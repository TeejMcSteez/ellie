# Ellie architecture

How Ellie is built: its parts, how they connect, and the Go interfaces between them. Why it is built this way is in [DESIGN.md](DESIGN.md); the protocol, methods and events that clients use are in [API.md](API.md).

## Components of one gateway

```mermaid
flowchart LR
  subgraph clients[Clients]
    UI["Web UI (embedded)"]
    CLI["CLI"]
  end
  subgraph gw["Gateway process"]
    SRV["server: HTTP, WebSocket, auth"]
    GWY["gateway: router, child supervisor"]
    CHAT["chat: messages, threads"]
    DISP["dispatch: who answers what"]
    TASK["task: tasks, steps, states"]
    RUN["run: pool, per-session queue, cancel"]
    LOOP["agent: model and tool loop"]
    TOOL["tool: registry, approval gate"]
    SCHED["routine: scheduler"]
    BUS(["bus: pub/sub"])
    DB[("store: SQLite")]
  end
  PROV["provider: anthropic, openai, ollama"]
  API[("Model HTTP APIs")]
  KIDS["child gateways (in-process or remote)"]
  UI -->|"JSON frames over WS"| SRV
  CLI -->|"JSON frames over WS"| SRV
  SRV --> GWY
  GWY --> DISP
  GWY --> SCHED
  GWY -->|"Peer.Call"| KIDS
  DISP --> CHAT
  DISP --> TASK
  DISP --> RUN
  CHAT --> DB
  TASK --> DB
  RUN --> LOOP
  LOOP --> PROV
  PROV --> API
  LOOP --> TOOL
  CHAT --> BUS
  TASK --> BUS
  RUN --> BUS
  BUS --> SRV
```

Every gateway serves the same JSON protocol over WebSocket. The web UI and the CLI are ordinary protocol clients; neither has a private API. A request carries a `target` path; the router either handles it with a local method or forwards it to the child named by the path's first segment. State changes are written to the gateway's own SQLite file, then published on its bus, which feeds subscribed clients and any parent.

## The gateway tree

```mermaid
flowchart TB
  root["root, path ''<br/>main chat, coordinator"]
  work["work<br/>own DB, own provider keys"]
  home["home"]
  lab["lab (remote)<br/>home server, local tools"]
  research["work/research"]
  root --> work
  root --> home
  root -.->|"wss + token"| lab
  work --> research
```

How the tree behaves:

| Rule | What it means |
| --- | --- |
| Addressing | A gateway's path is its children's IDs joined by `/` from the root (`work/research`). The empty path is the gateway you are connected to. |
| Routing down | `Call` with `target: "work/research"` is forwarded to child `work` with target `research`, and so on. Each hop strips one segment. |
| Events up | A parent subscribes to each child's events and republishes them with the child's ID prefixed to `source`. A client on the root sees `source: "work/research"`. |
| Ownership | Each gateway owns its own store, providers, agents, tasks and routines. A parent never reads a child's database; it only calls the child's methods. |
| Unaware children | A child does not know it has a parent. Being a parent is just being a client with a token the child issued. Any gateway can be run alone. |
| Failure isolation | Each child is supervised. A panic, a return from `Run` or a lost connection marks the child down, publishes `gateway.child.down`, and calls to it fail fast with `unavailable`. The parent keeps running and restarts or reconnects after 1 second, doubling up to 30 seconds, and back to 1 second once a child has served for a minute. `gateway.child.up` says it is back. |
| No cycles | Every gateway has a random instance ID. The connect handshake returns the child's instance ID and those of its descendants that are up; a parent refuses a mount that would include itself. Two gateways that dial each other at the same moment each see the other without itself, so paths are also capped at 16 gateways: a parent drops a child whose events come from deeper, and the next connect finds the loop. |
| Lifecycle | Parent context cancellation stops in-process children. Remote children keep running when the parent goes away; the parent just reconnects. |

Clients choose which gateway they show. The web UI has a picker in its header that lists the tree, built by calling `gateway.info` down from the root, and marks children that are down; the chat, task list and task pages below it show the one picked. Approvals are the exception: they are gathered from every gateway in the tree, because a task the coordinator started in a child waits there, and the person should not have to go looking. `ellie chat` and `ellie tasks` take `-gateway work/research`.

Why this is useful: a separate `work` gateway keeps work provider keys, history and memory apart from personal ones; a `lab` gateway on a home server runs tools that need that machine; and a gateway per long-lived subject (a house move, a project) plays the role of a channel in Duet, with its own chat, tasks and memory, while the root still shows everything.

## A chat message becomes a task and a reply

```mermaid
sequenceDiagram
  autonumber
  actor U as You (web UI)
  participant R as root gateway
  participant C as coordinator run
  participant P as model provider
  participant W as child gateway "work"
  participant T as worker run (in work)
  U->>R: req chat.send {target "", text}
  R-->>U: res {messageId}
  R-->>U: event message.created
  R->>C: start run on the main-chat session
  C->>P: Stream(history, tools)
  P-->>C: tool call start_task {gateway "work", title, brief}
  C->>W: Call task.create (target "work")
  W-->>C: res {taskId}
  W-->>U: event task.created (source "work")
  W->>T: start worker run when a pool slot is free
  loop until the model asks for no more tools
    T->>P: Stream(history, tools)
    P-->>T: text deltas, tool calls
    T-->>U: event run.delta (source "work")
  end
  T->>W: finish task with report
  W-->>R: event task.updated {state done, report}
  R->>C: start a run with the report
  C-->>U: event message.created (reply in main chat)
```

Two things to notice. The request returns as soon as the message is stored (step 2); everything after streams as events, as in OpenClaw. And the coordinator learns that a task finished from an event, not by waiting, so a task can take hours without holding anything open.

## Core concepts and Go interfaces

Signatures are sketches to agree on shape and ownership; field lists will grow only when a stage needs them.

### Protocol (`internal/protocol`)

The frames, paths and errors that every connection carries are described in [API.md](API.md).

### Gateway (`internal/gateway`)

```go
// Peer is a gateway as its parent sees it. *Gateway and remote.Client both implement it.
type Peer interface {
    // Call returns the method's JSON result. A failure that should reach the caller is a *protocol.Error.
    Call(ctx context.Context, req protocol.Request) (json.RawMessage, error)
    // Events streams events from the peer and its descendants until ctx ends, then closes the channel.
    Events(ctx context.Context) (<-chan protocol.Event, error)
}

// Child is a gateway its parent runs. If Run returns before ctx ends, or panics, the child
// has failed and the parent replaces it.
type Child interface {
    Peer
    // Instances returns the instance IDs of the child and its descendants that are up.
    Instances() []string
    Run(ctx context.Context) error
}

// NewChild builds a fresh child: opens an in-process one, or dials a remote one. The parent
// calls it when it starts and again after each failure.
type NewChild func(ctx context.Context) (Child, error)

// Handler serves one method on this gateway. A *protocol.Error reaches the caller as is;
// any other error is logged and reaches the caller as internal.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

func New(cfg Config, deps Deps) (*Gateway, error)
func (g *Gateway) Mount(id string, build NewChild) error // before Run
func (g *Gateway) Run(ctx context.Context) error       // owns every goroutine; returns when ctx ends
func (g *Gateway) Call(ctx context.Context, req protocol.Request) (json.RawMessage, error)
func (g *Gateway) Events(ctx context.Context) (<-chan protocol.Event, error)
```

`remote.Client` is one connection to a child's WebSocket: `Dial` signs in with a token the child issued and completes connect, `Call` sends a request and waits for its answer, and `Run` reads until the connection ends. It implements `Child`, and is never reconnected: when its `Run` returns, the parent's supervisor dials a new one with the usual backoff, so a remote child that restarts or drops off the network is down for a moment and then back. Calls waiting when the connection drops fail as `unavailable`, never resent. The package knows nothing about the network in between. Because local and remote children share one interface, the router has no special cases. An in-process child is a `*Gateway` with its store, which it closes when `Run` returns; `cmd/ellie` builds them from config. The parent subscribes to a new child's events before running it, so none are missed, and forwards them with `bus.Forward`, which keeps the child's `seq`. A request whose target names no child is `not_found`; one for a child that is down is `unavailable`. `gateway.info` lists the children and whether each is up. The `RestartPolicy` planned earlier was dropped in stage 8: a child is always restarted, and one that should stay down is left out of the config. The gateway does not tag its own log lines with its ID, because only the caller knows its path in the tree.


### Chat and threads (`internal/chat`)

A gateway has one main conversation. Any message can root a thread; each task has its own thread.

```go
type Message struct {
    ID        string
    ThreadID  string // "" for the main conversation
    Author    Author // user, agent or system
    Text      string
    CreatedAt time.Time
}

func (s *Service) Send(ctx context.Context, in SendInput) (Message, error) // stores, then publishes message.created
func (s *Service) List(ctx context.Context, threadID string, page Page) ([]Message, error)
```

### Tasks (`internal/task`)

```go
type State string // queued, working, needs_input, done, failed, canceled

type Task struct {
    ID, Title, Brief string
    Agent            string // which agent spec runs it
    ThreadID         string
    State            State
    Steps            []Step
    Report           string // the worker's final answer, or its question while blocked
}

func (s *Service) Create(ctx context.Context, in CreateInput) (Task, error)
func (s *Service) Transition(ctx context.Context, id string, to State) (Task, error)            // rejects illegal moves
func (s *Service) Finish(ctx context.Context, id string, to State, report string) (Task, error) // blocked, done, failed or canceled
```

A task always runs in the gateway that owns its agent, so its thread, transcript and approvals live there. The coordinator reaches agents below its gateway by name: `start_task` offers this gateway's workers and, for every gateway below that is up when the run starts, each of its workers as path and name, such as `work/researcher`. Agent names therefore cannot contain `/`, which config checks. Starting one calls `task.create` on that gateway and stores a delegation in the parent:

| Decision | Choice |
| --- | --- |
| What the parent keeps | One row per delegated task: the gateway's path, its task ID, title, agent and the last state heard. The task itself stays in the child. |
| How the parent hears | The child's `task.updated` events, which reach the parent with their source path. The dispatcher's `Watch` matches them to delegations by path and task ID. |
| Missed events | A child that was down, or a parent that restarted, misses events. `Watch` asks each gateway below about every unfinished delegation when it starts and once a minute after. A child that no longer has the task fails the delegation; one that cannot be reached is asked again later. |
| Order | The delegation keeps the child's `updatedAt` of the last state it took, and an event or answer older than that is ignored, so a slow catch-up cannot undo a newer state. |
| Follow-ups | `message_task` with the gateway's path sends `task.message` to the child and opens the delegation again, so the next report comes back as the first did. A follow-up sent on the child directly, while the parent counts the task as finished, is not reported to the parent. |
| Reporting | When a delegation moves to `blocked`, `done` or `failed`, the parent posts the child's report in its main conversation and starts its coordinator, as for a local task. A task canceled is not reported. The record moves with a compare-and-set, so an event and a catch-up that race report it once. |
| What the child knows | Nothing about the parent. To the child it is a task created through `task.create`, like one the person started. |

The parent lists its delegations with `delegation.list` and publishes `delegation.updated`; the web UI shows them under the task list as "On other gateways", and opening one switches the picker to that gateway.

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> working: run slot free
  working --> needs_input: approval asked
  needs_input --> working: you decide
  working --> blocked: worker asked a question
  working --> done
  working --> failed
  needs_input --> failed: Ellie stopped
  queued --> failed: no agent to run it
  blocked --> queued: follow-up
  done --> queued: follow-up
  failed --> queued: follow-up
  queued --> canceled
  working --> canceled
  needs_input --> canceled
  blocked --> canceled
```

A move is checked against this diagram and then written with a compare-and-set on the old state, so two callers racing to move one task cannot both win. `blocked`, `done`, `failed` and `canceled` are the states a run stops in; all but `canceled` take a follow-up, which queues the task again with the follow-up added to its transcript, so the worker carries on with everything it did before.

### Agent runner (`internal/agent`)

```go
// Runner executes one agent run. The built-in Loop implements it; an SDK-based harness can too.
type Runner interface {
    Run(ctx context.Context, in Input, emit func(Event)) (Result, error)
}

type Spec struct {
    Name, SystemPrompt string
    Model              string // a name from config; no model names in code
    MaxTurns           int    // model calls per run; 0 means 25
    MaxTokens          int
}

type Input struct {
    Spec    Spec
    History []provider.Message
    Tools   []tool.Tool // resolved from the agent's config by the caller
    Approve func(ctx context.Context, call provider.ToolCall) (bool, error) // nil denies every gated call
}

type Result struct {
    Messages []provider.Message // added by this run; the caller persists them
    Text     string             // the agent's final answer
    Stop     provider.StopReason
    Usage    provider.Usage
}
```

`Loop` calls the provider, runs any tool calls one at a time in order, appends results, and repeats until the model stops asking for tools, `MaxTurns` is reached, or `ctx` is canceled. It emits `run.delta`, `run.tool_call`, `approval.requested` and `run.tool_result` events through `emit`. A failed tool, an unknown tool, bad input, a denial and even a panic in a tool all become error results the model can see. When a run fails or is canceled, it still returns what it added, and every tool call in it has a result, so the transcript can be sent to a model again. The loop knows nothing about storage, tasks or gateways. Which provider a run uses is wiring: `cmd/ellie` builds one `Loop{Provider: …}` per configured agent.

`agenttest.Run` is the Runner contract: answer, use a tool, a denied approval, a failing model and cancellation, each checked for events, result and a valid transcript. `Loop` passes it with the `fake` provider.

### Run management (`internal/run`)

```go
type Job struct {
    Session string       // "main" or a task ID; jobs in one session never overlap
    Runner  agent.Runner
    Start   func(ctx context.Context) (agent.Input, error)          // called when a slot is free
    Waiting func(ctx context.Context, waiting bool)                  // optional: an approval is pending, or decided
    Finish  func(ctx context.Context, res agent.Result, err error)  // always called once a job has started
}

func (m *Manager) Run(ctx context.Context) error // starts jobs until ctx ends, then stops them and waits for Finish
func (m *Manager) Submit(job Job) error
func (m *Manager) Stop(session string) bool
func (m *Manager) Decide(callID string, approve bool) error // run.approve and run.deny
```

`run.Manager` decides when runs start: a gateway-wide limit (default 4 concurrent runs), one active run per session, and a cancel function per run so `task.cancel` aborts the model request and any running tool. A session keeps at most one job waiting; a newer one replaces it, which is how three quick messages to the coordinator become one run that reads all three. The input is loaded by `Start` when the slot frees, not at submit time, for the same reason. `run` knows nothing about chats or tasks: those hooks are where the caller loads history and records the result. A panic in a run becomes that run's error. Each run gets an ID, and the agent's events are published with it as `run.delta`, `run.tool_call`, `approval.requested` and `run.tool_result`, between `run.started` and `run.finished`.

### Tools (`internal/tool`)

```go
type Spec struct {
    Name          string
    Description   string
    InputSchema   json.RawMessage // hand-written JSON Schema, kept next to the tool
    NeedsApproval bool            // pause the run and ask before calling
}

type Tool interface {
    Spec() Spec
    Call(ctx context.Context, input json.RawMessage) (Result, error)
}

// Func adapts a typed function to Tool and decodes the JSON input for it.
func Func[In any](spec Spec, fn func(ctx context.Context, in In) (Result, error)) Tool

// Gate is where calls that need approval wait. run.Manager passes gate.Wait to the agent
// and calls Decide when run.approve or run.deny arrives.
func (g *Gate) Wait(ctx context.Context, callID string) (approved bool, err error)
func (g *Gate) Decide(callID string, approve bool) error
```

When a tool has `NeedsApproval`, the loop publishes `approval.requested`, `dispatch` moves the task to `needs_input`, and the run blocks until `run.approve` or `run.deny` arrives or the run is canceled. While it waits, the run manager keeps the call in a list that `run.pending` returns; for that, `agent.Input.Approve` receives the whole tool call, not only its ID. Built-in tools so far, in `tool/builtin`: `start_task` for the coordinator, `update_task` (set the task's steps) for workers, `message_task` (send a follow-up to a task, here or below) for the coordinator, `wait_for_reply` (stop with a question) for workers, `memory_write` (replace the notes), and `list_routines`, `save_routine` and `delete_routine` (which needs approval) for whichever agents the config gives them to. Each takes a small interface that `dispatch` fills, and the task tools are bound to the run's own task, so a worker cannot touch another task. Still to come: `http_fetch`, which needs approval.

### Dispatch (`internal/dispatch`)

`dispatch` is the one package that joins conversations and tasks to runs; `chat`, `task` and `run` know nothing of each other.

| When | Session | What runs | What happens to its answer |
| --- | --- | --- | --- |
| You send a message in the main conversation | `main` | the coordinator, with the newest 50 main-conversation messages as history | posted as its reply in the main conversation |
| A task is created (by the coordinator's `start_task` or by `task.create`) | the task's ID | the task's worker, with the task's transcript as history, starting from the brief | becomes the task's report and is posted in the task's thread |
| A task finishes, fails or stops with a question | `main` | the coordinator again, after a note from Ellie with the report or question is posted in the main conversation | posted as its reply, so it can tell you |
| A follow-up arrives, from you with `task.message` or from the coordinator's `message_task` | the task's ID | the task's worker again, with the follow-up as the newest turn of its transcript | as for a new task |

There is no `reply` or `finish_task` tool: an agent's final answer is its reply or its report, which leaves the model one less thing to get wrong. `wait_for_reply` follows the same idea: it only saves the question, the run ends as usual, and the task stops as `blocked` with the question as its report instead of `done`. A follow-up you send reaches the worker marked as from you; one from the coordinator comes unmarked, as the coordinator wrote it. Both are also posted in the task's thread. The gateway's notes are added to every agent's system prompt. In the coordinator's history, messages from Ellie (such as task reports) go in the person's turn, marked as not from the person, because a report can carry text the worker read on the web. A coordinator run that would only reread what an earlier run read is skipped, and if its own last reply is the newest message (because messages arrived while it was writing), the history ends with a note asking it to answer whatever that reply missed.

At start, `Recover` fails the tasks a previous process left `working` or `needs_input` (their runs are gone) and queues the `queued` ones again. Canceling a task finishes it as `canceled` and stops its run; a task you cancel is not reported back to the coordinator.

### Providers (`internal/provider`)

```go
type Provider interface {
    // Stream sends one model request. Tool calls are yielded only once complete.
    Stream(ctx context.Context, req Request) iter.Seq2[Delta, error]
}

type Request struct {
    Model     string
    System    string
    Messages  []Message
    Tools     []ToolDef // name, description, JSON Schema; agent maps tool.Spec to this
    MaxTokens int
}

type Message struct {
    Role  Role   // user or assistant; tool results go back as user
    Parts []Part // each part is text, a tool call or a tool result
}

type Delta struct {
    Text     string
    ToolCall *ToolCall  // complete call with parsed arguments
    Stop     StopReason // set on the last delta
    Usage    *Usage
}

// Error is an API error: HTTP status (0 inside a stream), whether a retry may work, and the API's message.
type Error struct { Status int; Retryable bool; Message string }
```

v1 ships three implementations over `net/http`:

| Package | API | Streaming format | Covers |
| --- | --- | --- | --- |
| `anthropic` | Messages API | server-sent events | Anthropic |
| `openai` | Chat Completions | server-sent events | OpenAI and any server with an OpenAI-compatible endpoint (vLLM, LM Studio and others) |
| `ollama` | Ollama `/api/chat` | newline-delimited JSON | a local or remote Ollama server, with no API key |

All three translate the shared `Message` and `ToolCall` types to and from their wire formats in one file each. The HTTP plumbing they share (posting JSON, mapping error responses to `*provider.Error`, reading server-sent events and newline-delimited JSON) lives in `provider/wire`, which knows no vendor's format. `provider` imports no other internal package, so it can be tested and reused on its own.

`providertest.Run` is the contract: nine scenarios (text, one and two tool calls, max tokens, rate limit, bad request, an error inside the stream, a truncated stream, and a server that hangs) plus cancellation and breaking out of the loop early. Each HTTP provider passes it against fixtures in its `testdata` folder, written by hand from the API's published stream format, and has a golden test of the request body it sends. The `fake` provider passes the same contract, so agent tests built on it behave like the real thing.

### Routines (`internal/routine`)

```go
type Routine struct {
    ID, Name   string
    Schedule   string     // cron expression in the gateway's time zone
    Prompt     string     // the brief of each task it starts
    Agent      string     // a worker
    Enabled    bool
    NextAt     *time.Time // nil while disabled
    LastTaskID string
}

// Tasks starts a routine's tasks. gateway.RoutineTasks fills it with dispatch.StartTask,
// the same path task.create takes, and task.Service.Get.
type Tasks interface {
    Start(ctx context.Context, title, brief, agent string) (id string, err error)
    Finished(ctx context.Context, id string) (bool, error) // a task that is gone counts as finished
}

type Clock interface { Now() time.Time; After(time.Duration) <-chan time.Time }

func (s *Service) List(ctx context.Context) ([]Routine, error)
func (s *Service) Create(ctx context.Context, in Input) (Routine, error)
func (s *Service) Update(ctx context.Context, id string, in Input) (Routine, error)
func (s *Service) Delete(ctx context.Context, id string) error
func (s *Service) RunNow(ctx context.Context, id string) (Routine, error)
func (s *Service) Run(ctx context.Context) // one timer loop until ctx ends
```

Changes publish `routine.updated` with the routine and `routine.deleted` with its ID. A routine firing creates an ordinary task, named after the routine and briefed with its prompt, so its run, thread, events, report and failures behave like any other task. Scheduled runs never count as your approval: approval-gated tools in a routine wait for you.

Routines live in each gateway's database and are managed at run time through `routine.list`, `routine.create`, `routine.update`, `routine.delete` and `routine.run` (run now), not in the config file, so they can be changed without a restart and a parent manages a child's routines the way it manages its tasks. The decisions:

| Question | Decision | Why |
| --- | --- | --- |
| Schedule format | Standard five-field cron and the descriptors `@daily`, `@every 2h` and the like, parsed with `robfig/cron/v3`; Ellie runs its own timer | The format people already know; the library's own runner would be a second loop to stop and test. |
| Time zone | One per gateway, `time_zone` in its config, the machine's zone if unset; a schedule may not name its own | One place to look; "8 AM" means the same thing on every routine of a gateway. The binary carries the zone database so this works on any OS. |
| How often | No more than once a minute | A tighter loop spends model calls faster than anyone can read the results. |
| Missed while stopped | Fires once when the gateway starts, not once per missed time | Five copies of the same morning summary help no one. |
| Last task unfinished | That time is skipped; run now is refused as a conflict | Tasks waiting on you do not pile up behind each other. |
| Changes | Any update, including turning it on, counts the schedule from that moment | Turning on a routine never fires it for a time it was off. |
| Clock jumps | The loop wakes at least once a minute and at once on any change | A machine that slept or had its time set catches up within a minute. |

The coordinator manages routines from the main chat with `list_routines`, `save_routine` (create, or replace by ID) and `delete_routine`. They go through the same `routine.Service` as the methods, so the same checks apply and the page updates live. Deleting needs your approval, since a deleted routine cannot be brought back; pausing one is a save with `enabled` false. The starter config gives the coordinator all three.

Each routine stores `since`, the moment its schedule counts from: its creation, its last update, or its last firing or skipped firing. The next time is the schedule's first time after `since`, so the scheduler keeps no state of its own and a restart needs no recovery. A firing that cannot start its task (its agent was removed from the config, say) is logged and the schedule moves on. `routinetest.Clock` is the fake clock the tests move by hand.

### Event bus (`internal/bus`)

```go
func (b *Bus) Publish(topic string, data any) error // this gateway's own event; the bus assigns Seq; never blocks
func (b *Bus) Forward(e protocol.Event)              // a child's event, already prefixed; keeps the child's Seq
func (b *Bus) Subscribe(ctx context.Context, match func(protocol.Event) bool) *Subscription
func (s *Subscription) Events() <-chan protocol.Event // bounded buffer, closed when ctx ends
func (s *Subscription) Dropped() uint64               // events lost because the subscriber fell behind
```

### Memory

Each gateway keeps one markdown notes document in its store. It is added to every agent's system prompt and changed only through `memory_write` or by you with `memory.set`. Nothing else is remembered between runs except chat, task and transcript rows.

## Package layout and dependency rules

```text
cmd/ellie/           main: serve, login, chat and tasks commands; default prompts; all wiring
internal/
  config/              load and validate YAML, expand ${ENV} secrets
  protocol/            wire types: frames, paths, errors; imports nothing internal
  bus/                 in-process pub/sub
  store/               SQLite: goose migrations, SQL queries, one file of methods per table group
    query/             generated by sqlc from store's SQL; only store imports it
  provider/            Provider interface and shared message types
    anthropic/         Messages API over HTTP
    openai/            OpenAI-compatible Chat Completions over HTTP
    ollama/            Ollama native chat API over HTTP
    wire/              shared HTTP plumbing: JSON posts, error mapping, SSE and NDJSON readers
    fake/              scripted provider for tests
    providertest/      contract suite every Provider must pass
  tool/                Tool interface, Func helper, registry, approval gate
    builtin/           start_task, update_task, message_task, wait_for_reply, memory_write, the routine tools
  agent/               Runner interface and the built-in Loop
  run/                 run Manager: pool, per-session queue, cancellation
  dispatch/            who answers what: coordinator and worker runs, their history and reports
  chat/                messages and threads
  task/                tasks, steps, state machine
  routine/             routines: stored per gateway, fired as tasks by one timer loop
    routinetest/       a clock tests move by hand
  gateway/             method table and router, child mounting and supervision
    remote/            Peer implementation over WebSocket
  server/              HTTP and WebSocket transport, sign-in tokens, serving the UI
web/                   package web: embed.go serves dist through Assets()
  src/                 React components (.jsx), the protocol client, one stylesheet
  third_party/         the production files of React, ReactDOM and scheduler, unchanged from npm
  build/               go run program for `go generate ./web`; its test fails if dist is stale
  dist/                generated bundle, committed, embedded
  smoke/               optional browser smoke test (Node and jsdom), not part of the build
docs/                  ARCHITECTURE.md, DESIGN.md, API.md, GUIDE.md
```

There is no `pkg/` yet. Everything is `internal/` until code outside this module needs to import it; the likely first candidate is `protocol` for a Go client.

```mermaid
flowchart TB
  cmd["cmd/ellie"] --> server
  cmd --> gateway
  cmd --> config
  server --> protocol
  cmd --> web
  gateway --> dispatch
  gateway --> routine
  dispatch --> chat
  dispatch --> task
  dispatch --> run
  dispatch --> builtin
  run --> agent
  agent --> provider
  agent --> tool
  builtin["tool/builtin"] --> tool
  impl["provider/anthropic, openai, ollama"] --> provider
  chat --> store
  task --> store
  routine --> store
  chat --> bus
  task --> bus
  bus --> protocol
```

Rules, checked by a test in `internal/archtest` that parses every package's imports and compares them with an allow list, so `go test` fails on a wrong arrow:

1. Arrows point down only. Domain packages (`chat`, `task`, `routine`) never import `gateway`, `server`, `dispatch` or `run`, and `run` knows nothing of chats or tasks.
2. `provider` and `tool` import no other internal package. `agent` imports only those two. None of them import `store`, `bus`, `chat`, `task` or `gateway`, so the agent core stays usable on its own.
3. Interfaces are declared by the package that uses them. `agent` needs no storage, because its caller persists what a run returns; `tool/builtin` declares the small task and memory interfaces its tools call, and `dispatch` fills them; `server` declares the two-method `Gateway` and `Tokens` it serves, so it imports neither `gateway` nor `store`; `cmd/ellie` passes in the concrete services.
4. Only `cmd/ellie` constructs and connects concrete types. No `init()` side effects, no package-level mutable state, no service locator.

## Runtime model

### Concurrency

- **Ownership.** `Gateway.Run` starts every long-lived goroutine of the gateway (scheduler, run manager, child supervisors) tied to its context, and `cmd/ellie` runs it and the server's `Serve` under one context, so either failing stops both. Nothing is started that cannot be stopped by canceling that context.
- **Runs.** Each agent run is a goroutine started by `run.Manager` and bounded by its semaphore. Work waiting for a slot sits in the store as a `queued` task, not as a blocked goroutine.
- **Cancellation.** Every call takes `context.Context` first. Stopping a task cancels its run context, which aborts the HTTP request to the provider and is passed to tools. Model calls and tool calls also get their own timeouts.
- **Channels vs mutexes.** Channels for streams and hand-offs (events, run results). Mutexes for small shared maps such as the method registry and child table. No lock is held across I/O or a channel send.
- **Backpressure.** `Publish` never blocks. Each subscriber has a bounded buffer (256 by default); when it is full, that subscriber's events are dropped and counted. Clients notice the gap from `seq` and refetch state. Token deltas are allowed to drop; everything that matters (messages, task states) is in the store first.
- **Panics.** Recovered at two boundaries only: a run (the task becomes `failed` with the panic in its log) and an in-process child gateway's `Run` (marked down and restarted). Anywhere else a panic is a bug and crashes the process; that includes a goroutine a child starts outside a run.

### Persistence

One SQLite database per gateway in its data directory, through `modernc.org/sqlite` (pure Go, so cross-compiling needs no C toolchain). WAL mode, one writer connection and a small read pool. The schema is built by [goose](https://github.com/pressly/goose) migrations, numbered `.sql` files in `store/migrations` that are embedded in the binary and applied at start; a database written by a newer binary is refused. Every query is written in SQL in `store/queries`, and [sqlc](https://sqlc.dev) turns them into typed Go in `store/query`, checked against the schema the migrations build. The store's methods call that code and convert its rows, so nothing outside `store` sees SQL or generated types. Databases made before goose kept their versions in a `schema_migrations` table; the first start of a newer binary moves them into goose's table. Tables: messages, threads, tasks, task_steps, transcript_entries, memory, tokens, routines and delegations. `store` returns its own plain row types and the errors `ErrNotFound` and `ErrConflict`; which task states exist and which moves are legal is decided in `task`, while `store` only refuses a move from a state the task is no longer in.

### Configuration

One YAML file describes a gateway. Secrets are never written in it; values like `${WORK_API_KEY}` are read from the environment when the file is loaded (quote them, since `{` and `}` mean something to YAML), inside values only, so a variable can never add YAML structure. A variable that is not set is an error that names it, and an unknown key is an error rather than silently ignored. Model names are plain config values chosen by you.

```yaml
id: root
listen: 127.0.0.1:7420             # the default; loopback only
data_dir: ~/.ellie/root            # the default; a relative path is taken from this file's folder
coordinator: coordinator           # the default; the agent that answers the main conversation
time_zone: America/New_York        # routines' zone; the machine's if unset
providers:
  personal: { kind: anthropic, api_key: "${PERSONAL_API_KEY}" }
  local:    { kind: ollama, base_url: http://127.0.0.1:11434 }
agents:
  coordinator: { provider: personal, model: "${COORDINATOR_MODEL}", tools: [start_task, message_task, memory_write, list_routines, save_routine, delete_routine] }
  worker:      { provider: local, model: "${WORKER_MODEL}", tools: [update_task, wait_for_reply], max_turns: 30 }
```

An agent may set `prompt` to replace Ellie's default system prompt for its role, and `max_tokens`. Provider kinds are `anthropic`, `openai` (any OpenAI-compatible endpoint, with `base_url`) and `ollama`. `config` checks what it can on its own (kinds, keys, that every agent's provider exists and the coordinator is defined); tool names are checked by `dispatch` when the gateway starts. A gateway's children are listed by ID; `inline` children run in the same process (stage 8) and `remote` ones on another machine (stage 9):

```yaml
children:
  - id: work
    inline: ./work.yaml            # in-process child with its own config and data dir
  - id: lab
    remote: { url: https://lab.local:7420, token: "${LAB_TOKEN}", ca: lab-ca.pem }
```

A remote child's `url` is its address in the same form `ellie login` takes. `ca`, if set, is a PEM file of the only certificates to trust for it, for a gateway with a certificate it made itself; without it the system's authorities are trusted. A gateway serves HTTPS when its file has `tls: { cert, key }`. Exactly one of `inline` and `remote` is set.

An inline child's file is a complete config of its own, and its path is taken from the folder of the file that names it. Its `id` must match the ID it is listed under, and its `listen` is unused, since it is reached only through its parent. `config.Load` reads the whole tree and refuses a file that includes itself, directly or through its children, and two gateways sharing a `data_dir`, as two children with the same ID and the default `data_dir` would.

### Logging

`log/slog` with JSON output; every line in a request or run carries `gateway` (path), `run_id` or `task_id`.

## Providers today, SDK layers later

There are two seams for adding a vendor SDK:

| Seam | Interface | Use it when | Example |
| --- | --- | --- | --- |
| Model transport | `provider.Provider` | You want a vendor's official Go SDK for retries, typed requests or new API features, but Ellie's own loop and tools. | `internal/provider/anthropicsdk` wrapping the vendor's Go SDK, registered as `kind: anthropic-sdk`. |
| Whole agent run | `agent.Runner` | A vendor's agent SDK runs its own loop, tools or sandbox and you want Ellie to schedule it, stream its events and store its result. | `internal/agent/vendorsdk` adapting the SDK's event stream to `agent.Event`. |

Adding either means one new package, one line in the registry in `cmd/ellie`, and a config `kind`. Both get contract tests that every implementation must pass (`providertest`, `agenttest`), so a new layer is checked against the same behaviour as the built-in one: streaming order, tool call assembly, cancellation, and error mapping.
