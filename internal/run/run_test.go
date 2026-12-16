package run

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/provider"
)

// runnerFunc adapts a function to agent.Runner.
type runnerFunc func(ctx context.Context, in agent.Input, emit func(agent.Event)) (agent.Result, error)

func (f runnerFunc) Run(ctx context.Context, in agent.Input, emit func(agent.Event)) (agent.Result, error) {
	return f(ctx, in, emit)
}

// answer is a runner that replies at once.
func answer(text string) agent.Runner {
	return runnerFunc(func(_ context.Context, _ agent.Input, emit func(agent.Event)) (agent.Result, error) {
		emit(agent.Event{Kind: agent.EventDelta, Text: text})
		return agent.Result{Text: text, Stop: provider.StopEnd}, nil
	})
}

// block is a runner that waits until release is closed or its run is
// stopped.
func block(release <-chan struct{}) agent.Runner {
	return runnerFunc(func(ctx context.Context, _ agent.Input, _ func(agent.Event)) (agent.Result, error) {
		select {
		case <-release:
			return agent.Result{Text: "released"}, nil
		case <-ctx.Done():
			return agent.Result{}, ctx.Err()
		}
	})
}

// outcome is what a job's Finish hook was called with.
type outcome struct {
	session string
	res     agent.Result
	err     error
}

// recorder collects what jobs' hooks were called with.
type recorder struct {
	mu       sync.Mutex
	started  []string
	finished []outcome
}

func (r *recorder) job(session string, runner agent.Runner) Job {
	return Job{
		Session: session,
		Runner:  runner,
		Start: func(context.Context) (agent.Input, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.started = append(r.started, session)
			return agent.Input{}, nil
		},
		Finish: func(_ context.Context, res agent.Result, err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.finished = append(r.finished, outcome{session, res, err})
		},
	}
}

func (r *recorder) snapshot() ([]string, []outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.started...), append([]outcome(nil), r.finished...)
}

// newManager returns a Manager that logs nothing.
func newManager(limit int, b *bus.Bus) *Manager {
	return New(Config{Limit: limit, Log: slog.New(slog.DiscardHandler)}, b)
}

// start runs m until the test's bubble ends, and returns a function that
// stops it and returns Run's error.
func start(t *testing.T, m *Manager) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	synctest.Wait() // let Run take over before the test submits jobs
	return func() error {
		cancel()
		return <-done
	}
}

func TestRunPublishesInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bus.New(0)
		sub := b.Subscribe(t.Context(), nil)
		m := newManager(0, b)
		stop := start(t, m)
		var r recorder

		if err := m.Submit(r.job("main", answer("Hello."))); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		_, finished := r.snapshot()
		if len(finished) != 1 || finished[0].res.Text != "Hello." || finished[0].err != nil {
			t.Fatalf("finished = %+v, want one run that answered Hello.", finished)
		}
		var topics []string
		var runIDs []string
		for range 3 {
			e := <-sub.Events()
			topics = append(topics, e.Topic)
			var data struct {
				RunID   string `json:"runId"`
				Session string `json:"session"`
			}
			if err := json.Unmarshal(e.Data, &data); err != nil {
				t.Fatal(err)
			}
			if data.Session != "main" {
				t.Errorf("%s event session = %q, want main", e.Topic, data.Session)
			}
			runIDs = append(runIDs, data.RunID)
		}
		want := []string{TopicStarted, string(agent.EventDelta), TopicFinished}
		if strings.Join(topics, " ") != strings.Join(want, " ") {
			t.Errorf("topics = %v, want %v", topics, want)
		}
		if runIDs[0] == "" || runIDs[0] != runIDs[1] || runIDs[1] != runIDs[2] {
			t.Errorf("run IDs = %v, want one ID on every event", runIDs)
		}
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}

func TestLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(2, bus.New(0))
		stop := start(t, m)
		var r recorder
		release := make(chan struct{})
		for _, s := range []string{"a", "b", "c"} {
			if err := m.Submit(r.job(s, block(release))); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		started, _ := r.snapshot()
		slices.Sort(started)
		if strings.Join(started, "") != "ab" {
			t.Errorf("started = %v with a limit of 2, want a and b", started)
		}

		close(release)
		synctest.Wait()
		if started, finished := r.snapshot(); len(started) != 3 || len(finished) != 3 {
			t.Errorf("after release: %d started and %d finished, want 3 and 3", len(started), len(finished))
		}
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}

func TestOneRunPerSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(0, bus.New(0))
		stop := start(t, m)
		var r recorder
		release := make(chan struct{})

		first := r.job("main", block(release))
		replaced := r.job("main", answer("replaced"))
		replaced.Start = func(context.Context) (agent.Input, error) {
			t.Error("a replaced job was started")
			return agent.Input{}, nil
		}
		for _, j := range []Job{first, replaced, r.job("main", answer("latest"))} {
			if err := m.Submit(j); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if started, _ := r.snapshot(); len(started) != 1 {
			t.Fatalf("started %d jobs in one session at once, want 1", len(started))
		}

		close(release)
		synctest.Wait()
		_, finished := r.snapshot()
		if len(finished) != 2 || finished[0].res.Text != "released" || finished[1].res.Text != "latest" {
			t.Errorf("finished = %+v, want the first job, then the latest", finished)
		}
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}

func TestStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(0, bus.New(0))
		stopManager := start(t, m)
		var r recorder

		for _, j := range []Job{r.job("task", block(nil)), r.job("task", answer("never"))} {
			if err := m.Submit(j); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if !m.Stop("task") {
			t.Fatal("Stop(task) = false, want true")
		}
		synctest.Wait()

		started, finished := r.snapshot()
		if len(started) != 1 || len(finished) != 1 || !errors.Is(finished[0].err, context.Canceled) {
			t.Errorf("started %v, finished %+v; want one run, stopped with context.Canceled", started, finished)
		}
		if m.Stop("task") || m.Stop("unknown") {
			t.Error("Stop of an idle session = true, want false")
		}
		if err := stopManager(); err != nil {
			t.Error(err)
		}
	})
}

func TestApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(0, bus.New(0))
		stop := start(t, m)
		var (
			r       recorder
			waiting []bool
		)
		job := r.job("task", runnerFunc(func(ctx context.Context, in agent.Input, _ func(agent.Event)) (agent.Result, error) {
			ok, err := in.Approve(ctx, provider.ToolCall{ID: "call_1", Name: "send", Input: json.RawMessage(`{}`)})
			if err != nil {
				return agent.Result{}, err
			}
			if !ok {
				return agent.Result{Text: "denied"}, nil
			}
			return agent.Result{Text: "approved"}, nil
		}))
		job.Waiting = func(_ context.Context, w bool) { waiting = append(waiting, w) }
		if err := m.Submit(job); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if p := m.Pending(); len(p) != 1 || p[0].CallID != "call_1" || p[0].Session != "task" || p[0].Tool != "send" {
			t.Errorf("Pending() = %+v, want the one waiting call", p)
		}
		if err := m.Decide("call_unknown", true); protocol.CodeOf(err) != protocol.CodeNotFound {
			t.Errorf("Decide(unknown) error = %v, want not_found", err)
		}
		if err := m.Decide("call_1", true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		_, finished := r.snapshot()
		if len(finished) != 1 || finished[0].res.Text != "approved" {
			t.Errorf("finished = %+v, want an approved run", finished)
		}
		if p := m.Pending(); len(p) != 0 {
			t.Errorf("Pending() after the decision = %+v, want none", p)
		}
		if len(waiting) != 2 || !waiting[0] || waiting[1] {
			t.Errorf("Waiting hook calls = %v, want [true false]", waiting)
		}
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}

func TestFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(0, bus.New(0))
		stop := start(t, m)
		var r recorder

		panics := r.job("panics", runnerFunc(func(context.Context, agent.Input, func(agent.Event)) (agent.Result, error) {
			panic("tool exploded")
		}))
		noInput := r.job("no-input", runnerFunc(func(context.Context, agent.Input, func(agent.Event)) (agent.Result, error) {
			t.Error("the runner ran although Start failed")
			return agent.Result{}, nil
		}))
		noInput.Start = func(context.Context) (agent.Input, error) { return agent.Input{}, errors.New("no history") }
		for _, j := range []Job{panics, noInput, r.job("after", answer("still working"))} {
			if err := m.Submit(j); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()

		_, finished := r.snapshot()
		got := make(map[string]outcome)
		for _, o := range finished {
			got[o.session] = o
		}
		if err := got["panics"].err; err == nil || !strings.Contains(err.Error(), "tool exploded") {
			t.Errorf("panicking run error = %v, want the panic value", err)
		}
		if err := got["no-input"].err; err == nil || err.Error() != "no history" {
			t.Errorf("run whose Start failed: error = %v, want Start's error", err)
		}
		if o := got["after"]; o.err != nil || o.res.Text != "still working" {
			t.Errorf("run after the failures = %+v, want it to answer", o)
		}
		if err := m.Submit(Job{Session: "x"}); err == nil {
			t.Error("Submit of a job without hooks succeeded, want an error")
		}
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}

func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManager(1, bus.New(0))
		var r recorder

		// Jobs submitted before Run wait for it.
		for _, j := range []Job{r.job("running", block(nil)), r.job("waiting", answer("never"))} {
			if err := m.Submit(j); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if started, _ := r.snapshot(); len(started) != 0 {
			t.Fatalf("%d jobs started before Run, want none", len(started))
		}

		stop := start(t, m)
		synctest.Wait()
		if err := stop(); err != nil {
			t.Fatal(err)
		}

		started, finished := r.snapshot()
		if len(started) != 1 || len(finished) != 1 || !errors.Is(finished[0].err, context.Canceled) {
			t.Errorf("started %v, finished %+v; want the running job stopped and the waiting one dropped", started, finished)
		}
		if err := m.Submit(r.job("late", answer("no"))); !errors.Is(err, ErrClosed) {
			t.Errorf("Submit after shutdown: error = %v, want ErrClosed", err)
		}
		if err := m.Run(t.Context()); err == nil {
			t.Error("a second Run succeeded, want an error")
		}
	})
}
