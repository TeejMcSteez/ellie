# Every target here is also what CI runs. Run `make check` before sending a change.

.PHONY: check fmt vet lint test build

check: fmt vet lint test

fmt:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

vet:
	go vet ./...

lint:
	golangci-lint run

test:
	go test -race -count=1 ./...

build:
	go build -o bin/ellie ./cmd/ellie
