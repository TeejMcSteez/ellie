# Ellie

Ellie is a self-hosted personal agent harness written in Go. You talk to a
coordinator agent in a main chat; it hands longer work to worker agents that
run as tasks in their own threads, and routines start them on a schedule.
Gateways nest: any gateway can own child gateways, in the same process or on
another machine, and hand them tasks.

One binary serves the web UI, the CLI's API and the child gateways' links.
Agents talk to Anthropic, any OpenAI-compatible server, or Ollama.

## Try it

```sh
go install ./cmd/ellie
ELLIE_MODEL=<an Ollama model> ellie serve   # writes a starter ellie.yaml, prints a setup token
```

Open http://127.0.0.1:7420 and paste the setup token, or use the CLI:

```sh
ellie login <setup token>
ellie chat "Find me a dentist open on Saturdays."
```

## Docs

- [GUIDE.md](docs/GUIDE.md): config, follow-ups, routines, child gateways and
  other machines.
- [ARCHITECTURE.md](docs/ARCHITECTURE.md): the parts, their Go interfaces, the
  package rules, and how to add a vendor SDK.
- [API.md](docs/API.md): the protocol, every method and event, sign-in.
- [DESIGN.md](docs/DESIGN.md): goals, key decisions and the build plan.

## Develop

You need Go (the version in `go.mod` or newer) and
[golangci-lint](https://golangci-lint.run) v2.

```sh
make check   # gofmt, go vet, golangci-lint, race tests
make build   # bin/ellie
```

After changing `web/src`, run `go generate ./web` to rebuild the embedded
bundle; a test fails if you forget. `make smoke` drives the UI in jsdom and
needs Node. New packages go in `internal/archtest/rules.go` with the packages
they may import. See [web/README.md](web/README.md) for the UI.

The database schema is the numbered goose migrations in
`internal/store/migrations`; add a new file for each change rather than
editing an old one. Queries live in `internal/store/queries`. After changing
either, run `go generate ./internal/store` to regenerate `internal/store/query`
with sqlc; `make generated` fails if you forget.
