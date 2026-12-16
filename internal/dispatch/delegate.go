package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ellie/internal/protocol"
	"ellie/internal/task"
)

// Remote is a gateway below this one and the agents that run tasks there.
type Remote struct {
	Path   string   // relative to this gateway, such as "work/lab"
	Agents []string // sorted
}

// Gateways reaches the gateways below this one, so that the coordinator can
// start tasks there. The gateway fills it with its children; see Reach.
type Gateways interface {
	// Below returns the gateways below this one that are up now.
	Below(ctx context.Context) []Remote
	// StartTask creates a task for agent on the gateway at path.
	StartTask(ctx context.Context, path, title, brief, agent string) (task.Task, error)
	// Task returns the task with the given ID on the gateway at path.
	Task(ctx context.Context, path, id string) (task.Task, error)
	// MessageTask sends a follow-up to the task with the given ID on the
	// gateway at path.
	MessageTask(ctx context.Context, path, id, text string) (task.Task, error)
}

// DefaultCatchUp is how often Watch asks gateways below about the tasks it
// started there, in case it missed their events while they were down.
const DefaultCatchUp = time.Minute

// remoteTimeout bounds each call Ellie makes to a gateway below on its own
// account, so a slow one cannot hold up a run or the watch.
const remoteTimeout = 10 * time.Second

// Reach lets the coordinator start tasks on the gateways below this one.
// Call it before Watch and before any run starts.
func (d *Dispatcher) Reach(g Gateways) {
	d.gateways = g
}

// delegate starts a task on the gateway at path and records it, so that
// Watch reports it when it finishes.
func (d *Dispatcher) delegate(ctx context.Context, path, title, brief, agentName string) (task.Task, error) {
	if d.gateways == nil || path == "" {
		return task.Task{}, protocol.Errorf(protocol.CodeBadRequest, "no agent named %q runs tasks", path+"/"+agentName)
	}
	t, err := d.gateways.StartTask(ctx, path, title, brief, agentName)
	if err != nil {
		return task.Task{}, err
	}
	if _, err := d.deps.Tasks.Delegate(ctx, path, t); err != nil {
		return task.Task{}, fmt.Errorf("record the task %s started on %s: %w", t.ID, path, err)
	}
	// The task may have moved on before it was recorded, and its events
	// with it, so look once now.
	d.check(ctx, path, t.ID)
	return t, nil
}

// messageRemote sends a follow-up to a task started from here on the
// gateway at path, and records its new state so that Watch follows it again.
func (d *Dispatcher) messageRemote(ctx context.Context, path, id, text string) (task.Task, error) {
	if d.gateways == nil {
		return task.Task{}, protocol.Errorf(protocol.CodeBadRequest, "there are no gateways below this one")
	}
	if _, err := d.deps.Tasks.DelegationOf(ctx, path, id); err != nil {
		return task.Task{}, err
	}
	t, err := d.gateways.MessageTask(ctx, path, id, text)
	if err != nil {
		return task.Task{}, err
	}
	d.track(ctx, path, t)
	return t, nil
}

// remoteAgents returns the agents of the gateways below, named as start_task
// takes them: the gateway's path, a slash, and the agent's name.
func (d *Dispatcher) remoteAgents(ctx context.Context) []string {
	if d.gateways == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	var names []string
	for _, r := range d.gateways.Below(ctx) {
		for _, a := range r.Agents {
			names = append(names, r.Path+"/"+a)
		}
	}
	return names
}

// Watch follows the tasks this gateway started on gateways below it until
// ctx ends, and reports each one that finishes to the main conversation. It
// learns of changes from their events, and every catchUp from asking, for
// those whose events it missed.
func (d *Dispatcher) Watch(ctx context.Context) {
	if d.gateways == nil {
		return
	}
	sub := d.deps.Bus.Subscribe(ctx, func(e protocol.Event) bool {
		return e.Source != "" && e.Topic == task.TopicUpdated
	})
	tick := time.NewTicker(d.catchUp)
	defer tick.Stop()
	d.catchUpAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.Events():
			if !ok {
				return
			}
			var t task.Task
			if err := json.Unmarshal(e.Data, &t); err != nil {
				d.log.Warn("decode a task event from below", "source", e.Source, "error", err)
				continue
			}
			d.track(ctx, string(e.Source), t)
		case <-tick.C:
			d.catchUpAll(ctx)
		}
	}
}

// catchUpAll asks about every delegated task last seen unfinished.
func (d *Dispatcher) catchUpAll(ctx context.Context) {
	open, err := d.deps.Tasks.OpenDelegations(ctx)
	if err != nil {
		if ctx.Err() == nil {
			d.log.Error("list delegated tasks", "error", err)
		}
		return
	}
	for _, dl := range open {
		d.check(ctx, dl.Gateway, dl.TaskID)
	}
}

// check asks the gateway at path how its task stands and records it. A
// gateway that cannot be reached is asked again later; one that no longer
// has the task fails it here.
func (d *Dispatcher) check(ctx context.Context, path, id string) {
	callCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	t, err := d.gateways.Task(callCtx, path, id)
	switch {
	case protocol.CodeOf(err) == protocol.CodeNotFound:
		t = task.Task{ID: id, State: task.Failed, Report: fmt.Sprintf("Gateway %s no longer has this task.", path)}
	case err != nil:
		return
	}
	d.track(ctx, path, t)
}

// track records that a delegated task is in t.State, and reports it if
// this is the change that stopped it. A task you canceled is not reported,
// as on this gateway.
func (d *Dispatcher) track(ctx context.Context, path string, t task.Task) {
	dl, moved, err := d.deps.Tasks.Track(ctx, path, t)
	if err != nil {
		if ctx.Err() == nil {
			d.log.Error("record a delegated task", "gateway", path, "task_id", t.ID, "error", err)
		}
		return
	}
	if !moved || !t.State.Stopped() || t.State == task.Canceled {
		return
	}
	d.announce(ctx, dl.Title, dl.TaskID+" on gateway "+dl.Gateway, t.State, t.Report)
}
