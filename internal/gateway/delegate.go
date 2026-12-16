package gateway

import (
	"context"
	"encoding/json"
	"fmt"

	"ellie/internal/dispatch"
	"ellie/internal/protocol"
	"ellie/internal/task"
)

// MethodDelegationList lists the tasks this gateway started on gateways
// below it.
const MethodDelegationList = "delegation.list"

// DelegationListResult is the most recently changed delegated tasks first.
type DelegationListResult struct {
	Delegations []task.Delegation `json:"delegations"`
}

func (g *Gateway) delegationList(ctx context.Context, p TaskListParams) (DelegationListResult, error) {
	ds, err := g.deps.Tasks.Delegations(ctx, p.Limit)
	return DelegationListResult{Delegations: nonNil(ds)}, err
}

// below lets the dispatcher reach the gateways below g through g's own
// methods, so a task on a grandchild goes through the child like any other
// request.
type below struct{ g *Gateway }

var _ dispatch.Gateways = below{}

// Below asks every gateway below g that is up for its agents, depth first.
// One that does not answer is left out, with those below it.
func (b below) Below(ctx context.Context) []dispatch.Remote {
	var out []dispatch.Remote
	var walk func(path protocol.Path, children []ChildStatus)
	walk = func(path protocol.Path, children []ChildStatus) {
		for _, c := range children {
			if !c.Up {
				continue
			}
			p := path.Child(c.ID)
			var info InfoResult
			if err := b.call(ctx, p, MethodInfo, nil, &info); err != nil {
				continue
			}
			if len(info.Agents) > 0 {
				out = append(out, dispatch.Remote{Path: string(p), Agents: info.Agents})
			}
			walk(p, info.Children)
		}
	}
	own, _ := b.g.info(ctx, Empty{})
	walk("", own.Children)
	return out
}

func (b below) StartTask(ctx context.Context, path, title, brief, agentName string) (task.Task, error) {
	var t task.Task
	err := b.call(ctx, protocol.Path(path), MethodTaskCreate, TaskCreateParams{Title: title, Brief: brief, Agent: agentName}, &t)
	return t, err
}

func (b below) MessageTask(ctx context.Context, path, id, text string) (task.Task, error) {
	var t task.Task
	err := b.call(ctx, protocol.Path(path), MethodTaskMessage, TaskMessageParams{ID: id, Text: text}, &t)
	return t, err
}

func (b below) Task(ctx context.Context, path, id string) (task.Task, error) {
	var r TaskGetResult
	err := b.call(ctx, protocol.Path(path), MethodTaskGet, IDParams{ID: id}, &r)
	return r.Task, err
}

// call runs method on the gateway at path and decodes its result into out.
// path must not be empty: these calls are for gateways below.
func (b below) call(ctx context.Context, path protocol.Path, method string, params, out any) error {
	if path == "" {
		return protocol.Errorf(protocol.CodeBadRequest, "no gateway named")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode %s params: %w", method, err)
	}
	data, err := b.g.Call(ctx, protocol.Request{Method: method, Target: path, Params: raw})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode %s result from %s: %w", method, path, err)
	}
	return nil
}
