// Package dispatch decides which agent answers what. A message in the main
// conversation starts a run of the coordinator. A new task starts a run of
// its worker, and so does a follow-up to a task that has stopped. A task
// that finishes or asks a question is reported in the main conversation,
// which starts the coordinator again so it can tell you.
//
// dispatch is the one place that joins chat, task and run, and it builds
// each run's input: history, notes and tools. It holds no state that
// matters after a restart; everything it reads is in the store.
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/run"
	"ellie/internal/task"
	"ellie/internal/tool"
	"ellie/internal/tool/builtin"
)

// MainSession is the run session of the coordinator. A worker's session is
// its task's ID.
const MainSession = "main"

// TopicMemoryUpdated is published when the notes change; its data is
// {"text": ...}.
const TopicMemoryUpdated = "memory.updated"

// DefaultHistory is how many main-conversation messages the coordinator
// reads unless told otherwise.
const DefaultHistory = 50

// systemPrefix marks messages from Ellie itself in the coordinator's
// history, which a model receives in the person's turn.
const systemPrefix = "(From Ellie, not from the person) "

// lateNote ends the coordinator's history when its own reply is the newest
// message, which happens when messages arrived while it was answering.
const lateNote = systemPrefix + "Messages arrived while you wrote your last reply, so it may not cover them. " +
	"Answer anything above that it did not cover. If it covered everything, reply with nothing."

// errNothingNew ends a coordinator job whose messages an earlier run
// already read.
var errNothingNew = errors.New("dispatch: nothing new to answer")

// Agent is one configured agent.
type Agent struct {
	Spec   agent.Spec // Spec.Name is set to the agent's name in Config.Agents
	Runner agent.Runner
	Tools  []string // names of built-in tools or of tools in Config.Tools
}

// Config says which agents exist and which one is the coordinator.
type Config struct {
	Coordinator string           // the agent that answers the main conversation
	Agents      map[string]Agent // every agent; all but the coordinator run tasks
	Tools       []tool.Tool      // tools other than the built-in ones
	History     int              // main-conversation messages the coordinator reads; 0 means DefaultHistory
	CatchUp     time.Duration    // how often Watch asks about delegated tasks; 0 means DefaultCatchUp
	Log         *slog.Logger     // nil means slog.Default()
}

// Memory is where the gateway's notes are kept.
type Memory interface {
	Memory(ctx context.Context) (string, error)
	SetMemory(ctx context.Context, text string) error
}

// Deps are the services a Dispatcher drives.
type Deps struct {
	Bus    *bus.Bus
	Chat   *chat.Service
	Tasks  *task.Service
	Runs   *run.Manager
	Memory Memory
}

// Dispatcher starts agent runs in answer to messages and tasks.
type Dispatcher struct {
	coordinator string
	agents      map[string]Agent
	workers     []string // sorted
	extra       []tool.Tool
	history     int
	catchUp     time.Duration
	log         *slog.Logger
	deps        Deps
	gateways    Gateways         // nil until Reach; then only read
	routines    builtin.Routines // nil until ManageRoutines; then only read

	mu    sync.Mutex
	seen  string            // ID of the newest main-conversation message a coordinator run has read
	asked map[string]string // by task ID, the question of a run that called wait_for_reply
}

// New checks the configuration and returns a Dispatcher. Every agent's tools
// must exist for its role: start_task and message_task are for the
// coordinator, update_task and wait_for_reply for workers, and the others
// for both.
func New(cfg Config, deps Deps) (*Dispatcher, error) {
	d := &Dispatcher{
		coordinator: cfg.Coordinator,
		agents:      make(map[string]Agent, len(cfg.Agents)),
		extra:       cfg.Tools,
		history:     cfg.History,
		catchUp:     cfg.CatchUp,
		log:         cfg.Log,
		deps:        deps,
		asked:       make(map[string]string),
	}
	if d.history <= 0 {
		d.history = DefaultHistory
	}
	if d.catchUp <= 0 {
		d.catchUp = DefaultCatchUp
	}
	if d.log == nil {
		d.log = slog.Default()
	}
	if _, ok := cfg.Agents[cfg.Coordinator]; !ok {
		return nil, fmt.Errorf("dispatch: the coordinator %q is not among the agents", cfg.Coordinator)
	}
	for name, a := range cfg.Agents {
		if a.Runner == nil {
			return nil, fmt.Errorf("dispatch: agent %s has no runner", name)
		}
		a.Spec.Name = name
		d.agents[name] = a
		if name != cfg.Coordinator {
			d.workers = append(d.workers, name)
		}
	}
	sort.Strings(d.workers)
	for _, t := range cfg.Tools {
		switch t.Spec().Name {
		case builtin.NameStartTask, builtin.NameMessageTask, builtin.NameUpdateTask, builtin.NameWaitForReply,
			builtin.NameMemoryWrite, builtin.NameListRoutines, builtin.NameSaveRoutine, builtin.NameDeleteRoutine:
			return nil, fmt.Errorf("dispatch: tool %s has the name of a built-in tool", t.Spec().Name)
		}
	}
	for name, a := range d.agents {
		if name == d.coordinator && len(d.workers) == 0 && slices.Contains(a.Tools, builtin.NameStartTask) {
			return nil, errors.New("dispatch: start_task needs at least one agent besides the coordinator")
		}
		taskID := ""
		if name != d.coordinator {
			taskID = "check"
		}
		if _, err := d.tools(context.Background(), a, taskID); err != nil {
			return nil, fmt.Errorf("dispatch: agent %s: %w", name, err)
		}
	}
	return d, nil
}

// Send adds a message from the person to the main conversation and starts
// the coordinator on it.
func (d *Dispatcher) Send(ctx context.Context, text string) (chat.Message, error) {
	m, err := d.deps.Chat.Send(ctx, chat.SendInput{Author: chat.AuthorUser, Text: text})
	if err != nil {
		return chat.Message{}, err
	}
	return m, d.submit(d.coordinatorJob())
}

// Workers returns the names of the agents that run tasks, sorted.
func (d *Dispatcher) Workers() []string {
	return slices.Clone(d.workers)
}

// StartTask creates a task with its own thread for the named worker and
// queues its run. An agent named with a gateway's path in front, such as
// "work/researcher", runs the task on that gateway below this one; the task
// returned is that gateway's.
func (d *Dispatcher) StartTask(ctx context.Context, title, brief, agentName string) (task.Task, error) {
	if i := strings.LastIndexByte(agentName, '/'); i >= 0 {
		return d.delegate(ctx, agentName[:i], title, brief, agentName[i+1:])
	}
	if !slices.Contains(d.workers, agentName) {
		return task.Task{}, protocol.Errorf(protocol.CodeBadRequest,
			"no agent named %q runs tasks; the agents are %s", agentName, strings.Join(d.workers, ", "))
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(brief) == "" {
		return task.Task{}, protocol.Errorf(protocol.CodeBadRequest, "a task needs a title and a brief")
	}
	thread, err := d.deps.Chat.CreateThread(ctx, title, "")
	if err != nil {
		return task.Task{}, err
	}
	t, err := d.deps.Tasks.Create(ctx, task.CreateInput{Title: title, Brief: brief, Agent: agentName, ThreadID: thread.ID})
	if err != nil {
		return task.Task{}, err
	}
	return t, d.submit(d.workerJob(t))
}

// CancelTask stops a task that is queued, running or waiting for a reply,
// and its run. If the task moves on while being canceled, such as when its
// run starts at that moment, the cancel is tried again while its new state
// can still be canceled.
func (d *Dispatcher) CancelTask(ctx context.Context, id string) (task.Task, error) {
	const attempts = 5
	for i := 1; ; i++ {
		t, err := d.deps.Tasks.Finish(ctx, id, task.Canceled, "Canceled by you.")
		if err == nil {
			d.deps.Runs.Stop(id)
			return t, nil
		}
		if protocol.CodeOf(err) != protocol.CodeConflict || i == attempts {
			return task.Task{}, err
		}
		if current, getErr := d.deps.Tasks.Get(ctx, id); getErr != nil || !task.CanMove(current.State, task.Canceled) {
			return task.Task{}, err
		}
	}
}

// MessageTask sends a follow-up to a task that has stopped: one that is
// done, failed or waiting for a reply. The task is queued again, the text
// is added to its thread and to the end of its agent's history, and its
// agent runs on from there. from is the person or, for the coordinator's
// message_task, AuthorAgent; the thread shows which.
//
// gateway is "" for a task on this gateway, or the path of a gateway below
// for a task started there from here; then the task returned is that
// gateway's, and this gateway follows it again until it reports.
func (d *Dispatcher) MessageTask(ctx context.Context, gateway, id, text string, from chat.Author) (task.Task, error) {
	if strings.TrimSpace(text) == "" {
		return task.Task{}, protocol.Errorf(protocol.CodeBadRequest, "a follow-up needs text")
	}
	if gateway != "" {
		return d.messageRemote(ctx, gateway, id, text)
	}
	t, err := d.deps.Tasks.Get(ctx, id)
	if err != nil {
		return task.Task{}, err
	}
	if !task.CanMove(t.State, task.Queued) {
		return task.Task{}, protocol.Errorf(protocol.CodeConflict,
			"task %s is %s; only a task that is done, failed or waiting for a reply takes a follow-up", id, t.State)
	}
	if _, ok := d.agents[t.Agent]; !ok || t.Agent == d.coordinator {
		return task.Task{}, protocol.Errorf(protocol.CodeConflict, "no agent named %q runs tasks any more", t.Agent)
	}
	// Moving first means that of two follow-ups at once only one is taken;
	// the run cannot start before submit, so the history is in place by then.
	if t, err = d.deps.Tasks.Transition(ctx, id, task.Queued); err != nil {
		return task.Task{}, err
	}
	turn, post := text, text
	if from == chat.AuthorUser {
		turn = personPrefix + text
	} else {
		from, post = chat.AuthorSystem, "From the coordinator: "+text
	}
	if err := d.appendTranscript(ctx, id, []provider.Message{provider.TextMessage(provider.RoleUser, turn)}); err != nil {
		return task.Task{}, errors.Join(err, d.fail(ctx, t, "Ellie could not save the follow-up."))
	}
	d.post(ctx, t.ThreadID, from, post)
	return t, d.submit(d.workerJob(t))
}

// personPrefix marks a follow-up from the person in a worker's history,
// where the brief and the coordinator's follow-ups have no mark.
const personPrefix = "(From the person) "

// Recover deals with the tasks a previous process left behind: those that
// were running have lost their run and fail, and those still queued are
// queued again. Call it before the run manager starts.
func (d *Dispatcher) Recover(ctx context.Context) error {
	for _, state := range []task.State{task.Working, task.NeedsInput} {
		tasks, err := d.deps.Tasks.InState(ctx, state)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			if err := d.fail(ctx, t, "Ellie stopped before the task finished."); err != nil {
				return err
			}
		}
	}
	queued, err := d.deps.Tasks.InState(ctx, task.Queued)
	if err != nil {
		return err
	}
	for _, t := range queued {
		if _, ok := d.agents[t.Agent]; !ok || t.Agent == d.coordinator {
			if err := d.fail(ctx, t, fmt.Sprintf("No agent named %q runs tasks any more.", t.Agent)); err != nil {
				return err
			}
			continue
		}
		if err := d.submit(d.workerJob(t)); err != nil {
			return err
		}
	}
	return nil
}

// Memory returns the gateway's notes.
func (d *Dispatcher) Memory(ctx context.Context) (string, error) {
	return d.deps.Memory.Memory(ctx)
}

// SetMemory replaces the gateway's notes and publishes memory.updated.
func (d *Dispatcher) SetMemory(ctx context.Context, text string) error {
	if err := d.deps.Memory.SetMemory(ctx, text); err != nil {
		return err
	}
	return d.deps.Bus.Publish(TopicMemoryUpdated, map[string]string{"text": text})
}

func (d *Dispatcher) submit(job run.Job) error {
	if err := d.deps.Runs.Submit(job); err != nil {
		if errors.Is(err, run.ErrClosed) {
			return protocol.Errorf(protocol.CodeUnavailable, "Ellie is shutting down")
		}
		return err
	}
	return nil
}

// coordinatorJob runs the coordinator on the main conversation. Its final
// answer becomes its reply there.
func (d *Dispatcher) coordinatorJob() run.Job {
	a := d.agents[d.coordinator]
	return run.Job{
		Session: MainSession,
		Runner:  a.Runner,
		Start: func(ctx context.Context) (agent.Input, error) {
			msgs, err := d.deps.Chat.List(ctx, "", chat.Page{Limit: d.history})
			if err != nil {
				return agent.Input{}, err
			}
			if !d.markRead(msgs) {
				return agent.Input{}, errNothingNew
			}
			return d.input(ctx, a, "", conversation(msgs))
		},
		Finish: func(ctx context.Context, res agent.Result, err error) {
			if errors.Is(err, errNothingNew) {
				return
			}
			if text := strings.TrimSpace(res.Text); text != "" {
				d.post(ctx, "", chat.AuthorAgent, text)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				d.post(ctx, "", chat.AuthorSystem, fmt.Sprintf("The coordinator stopped before finishing: %v", err))
			}
		},
	}
}

// markRead records that a run is reading msgs, and reports whether any of
// them is news to the coordinator: a message from the person or from Ellie
// after the newest one an earlier run read.
func (d *Dispatcher) markRead(msgs []chat.Message) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	start := 0
	for i, m := range msgs {
		if m.ID == d.seen {
			start = i + 1
		}
	}
	if len(msgs) > 0 {
		d.seen = msgs[len(msgs)-1].ID
	}
	return slices.ContainsFunc(msgs[start:], func(m chat.Message) bool { return m.Author != chat.AuthorAgent })
}

// conversation turns main-conversation messages into a model's history:
// the person's and Ellie's messages in the user's turn, the coordinator's
// in its own, with neighbouring messages of one side joined. A model's
// history must start with the user and end with the user, so leading
// replies are dropped and a trailing reply is followed by lateNote.
func conversation(msgs []chat.Message) []provider.Message {
	var history []provider.Message
	for _, m := range msgs {
		role, text := provider.RoleUser, m.Text
		switch m.Author {
		case chat.AuthorAgent:
			role = provider.RoleAssistant
		case chat.AuthorSystem:
			text = systemPrefix + text
		}
		n := len(history)
		switch {
		case n == 0 && role == provider.RoleAssistant:
			continue
		case n > 0 && history[n-1].Role == role:
			history[n-1].Parts[0].Text += "\n\n" + text
		default:
			history = append(history, provider.TextMessage(role, text))
		}
	}
	if n := len(history); n > 0 && history[n-1].Role == provider.RoleAssistant {
		history = append(history, provider.TextMessage(provider.RoleUser, lateNote))
	}
	return history
}

// workerJob runs a task's agent. Its final answer becomes the task's
// report.
func (d *Dispatcher) workerJob(t task.Task) run.Job {
	a := d.agents[t.Agent]
	return run.Job{
		Session: t.ID,
		Runner:  a.Runner,
		Start: func(ctx context.Context) (agent.Input, error) {
			if _, err := d.deps.Tasks.Transition(ctx, t.ID, task.Working); err != nil {
				return agent.Input{}, err
			}
			history, err := d.taskHistory(ctx, t)
			if err != nil {
				return agent.Input{}, err
			}
			return d.input(ctx, a, t.ID, history)
		},
		Waiting: func(ctx context.Context, waiting bool) {
			to := task.Working
			if waiting {
				to = task.NeedsInput
			}
			if _, err := d.deps.Tasks.Transition(ctx, t.ID, to); err != nil {
				d.log.Warn("move task while it waits for approval", "task_id", t.ID, "to", to, "error", err)
			}
		},
		Finish: func(ctx context.Context, res agent.Result, err error) {
			d.finishTask(ctx, t, res, err)
		},
	}
}

// taskHistory returns the task's transcript as a model's history. A task
// that has not run yet starts from its brief, which is saved as the first
// entry of its transcript. Neighbouring messages of one role are joined: a
// follow-up to a run that stopped after tool results would otherwise make
// two user turns in a row.
func (d *Dispatcher) taskHistory(ctx context.Context, t task.Task) ([]provider.Message, error) {
	entries, err := d.deps.Tasks.Transcript(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		brief := []provider.Message{provider.TextMessage(provider.RoleUser, t.Brief)}
		return brief, d.appendTranscript(ctx, t.ID, brief)
	}
	var history []provider.Message
	for i, e := range entries {
		var m provider.Message
		if err := json.Unmarshal(e, &m); err != nil {
			return nil, fmt.Errorf("dispatch: transcript of task %s, entry %d: %w", t.ID, i+1, err)
		}
		if n := len(history); n > 0 && history[n-1].Role == m.Role {
			history[n-1].Parts = append(history[n-1].Parts, m.Parts...)
			continue
		}
		history = append(history, m)
	}
	return history, nil
}

func (d *Dispatcher) appendTranscript(ctx context.Context, taskID string, msgs []provider.Message) error {
	entries := make([]json.RawMessage, len(msgs))
	for i, m := range msgs {
		data, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("dispatch: encode transcript of task %s: %w", taskID, err)
		}
		entries[i] = data
	}
	return d.deps.Tasks.AppendTranscript(ctx, taskID, entries)
}

// finishTask records what a worker's run returned and reports the task. A
// run that asked a question with wait_for_reply and ended well leaves the
// task blocked, with the question as its report.
func (d *Dispatcher) finishTask(ctx context.Context, t task.Task, res agent.Result, runErr error) {
	d.mu.Lock()
	question := d.asked[t.ID]
	delete(d.asked, t.ID)
	d.mu.Unlock()
	if len(res.Messages) > 0 {
		if err := d.appendTranscript(ctx, t.ID, res.Messages); err != nil {
			d.log.Error("save transcript", "task_id", t.ID, "error", err)
		}
	}
	report := strings.TrimSpace(res.Text)
	var err error
	switch {
	case errors.Is(runErr, context.Canceled):
		err = d.fail(ctx, t, "Ellie stopped before the task finished.")
	case runErr != nil:
		err = d.fail(ctx, t, fmt.Sprintf("The run failed: %v", runErr))
	case report == "":
		err = d.fail(ctx, t, "The agent stopped without writing an answer.")
	default:
		to := task.Done
		if question != "" {
			to, report = task.Blocked, question
		}
		var stopped task.Task
		if stopped, err = d.deps.Tasks.Finish(ctx, t.ID, to, report); err == nil {
			d.report(ctx, stopped)
		}
	}
	// A conflict means the task was canceled or already finished, so there
	// is nothing to report.
	if err != nil && protocol.CodeOf(err) != protocol.CodeConflict {
		d.log.Error("finish task", "task_id", t.ID, "error", err)
	}
}

// fail moves a task to failed with report and reports it.
func (d *Dispatcher) fail(ctx context.Context, t task.Task, report string) error {
	failed, err := d.deps.Tasks.Finish(ctx, t.ID, task.Failed, report)
	if err != nil {
		return err
	}
	d.report(ctx, failed)
	return nil
}

// report posts the report of a task that stopped in its thread and a note
// in the main conversation, and starts the coordinator so it can pass it on.
func (d *Dispatcher) report(ctx context.Context, t task.Task) {
	author := chat.AuthorAgent
	if t.State == task.Failed || t.State == task.Canceled {
		author = chat.AuthorSystem
	}
	d.post(ctx, t.ThreadID, author, t.Report)
	d.announce(ctx, t.Title, t.ID, t.State, t.Report)
}

// announce posts a note in the main conversation that a task stopped in
// state, and starts the coordinator so it can pass the report on. which
// names the task, such as its ID.
func (d *Dispatcher) announce(ctx context.Context, title, which string, state task.State, report string) {
	outcome, label := string(state), "Its report"
	switch state {
	case task.Done:
		outcome = "is done"
	case task.Blocked:
		outcome, label = "is waiting for a reply", "Its question"
	}
	d.post(ctx, "", chat.AuthorSystem, fmt.Sprintf("Task %q (%s) %s. %s:\n\n%s", title, which, outcome, label, report))
	if err := d.submit(d.coordinatorJob()); err != nil {
		d.log.Warn("start the coordinator on a task report", "task", which, "error", err)
	}
}

// post adds a message, logging a failure: it is called where there is no
// caller to return an error to.
func (d *Dispatcher) post(ctx context.Context, threadID string, author chat.Author, text string) {
	if _, err := d.deps.Chat.Send(ctx, chat.SendInput{ThreadID: threadID, Author: author, Text: text}); err != nil {
		d.log.Error("post message", "thread_id", threadID, "error", err)
	}
}

// input builds a run's input: the agent's spec with the notes added to its
// instructions, the history, and its tools. taskID is "" for the
// coordinator.
func (d *Dispatcher) input(ctx context.Context, a Agent, taskID string, history []provider.Message) (agent.Input, error) {
	notes, err := d.deps.Memory.Memory(ctx)
	if err != nil {
		return agent.Input{}, err
	}
	tools, err := d.tools(ctx, a, taskID)
	if err != nil {
		return agent.Input{}, err
	}
	spec := a.Spec
	if strings.TrimSpace(notes) != "" {
		spec.SystemPrompt = strings.TrimSpace(spec.SystemPrompt + "\n\n## Your notes\n\n" + notes)
	}
	return agent.Input{Spec: spec, History: history, Tools: tools}, nil
}

// tools returns an agent's tools for one run, with the built-in ones bound
// to the run's task, or to the main conversation when taskID is "". The
// coordinator's start_task offers the agents of the gateways below that are
// up now as well as this gateway's.
func (d *Dispatcher) tools(ctx context.Context, a Agent, taskID string) ([]tool.Tool, error) {
	all := append([]tool.Tool{
		builtin.MemoryWrite(d),
		builtin.ListRoutines(routineTools{d}),
		builtin.SaveRoutine(routineTools{d}, d.workers),
		builtin.DeleteRoutine(routineTools{d}),
	}, d.extra...)
	if taskID == "" {
		agents := d.workers
		if slices.Contains(a.Tools, builtin.NameStartTask) {
			agents = append(slices.Clone(d.workers), d.remoteAgents(ctx)...)
		}
		all = append(all, builtin.StartTask(taskTools{d}, agents), builtin.MessageTask(taskTools{d}))
	} else {
		all = append(all, builtin.UpdateTask(taskTools{d}, taskID), builtin.WaitForReply(taskTools{d}, taskID))
	}
	reg, err := tool.NewRegistry(all...)
	if err != nil {
		return nil, err
	}
	return reg.Lookup(a.Tools...)
}

// taskTools adapts a Dispatcher to builtin.Tasks.
type taskTools struct{ d *Dispatcher }

func (tt taskTools) StartTask(ctx context.Context, title, brief, agentName string) (string, error) {
	t, err := tt.d.StartTask(ctx, title, brief, agentName)
	if i := strings.LastIndexByte(agentName, '/'); i >= 0 && err == nil {
		return fmt.Sprintf("%s on gateway %s", t.ID, agentName[:i]), nil
	}
	return t.ID, err
}

func (tt taskTools) MessageTask(ctx context.Context, gateway, taskID, text string) (string, error) {
	if _, err := tt.d.MessageTask(ctx, gateway, taskID, text, chat.AuthorAgent); err != nil {
		return "", err
	}
	return fmt.Sprintf("Sent. Task %s runs again; its new report comes back to you.", taskID), nil
}

func (tt taskTools) Ask(_ context.Context, taskID, question string) error {
	tt.d.mu.Lock()
	defer tt.d.mu.Unlock()
	tt.d.asked[taskID] = question
	return nil
}

func (tt taskTools) SetSteps(ctx context.Context, taskID string, steps []builtin.Step) error {
	converted := make([]task.Step, len(steps))
	for i, st := range steps {
		converted[i] = task.Step(st)
	}
	_, err := tt.d.deps.Tasks.SetSteps(ctx, taskID, converted)
	return err
}

// ManageRoutines gives the routine tools the gateway's routines. Call it
// before any run starts.
func (d *Dispatcher) ManageRoutines(r builtin.Routines) {
	d.routines = r
}

// routineTools adapts the routines given to ManageRoutines to
// builtin.Routines, so the tools can be built before they are given.
type routineTools struct{ d *Dispatcher }

func (rt routineTools) get() (builtin.Routines, error) {
	if rt.d.routines == nil {
		return nil, errors.New("this gateway has no routines")
	}
	return rt.d.routines, nil
}

func (rt routineTools) ListRoutines(ctx context.Context) ([]builtin.Routine, error) {
	r, err := rt.get()
	if err != nil {
		return nil, err
	}
	return r.ListRoutines(ctx)
}

func (rt routineTools) SaveRoutine(ctx context.Context, in builtin.Routine) (builtin.Routine, error) {
	r, err := rt.get()
	if err != nil {
		return builtin.Routine{}, err
	}
	return r.SaveRoutine(ctx, in)
}

func (rt routineTools) DeleteRoutine(ctx context.Context, id string) error {
	r, err := rt.get()
	if err != nil {
		return err
	}
	return r.DeleteRoutine(ctx, id)
}
