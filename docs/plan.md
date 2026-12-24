# tinvoice — Implementation Plan

| | |
|---|---|
| **Status** | Draft v0.1 — awaiting review |
| **Date** | 2026-12-15 |
| **Implements** | `docs/prd.md` v0.3, `docs/design.md` v0.2 |

---

## 1. Approach

- **Deploy something to TrueNAS early, then add features.** The release pipeline is built in Milestone 2 and the first image (`v0.1.0`) goes to TrueNAS before any business features exist. Every later milestone ends with a tagged `v0.N.0` release installed on the NAS. That way the release process gets used about ten times before `v1.0.0`.
- **Pure logic before I/O.** Money, totals, status and numbering (`internal/money`, `internal/invoice`) are written and fully tested before any handler depends on them.
- **Every milestone is shippable.** Each one ends with tests passing on CI, an updated `CHANGELOG.md`, a tag, and a manual check on the NAS.
- **Small PRs to `main`**, one or a few tasks each. `main` must always pass CI.

**Definition of done (every task)**
- `go vet` and `go test -race ./...` pass; new logic has tests.
- No SQL or business logic in templates. Handlers stay thin.
- Requests that change data are protected by the middleware chain (once Milestone 3 lands).
- An entry is added under `CHANGELOG.md` → `[Unreleased]` for anything you'd notice as a user.
- If a task covers a PRD story that has an **Example** block, the example passes as a test exactly as written. If the code and the example disagree, stop and decide which one is wrong. Don't quietly change the example to match the code.

## 2. Milestone overview

| Milestone | Theme | Release | PRD coverage |
|---|---|---|---|
| M0 | Spikes & repo bootstrap | — | — |
| M1 | Walking skeleton: config, DB, migrations, healthz | — | §8 persistence, observability |
| M2 | Container + release pipeline, first TrueNAS install | `v0.1.0` | §8 deployment, upgrades |
| M3 | Auth & app shell | `v0.2.0` | S1, §8 security |
| M4 | Domain core: money, totals, numbering, status | (no release; library only) | I2, I3, I7, P2 |
| M5 | Settings & clients | `v0.3.0` | S2, S3, C1–C3, B1 |
| M6 | Draft invoices & lists | `v0.4.0` | I1, I3–I6, I8, D2 |
| M7 | PDF + finalize + void | `v0.5.0` | I5, I7, E4, P3, P4 |
| M8 | Gmail send checklist | `v0.6.0` | E1, E2, E3, E5 |
| M9 | Payments & dashboard | `v0.7.0` | P1, P2, C2, D1 |
| M10 | CSV export & backup | `v0.8.0` | Goal 5, D3, B2 |
| M11 | Hardening, real-use trial, v1.0.0 | `v1.0.0` | §9 success criteria |
| M12 | PO numbers and projects | `v1.1.0` | issue #20; #21 (projects) |
| M13 | Read-only API, CLI, cross-platform binaries | `v1.2.0` | issue #22 |
| M14 | Write API and Harvest import | `v1.3.0` | issues #21, #22 |
| M15 | Per-table exports for accounting | `v1.4.0` | issue #21 |

Rough size, part-time solo with Claude Code: M0–M3 about 1 week, M4–M7 about 1.5 weeks, M8–M11 about 1.5 weeks.

---

## M0 — Spikes & repo bootstrap

| # | Task | Done when |
|---|---|---|
| 0.1 | `git init`, `.gitignore` (Go, `/data`, `.env`), `README.md` stub, create GitHub repo, protect `main` (require CI). | Repo pushed; branch protection on. |
| 0.2 | `go mod init github.com/<owner>/tinvoice` with the current stable Go (≥ 1.25). | `go build ./...` passes. |
| 0.3 | **Spike: PDF library.** Check that `go-pdf/fpdf` is maintained (recent commits/releases, not archived). In a throwaway `cmd/pdfspike`, render a Letter page with an embedded TTF, unicode text, a PNG logo, a table that spills onto page 2, and a rotated "DRAFT" watermark. If fpdf is archived or fails, repeat with `signintech/gopdf`. | Library chosen; note added to design §2/§12; spike deleted. |
| 0.4 | **Spike: Gmail compose URL.** Build a test URL by hand with `to`, `cc`, `bcc`, `su`, a multi-line `body` containing `&`, `#` and unicode. Check it in your browser with your real Google account. | Confirmed parameter behaviour written into design §6 (any surprises noted). |
| 0.5 | `Makefile`: `run`, `test`, `lint` (`go vet` + `staticcheck`), `build`, `docker`, `release`. | `make test` runs. |

## M1 — Walking skeleton

| # | Task | Files | Done when |
|---|---|---|---|
| 1.1 | Config from env (design §9) with validation and defaults; checks that `DATA_DIR` is writable. | `internal/config` | Unit tests for defaults, bad values, unwritable dir. |
| 1.2 | `cmd/tinvoice`: subcommands `serve`, `healthcheck`, `version` (`reset-password` added in M3). `slog` JSON handler; startup log includes version, data dir, TZ. Graceful SIGTERM shutdown. `import _ "time/tzdata"`. | `cmd/tinvoice` | `go run ./cmd/tinvoice serve` starts; Ctrl-C exits cleanly. |
| 1.3 | SQLite open with WAL, foreign keys and busy-timeout pragmas; separate pools for writes (1 connection) and reads. | `internal/store/db.go` | Test opens a temp DB and checks the pragmas. |
| 1.4 | Migration runner: embedded `migrations/NNNN_name.sql`, `schema_migrations` table, one transaction per file, exit if one fails, **`VACUUM INTO /data/backups/pre-migration-<ver>.db` before applying any pending migration** (skipped on a fresh DB). | `internal/store/migrate.go` | Tests: fresh DB, already up to date, partial run, failing migration rolls back. |
| 1.5 | Migration `0001_init.sql`: full schema from design §4, plus seeding the `settings` row with default email templates. | `internal/store/migrations` | Schema created; `settings` row exists. |
| 1.6 | `GET /healthz` (pings the DB) and a placeholder `GET /` page. | `internal/web` | `httptest`: 200 + `ok`. |

## M2 — Container & release pipeline → `v0.1.0`

| # | Task | Done when |
|---|---|---|
| 2.1 | `deploy/Dockerfile` (design §13): multi-stage, `CGO_ENABLED=0`, distroless static, `USER 568:568`, `HEALTHCHECK` using `tinvoice healthcheck`, version passed in via build-arg/ldflags. | `make docker` builds; image < 30 MB; `docker run -v $PWD/tmpdata:/data` passes healthcheck. |
| 2.2 | `.github/workflows/ci.yml`: on PRs and pushes to all branches, run setup-go, `go vet`, `staticcheck`, `go test -race ./...`, and `docker build` (no push). | Green on a PR. |
| 2.3 | `.github/workflows/edge.yml`: on push to `main`, buildx `linux/amd64,linux/arm64`, push **only** `edge` + `sha-<7>` to GHCR. | Push to `main` → `edge` tag appears; `latest` does **not** change. |
| 2.4 | `.github/workflows/release.yml`: on tag `v*`, (a) check the tag is semver and the commit is on `origin/main`, (b) run the tests, (c) buildx multi-arch with `docker/metadata-action` (`flavor: latest=false`; semver `{{version}}`, `{{major}}.{{minor}}`, `{{major}}` and `raw latest` enabled **only for stable tags**, i.e. no `-` pre-release suffix), (d) create a GitHub Release from the matching `CHANGELOG.md` section. | Tested with `v0.1.0-rc.1`: only the `0.1.0-rc.1` tag is pushed; then `v0.1.0`: `0.1.0`, `0.1`, `0`, `latest` pushed. |
| 2.5 | `CHANGELOG.md` (Keep a Changelog format) and `RELEASING.md` (steps from design §13). `scripts/release.sh prepare|tag` (wrapped by `make release-prepare` / `release-tag`): prepare puts the changelog commit on a `release/vX.Y.Z` branch for a PR (since `main` is protected); tag checks the changelog and tags the merged commit. Neither step pushes; each prints the push command. | Exercised against a throwaway repo: happy path and every guard (dirty tree, not on main, behind origin, existing tag, empty Unreleased, missing section, bad version). |
| 2.6 | Make the GHCR package public (or add a TrueNAS registry credential). `deploy/truenas-compose.yaml` pins `:0.1.0`. | — |
| 2.7 | **TrueNAS install:** create the `apps/tinvoice` dataset (owner `apps`), set up a periodic snapshot task, install the app via YAML, check that the app's health shows healthy and the placeholder page loads over the LAN. | Running on the NAS. Release `v0.1.0`. |

## M3 — Auth & app shell → `v0.2.0`

| # | Task | Done when |
|---|---|---|
| 3.1 | Base layout template, nav, `app.css` (responsive base styles, forms, tables→cards), embedded static files served with hashed URLs and cache headers. Template loading with one parsed set per page. | Placeholder pages render on desktop and phone widths. |
| 3.2 | Middleware chain (design §8.2): recover, request-id + access log, security headers + CSP, `http.CrossOriginProtection`. | Tests: headers present; a cross-origin POST gets 403. |
| 3.3 | `internal/auth`: argon2id hash/verify (PHC string), session create/lookup/delete (sha256 token storage), sliding expiry, hourly cleanup of expired sessions. | Unit tests; a tampered or expired token is rejected. |
| 3.4 | `/setup` (only while there are no users), `/login`, `/logout`; `requireAuth` and `setupGuard`. Password policy: at least 12 characters. | `httptest` flow: setup → logout → login → protected page; `/setup` gives 404 once a user exists. |
| 3.5 | Login rate limiter per IP (5 failures per 15 min, lockout that doubles each time). | Test with a fake clock. |
| 3.6 | `tinvoice reset-password` CLI (prompts on the terminal, or reads `--password-stdin`). Settings → Account: change password. | Works with `docker exec -it`. |
| 3.7 | Release `v0.2.0` → upgrade the TrueNAS app by editing the tag; check that the data survives the container being recreated. | First real upgrade done using `RELEASING.md`. |

## M4 — Domain core (pure Go, heavily tested)

| # | Task | Done when |
|---|---|---|
| 4.1 | `money`: `Minor` type, currency table (code → exponent, symbol), round half away from zero, parse user input (`"1,234.5"` → 123450), format (`$1,234.50`) and CSV format (`1234.50`). | Table tests incl. JPY (exponent 0) and negative values. |
| 4.2 | Quantity (`milli`) and basis-point parsing and formatting (`"7.5"` → 7500, `"13"`% → 1300). | Tests. |
| 4.3 | `invoice.Calculate(lines, discount) Totals`: line amounts, subtotal, percent/fixed discount, largest-remainder spreading of the discount, per-rate tax groups, total (design §5.1). | Table tests from design §14, including a 100% discount, a credit line, many small lines, fixed and rate lines mixed, and a fixed discount larger than the subtotal. A property test checks `Σ discount shares == discount`. **The PRD I1–I3 example (total $5,005.80) and the 2.125 h × $85.00 = $180.63 rounding case are test cases, copied as written.** |
| 4.4 | `invoice.Status(...)` + `IsOverdue(today)` (design §5.2). | Tests for every row of the status rules, plus the PRD P2 timeline example, checked row by row. |
| 4.5 | Number format: parse and check the tokens, `Format(seq, issueDate)`, `Scope(issueDate)`. | Tests: `{SEQ:3}` padding, `{SEQ}` missing → error, year scope vs scope 0. |
| 4.6 | `internal/gmail`: `ComposeURL(to, cc, bcc, subject, body)` with the length check; `RenderTemplates(subjectTmpl, bodyTmpl, data)`; template check used by Settings. | Tests: escaping of `&`, `#`, `+`, newlines, unicode; empty cc omitted; length limit error; the PRD E1 template example renders exactly as written. |

## M5 — Settings & clients → `v0.3.0`

| # | Task | Done when |
|---|---|---|
| 5.1 | Store: settings get/update; clients CRUD, archive/unarchive, search (name/contact/email `LIKE`), list including or excluding archived clients. | Store tests against a temp DB. |
| 5.2 | Settings pages: Business (S2), Invoicing (number format, next number with a warning if it's lower than one already issued, currency, terms, default tax, default line kind + unit, notes, footer) (S3), Email (subject/body templates, BCC self, with a live **preview** rendered from sample data), About (version, TZ, data dir). | Invalid format or template is rejected with a message next to the field. |
| 5.3 | Logo upload: content type detected from the bytes (PNG/JPEG only), 1 MB cap, saved to `/data/uploads/logo.<ext>`, preview, remove. | Tests: a renamed `.exe` is rejected; an oversized file is rejected. |
| 5.4 | Client pages: list + search + "show archived", new/edit form (emails list editor works without JS as one textarea, one email per line), detail page (invoice list and balance filled in by M6 and M9), archive. Currency/terms overrides (C3). | `httptest` CRUD flow. |
| 5.5 | Release `v0.3.0`; enter your real business profile and clients on the NAS. | Real data in place. |

## M6 — Draft invoices & lists → `v0.4.0`

| # | Task | Done when |
|---|---|---|
| 6.1 | Store: create/update/delete drafts with their lines (replaced in one transaction); load an invoice with its lines; list with filters (status, client, from/to date, `q` on number or client name, sort). Status filtering happens in SQL using the same rules as `invoice.Status` (shared SQL fragments, tested against the Go function). | Store tests, including the SQL and Go status rules agreeing on fixtures. |
| 6.2 | Draft form (I1, I3): client picker (fills in currency and terms → due date), issue/due dates (`YYYY-MM-DD` inputs), line rows with a **Fixed / Rate** kind per row (defaults from settings; a fixed line stores quantity 1000 and ignores the unit) (works without JS: 5 rows + "add rows" post-back), discount, notes, terms, totals computed on the server on save. Only drafts can be edited; edits to finalized invoices are rejected with 409. | `httptest`: create → edit → server-computed totals match `invoice.Calculate`. |
| 6.3 | `app.js`: add/remove/reorder rows, live totals using the same rounding (ported from Go; tested against shared JSON fixtures that both Go and JS tests read). | JS fixture test runs in CI with `node --test` (Node is used only in CI; nothing ships). The Fixed/Rate toggle hides the quantity, unit and rate inputs. |
| 6.4 | Invoice detail page (totals, per-rate tax lines, status badge, overdue badge). Duplicate (I6), delete draft. | — |
| 6.5 | Invoices list page with filter UI (D2/I8); client detail page lists that client's invoices (C2). | Filters combine correctly; the URL keeps the filter state. |
| 6.6 | Release `v0.4.0`. | — |

## M7 — PDF, finalize, void → `v0.5.0`

| # | Task | Done when |
|---|---|---|
| 7.1 | `InvoiceView` view model shared by the HTML detail page and the PDF; built either from a draft (live data) or from a finalized invoice (`snapshot_json` + frozen totals). | Tests: the view built from a snapshot ignores later client and settings edits. |
| 7.2 | `internal/pdf.Render` (design §7): Letter, embedded fonts, logo, all blocks, table continuing across pages with header repeated, DRAFT watermark mode. | Smoke tests (design §14); visual check of 3 sample invoices: all-rate (hourly), **all-fixed (Qty/Rate columns left out)**, and mixed. |
| 7.3 | Finalize transaction (design §5.3): `BEGIN IMMEDIATE` → sequence → number → freeze totals + snapshot → render PDF → write to a temp file → rename to `/data/pdfs/{number}.pdf` → commit. If the PDF write fails, the transaction rolls back and the number isn't used. | Tests: the PRD I7 numbering example replayed step by step (including the issue-date-year case), sequential numbers, year rollover, concurrent finalizes get distinct numbers, a failed render leaves the invoice as a draft with no number used. |
| 7.4 | Lifecycle endpoints: finalize (with a confirmation page), void (with a reason; blocked if payments exist), mark-sent manual (E3, finalizes a draft first). `GET /invoices/{id}/pdf` (draft = on-demand watermarked; finalized = stored file) (I5, E4). | `httptest` lifecycle flow; finalized invoices are read-only in the UI and return 409 on POSTs that would change them. |
| 7.5 | Release `v0.5.0`; produce a real PDF on the NAS and check it visually and in print. | — |

## M8 — Gmail send checklist → `v0.6.0`

| # | Task | Done when |
|---|---|---|
| 8.1 | Store: set the checklist columns (`pdf_downloaded_at`, `compose_opened_at` + `sent_to`/`sent_subject`, `sent_at`/`sent_method`); refuse any change once the invoice is sent or void. | Tests: repeating steps 1–2 overwrites; steps after sending are rejected. |
| 8.2 | Send panel on the detail page (design §6): recipients prefilled from the client's emails, CC, BCC-self toggle, subject and body rendered from the templates and editable. | Renders for finalized and sent invoices; for a draft it shows "Finalize & send". |
| 8.3 | `GET /invoices/{id}/pdf?for=send` sets `pdf_downloaded_at`. `POST /invoices/{id}/send/compose` checks recipients, sets `compose_opened_at` + `sent_to` + `sent_subject`, and returns 303 to the Gmail URL; the form uses `target="_blank"`. CSP `form-action` allows `https://mail.google.com`. | `httptest`: redirect `Location` matches the expected URL; columns set. Manual check in Chrome and Firefox that the CSP doesn't block the redirect. |
| 8.4 | `POST /invoices/{id}/send/confirm`: if steps are missing, show a confirmation page asking to continue (submitting `force=1`); otherwise set `sent_at`/`sent_method=checklist`. A second confirm on a sent invoice gives 409. | `httptest` for all paths, including the PRD E1/E5 walkthrough and its send record. |
| 8.5 | Read-only send record on the detail page once sent (E5). `app.js` ticks the checklist boxes immediately after clicks (the server records them either way). | — |
| 8.6 | Release `v0.6.0`; **send one real invoice end to end**, timing it against the 2-minute goal. | Measured time noted in the changelog / M11 notes. |

## M9 — Payments & dashboard → `v0.7.0`

| # | Task | Done when |
|---|---|---|
| 9.1 | Store: add/delete payments; paid totals per invoice; outstanding balance per client. | Tests. |
| 9.2 | Payment form on the invoice detail page (date defaults to today, amount defaults to the balance, method, note); overpayment warning; delete payment. Status updates (partially paid → paid). | `httptest`: the PRD P1 example, row by row (partial → paid → delete → overpay warning). |
| 9.3 | Client detail page: outstanding balance (C2). | — |
| 9.4 | Dashboard (D1): totals for outstanding, overdue, paid in the last 30 days, and paid this year (in the default currency; other currencies listed separately with no conversion), the 10 most recent events (finalized/sent/payment), and an overdue list. | Totals checked against fixtures. |
| 9.5 | Release `v0.7.0`. | — |

## M10 — CSV export & backup → `v0.8.0`

| # | Task | Done when |
|---|---|---|
| 10.1 | `internal/export`: `invoices.csv` and `payments.csv` (design §11), UTF-8 BOM, `YYYY-MM-DD`, plain decimal amounts, from/to filters; export page in the UI. | Golden-file tests (the golden files are the PRD D3 example rows); imported into Google Sheets by hand, and amounts show up as numbers. |
| 10.2 | `internal/backup`: `VACUUM INTO` temp file → stream a zip of the DB, `uploads/` and `pdfs/` → delete the temp file. Settings → Backup button. | Test: unzip, open the DB, row counts match. |
| 10.3 | `RESTORE.md` (or a README section): restore from the backup zip, and from a TrueNAS snapshot. | — |
| 10.4 | Release `v0.8.0`. | — |

## M11 — Hardening & `v1.0.0`

| # | Task | Done when |
|---|---|---|
| 11.1 | End-to-end `httptest` suite covering the whole flow (setup → client → draft → finalize → checklist → partial payment → paid → export → backup). | Green in CI. |
| 11.2 | Security pass: check the headers and CSP in the browser, cookie flags with `TINVOICE_SECURE_COOKIE=true` behind Tailscale Serve, login throttling, the upload checks, that `/setup` is unavailable after setup, `govulncheck` added to CI. | Checklist ticked in the PR. |
| 11.3 | Phone/usability pass: every page usable at a 375 px width; keyboard navigation for the invoice form. | — |
| 11.4 | Performance check on the NAS: page render < 200 ms, PDF < 1 s, idle memory < 50 MB, image < 50 MB (PRD §8). | Numbers recorded. |
| 11.5 | **Restore drill** (PRD §9): clone the dataset snapshot to a new dataset, run a second app instance against it, check the data is all there. | Done and noted. |
| 11.6 | `README.md`: what it is, screenshots, TrueNAS install guide, configuration reference, upgrade and rollback, links to the release docs. | — |
| 11.7 | Release `v1.0.0` (no `-rc` for 1.0 once `v1.0.0-rc.1` has run on the NAS for a few days). Pin TrueNAS to `:1.0.0`. | `latest` = `1.0.0`. |
| 11.8 | **Real-use trial:** a month of real invoicing (PRD §9). Fixes go out as `1.0.x` patch releases. | Success criteria met. |

**rc.1 feedback (before `v1.0.0`):** new installs default to `{CLIENT}-{YYYY}-{SEQ}`; Settings pages ask Save / Undo changes / Keep editing before leaving with unsaved changes; a draft's Finalize button sits at the bottom, above Delete this draft.

## M12 — PO numbers and projects → `v1.1.0`

From the client's answers on #20 and #21.

| # | Task | Done when |
|---|---|---|
| 12.1 | Migration: `clients.default_po`; `projects` (id, client_id, name, code, default_po, archived_at, timestamps); `invoices.po_number`, `invoices.project_id`. A project's default PO, when set, overrides the client's. | Migration tests from 1.0 data. |
| 12.2 | PO #: a new invoice copies the client's default PO; editable on a draft; frozen at finalize (snapshot). Changing a default affects only invoices created later. Duplicate takes the current default. | Store + web tests. |
| 12.3 | Projects: create/edit/archive on the client's page; pick one on the invoice form (filtered to the client). | Web tests. |
| 12.4 | `{PROJECT}` number token: the project's code. Each distinct client/project prefix counts on its own; an invoice without a project can't be finalized while the format uses `{PROJECT}` (same rule as `{CLIENT}`); a code is locked once it's on an issued invoice. | `internal/invoice` number tests. |
| 12.5 | Show PO # and project on the PDF, invoice page, invoice list (columns + filters; search matches both), invoice CSV, and `{{.PO}}` / `{{.Project}}` in email templates. | Tests; PDF fixture. |
| 12.6 | Help page and acceptance checklist; release `v1.1.0`. | — |

## M13 — Read-only API, CLI, cross-platform binaries → `v1.2.0`

| # | Task | Done when |
|---|---|---|
| 13.1 | `api_tokens` table (SHA-256 hash, name, created, last used, expiry, revoked). Settings → API tokens: create (shown once), revoke. Shaped so a short-lived token exchange can follow. | Store + web tests. |
| 13.2 | `/api/v1` on the app's port, `Authorization: Bearer` only (no cookies): clients, projects, invoices (list filters incl. PO/project; lookup by number), invoice detail with lines, invoice PDF, payments. JSON gives names beside IDs. | `httptest` suite. |
| 13.3 | CLI in the same binary: `tinvoice server` (`serve` and no arguments still work, so the image is unchanged); `login`, `clients list`, `invoices list/get/pdf`, `payments list`; table output or `--json`. | CLI tests against `httptest`. |
| 13.4 | Credentials precedence: `--url`/`--token` → `TINVOICE_URL`/`TINVOICE_API_TOKEN` → `~/.config/tinvoice/config.json` (written by `login`, on every OS). | Tests. |
| 13.5 | Release workflow attaches binaries for darwin/arm64, darwin/amd64, linux/amd64, linux/arm64, windows/amd64 (pure-Go SQLite, `CGO_ENABLED=0`). Release `v1.2.0`. | Binaries on the release. |

## M14 — Write API and Harvest import → `v1.3.0`

Built from the client's Harvest exports (issue #21): the invoice report and the invoice line item report. The tests use made-up files in the same format (`internal/harvest/testdata`). Instead of warning about numbers that could clash, finalizing now skips numbers that are already used.

| # | Task | Done when |
|---|---|---|
| 14.1 | Write endpoints: create client, create project, create draft, record payment. | Tests. |
| 14.2 | Import endpoint: an invoice with its original number, dates, status (sent / paid / void), lines and payments; marked imported; doesn't consume the numbering sequence; warns when a number could clash with future ones. | Tests. |
| 14.3 | `tinvoice import harvest <files>`: match or create clients and projects by name; skip numbers that already exist (safe to re-run); `--dry-run`. | Tests on the sample. |
| 14.4 | Release `v1.3.0`. | — |

**Not yet:** discounts, tax and credit notes from Harvest (listed for adding by hand); Harvest's individual payments (the report has only the total and the last date).

## M15 — Per-table exports for accounting → `v1.4.0`

| # | Task | Done when |
|---|---|---|
| 15.1 | CSVs for clients, projects, invoices (with PO # and project), invoice lines, payments — names, not IDs. | Golden-file tests. |
| 15.2 | Available from the API, `tinvoice export <table>`, and Settings → Data. Release `v1.4.0`. | — |

Also a zip of all five with a README (Settings, `GET /api/v1/export/all.zip`, `tinvoice export all`).

**Not scheduled:** versioned JSON backup/migration format, short-lived token exchange, an import screen in the app.

---

## 3. Requirements traceability

| PRD item | Milestone / task |
|---|---|
| S1 | 3.4 |
| S2, S3 | 5.2, 5.3 |
| C1, C3 | 5.4 |
| C2 | 6.5, 9.3 |
| I1, I3, I4 | 6.2 |
| I2 | 4.1–4.3 |
| I5 | 7.2, 7.4 |
| I6 | 6.4 |
| I7 | 4.5, 7.3 |
| I8, D2 | 6.1, 6.5 |
| E1, E2 | 8.2–8.4 |
| E3 | 7.4 |
| E4 | 7.4 |
| E5 | 8.1, 8.5 |
| P1 | 9.2 |
| P2 | 4.4, 9.2 |
| P3, P4 | 7.4 |
| D1 | 9.4 |
| D3, Goal 5 | 10.1 |
| B1 | 1.1, 5.3 |
| B2 | 10.2, 10.3 |
| §8 Deployment / upgrades | M2, 1.4, 3.7 |
| §8 Security | M3, 11.2 |
| §8 Performance / footprint | 11.4 |
| §9 Success criteria | 8.6, 11.5, 11.8 |
| "Should" items (2FA, per-line discounts, templates, revenue chart, JSON export, tax presets) | Not scheduled. Look at them after the 11.8 trial. |

## 4. Risks to watch during implementation

| Risk | When it surfaces | Response |
|---|---|---|
| The PDF library turns out unsuitable | M0.3 spike | **Resolved in M0:** `go-pdf/fpdf` is archived; `signintech/gopdf` passed the spike and is the choice (design §2). |
| Gmail URL parameters behave differently than expected (e.g. body length, newline handling) | M0.4 spike | **Resolved in M0:** `url.Values` encoding checked in Gmail; all parameters and special characters behave as designed. |
| CSP `form-action` blocks the redirect to Gmail in some browser | 8.3 | Cross-browser check; if it's blocked, drop `form-action` or switch step 2 to a GET link that records the event with JS `sendBeacon`. |
| The JS and Go totals drift apart | 6.3 | Shared fixtures; the server's figure is always the one stored. |
| GHCR permissions or multi-arch build problems | M2 | Fixed while the app is still empty, which is when it's cheapest to fix. |

---

## 5. M11 notes

**11.1 End-to-end test.** `internal/web/e2e_test.go` (`TestEndToEnd`) runs setup → business profile → client → draft (hourly + fixed lines) → draft PDF → finalize → checklist (PDF, Gmail compose, mark as sent) → partial payment → paid → dashboard → CSV export → backup zip, all over HTTP. It then unzips the backup into a new data folder, starts a second instance on it, signs in and checks the invoice, its PDF and the export are unchanged (a code-level version of the 11.5 drill).

**11.2 Security checklist.**

- [x] Security headers and CSP on every response (`TestSecurityHeadersAndAssets`); no inline script or style, so `script-src 'self'` holds.
- [x] Cross-origin POSTs refused (`TestCrossOriginPostRejected`).
- [x] Session cookie `HttpOnly`, `SameSite=Lax`, `Secure` when `TINVOICE_SECURE_COOKIE=true` (`TestCookieFlags`); tokens stored as SHA-256; sliding expiry; changing the password signs out other sessions.
- [x] Login throttling with doubling lockouts (`TestLoginLockout`); no open redirect via `next` (`TestLoginRejectsOpenRedirect`).
- [x] Logo upload checked by content and size (`TestLogoUpload`).
- [x] `/setup` is 404 once an account exists (`TestSetupFlow`).
- [x] Server read/write/idle timeouts; the backup download extends its own write deadline.
- [x] `govulncheck` in CI (no findings at v1.0.0).
- [ ] On the NAS behind Tailscale Serve: confirm the cookie shows `Secure` in the browser's dev tools.

**11.3 Phones.** Every signed-in page was loaded in headless Edge at 375 px and checked for horizontal overflow; all 18 pass after the fixes listed in the changelog. Keyboard: focus stays in the line list after removing a line.

**11.4 Performance (local, Windows, seeded data).** Pages 2–3 ms, draft PDF 6 ms, stored PDF 2 ms; idle working set about 21 MB. To record on the NAS: `docker stats` idle memory and the image size (`docker image ls`).

**11.5 Restore drill on the NAS** (to do): clone the latest snapshot of the dataset to a new dataset, run a second app from it on another port, sign in and check the latest invoices and PDFs.
