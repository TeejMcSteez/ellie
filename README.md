# Ellie

Ellie is a self-hosted personal agent harness written in Go. You talk to a
coordinator agent in a main chat; it hands longer work to worker agents that
run as tasks in their own threads. Gateways nest: any gateway can own child
gateways, in the same process or on another machine.

Ellie is being built in stages. The design, the decisions behind it and the
build plan are in [docs/DESIGN.md](docs/DESIGN.md).

## Develop

You need Go (the version in `go.mod` or newer) and
[golangci-lint](https://golangci-lint.run) v2.

```sh
make check   # gofmt, go vet, golangci-lint, race tests
make build   # bin/ellie
```

The package dependency rules from the design are enforced by a test in
`internal/archtest`. When you create a package, add it to
`internal/archtest/rules.go` with the packages it may import.
