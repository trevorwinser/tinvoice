# tinvoice

A small, self-hosted invoicing app for one freelancer. Single Go binary + SQLite, packaged as a container for TrueNAS SCALE.

> **Status:** under development. See [`docs/plan.md`](docs/plan.md) for progress.

## Docs

- [Product requirements](docs/prd.md)
- [Design](docs/design.md)
- [Implementation plan](docs/plan.md)

## Development

Requires Go (see `go.mod` for the minimum version).

```sh
go run ./cmd/tinvoice        # run
go test ./...                # test
```

Or with `make`: `make run`, `make test`, `make lint`, `make build`.
