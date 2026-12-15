VERSION     ?= dev
STATICCHECK ?= honnef.co/go/tools/cmd/staticcheck@v0.8.2
LDFLAGS     := -s -w -X main.version=$(VERSION)
IMAGE       ?= tinvoice:local

.PHONY: run test lint fmt build docker smoke release-prepare release-tag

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

docker:
	docker build -f deploy/Dockerfile --build-arg VERSION=$(VERSION) -t $(IMAGE) .

smoke: docker
	scripts/smoke-image.sh $(IMAGE)

# Releasing: see RELEASING.md. Neither target pushes anything.
release-prepare:
	scripts/release.sh prepare $(VERSION)

release-tag:
	scripts/release.sh tag $(VERSION)
