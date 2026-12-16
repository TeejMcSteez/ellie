# Using Ellie

How to set up a gateway, talk to it, schedule work and build a tree of
gateways. Every key the config file takes is in
[ARCHITECTURE.md](ARCHITECTURE.md#configuration).

## Config and first start

Run `ellie serve` where there is no `ellie.yaml` and it writes a starter
one that runs both agents on Ollama, with the model named in `ELLIE_MODEL`.
Or write one yourself. Keys stay in the environment; the file only names
them, and model names are yours to choose.

```yaml
id: root
time_zone: America/New_York   # for routines; the machine's zone if unset
providers:
  personal: { kind: anthropic, api_key: "${PERSONAL_API_KEY}" }
  local:    { kind: ollama }
agents:
  coordinator:
    provider: personal
    model: "${COORDINATOR_MODEL}"
    tools: [start_task, message_task, memory_write, list_routines, save_routine, delete_routine]
  worker: { provider: local, model: "${WORKER_MODEL}", tools: [update_task, wait_for_reply] }
```

Provider kinds are `anthropic`, `openai` (any OpenAI-compatible server, with
`base_url`) and `ollama`. The first start prints a one-time setup token.
Sign in with it once, from the CLI or the browser at http://127.0.0.1:7420:

```sh
ellie serve -config ellie.yaml
ellie login <setup token>
ellie chat "Find me a dentist open on Saturdays."
ellie tasks
```

A setup token works once, so if `ellie login` used it, paste the `token`
from `~/.ellie/cli.json` into the browser instead, or restart with
`ellie serve -setup` for a new one. The gateway listens on loopback only
until you change `listen`.

## Follow-ups

A finished task can be picked up again. Open it and write in the box under
its thread, such as "Only mornings, please"; the worker carries on from where
it stopped, and its new report comes back to the main chat. The coordinator
can do the same when you ask it for more from a task.

A worker that needs an answer only you can give stops with a question. The
task shows "Waiting for a reply", and the coordinator answers it if it can or
asks you in the main chat. You can also answer on the task's page.

## Routines

A routine starts a task on a schedule, such as a summary of your inbox at
8 AM on weekdays. Ask for one in the main chat ("Every weekday at 8, sum up
what came in overnight"), or make one on the Routines page. The coordinator
can list, change and delete routines too; deleting asks for your approval.

Each time a routine is due it starts an ordinary task that shows in the task
list and reports to the main chat, and a tool that needs your approval still
waits for you. Schedules are cron expressions, or `@daily` and `@every 2h`,
read in the gateway's `time_zone`. A routine missed while the gateway was
stopped runs once when it starts; one whose last task is unfinished waits for
its next time.

## Child gateways

A gateway can own children, each with its own chat, tasks, memory and keys.
An inline child runs in the same process from its own config file:

```yaml
children:
  - id: work
    inline: work.yaml
```

The gateway picker in the browser and `ellie chat -gateway work` reach a
child through its parent. Approvals from every gateway in the tree show at
the top of every page.

The coordinator can hand a task to a child's agent by naming it with the
child's path, such as `work/researcher`. The task runs on the child; the
parent lists it under "On other gateways" and posts its report in the main
chat when it finishes, even if the child was down for a while.

## Gateways on other machines

The parent dials the child's WebSocket, so any network that carries one
works. Set the child's `listen` to an address the parent can reach, such as
its Tailscale address, and on the child's machine get a token for the parent:

```sh
ellie serve -setup                                    # prints a setup token
ellie login -url https://lab.example:7420 -print <setup token>
```

Then list the child in the parent's config, with the token in the
environment:

```yaml
children:
  - id: lab
    remote: { url: "https://lab.example:7420", token: "${LAB_TOKEN}" }
```

If the child goes away, the parent shows it as down and reconnects when it
comes back. Choose how the link is protected:

- **Tailscale, NetBird or WireGuard.** The network encrypts and lets in only
  your machines, so plain `http://` is fine: add `plaintext: true` to the
  child's entry. This is also the way through NAT.
- **A LAN.** Give the child `tls: { cert: cert.pem, key: key.pem }` with a
  certificate it made itself, and the parent `ca: cert.pem` to trust it.
  Or use `plaintext: true` if you trust everyone on the network.
- **The open internet.** Use `tls` with a certificate from a public
  authority. The token is the only lock, so keep it secret.

Without `plaintext: true`, a parent refuses an `http://` address that is not
this machine.
