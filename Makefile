VERSION     ?= dev
STATICCHECK ?= honnef.co/go/tools/cmd/staticcheck@v0.8.2
LDFLAGS     := -s -w -X main.version=$(VERSION)

.PHONY: run test lint fmt build

run:
	go run ./cmd/tinvoice

test:
	go test -race ./...

lint:
	go vet ./...
	go run $(STATICCHECK) ./...

fmt:
	gofmt -s -w .

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tinvoice ./cmd/tinvoice

# docker and release targets are added in M2 (see docs/plan.md).
