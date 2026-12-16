# Ellie

Ellie is a self-hosted personal agent harness written in Go. You talk to a
coordinator agent in a main chat; it hands longer work to worker agents that
run as tasks in their own threads. Gateways nest: any gateway can own child
gateways, in the same process or on another machine.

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

The gateway listens on loopback only. To reach it from another machine, put
both on a private network such as Tailscale or NetBird.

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
