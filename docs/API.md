# Ellie API

Everything a client does with a gateway, whether the web UI, the CLI or a parent gateway, goes through the methods and events here. How the gateway is built is in [ARCHITECTURE.md](ARCHITECTURE.md).

## Protocol

```go
// Path addresses a gateway relative to the receiver: "" is the receiver, "work/research" a descendant.
type Path string

// Frame is the only thing sent over a connection.
type Frame struct {
    Type   string          `json:"type"`             // "req", "res" or "event"
    ID     string          `json:"id,omitempty"`     // correlates req and res
    Method string          `json:"method,omitempty"` // req only, e.g. "chat.send"
    Target Path            `json:"target,omitempty"` // req only
    Params json.RawMessage `json:"params,omitempty"`
    Result json.RawMessage `json:"result,omitempty"`
    Error  *Error          `json:"error,omitempty"`
    Event  *Event          `json:"event,omitempty"`
}

type Event struct {
    Source Path            `json:"source"` // which gateway published it
    Topic  string          `json:"topic"`  // "message.created", "run.delta", "task.updated", ...
    Seq    uint64          `json:"seq"`    // per-source, lets clients detect gaps
    Data   json.RawMessage `json:"data"`
}

type Error struct {
    Code    string `json:"code"` // bad_request, unauthorized, not_found, conflict, unavailable, internal
    Message string `json:"message"`
}
```

Signing in happens on the HTTP request that opens a connection (see Authentication). The first frame on a connection is a `connect` request carrying the protocol version; the answer carries the gateway's ID, its instance ID and those of its descendants that are up. No other request is answered before it. After it, requests run concurrently (up to 16 at a time per connection) and are answered as they finish, and every event the gateway publishes is sent. A frame that is not a valid request closes the connection. The same method dispatch is also exposed as `POST /rpc` so it can be driven with `curl`: the body is `{method, target, params}`, and the answer is `{result}` or `{error}` with the HTTP status for its code. A call is never resent: if the connection drops before its answer comes, the client reports the call as failed, because the gateway may already have acted on it. After reconnecting, the web UI reloads what it shows, since events published while it was away are lost. A client that never resends needs no idempotency keys, so the keys planned earlier were dropped in stage 7.

From the command line, with the token `ellie login` saved in `~/.ellie/cli.json`:

```sh
curl -H "Authorization: Bearer $TOKEN" -d '{"method":"task.list"}' http://127.0.0.1:7420/rpc
curl -H "Authorization: Bearer $TOKEN" -d '{"method":"chat.send","target":"work","params":{"text":"Hi"}}' http://127.0.0.1:7420/rpc
```

`target` names a gateway below the one you call, by path; leave it out for that gateway itself.

## Methods

Each method is in the table in `internal/gateway/methods.go` with typed params and result. Params are decoded strictly: an unknown field is a `bad_request`. Optional params are marked with `?`.

| Method | Params | Result |
| --- | --- | --- |
| `gateway.info` | none | `{id, agents, methods, children: [{id, up, error?}]}`; `agents` are those that run tasks and routines |
| `chat.send` | `{text}` | the message, posted to the main conversation; the coordinator answers it |
| `chat.list` | `{threadId?, before?, limit?}` | `{messages}`, oldest first; no `threadId` means the main conversation |
| `thread.get` | `{id}` | the thread |
| `task.list` | `{limit?}` | `{tasks}`, most recently changed first |
| `task.get` | `{id}` | `{task, transcript}` |
| `task.create` | `{title, brief, agent}` | the task; an agent named `path/agent` starts it on that gateway below and returns that gateway's task |
| `task.cancel` | `{id}` | the task |
| `task.message` | `{id, text}` | the task, queued again; a follow-up to a task that is `blocked`, `done` or `failed`, which its worker reads as the next turn |
| `run.pending` | none | `{approvals: [{callId, runId, session, tool, input}]}`, the tool calls waiting for a decision |
| `run.approve`, `run.deny` | `{callId}` | `{}` |
| `memory.get` | none | `{text}`, the gateway's notes |
| `memory.set` | `{text}` | `{}` |
| `routine.list` | none | `{routines}`, oldest first |
| `routine.create` | `{name, schedule, prompt, agent, enabled}` | the routine, with `nextAt` |
| `routine.update` | `{id, name, schedule, prompt, agent, enabled}` | the routine; its schedule counts from now |
| `routine.delete` | `{id}` | `{}` |
| `routine.run` | `{id}` | the routine; refused as `conflict` while its last task is unfinished |
| `delegation.list` | `{limit?}` | `{delegations: [{id, gateway, taskId, title, agent, state}]}`, tasks this gateway started on gateways below it |

Errors carry one of the codes `bad_request`, `unauthorized`, `not_found`, `conflict`, `unavailable` (a gateway below is down; trying later may work) and `internal` (the gateway's log has the details).

## Events

An event's `source` is the path of the gateway that published it, relative to the one you are connected to, and missing for that gateway itself. `seq` counts per source, so a gap means events were dropped and what is shown should be reread.

| Topic | Data |
| --- | --- |
| `message.created` | the message |
| `thread.created` | the thread |
| `task.created`, `task.updated` | the task |
| `run.started` | `{runId, session}`; `session` is `main` or a task's ID |
| `run.delta` | `{runId, session, text}`, text as the model writes it |
| `run.tool_call` | `{runId, session, call}` |
| `approval.requested` | `{runId, session, call}`; the call waits for `run.approve` or `run.deny` |
| `run.tool_result` | `{runId, session, result}` |
| `run.finished` | `{runId, session, stop?, usage, error?}` |
| `memory.updated` | `{text}` |
| `routine.updated` | the routine |
| `routine.deleted` | `{id}` |
| `delegation.updated` | the delegation |
| `gateway.child.up`, `gateway.child.down` | `{id, up, error?}` |

## Authentication

- **You to a gateway.** A gateway with no tokens yet, or started with `ellie serve -setup`, prints a one-time setup token. `POST /auth/setup` exchanges it for a long-lived token: `ellie login` saves that in `~/.ellie/cli.json` (readable only by you), and a browser gets it as an `HttpOnly`, `SameSite=Strict` cookie. Only a SHA-256 hash of each token is stored; tokens are 130 random bits, so there is nothing to guess. `/rpc` and `/ws` take the token as `Authorization: Bearer` or the cookie, and refuse any request whose `Origin` is another site, so a page elsewhere cannot use the cookie; the two sign-in routes refuse such requests too, so no other site can set it. `POST /auth/session` sets the cookie from a long-lived token, so a browser can sign in with the token `ellie login` saved. The UI's pages are served with a Content-Security-Policy that allows only the gateway's own scripts, styles and connections and forbids framing. The default listen address is loopback.
- **Parent to remote child.** The parent always dials the child; a child never dials out. The parent signs in with an ordinary token: on the child, `ellie serve -setup` prints a setup token, and `ellie login -url <child> -print <setup token>`, run anywhere that reaches the child, prints the long-lived token for the parent's config instead of saving it. Each link gets its own token, so dropping one link's leaves the others. A separate `parent` role was planned and dropped in stage 9: a parent needs every method a person has, no method reads a gateway's config or tokens, and one kind of token keeps the server simple. An `http://` address to a host that is not loopback is refused unless the child entry says `plaintext: true`. The trade-offs, in the order to prefer them:
  - **A private network** (Tailscale, NetBird, WireGuard). It encrypts and admits only your machines, so `plaintext: true` is fine, and the child can listen on that interface alone. Nothing else to manage.
  - **A LAN.** Use `tls` with a certificate the child makes itself and `ca` in the parent, or `plaintext: true` if everyone on the network is trusted with the token and the conversation.
  - **The open internet.** Use `tls` with a certificate from a public authority. The token is the only lock, so keep it secret. A gateway that serves without TLS where other machines can reach it says so in its log when it starts.
- **Trust.** Events and results from a child are data. A child cannot approve a tool call in its parent, and an agent never treats text from another gateway as your instruction.
