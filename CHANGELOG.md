# Changelog

All notable changes to tinvoice are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.1.0] - 2026-12-15

### Added

- `tinvoice serve` runs the web server with a placeholder home page; `GET /healthz` reports database health for the container health check.
- `tinvoice healthcheck` and `tinvoice version` subcommands.
- Configuration from environment variables: `TINVOICE_ADDR`, `TINVOICE_DATA_DIR`, `TZ`, `TINVOICE_SECURE_COOKIE`, `TINVOICE_SESSION_TTL`, `TINVOICE_LOG_LEVEL`. Invalid values stop startup with a message naming each problem.
- SQLite database in the data directory (WAL mode), with automatic migrations on startup and a backup taken before migrating an existing database.
- Startup refuses a missing or read-only data directory instead of writing inside the container.
