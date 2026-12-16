# Ellie

Ellie is a self-hosted personal agent harness written in Go. You talk to a
coordinator agent in a main chat; it hands longer work to worker agents that
run as tasks in their own threads, and routines start them on a schedule.
Gateways nest: any gateway can own child gateways, in the same process or on
another machine.

Ellie is being built in stages. The design, the decisions behind it and the
build plan are in [docs/DESIGN.md](docs/DESIGN.md).

## Run

Write a config file, `ellie.yaml`. Keys stay in the environment; the file
only names them. Model names are yours to choose.

```yaml
id: root
providers:
  personal: { kind: anthropic, api_key: "${PERSONAL_API_KEY}" }
  local:    { kind: ollama }
agents:
  coordinator: { provider: personal, model: "${COORDINATOR_MODEL}", tools: [start_task, memory_write] }
  worker:      { provider: local, model: "${WORKER_MODEL}", tools: [update_task] }
```

Start the gateway. The first time, it prints a one-time setup token.

```sh
ellie serve -config ellie.yaml
```

In another terminal, sign in once, then talk to it:

```sh
ellie login <setup token>
ellie chat "Find me a dentist open on Saturdays."
ellie tasks
```

Or open http://127.0.0.1:7420 in a browser and paste the setup token there.
A setup token works once, so if `ellie login` used it, paste the `token` from
`~/.ellie/cli.json` instead, or restart with `ellie serve -setup` for a new one.

Everything the commands do is also plain JSON over HTTP, so you can use curl
with the token that `ellie login` saved in `~/.ellie/cli.json`:

```sh
curl -H "Authorization: Bearer $TOKEN" -d '{"method":"task.list"}' http://127.0.0.1:7420/rpc
```

The gateway listens on loopback only until you change `listen`.

## Routines

A routine starts a worker on a schedule, such as a summary of your inbox at
8 AM on weekdays. Make one on the Routines page in the browser, or with
`routine.create`:

```sh
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7420/rpc -d '{"method":"routine.create","params":
  {"name":"Inbox summary","schedule":"0 8 * * 1-5","prompt":"Summarize what came in overnight.","agent":"worker","enabled":true}}'
```

Each time it is due, it starts an ordinary task that shows in the task list
and reports to the main chat. A tool that needs your approval still waits for
you. Schedules are cron expressions, or `@daily` and `@every 2h`, read in the
gateway's `time_zone` (for example `time_zone: Europe/Paris` in its config;
the machine's zone if unset). A routine missed while the gateway was stopped
runs once when it starts, and a routine whose last task is unfinished waits
for its next time.

## Gateways on other machines

A gateway can own a child gateway that serves somewhere else. The parent
dials the child's WebSocket, so any network that carries one works. Set the
child's `listen` to an address the parent can reach, such as its Tailscale
address, and on the child's machine get a token for the parent:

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

`ellie chat -gateway lab` and the gateway picker in the browser reach it
through the parent. If the child goes away, the parent shows it as down and
reconnects when it comes back.

Choose how the link is protected:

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

## Develop

You need Go (the version in `go.mod` or newer) and
[golangci-lint](https://golangci-lint.run) v2.

```sh
make check   # gofmt, go vet, golangci-lint, race tests
make build   # bin/ellie
```

The web UI lives in `web/` (see `web/README.md`). After changing anything in
`web/src`, rebuild the embedded bundle with `go generate ./web`; a test fails
if you forget. The bundle is built with esbuild's Go library, so this needs no
Node. `make smoke` is an optional end-to-end check of the UI in jsdom, and it
does need Node and npm.

The package dependency rules from the design are enforced by a test in
`internal/archtest`. When you create a package, add it to
`internal/archtest/rules.go` with the packages it may import.
