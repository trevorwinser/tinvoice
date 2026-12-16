# Changelog

All notable changes to tinvoice are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Changed

- README: explains why an app set to the `latest` tag doesn't pick up new releases, and recommends version tags.

## [0.3.0] - 2026-12-15

### Added

- Settings → Business: your name, address, email, phone, tax ID and payment instructions, plus a logo (PNG or JPEG, up to 1 MB).
- Settings → Invoicing: number format with a preview of the next number, the next number itself (to continue numbering from another app), and defaults for currency, payment terms, tax rate, line type, unit, notes and footer.
- Settings → Email: the subject and body used to pre-fill Gmail, with a preview. Typos in placeholders are caught when saving.
- Settings → About: version, time zone and data folder.
- Clients: list with search, add, edit, archive and restore. Each client can have several email addresses and its own currency and payment terms.
- Domain core, not yet visible in the app: exact money arithmetic, invoice totals with shared discounts and per-rate tax, derived invoice status and overdue rules, invoice number formats, and the Gmail compose link and email templates.

## [0.2.0] - 2026-12-15

### Added

- First-run setup page to create your account (username + password of at least 12 characters). It disappears once the account exists.
- Sign in and sign out. Sessions last 30 days and are extended while you use the app (`TINVOICE_SESSION_TTL`).
- Sign-in throttling: 5 failed attempts in 15 minutes lock sign-in for 15 minutes, doubling on repeat (up to 4 hours).
- Settings → Account: change your password; every other signed-in browser is signed out.
- `tinvoice reset-password` to set a new password from the TrueNAS shell (`docker exec -it <container> /tinvoice reset-password`).
- App layout and styling for desktop and phone, with a navigation bar.
- Security headers (Content-Security-Policy and others) and rejection of forms submitted from other websites.

### Changed

- The "data directory is not writable" startup error now names the folder's owner and the user tinvoice runs as.

## [0.1.0] - 2026-12-15

### Added

- `tinvoice serve` runs the web server with a placeholder home page; `GET /healthz` reports database health for the container health check.
- `tinvoice healthcheck` and `tinvoice version` subcommands.
- Configuration from environment variables: `TINVOICE_ADDR`, `TINVOICE_DATA_DIR`, `TZ`, `TINVOICE_SECURE_COOKIE`, `TINVOICE_SESSION_TTL`, `TINVOICE_LOG_LEVEL`. Invalid values stop startup with a message naming each problem.
- SQLite database in the data directory (WAL mode), with automatic migrations on startup and a backup taken before migrating an existing database.
- Startup refuses a missing or read-only data directory instead of writing inside the container.
