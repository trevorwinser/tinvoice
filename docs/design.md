# tinvoice — Design Document

| | |
|---|---|
| **Status** | Draft v0.1 — awaiting review |
| **Date** | 2026-12-15 |
| **Implements** | `docs/prd.md` v0.3 |
| **Next step** | Implementation plan (`docs/plan.md`) once this design is approved |

---

## 1. Overview

tinvoice is a single Go binary that serves a web UI rendered on the server and stores everything in a SQLite database inside `/data`. It ships as a small container image and runs as a TrueNAS SCALE Custom App.

```
 Browser ──HTTP──▶ tinvoice (Go, net/http)
   │                 ├─ web: routes, handlers, html/template pages
   │                 ├─ domain: invoice math, numbering, status
   │                 ├─ store: SQLite (modernc.org/sqlite, WAL)
   │                 ├─ pdf: invoice renderer (pure Go)
   │                 └─ export / backup
   │                         │
   │                         ▼
   │                 /data  (TrueNAS dataset)
   │                   ├─ tinvoice.db
   │                   ├─ uploads/logo.png
   │                   └─ pdfs/INV-2026-007.pdf   (frozen at finalize)
   │
   └──new tab──▶ mail.google.com/mail/?view=cm&...   (Gmail compose, user sends)
```

**Guiding choices**

- **No CGO, no outside services.** Everything is pure Go, so the build gives one static binary that cross-compiles for amd64 and arm64.
- **Pages rendered on the server.** Pages are plain HTML forms that work without JavaScript. A small amount of plain JavaScript adds convenience, such as adding line items and showing live totals, but nothing depends on it.
- **The standard library first.** Use `net/http` routing (method and path patterns), `html/template`, `database/sql`, `log/slog` and `embed`. Outside dependencies are kept to a short list (§12).

## 2. Technology choices

| Concern | Choice | Why |
|---|---|---|
| Language | Go 1.25+ (current stable) | Single binary, low memory. 1.25 adds `http.CrossOriginProtection`. |
| HTTP | `net/http` `ServeMux` with method/path patterns | Covers everything needed; no framework required. |
| Templates | `html/template` + `embed.FS` | Escapes output automatically; assets are compiled into the binary. |
| CSS | One hand-written stylesheet (no build step) | Small app; nothing to build with npm. |
| JS | One small vanilla `app.js` | Line-item rows, live totals preview. Optional extra on top of working HTML. |
| Database | SQLite through `modernc.org/sqlite` (pure Go) | No CGO; one file to back up; WAL mode. |
| SQL access | Hand-written `database/sql` queries in `internal/store` | About 8 tables, so a code generator or ORM isn't worth it. |
| Migrations | Embedded numbered `.sql` files with a small runner | Runs automatically on startup (PRD §8). |
| PDF | `github.com/go-pdf/fpdf` + embedded TTF font | Pure Go, fast, supports UTF-8 with a TTF font. **Check that it's still maintained when implementation starts;** the fallback is `github.com/signintech/gopdf`. |
| Passwords | `golang.org/x/crypto/argon2` (argon2id) | PRD §8. |
| Logging | `log/slog` JSON to stdout | Shows up in TrueNAS app logs. |
| Timezones | `import _ "time/tzdata"` | The image has no OS tz database; the `TZ` env var still works. |

## 3. Project layout

```
tinvoice/
├─ cmd/tinvoice/main.go          # flags/env, wiring, `serve` and `healthcheck` subcommands
├─ internal/
│  ├─ config/                    # env parsing + validation
│  ├─ money/                     # Money type, minor units, rounding, formatting
│  ├─ invoice/                   # domain: totals calc, status derivation, numbering format
│  ├─ store/                     # SQLite open, migrations, repositories, transactions
│  │   └─ migrations/*.sql
│  ├─ auth/                      # password hashing, sessions, login rate limiter
│  ├─ pdf/                       # invoice PDF renderer (+ embedded fonts)
│  ├─ gmail/                     # compose URL builder + email template rendering
│  ├─ export/                    # CSV writers
│  ├─ backup/                    # VACUUM INTO + zip streaming
│  └─ web/                       # router, middleware, handlers, view models
│      ├─ templates/*.html
│      └─ static/{app.css,app.js}
├─ deploy/
│  ├─ Dockerfile
│  └─ truenas-compose.yaml
├─ docs/{prd.md,design.md,plan.md}
└─ Makefile
```

Dependencies only point inward: `web` → `invoice`/`store`/`pdf`/`gmail`/`export` → `money`. The `invoice` and `money` packages have no I/O, so they're easy to unit test.

## 4. Data model

Every table uses `INTEGER PRIMARY KEY`. Timestamps are stored as UTC RFC 3339 text. Calendar dates (issue date, due date, payment date) are stored as `YYYY-MM-DD` text, which matches the display format (PRD §11.2) and sorts correctly as text.

```sql
-- single row (id = 1)
CREATE TABLE settings (
  id                    INTEGER PRIMARY KEY CHECK (id = 1),
  business_name         TEXT NOT NULL DEFAULT '',
  business_address      TEXT NOT NULL DEFAULT '',     -- multi-line
  business_email        TEXT NOT NULL DEFAULT '',
  business_phone        TEXT NOT NULL DEFAULT '',
  business_tax_id       TEXT NOT NULL DEFAULT '',
  payment_instructions  TEXT NOT NULL DEFAULT '',     -- multi-line, printed on PDF
  logo_path             TEXT,                         -- relative to /data/uploads
  number_format         TEXT NOT NULL DEFAULT 'INV-{YYYY}-{SEQ:3}',
  default_currency      TEXT NOT NULL DEFAULT 'USD',
  default_terms_days    INTEGER NOT NULL DEFAULT 30,
  default_tax_bp        INTEGER NOT NULL DEFAULT 0,   -- basis points: 1300 = 13.00%
  default_notes         TEXT NOT NULL DEFAULT '',
  default_footer        TEXT NOT NULL DEFAULT '',
  email_subject_tmpl    TEXT NOT NULL,
  email_body_tmpl       TEXT NOT NULL,
  gmail_authuser        TEXT NOT NULL DEFAULT '',     -- which signed-in Google account to use
  bcc_self              INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE users (                                   -- exactly one row after setup
  id            INTEGER PRIMARY KEY,
  username      TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,                         -- PHC-format argon2id string
  created_at    TEXT NOT NULL
);

CREATE TABLE sessions (
  token_hash  BLOB PRIMARY KEY,                        -- sha256(cookie token)
  user_id     INTEGER NOT NULL REFERENCES users(id),
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);

CREATE TABLE clients (
  id              INTEGER PRIMARY KEY,
  name            TEXT NOT NULL,
  contact_name    TEXT NOT NULL DEFAULT '',
  emails          TEXT NOT NULL DEFAULT '[]',          -- JSON array of strings
  billing_address TEXT NOT NULL DEFAULT '',
  tax_id          TEXT NOT NULL DEFAULT '',
  notes           TEXT NOT NULL DEFAULT '',
  currency        TEXT,                                -- NULL = use default
  terms_days      INTEGER,                             -- NULL = use default
  archived_at     TEXT,
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);

CREATE TABLE number_sequences (                        -- one row per year (or 0 if format has no {YYYY})
  scope     INTEGER PRIMARY KEY,
  next_seq  INTEGER NOT NULL
);

CREATE TABLE invoices (
  id               INTEGER PRIMARY KEY,
  client_id        INTEGER NOT NULL REFERENCES clients(id),
  number           TEXT UNIQUE,                        -- NULL while draft
  currency         TEXT NOT NULL,
  issue_date       TEXT NOT NULL,                      -- YYYY-MM-DD
  due_date         TEXT NOT NULL,
  discount_kind    TEXT NOT NULL DEFAULT 'none' CHECK (discount_kind IN ('none','percent','fixed')),
  discount_value   INTEGER NOT NULL DEFAULT 0,         -- bp if percent, minor units if fixed
  notes            TEXT NOT NULL DEFAULT '',
  terms            TEXT NOT NULL DEFAULT '',
  -- frozen at finalize (NULL while draft):
  subtotal_minor   INTEGER,
  discount_minor   INTEGER,
  tax_minor        INTEGER,
  total_minor      INTEGER,
  snapshot_json    TEXT,                               -- business + client details as printed
  pdf_path         TEXT,                               -- relative to /data/pdfs
  -- lifecycle:
  finalized_at     TEXT,
  sent_at          TEXT,
  sent_method      TEXT CHECK (sent_method IN ('checklist','manual')),
  voided_at        TEXT,
  void_reason      TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);

CREATE TABLE invoice_lines (
  id                INTEGER PRIMARY KEY,
  invoice_id        INTEGER NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
  position          INTEGER NOT NULL,
  description       TEXT NOT NULL,
  quantity_milli    INTEGER NOT NULL,                  -- 1.5 hours = 1500
  unit_price_minor  INTEGER NOT NULL,
  tax_bp            INTEGER NOT NULL DEFAULT 0,
  amount_minor      INTEGER NOT NULL                   -- computed, stored for reporting
);

CREATE TABLE payments (
  id            INTEGER PRIMARY KEY,
  invoice_id    INTEGER NOT NULL REFERENCES invoices(id),
  paid_on       TEXT NOT NULL,                         -- YYYY-MM-DD
  amount_minor  INTEGER NOT NULL CHECK (amount_minor > 0),
  method        TEXT NOT NULL DEFAULT '',              -- free text: e-transfer, cheque, ...
  note          TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL
);

CREATE TABLE send_events (
  id          INTEGER PRIMARY KEY,
  invoice_id  INTEGER NOT NULL REFERENCES invoices(id),
  step        TEXT NOT NULL CHECK (step IN ('pdf_downloaded','compose_opened','sent_confirmed','marked_sent_manual')),
  recipients  TEXT NOT NULL DEFAULT '',                -- JSON {to,cc,bcc}
  subject     TEXT NOT NULL DEFAULT '',
  at          TEXT NOT NULL
);
```

**Why freeze values at finalize:** a finalized invoice is a legal record. Copying the totals, the business and client details (`snapshot_json`) and the rendered PDF onto the invoice means that later edits to the client, the business profile, the PDF template or the rounding code can't change what was issued (PRD Goal 4, P4).

## 5. Domain rules

### 5.1 Money and arithmetic

- `money.Minor` is an `int64` count of the currency's minor unit. A small built-in table gives each currency's exponent (USD/CAD/EUR/GBP… = 2, JPY = 0). The set of allowed currencies is a fixed list in code.
- Quantity is fixed-point with 3 decimals (`quantity_milli`). Tax and percent discounts are in basis points.
- **Rounding:** round half away from zero, applied only at the steps listed below and nowhere else.

**Calculating totals** (in `invoice.Calculate`, a pure function used for both drafts and finalizing):

1. For each line, `amount = round(quantity_milli × unit_price_minor / 1000)`.
2. `subtotal = Σ line amounts`.
3. Discount:
   - `percent`: `discount = round(subtotal × bp / 10000)`.
   - `fixed`: `discount = min(value, subtotal)`.
4. Spread the discount across lines in proportion to their amounts, using the largest-remainder method so the shares add up exactly to `discount`.
5. Group lines by `tax_bp`. For each group, `tax = round((Σ group amount − Σ group discount share) × bp / 10000)`.
6. `tax_total = Σ group taxes`; `total = subtotal − discount + tax_total`.

The PDF and UI show a tax line for each rate (e.g. "Tax 13%: $130.00"). These rules get table-driven tests, including edge cases: zero lines, a 100% discount, a line with a negative amount (a credit line, which is allowed), and many small lines whose individual rounding adds up.

### 5.2 Invoice lifecycle

The database stores timestamps; status is always **worked out from them** and never stored, so the two can't disagree:

```
status(inv, paid_total, today):
  voided_at  != NULL                        → void
  finalized_at == NULL                      → draft
  paid_total >= total_minor (total > 0)     → paid
  sent_at == NULL                           → finalized
  paid_total > 0                            → partially_paid
  else                                      → sent
overdue = status ∈ {sent, partially_paid} && due_date < today   (shown as a badge/filter)
```

"Today" is the date in the configured `TZ` (§9).

**Allowed changes:**

| Action | From | Effect |
|---|---|---|
| Edit / delete | draft | Free to change. A draft can be hard-deleted. |
| Finalize | draft | In one transaction: assign the number, freeze the totals and snapshot, render the PDF to `/data/pdfs/`, set `finalized_at`. |
| Mark sent (checklist or manual) | finalized | Set `sent_at` and `sent_method`; record a `send_events` row. Mark sent on a draft finalizes it first. |
| Record / delete payment | finalized, sent, partially paid, paid | Payments can be recorded before an invoice is sent (a client paying early is allowed). An overpayment shows a warning, but is allowed. |
| Void | finalized, sent, partially paid | Set `voided_at` and the reason. Not allowed if any payments exist; delete them first. |
| Duplicate | any | Create a new draft with the same client and lines, dated today. |

### 5.3 Invoice numbering

- The format uses the tokens `{YYYY}`, `{YY}`, `{MM}`, `{SEQ}` and `{SEQ:n}` (zero-padded to n digits). It must contain `{SEQ}`.
- **Scope:** if the format contains `{YYYY}` or `{YY}`, the sequence restarts every year (`scope` = issue-date year). Otherwise there's one running sequence (`scope = 0`).
- Finalizing runs in a single `BEGIN IMMEDIATE` transaction: read `next_seq` for the scope (default 1), format the number, write the invoice, then increment. The `UNIQUE(number)` constraint is a last line of defense.
- The "Next number" setting (S3) edits `next_seq` for the current scope. The UI warns if the new value is lower than a number already issued.

## 6. Gmail send flow (PRD E1/E2/E5)

The invoice page shows a **Send** panel once the invoice is finalized, or while it's a draft, in which case the first action finalizes it after confirmation.

```
┌ Send via Gmail ─────────────────────────────────────────┐
│ To:  [ap@client.com, jane@client.com]   CC: [        ]  │
│ BCC me: [x]                                             │
│ Subject: [Invoice INV-2026-007 from Acme Consulting   ] │
│ Body:    [ Hi Jane, ... due 2026-12-31 ...            ] │
│                                                         │
│ ☑ 1. Download PDF          2026-12-15 14:02             │
│ ☐ 2. Open Gmail draft                                   │
│ ☐ 3. I've sent it from Gmail                            │
└─────────────────────────────────────────────────────────┘
```

**Step 1: Download PDF.** `GET /invoices/{id}/pdf?for=send` serves the frozen PDF as an attachment named `{number}.pdf` and records `pdf_downloaded`. A plain `GET /invoices/{id}/pdf` (PRD E4) serves the same file without recording a step.

**Step 2: Open Gmail draft.** A `<form method="post" target="_blank">` posts the current to/cc/subject/body to `POST /invoices/{id}/send/compose`. The handler:
1. checks the recipients' email syntax,
2. saves the edited subject and body as `compose_opened` (with recipients),
3. responds with `303 See Other` to:

```
https://mail.google.com/mail/?view=cm&fs=1&tf=1
    &to=<comma-separated>&cc=...&bcc=<business_email if bcc_self>
    &su=<subject>&body=<body>
    [&authuser=<gmail_authuser>]
```

Every value is query-escaped with `url.Values`. Using a form post means this step works and gets recorded without JavaScript; `target="_blank"` keeps tinvoice open in the original tab. If the finished URL is longer than about 8,000 characters, the page shows an error asking you to shorten the body (in practice an invoice email is around 500 characters).

**Step 3: Sent.** Ticking the checkbox submits `POST /invoices/{id}/send/confirm`. If step 1 or 2 has no recorded event, the page shows a confirmation ("You haven't downloaded the PDF / opened Gmail yet. Mark as sent anyway?") and re-submits with `force=1`. If both are recorded, the invoice is marked sent with `sent_method='checklist'` and a `sent_confirmed` event.

The checklist ticks come from `send_events` recorded after the latest `finalized_at`. Re-sending a sent invoice (for a reminder) is allowed: the steps are recorded again and the original `sent_at` is kept.

**Email templates** use `text/template` with a fixed data struct: `{{.Number}} {{.ClientName}} {{.ContactName}} {{.Total}} {{.Balance}} {{.DueDate}} {{.IssueDate}} {{.BusinessName}}`. Amounts come pre-formatted with the currency symbol, and dates as `YYYY-MM-DD`. A template that won't parse is rejected when settings are saved. A template that fails to run shows an error inline on the send panel.

**`gmail_authuser`:** if you're signed into more than one Google account in the browser, this setting (an email or an index such as `1`) picks which one Gmail uses.

## 7. PDF rendering

- `pdf.Render(snapshot InvoiceView, opts) ([]byte, error)` is a pure function of its input. It renders from the same view model the HTML page uses, so the PDF and the page never disagree.
- Page: Letter or A4 (setting, default Letter). Font: an embedded open-licence TTF (e.g. Inter or Noto Sans) with regular and bold weights, so non-ASCII names render correctly.
- Layout, top to bottom:
  1. Logo and business block (left); "INVOICE", number, issue/due dates (right).
  2. Bill-to block.
  3. Line-item table (Description, Qty, Unit price, Tax %, Amount). Long descriptions wrap, and the table continues onto a second page with its header repeated.
  4. Totals block: subtotal, discount, a tax line per rate, total, amount paid, balance due.
  5. Notes and terms; payment instructions; footer.
- **Drafts:** rendered on demand with the number shown as "DRAFT" and a light diagonal "DRAFT" watermark (PRD I5).
- **Finalized invoices:** rendered once when finalized and written to `/data/pdfs/{number}.pdf` (temp file then rename, for atomicity). Later downloads serve that file. The PDF deliberately doesn't show the current paid status, so it always matches what the client received.
- Logo: PNG or JPEG uploads only, up to 1 MB, resized to fit a 60 mm × 25 mm box.

## 8. Web layer

### 8.1 Routes

| Method & path | Purpose |
|---|---|
| `GET /setup`, `POST /setup` | First-run account creation. Only available while `users` is empty. |
| `GET /login`, `POST /login`, `POST /logout` | Auth. |
| `GET /` | Dashboard (D1). |
| `GET /clients`, `GET /clients/new`, `POST /clients` | List (search, show archived), create. |
| `GET /clients/{id}`, `POST /clients/{id}`, `POST /clients/{id}/archive` | Client detail with invoices and balance (C2), edit, archive or unarchive. |
| `GET /invoices` | List with filters: `status`, `client`, `from`, `to`, `q`, `sort` (D2/I8). |
| `GET /invoices/new?client=`, `POST /invoices` | New draft. |
| `GET /invoices/{id}` | Detail: lines, totals, payments, send panel, send log. |
| `GET /invoices/{id}/edit`, `POST /invoices/{id}` | Edit draft only. |
| `POST /invoices/{id}/delete` | Delete draft only. |
| `POST /invoices/{id}/finalize`, `/void`, `/duplicate`, `/mark-sent` | Lifecycle actions (§5.2). |
| `GET /invoices/{id}/pdf[?for=send]` | PDF (draft preview or frozen file). |
| `POST /invoices/{id}/send/compose`, `/send/confirm` | Gmail checklist (§6). |
| `POST /invoices/{id}/payments`, `POST /payments/{id}/delete` | Payments. |
| `GET /export/invoices.csv`, `GET /export/payments.csv` | CSV (`from`, `to` params). |
| `GET /settings`, `POST /settings/{section}` | Business, invoicing, email templates, account (change password). |
| `POST /settings/logo` | Logo upload (multipart). |
| `GET /settings/backup` | Download backup zip (B2). |
| `GET /healthz` | Liveness: `200 ok` if the DB answers a ping. No auth needed. |
| `GET /static/*` | Embedded assets, served with long cache headers and a content hash in the URL. |

Form posts follow post/redirect/get. Validation errors re-render the form with the values entered and a message next to each field.

### 8.2 Middleware chain

`recover` → `requestID + slog access log` → `security headers` → `http.CrossOriginProtection` (CSRF) → `session load` → `requireAuth` (everything except `/login`, `/setup`, `/healthz`, `/static`) → `setupGuard` (redirects to `/setup` while no user exists).

**Security headers:**
- `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; form-action 'self' https://mail.google.com`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: same-origin`

### 8.3 Front end

- One layout with a top nav: Dashboard, Invoices, Clients, Settings.
- Responsive CSS: tables collapse into stacked cards on narrow screens, so it's usable on a phone (PRD §8).
- `app.js` (progressive enhancement only):
  - add, remove and reorder line-item rows (without JS: a draft form shows 5 blank rows plus an "add more rows" button that posts back);
  - live totals preview, using the same rounding rules as the server, though the server's figure is always the one stored;
  - auto-ticking checklist items when steps 1 and 2 are clicked (the server records them either way).

## 9. Configuration

Settings that belong to the environment come from env vars. Everything about the business is edited in the UI and stored in `settings`.

| Env var | Default | Meaning |
|---|---|---|
| `TINVOICE_ADDR` | `:8080` | Listen address. |
| `TINVOICE_DATA_DIR` | `/data` | DB, uploads, pdfs. Must be writable. |
| `TZ` | `UTC` | Decides "today" for due dates and overdue status. Set it to your local zone, e.g. `America/Toronto`. |
| `TINVOICE_SECURE_COOKIE` | `false` | Set `true` when served over HTTPS (reverse proxy / Tailscale Serve). |
| `TINVOICE_SESSION_TTL` | `720h` | Session lifetime (30 days, sliding). |
| `TINVOICE_LOG_LEVEL` | `info` | `debug`/`info`/`warn`/`error`. |

## 10. Security

The PRD's threat model (§11.3) is LAN or tunnel only, one user, never exposed directly to the internet.

- **Passwords:** argon2id (`m=64MiB, t=1, p=4`), stored as a PHC string. The minimum length is 12. You can change your password in Settings.
- **Sessions:** a 32-byte random token in cookie `tinvoice_session` (`HttpOnly`, `SameSite=Lax`, `Secure` when configured). Only the sha256 of the token is stored in the database. Logging out deletes the row, and expired rows are cleaned up hourly.
- **CSRF:** `http.CrossOriginProtection` (Sec-Fetch-Site / Origin checks) on every request that changes data, plus `SameSite=Lax`.
- **Login throttling:** an in-memory per-IP limiter of 5 failures per 15 minutes, then a lockout that doubles each time. It also slows guessing through a tunnel.
- **Recovery:** `tinvoice reset-password` resets the password from the CLI (run with `docker exec`), since there's no email-based reset.
- **Uploads:** the content type is detected from the file bytes, never trusted from the browser, and the file is stored under a fixed name.
- **Output:** `html/template` escapes everything automatically, and the CSP blocks inline scripts.

## 11. Export & backup

### CSV (PRD Goal 5, D3)

Files are UTF-8 with a BOM, so Excel opens them correctly (Google Sheets ignores the BOM). They are comma-separated with a header row. Dates are `YYYY-MM-DD`. Amounts are plain decimals with no currency symbol or thousands separator (`1234.50`), so Sheets reads them as numbers.

- `invoices.csv`: number, status, client, issue_date, due_date, sent_date, currency, subtotal, discount, tax, total, paid, balance, voided_date, void_reason
- `payments.csv`: invoice_number, client, paid_on, amount, currency, method, note

Drafts are excluded. A `from`/`to` filter applies to the issue date (invoices) or the payment date (payments).

### Backup (PRD B2)

`GET /settings/backup` streams `tinvoice-backup-YYYY-MM-DD.zip` containing:
- `tinvoice.db`, a consistent copy made with `VACUUM INTO` a temp file (safe while the app is running);
- `uploads/` and `pdfs/`.

**Restore:** stop the app, unzip into the data directory, and start it again. The main backup plan is still TrueNAS periodic snapshots of the dataset. Because of WAL mode, a snapshot taken while the app is running is crash-consistent, which SQLite handles correctly.

## 12. Dependencies

| Module | Purpose |
|---|---|
| `modernc.org/sqlite` | SQLite driver (pure Go) |
| `github.com/go-pdf/fpdf` (or `signintech/gopdf`) | PDF rendering |
| `golang.org/x/crypto` | argon2id |

That is the whole list. Tests use only the standard library.

## 13. Deployment (TrueNAS SCALE)

### Image

The Dockerfile is a multi-stage build:

```dockerfile
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/tinvoice ./cmd/tinvoice

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tinvoice /tinvoice
USER 568:568
VOLUME /data
EXPOSE 8080
HEALTHCHECK CMD ["/tinvoice", "healthcheck"]
ENTRYPOINT ["/tinvoice", "serve"]
```

- The expected image size is about 15–20 MB. UID/GID 568 is TrueNAS's built-in `apps` user, so the dataset permissions match without extra setup.
- `tinvoice healthcheck` makes a GET request to `http://127.0.0.1:8080/healthz` and exits 0 or 1. Distroless images have no `curl`.
- Images are built for `linux/amd64` and `linux/arm64` with `docker buildx`. They're published either to GHCR by a GitHub Actions workflow on each tag, or pushed by hand from the dev machine. The plan will pick one.

### TrueNAS Custom App

Create a dataset (e.g. `tank/apps/tinvoice`) owned by `apps:apps`, then add the app with **Apps → Discover → Install via YAML**:

```yaml
services:
  tinvoice:
    image: ghcr.io/<you>/tinvoice:1.0.0
    restart: unless-stopped
    ports: ["30080:8080"]
    environment:
      TZ: America/Toronto
      TINVOICE_SECURE_COOKIE: "false"
    volumes:
      - /mnt/tank/apps/tinvoice:/data
```

Remote access goes through Tailscale (the TrueNAS app or Tailscale Serve, which gives HTTPS; set `TINVOICE_SECURE_COOKIE=true`) or an existing reverse proxy. Nothing is exposed directly (PRD §11.3).

### Startup sequence

1. Parse config and check that `DATA_DIR` is writable.
2. Open the DB with `journal_mode=WAL`, `foreign_keys=ON`, `busy_timeout=5000` and `synchronous=NORMAL`, using one connection for writes.
3. Run pending migrations. Each migration runs in its own transaction, and the app exits if one fails.
4. Start the HTTP server. On SIGTERM, shut down gracefully (10 s timeout).

## 14. Testing strategy

| Layer | Approach |
|---|---|
| `money`, `invoice` | Table-driven unit tests for rounding, discount allocation, tax groups, status derivation and number formatting. This is where correctness matters most. |
| `gmail` | Encoding of the compose URL (commas, `&`, newlines and unicode in the body), the `authuser` parameter, the length limit, template rendering. |
| `store` | Tests against a temp-file SQLite DB with real migrations: finalizing in a transaction, sequence handling per year, rejecting edits to finalized invoices. |
| `web` | `httptest` end-to-end flows: setup → login → client → draft → finalize → checklist → payment → paid; CSRF rejection of cross-origin posts; auth redirects. |
| `pdf` | Smoke tests: renders without error for edge cases (no logo, 60 lines, long descriptions, unicode). The output starts with `%PDF` and has the expected page count. Plus a manual visual check. |
| `export` | Golden-file CSV comparison. |
| Container | A CI job builds the image, runs it against a temp volume, and checks that `/healthz` returns 200. |

## 15. Risks & mitigations

| Risk | Mitigation |
|---|---|
| Gmail changes or retires the `view=cm` compose URL parameters | Everything is in one place (`internal/gmail`). The checklist still works with a copy-to-clipboard fallback for subject and body. |
| You forget to attach the PDF in Gmail | The checklist tells you to attach it in step 2. The PDF filename matches the invoice number, so it's easy to find. |
| The PDF library is unmaintained | The renderer sits behind a small `pdf.Render` interface. `signintech/gopdf` is the fallback. Finalized PDFs are already saved as files, so swapping libraries never changes past invoices. |
| Wrong `TZ` makes overdue status off by a day | `TZ` is shown in Settings → About, and the TrueNAS compose example sets it explicitly. |
| Data loss on upgrade | Migrations only move forward. The release notes recommend taking a dataset snapshot before upgrading. The app writes a `VACUUM INTO` backup to `/data/backups/pre-migration-<ver>.db` before running any pending migration. |

## 16. Open design questions

1. **PDF page size:** should Letter or A4 be the default? (The `TZ` example assumes North America, so the draft default is Letter.)
2. **Image publishing:** GitHub repo + GHCR via Actions, or build and push by hand to a private registry or local TrueNAS?
3. **Partial-payment receipts:** the PRD lists a receipt email as a "Should". Is it worth including in v1, using the same compose-URL flow?
