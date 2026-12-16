# Ellie: design for a composable Go agent harness

Why Ellie is built the way it is: its goals, the decisions behind it, and the plan it was built to. How it is built is in [ARCHITECTURE.md](ARCHITECTURE.md); the protocol and methods are in [API.md](API.md).

Status: approved Dec 16 2026, with the decisions from review folded in.

Ellie is a self-hosted personal agent harness written in Go. You talk to a coordinator agent in a main chat; it hands longer work to worker agents that run as tasks in their own threads, and routines start agents on a schedule. The big structural change from OpenClaw is that a gateway can mount other gateways as children, so a deployment is a tree of gateways instead of one master process.

## Goals and non-goals

### Goals

1. **Composable gateways.** A gateway can own any number of child gateways, in the same process or in another process on another machine, through one interface. Requests route down the tree by path; events flow up.
2. **Duet-like workflow.** A main chat with a coordinator agent, tasks that run worker agents in threads, a task list with clear states, scheduled routines, and approval before risky tool calls.
3. **API-based agents behind interfaces.** Agents call model providers over plain HTTP. A provider interface and an agent-runner interface are the two seams for adding vendor SDKs later.
4. **One binary.** `go build` produces a single executable with the web UI embedded through `go:embed`. No Node toolchain in the build.
5. **Readable and reviewable.** Small packages with one job each, dependencies that point one way, explicit wiring in `main`, and every stage of the build small enough to review in one sitting.

### Non-goals for v1

- Third-party chat platforms (Telegram, Slack and so on). The interface lands with the first adapter, not before.
- Runtime plugin loading. Extensions are compiled in and registered in `main`; Go's `plugin` package is fragile across builds.
- Multiple users or tenants per gateway. One owner per gateway; separate people get separate gateways.
- Horizontal scaling of a single gateway, Postgres, vector memory, mobile apps, and sandboxed code execution.
- NAT traversal. Ellie never opens a connection from a child back to its parent and has no relay. A parent reaches a child by dialing its WebSocket, so any network that carries one works: the same machine, a LAN, a private network such as Tailscale or NetBird, or the open internet with TLS. To reach a gateway behind NAT, put both machines on such a private network and point the parent at the child's address there.

## Key decisions

| Decision | Chosen | Alternatives considered | Why |
| --- | --- | --- | --- |
| Gateway composition | `Peer` interface shared by local and remote children; tree addressed by path | One master gateway (OpenClaw); a flat mesh of peers | A tree keeps routing and event direction obvious. One interface means in-process and remote children are the same to the router. |
| Child awareness | Children don't know their parent | Children register with a parent | Any gateway runs alone or nested without changes, and a parent can be swapped. |
| Wire protocol | JSON `req`/`res`/`event` frames over WebSocket, plus `POST /rpc` | gRPC; REST + SSE | Same shape as OpenClaw, readable in browser devtools, one protocol for UI, CLI and parents. gRPC adds codegen and is awkward from a browser. |
| WebSocket library | `github.com/coder/websocket` | `gorilla/websocket` | Context-aware API, small, actively maintained. |
| Frontend | React with JSX, bundled by esbuild's Go API through `go generate`; React sources vendored; the bundle is committed and embedded | Preact with `htm` and no build; React with Vite and npm; htmx with server templates; Solid like OpenClaw | You asked for plain React. esbuild is a Go library, so building the UI needs only Go, no Node or npm. Committing `web/dist` keeps `go build` working on its own; a Go test rebuilds it and fails if it is stale, so CI catches a forgotten rebuild. |
| Database | SQLite per gateway, `modernc.org/sqlite`, hand-written SQL | `mattn/go-sqlite3` (cgo); GORM or ent; sqlc | No cgo; SQL you can read in review. sqlc stays an option if the query count grows. |
| Extensions | Compiled in, registered in `main` | Go `plugin` package; out-of-process plugins over RPC | Go plugins break across builds. Out-of-process plugins can come later as a child gateway, which the tree already supports. |
| Streaming API | `iter.Seq2[Delta, error]` | Channels; callback interfaces | Range-over-func reads like a loop, needs no goroutine, and stops cleanly when the caller breaks. |
| Events from runs | `emit func(Event)` callback | Returning a channel | The caller decides buffering and fan-out; the loop stays synchronous and easy to test. |
| Config | YAML with `${ENV}` expansion | TOML; JSON; flags only | Comments and nesting for the gateway tree; secrets stay in the environment. |
| Approvals | Per-tool `NeedsApproval`, run pauses on `needs_input` | Approve whole tasks; no approvals | Matches the Duet rule that risky steps wait for you, at the granularity where risk lives. |

### Conventions for everyone writing code, people or agents

- `gofmt`, `go vet`, `staticcheck` and `go test -race ./...` pass on every change; CI enforces them.
- Doc comments on every exported identifier; package comment in `doc.go` says what the package owns and what it must not import.
- Errors are wrapped with `%w` and context (`fmt.Errorf("task %s: transition to %s: %w", ...)`); sentinel errors for conditions callers branch on. A service returns a `*protocol.Error` (not found, conflict, bad request) for a condition the person at the other end should see; anything else reaches them as `internal` and is logged.
- Constructors take explicit dependencies (`New(cfg Config, deps Deps)`). No globals, no `init()` with side effects.
- Table-driven tests; hand-written fakes instead of mocking frameworks; no live network calls in tests (providers use `httptest` with recorded responses).
- No speculative abstractions or dead code: an interface exists only when there are two implementations or a test fake needs it.
- One stage per pull request. Each subagent gets this document and one stage, follows its interfaces and layout, and its output is reviewed against this document before it is accepted.

## Decisions from review

| Question | Decision |
| --- | --- |
| Name | Ellie. Binary `ellie`, config directory `~/.ellie`. |
| Where the code lives | A GitHub repository you created; you chose to make it public. |
| Frontend | React with JSX, built by esbuild's Go API (see Key decisions). |
| Providers | Anthropic, OpenAI-compatible, and Ollama (see [ARCHITECTURE.md](ARCHITECTURE.md#providers-internalprovider)). |
| Networking | Everything connects locally or parent to child over a WebSocket, on whatever network carries it. NAT traversal is left to Tailscale, NetBird or similar (see Non-goals). |
| Scope | Core first: stages 0 to 9. Routines, chat platforms and other extras come after. |

## Build plan

Each stage is one pull request with tests, and leaves `main` building and runnable.

| Stage | Delivers | Proof it works |
| --- | --- | --- |
| 0. Skeleton | `go.mod`, `cmd/ellie` that starts and stops cleanly, Makefile, CI (fmt, vet, staticcheck, race tests), golangci config with dependency rules, this document | CI green; dependency test fails on a deliberate bad import |
| 1. Protocol and bus | `protocol` types and validation, `bus` with bounded subscribers | Round-trip tests for every frame; slow-subscriber test shows drops without blocking |
| 2. Store | SQLite, migrations, repositories for messages, threads, tasks, transcripts | Tests on a temp database; migration from empty and re-run |
| 3. Providers | `Provider`, `fake`, `anthropic`, `openai`, `ollama`, `providertest` contract suite | The contract suite passes on all four; HTTP providers run against hand-written fixtures in each API's published stream format |
| 4. Tools and agent loop | `Tool`, `Func`, registry, approval gate, `agent.Loop`, `agenttest` | Scripted runs: multi-turn tool use, max turns, cancellation mid-stream, tool error, approval pause |
| 5. Gateway core | Method router, `chat`, `task`, `run.Manager`, coordinator and worker wiring, memory | In-process test: send a message, coordinator starts a task, worker finishes, reply appears |
| 6. Server and CLI | HTTP and WebSocket transport, auth, `/rpc`, `ellie chat` and `ellie tasks` commands | End-to-end test over a real socket with the fake provider |
| 7. Web UI | Embedded React app built with esbuild: main chat, threads, task list with states, live streaming, approve and deny | Served from the binary; browser smoke test script |
| 8. Nested gateways in-process | `Mount`, path routing, event forwarding with source prefixes, supervision and restart | Tree of three in one process; a panicking child is restarted while the root keeps serving |
| 9. Remote children | `remote.Client`, `login -print` tokens, TLS and the plaintext rule, cycle check and depth cap, reconnect with backoff | Two gateways over real sockets with HTTPS and a self-made certificate; stop and restart the child; a gateway mounted on itself refused |
| 10. Routines | Scheduler, routine methods, `time_zone`, UI page | Fake clock tests fire on schedule, catch up once and skip while busy; a routine's approval-gated tool waits for a decision |
| 10b. Tasks in child gateways | Delegations, `start_task` with gateway paths, `Watch` and catch-up, `delegation.list`, tree-wide approvals in the UI | A root's coordinator starts a task in an in-process child and passes on its report; catch-up after missed events; a canceled task stays quiet |
| 10c. Routines from the chat | `list_routines`, `save_routine`, `delete_routine` (approval needed) for the coordinator | The coordinator saves a routine from a message; a denied delete leaves it |
| 11. Docs | A short README, with the guide, architecture, API and design in their own files under `docs/` | A test keeps the guide's config example valid |
