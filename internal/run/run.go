// Package run decides when agent runs start, and stops them. A gateway runs
// at most a fixed number of agents at once, runs in one session never
// overlap, and every run can be stopped.
//
// A session is any name the caller chooses for a line of work, such as the
// main conversation or one task. run knows nothing about chats, tasks or
// storage: the caller passes hooks that load a run's input and keep its
// result. run imports agent, tool, provider, bus and protocol.
package run

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/tool"
)

// Event topics published by this package, besides the agent's own
// (run.delta, run.tool_call, approval.requested and run.tool_result), which
// are published with the same topic as their agent.EventKind.
const (
	TopicStarted  = "run.started"
	TopicFinished = "run.finished"
)

// DefaultLimit is the number of runs a Manager allows at once unless told
// otherwise.
const DefaultLimit = 4

// finishTimeout bounds a job's Finish hook, which runs even after the run's
// context has ended.
const finishTimeout = 30 * time.Second

// ErrClosed means the Manager has stopped and takes no more jobs.
var ErrClosed = errors.New("run: manager is closed")

// Job is one agent run to schedule.
type Job struct {
	Session string       // jobs in one session run one at a time
	Runner  agent.Runner // runs the agent

	// Start is called when the job gets a run slot, and returns the run's
	// input. Reading the input this late means a job that waited sees the
	// newest state. An error ends the job: Finish is called with it.
	Start func(ctx context.Context) (agent.Input, error)

	// Waiting, if set, is called with true when the run starts waiting for a
	// person to approve a tool call, and with false when it is approved or
	// denied.
	Waiting func(ctx context.Context, waiting bool)

	// Finish is called once with what the run returned, also when it failed
	// or was stopped. Its context is not canceled when the run's is, so it
	// can still record the outcome.
	Finish func(ctx context.Context, res agent.Result, err error)
}

// Config sets up a Manager.
type Config struct {
	Limit int          // runs allowed at once; 0 means DefaultLimit
	Log   *slog.Logger // nil means slog.Default()
}

// Manager schedules jobs. Create one with New and call Run.
type Manager struct {
	limit int
	bus   *bus.Bus
	log   *slog.Logger
	gate  tool.Gate

	mu       sync.Mutex
	ctx      context.Context // set by Run; runs start only once it is
	closed   bool
	sessions map[string]*session
	pending  map[string]Approval // tool calls waiting for a person, by call ID
	ready    []string            // sessions with a job waiting and none running, oldest first
	running  int
	wg       sync.WaitGroup
}

// session is the state of one session. It is in ready exactly when pending
// is set and cancel is not, and is deleted when neither is set.
type session struct {
	pending *Job               // the job to run next
	cancel  context.CancelFunc // stops the running job; nil when none runs
}

// New returns a Manager that publishes run events on b.
func New(cfg Config, b *bus.Bus) *Manager {
	limit := cfg.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Manager{limit: limit, bus: b, log: log, sessions: make(map[string]*session), pending: make(map[string]Approval)}
}

// Run starts the jobs submitted so far and those submitted later, until ctx
// ends. Then it stops every running job, drops the waiting ones, and returns
// once each running job's Finish hook has returned.
func (m *Manager) Run(ctx context.Context) error {
	m.mu.Lock()
	if m.ctx != nil || m.closed {
		m.mu.Unlock()
		return errors.New("run: Manager.Run called twice")
	}
	m.ctx = ctx
	m.dispatch()
	m.mu.Unlock()

	<-ctx.Done()

	m.mu.Lock()
	m.closed = true
	m.ready = nil
	for id, s := range m.sessions {
		s.pending = nil
		if s.cancel == nil {
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// Submit schedules a job. Each session keeps at most one job waiting: a job
// submitted while another in its session is still waiting replaces it,
// since the newer one reads the same state or newer when it starts. The
// replaced job's hooks are never called.
func (m *Manager) Submit(job Job) error {
	if job.Session == "" || job.Runner == nil || job.Start == nil || job.Finish == nil {
		return errors.New("run: a job needs a session, a runner, and Start and Finish hooks")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	s := m.sessions[job.Session]
	if s == nil {
		s = &session{}
		m.sessions[job.Session] = s
	}
	if s.pending == nil && s.cancel == nil {
		m.ready = append(m.ready, job.Session)
	}
	s.pending = &job
	m.dispatch()
	return nil
}

// Stop drops a session's waiting job and stops its running one. It reports
// whether there was anything to stop. A stopped run's Finish hook is called
// with an error that wraps context.Canceled; a dropped job's hooks are not
// called.
func (m *Manager) Stop(sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	if s == nil {
		return false
	}
	if s.pending != nil {
		s.pending = nil
		m.ready = slices.DeleteFunc(m.ready, func(id string) bool { return id == sessionID })
	}
	if s.cancel == nil {
		delete(m.sessions, sessionID)
		return true
	}
	s.cancel()
	return true
}

// Approval is a tool call that a run is waiting for a person to decide on.
type Approval struct {
	CallID  string          `json:"callId"`
	RunID   string          `json:"runId"`
	Session string          `json:"session"` // "main" or the task's ID
	Tool    string          `json:"tool"`
	Input   json.RawMessage `json:"input"`
	Asked   time.Time       `json:"asked"`
}

// Pending returns the tool calls waiting for a decision, oldest first, so a
// client that connects late can still show them.
func (m *Manager) Pending() []Approval {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Collect(maps.Values(m.pending))
	slices.SortFunc(out, func(a, b Approval) int { return a.Asked.Compare(b.Asked) })
	return out
}

// Decide approves or denies a tool call that a run is waiting on. It fails
// with not_found if no run waits on callID.
func (m *Manager) Decide(callID string, approve bool) error {
	if err := m.gate.Decide(callID, approve); err != nil {
		return protocol.Errorf(protocol.CodeNotFound, "no tool call %s is waiting for approval", callID)
	}
	return nil
}

// dispatch starts waiting jobs while run slots are free. It starts nothing
// before Run or once Run's context has ended, even before Run has noticed.
// m.mu must be held.
func (m *Manager) dispatch() {
	for m.ctx != nil && m.ctx.Err() == nil && m.running < m.limit && len(m.ready) > 0 {
		id := m.ready[0]
		m.ready = m.ready[1:]
		s := m.sessions[id]
		job := *s.pending
		s.pending = nil
		ctx, cancel := context.WithCancel(m.ctx)
		s.cancel = cancel
		m.running++
		m.wg.Add(1)
		go m.run(ctx, cancel, job)
	}
}

// run runs one job, then frees its slot and starts whatever waits.
func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, job Job) {
	defer m.wg.Done()
	defer func() {
		cancel()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.running--
		s := m.sessions[job.Session]
		s.cancel = nil
		if s.pending != nil {
			m.ready = append(m.ready, job.Session)
		} else {
			delete(m.sessions, job.Session)
		}
		m.dispatch()
	}()

	runID := newRunID()
	log := m.log.With("run_id", runID, "session", job.Session)
	m.publish(log, TopicStarted, started{RunID: runID, Session: job.Session})

	res, err := m.execute(ctx, runID, job)
	if err != nil {
		log.Info("run ended with an error", "error", err)
	}

	finishCtx, done := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer done()
	job.Finish(finishCtx, res, err)

	f := finished{RunID: runID, Session: job.Session, Stop: res.Stop, Usage: res.Usage}
	if err != nil {
		f.Error = err.Error()
	}
	m.publish(log, TopicFinished, f)
}

// execute loads the job's input and runs its agent. A panic in either
// becomes an error, so one bad run cannot take the gateway down.
func (m *Manager) execute(ctx context.Context, runID string, job Job) (res agent.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("run panicked", "run_id", runID, "session", job.Session, "panic", r)
			err = fmt.Errorf("run: the agent panicked: %v", r)
		}
	}()

	in, err := job.Start(ctx)
	if err != nil {
		return agent.Result{}, err
	}
	in.Approve = func(ctx context.Context, call provider.ToolCall) (bool, error) {
		m.mu.Lock()
		m.pending[call.ID] = Approval{CallID: call.ID, RunID: runID, Session: job.Session, Tool: call.Name, Input: call.Input, Asked: time.Now()}
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			delete(m.pending, call.ID)
			m.mu.Unlock()
		}()
		if job.Waiting != nil {
			job.Waiting(ctx, true)
		}
		approved, err := m.gate.Wait(ctx, call.ID)
		if err == nil && job.Waiting != nil {
			job.Waiting(ctx, false)
		}
		return approved, err
	}
	log := m.log.With("run_id", runID, "session", job.Session)
	return job.Runner.Run(ctx, in, func(e agent.Event) {
		m.publish(log, string(e.Kind), agentEvent{
			RunID: runID, Session: job.Session, Text: e.Text, Call: e.Call, Result: e.Result,
		})
	})
}

func (m *Manager) publish(log *slog.Logger, topic string, data any) {
	if err := m.bus.Publish(topic, data); err != nil {
		log.Error("publish run event", "topic", topic, "error", err)
	}
}

// started is the data of a run.started event.
type started struct {
	RunID   string `json:"runId"`
	Session string `json:"session"`
}

// finished is the data of a run.finished event.
type finished struct {
	RunID   string              `json:"runId"`
	Session string              `json:"session"`
	Stop    provider.StopReason `json:"stop,omitempty"`
	Usage   provider.Usage      `json:"usage"`
	Error   string              `json:"error,omitempty"`
}

// agentEvent is the data of an event the agent emitted.
type agentEvent struct {
	RunID   string               `json:"runId"`
	Session string               `json:"session"`
	Text    string               `json:"text,omitempty"`
	Call    *provider.ToolCall   `json:"call,omitempty"`
	Result  *provider.ToolResult `json:"result,omitempty"`
}

func newRunID() string {
	return "run_" + strings.ToLower(rand.Text()[:16])
}
