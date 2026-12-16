package gateway

import (
	"context"

	"ellie/internal/dispatch"
	"ellie/internal/protocol"
	"ellie/internal/routine"
	"ellie/internal/task"
	"ellie/internal/tool/builtin"
)

// RoutineListResult is every routine, oldest first.
type RoutineListResult struct {
	Routines []routine.Routine `json:"routines"`
}

// RoutineUpdateParams names a routine and what to set on it.
type RoutineUpdateParams struct {
	ID string `json:"id"`
	routine.Input
}

func (g *Gateway) routineList(ctx context.Context, _ Empty) (RoutineListResult, error) {
	rs, err := g.deps.Routines.List(ctx)
	return RoutineListResult{Routines: nonNil(rs)}, err
}

func (g *Gateway) routineCreate(ctx context.Context, p routine.Input) (routine.Routine, error) {
	return g.deps.Routines.Create(ctx, p)
}

func (g *Gateway) routineUpdate(ctx context.Context, p RoutineUpdateParams) (routine.Routine, error) {
	return g.deps.Routines.Update(ctx, p.ID, p.Input)
}

func (g *Gateway) routineDelete(ctx context.Context, p IDParams) (Empty, error) {
	return Empty{}, g.deps.Routines.Delete(ctx, p.ID)
}

func (g *Gateway) routineRun(ctx context.Context, p IDParams) (routine.Routine, error) {
	return g.deps.Routines.RunNow(ctx, p.ID)
}

// RoutineTasks returns the routine.Tasks that starts a routine's tasks the
// way task.create does, so they run, wait for approval and report like any
// other.
func RoutineTasks(d *dispatch.Dispatcher, tasks *task.Service) routine.Tasks {
	return routineTasks{d: d, tasks: tasks}
}

type routineTasks struct {
	d     *dispatch.Dispatcher
	tasks *task.Service
}

func (r routineTasks) Start(ctx context.Context, title, brief, agent string) (string, error) {
	t, err := r.d.StartTask(ctx, title, brief, agent)
	return t.ID, err
}

func (r routineTasks) Finished(ctx context.Context, id string) (bool, error) {
	t, err := r.tasks.Get(ctx, id)
	if protocol.CodeOf(err) == protocol.CodeNotFound {
		return true, nil
	}
	return t.State.Stopped(), err
}

// routineTools lets agents manage routines through the routine tools, with
// the same checks as the routine methods.
type routineTools struct{ s *routine.Service }

// nextFormat shows when a routine runs next, in the gateway's time zone.
const nextFormat = "Mon Jan 2 15:04 MST"

func toBuiltin(r routine.Routine) builtin.Routine {
	out := builtin.Routine{ID: r.ID, Name: r.Name, Schedule: r.Schedule, Prompt: r.Prompt, Agent: r.Agent, Enabled: r.Enabled}
	if r.NextAt != nil {
		out.Next = r.NextAt.Format(nextFormat)
	}
	return out
}

func (rt routineTools) ListRoutines(ctx context.Context) ([]builtin.Routine, error) {
	rs, err := rt.s.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]builtin.Routine, len(rs))
	for i, r := range rs {
		out[i] = toBuiltin(r)
	}
	return out, nil
}

func (rt routineTools) SaveRoutine(ctx context.Context, r builtin.Routine) (builtin.Routine, error) {
	in := routine.Input{Name: r.Name, Schedule: r.Schedule, Prompt: r.Prompt, Agent: r.Agent, Enabled: r.Enabled}
	var saved routine.Routine
	var err error
	if r.ID == "" {
		saved, err = rt.s.Create(ctx, in)
	} else {
		saved, err = rt.s.Update(ctx, r.ID, in)
	}
	return toBuiltin(saved), err
}

func (rt routineTools) DeleteRoutine(ctx context.Context, id string) error {
	return rt.s.Delete(ctx, id)
}
