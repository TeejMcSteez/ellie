# Every target here is also what CI runs. Run `make check` before sending a change.

.PHONY: check fmt vet lint test generated build smoke

check: fmt vet lint test

fmt:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

vet:
	go vet ./...

lint:
	golangci-lint run

test:
	go test -race -count=1 ./...

# Fails if the Go code sqlc generates from internal/store's SQL is out of
# date; `go generate ./internal/store` brings it up to date.
SQLC = github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
generated:
	cd internal/store && CGO_ENABLED=0 go run $(SQLC) diff

build:
	go build -o bin/ellie ./cmd/ellie

# Optional, needs Node and npm: drives the built UI in jsdom against a real
# gateway with a stub model server.
smoke: build
	cd web/smoke && npm ci --no-audit --no-fund && node smoke.mjs ../../bin/ellie "$$(mktemp -d)"
