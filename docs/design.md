# tinvoice — Design Document

| | |
|---|---|
| **Status** | v0.2 — design questions resolved |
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
| Language | Go 1.27 (current stable; minimum set in `go.mod`) | Single binary, low memory. 1.25 adds `http.CrossOriginProtection`. |
| HTTP | `net/http` `ServeMux` with method/path patterns | Covers everything needed; no framework required. |
| Templates | `html/template` + `embed.FS` | Escapes output automatically; assets are compiled into the binary. |
| CSS | One hand-written stylesheet (no build step) | Small app; nothing to build with npm. |
| JS | One small vanilla `app.js` | Line-item rows, live totals preview. Optional extra on top of working HTML. |
| Database | SQLite through `modernc.org/sqlite` (pure Go) | No CGO; one file to back up; WAL mode. |
| SQL access | Hand-written `database/sql` queries in `internal/store` | About 8 tables, so a code generator or ORM isn't worth it. |
| Migrations | Embedded numbered `.sql` files with a small runner | Runs automatically on startup (PRD §8). |
| PDF | `github.com/signintech/gopdf` + embedded TTF font | Pure Go, actively maintained, UTF-8 via TTF. Chosen in the M0 spike: `go-pdf/fpdf` was archived in March 2025. The spike rendered 60 lines over 2 Letter pages, with unicode, an image, wrapping and a rotated watermark, in about 10 ms. `SetTransparency` had no effect on text, so the DRAFT watermark is drawn first in a pale solid color (≈ `#F5D7D7`) with content on top. |
| Passwords | `golang.org/x/crypto/argon2` (argon2id) | PRD §8. |
| Logging | `log/slog` JSON to stdout | Shows up in TrueNAS app logs. |
| Timezones | `import _ "time/tzdata"` | The image has no OS tz database; the `TZ` env var still works. |

## 3. Project layout

```
tinvoice/
├─ cmd/tinvoice/main.go          # env, wiring, `server`, `healthcheck`, `reset-password`; hands client commands to cli
├─ internal/
│  ├─ api/                       # JSON shapes of /api/v1, shared by the server and the CLI
│  ├─ cli/                       # the command-line client (login, clients, invoices, …) over /api/v1
│  ├─ config/                    # env parsing + validation
│  ├─ money/                     # Money type, minor units, rounding, formatting
│  ├─ invoice/                   # domain: totals calc, status derivation, numbering format
│  ├─ store/                     # SQLite open, migrations, repositories, transactions
│  │   └─ migrations/*.sql
│  ├─ auth/                      # password hashing, sessions, login rate limiter
│  ├─ view/                      # invoice view model shared by the invoice page and the PDF
│  ├─ pdf/                       # invoice PDF renderer (Go fonts, embedded)
│  ├─ fsutil/                    # atomic file writes (temp file + rename)
│  ├─ gmail/                     # compose URL builder + email template rendering
│  ├─ export/                    # CSV writers
│  ├─ backup/                    # VACUUM INTO + zip streaming
│  └─ web/                       # router, middleware, handlers, view models
│      ├─ templates/*.html
│      └─ static/{app.css,app.js}
├─ .github/workflows/{ci.yml,edge.yml,release.yml}
├─ deploy/
│  ├─ Dockerfile
│  └─ truenas-compose.yaml
├─ docs/{prd.md,design.md,plan.md}
├─ CHANGELOG.md
├─ RELEASING.md
└─ Makefile
```

Dependencies only point inward: `web` → `view`/`pdf`/`gmail`/`export` → `store`/`invoice` → `money`. `store.Finalize` takes the PDF renderer as a function, so `store` doesn't import `pdf`. The `invoice` and `money` packages have no I/O, so they're easy to unit test.

## 4. Data model

Every table uses `INTEGER PRIMARY KEY` and is declared `STRICT`, so SQLite enforces column types. The real schema is `internal/store/migrations/0001_init.sql`. It adds indexes, plus `CHECK` constraints for the lifecycle rules: a number exists exactly when the invoice is finalized, sent/void require finalized, and a fixed line has quantity 1000 and no unit. The listing below omits these for readability. Timestamps are stored as UTC RFC 3339 text. Calendar dates (issue date, due date, payment date) are stored as `YYYY-MM-DD` text, which matches the display format (PRD §11.2) and sorts correctly as text.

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
  number_format         TEXT NOT NULL DEFAULT 'INV-{YYYY}-{SEQ:3}',  -- new installs: '{CLIENT}-{YYYY}-{SEQ}' (migration 0004)
  default_currency      TEXT NOT NULL DEFAULT 'USD',
  default_terms_days    INTEGER NOT NULL DEFAULT 30,
  default_tax_bp        INTEGER NOT NULL DEFAULT 0,   -- basis points: 1300 = 13.00%
  default_line_kind     TEXT NOT NULL DEFAULT 'rate' CHECK (default_line_kind IN ('fixed','rate')),
  default_unit          TEXT NOT NULL DEFAULT 'hrs',
  default_notes         TEXT NOT NULL DEFAULT '',
  default_footer        TEXT NOT NULL DEFAULT '',
  email_subject_tmpl    TEXT NOT NULL,
  email_body_tmpl       TEXT NOT NULL,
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
  code            TEXT UNIQUE,                         -- for {CLIENT} in numbers; uppercase, 2–10 chars; NULL = none (migration 0002)
  contact_name    TEXT NOT NULL DEFAULT '',
  emails          TEXT NOT NULL DEFAULT '[]',          -- JSON array of strings
  billing_address TEXT NOT NULL DEFAULT '',
  tax_id          TEXT NOT NULL DEFAULT '',
  notes           TEXT NOT NULL DEFAULT '',
  currency        TEXT,                                -- NULL = use default
  terms_days      INTEGER,                             -- NULL = use default
  default_po      TEXT NOT NULL DEFAULT '',            -- new invoices start with it (migration 0005)
  archived_at     TEXT,
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);

CREATE TABLE projects (                                -- migration 0005
  id          INTEGER PRIMARY KEY,
  client_id   INTEGER NOT NULL REFERENCES clients(id),
  name        TEXT NOT NULL,                           -- unique per client (NOCASE)
  code        TEXT,                                    -- for {PROJECT}; unique per client; locked once issued
  default_po  TEXT NOT NULL DEFAULT '',                -- wins over the client's when set
  archived_at TEXT,
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);

CREATE TABLE number_sequences (                        -- one row per (client, project, year)
  client_id  INTEGER NOT NULL DEFAULT 0,               -- 0 = the shared sequence; a client's ID with {CLIENT}
  project_id INTEGER NOT NULL DEFAULT 0,               -- 0 unless the format has {PROJECT} (migration 0005)
  scope      INTEGER NOT NULL,                         -- issue year, or 0 if the format has no year
  next_seq   INTEGER NOT NULL,
  PRIMARY KEY (client_id, project_id, scope)
);

CREATE TABLE invoices (
  id               INTEGER PRIMARY KEY,
  client_id        INTEGER NOT NULL REFERENCES clients(id),
  project_id       INTEGER REFERENCES projects(id),    -- NULL = none; same client (checked on save)
  po_number        TEXT NOT NULL DEFAULT '',           -- copied from the defaults, editable on drafts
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
  -- send checklist (§6); one send per invoice in v1:
  pdf_downloaded_at  TEXT,                             -- step 1 (latest download for sending)
  compose_opened_at  TEXT,                             -- step 2 (latest Gmail open)
  sent_to            TEXT,                             -- JSON {to,cc,bcc}, captured at step 2
  sent_subject       TEXT,                             -- captured at step 2
  sent_at          TEXT,                               -- step 3, or manual mark sent
  sent_method      TEXT CHECK (sent_method IN ('checklist','manual')),
  voided_at        TEXT,
  void_reason      TEXT NOT NULL DEFAULT '',
  imported_from    TEXT NOT NULL DEFAULT '',           -- migration 0007: 'harvest', 'api'…; '' if made here (§8.4)
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);

CREATE TABLE invoice_lines (
  id                INTEGER PRIMARY KEY,
  invoice_id        INTEGER NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
  position          INTEGER NOT NULL,
  description       TEXT NOT NULL,
  kind              TEXT NOT NULL DEFAULT 'rate' CHECK (kind IN ('fixed','rate')),
  quantity_milli    INTEGER NOT NULL,                  -- thousandths: 1.5 = 1500; always 1000 for 'fixed'
  unit              TEXT NOT NULL DEFAULT '',          -- 'hrs', 'days', 'items', free text; '' for 'fixed'
  unit_price_minor  INTEGER NOT NULL,                  -- for 'fixed' lines this is the line amount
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

CREATE TABLE api_tokens (                              -- migration 0006
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL,                         -- where it's used, e.g. "MacBook"
  token_hash    BLOB NOT NULL UNIQUE,                  -- sha256 of the token; the token is shown once
  prefix        TEXT NOT NULL,                         -- first characters ("tinv_ab12cd"), to recognise it
  kind          TEXT NOT NULL DEFAULT 'personal',      -- 'personal' (Settings); 'access' reserved for token exchange
  scope         TEXT NOT NULL DEFAULT 'read',          -- 'read' or 'write' (M14)
  parent_id     INTEGER REFERENCES api_tokens(id),     -- the personal token an access token was minted from
  created_at    TEXT NOT NULL,
  last_used_at  TEXT,                                  -- updated at most once a minute
  expires_at    TEXT,                                  -- NULL = never
  revoked_at    TEXT                                   -- revoking a parent also ends its children
);
```

**Why the send record is columns, not a table:** an invoice is sent once in v1, so steps 1–3 and the recipients and subject are a single set of values per invoice. Reminders for overdue invoices happen in the original Gmail thread, which keeps its own history. If tinvoice ever sends reminders itself (PRD §10 item 1), an events table can be added then as a small, self-contained migration.

**Why freeze values at finalize:** a finalized invoice is a legal record. Copying the totals, the business and client details (`snapshot_json`) and the rendered PDF onto the invoice means that later edits to the client, the business profile, the PDF template or the rounding code can't change what was issued (PRD Goal 4, P4).

## 5. Domain rules

### 5.1 Money and arithmetic

- `money.Minor` is an `int64` count of the currency's minor unit. A small built-in table gives each currency's exponent (USD/CAD/EUR/GBP… = 2, JPY = 0). The set of allowed currencies is a fixed list in code.
- Quantity is fixed-point with 3 decimals (`quantity_milli`). Tax and percent discounts are in basis points.
- **Line kinds:**
  - **`rate`** is quantity × unit price, with a unit label (hours, days, items, …).
  - **`fixed`** is a flat amount. It's stored as quantity 1 (`1000`) × the amount, with no unit.

  Both kinds go through the same arithmetic below, so a fixed line needs no special case in the math. The difference only shows in the forms and the PDF (§7, §8.3). An invoice can mix both kinds.
- **Rounding:** round half away from zero, applied only at the steps listed below and nowhere else.

**Calculating totals** (in `invoice.Calculate`, a pure function used for both drafts and finalizing):

1. For each line, `amount = round(quantity_milli × unit_price_minor / 1000)`.
2. `subtotal = Σ line amounts`.
3. Discount:
   - `percent`: `discount = round(subtotal × bp / 10000)`.
   - `fixed`: `discount = min(value, subtotal)`.
4. Spread the discount across lines in proportion to their amounts, using the largest-remainder method so the shares add up exactly to `discount`. Each exact share is floored, then the leftover cents go one each to the lines with the largest remainders; earlier lines win ties. A credit line gets a negative share, so every line shrinks by the same fraction. When the subtotal is zero or negative there is no discount.
5. Group lines by `tax_bp`. For each group, `tax = round((Σ group amount − Σ group discount share) × bp / 10000)`.
6. `tax_total = Σ group taxes`; `total = subtotal − discount + tax_total`.

The PDF and UI show a tax line for each rate above 0%, in ascending order (e.g. "Tax 13%: $130.00"). The arithmetic works on big integers, and any single amount is capped at 10^15 minor units, so a large quantity times a large price is an error rather than a silent overflow. These rules get table-driven tests, including edge cases: zero lines, a 100% discount, a line with a negative amount (a credit line, which is allowed), and many small lines whose individual rounding adds up.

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
overdue = status ∈ {sent, partially_paid} && due_date < today && balance > 0   (shown as a badge/filter)
```

"Today" is the date in the configured `TZ` (§9).

**Allowed changes:**

| Action | From | Effect |
|---|---|---|
| Edit / delete | draft | Free to change. A draft can be hard-deleted. |
| Finalize | draft | In one transaction: assign the number, freeze the totals and snapshot, render the PDF to `/data/pdfs/`, set `finalized_at`. |
| Mark sent (checklist or manual) | finalized | Set `sent_at` and `sent_method`. A draft must be finalized first (a separate step). Happens at most once; an invoice that's already sent can't be marked sent again. |
| Record / delete payment | finalized, sent, partially paid, paid | Payments can be recorded before an invoice is sent (a client paying early is allowed). An overpayment shows a warning, but is allowed. |
| Void | finalized, sent, partially paid | Set `voided_at` and the reason. Not allowed if any payments exist; delete them first. |
| Duplicate | any | Create a new draft with the same client and lines, dated today. |

### 5.2.1 Payments and the dashboard (PRD P1, C2, D1)

- **Recording:** the invoice page has a Payments section once the invoice is finalized: the payments so far, and a form with the date (today), the amount (the balance, when something is owed), the method (suggested from common methods and those used before) and a note. A date in the future is refused. An amount over the balance is shown back with *"This is $X more than the balance"* and a **Record anyway** button (`confirm_over=1`); once saved, the totals show **Overpaid** instead of a negative balance. Payments on a void invoice or a draft are refused.
- **Deleting** a payment (one entered by mistake) is a button on its row; the status follows the remaining payments.
- **Client balance (C2):** the client page sums the balance of their finalized, sent and partially paid invoices, per currency.
- **Dashboard (D1):** four totals in the default currency: outstanding (balance on finalized, sent and partially paid invoices), overdue (the part of that past due, per §5.2), and payments dated in the last 30 days (today included) and this calendar year. Other currencies with anything to show are listed in a table below, unconverted. Void invoices and drafts count for nothing. Then the overdue invoices (oldest due first) and the 10 most recent events: finalized, sent (their timestamps) and payments (when they were recorded), newest first.

### 5.3 Invoice numbering

- The format uses the tokens `{YYYY}`, `{YY}`, `{MM}`, `{SEQ}` and `{SEQ:n}` (zero-padded to at least n digits, 1–9). It must contain `{SEQ}` exactly once. Other characters are limited to letters, digits, `-`, `_` and `.`, because the number is also the PDF's file name; the format is at most 40 characters.
- **Scope:** if the format contains `{YYYY}` or `{YY}`, the sequence restarts every year (`scope` = issue-date year). Otherwise there's one running sequence (`scope = 0`).
- **Per-client numbers:** `{CLIENT}` puts the client's code into the number (e.g. `{CLIENT}-{YYYY}-{SEQ:3}` → `ACME-2026-001`), and each client then has its own sequence (`client_id` = the client's ID; otherwise 0). Codes are 2–10 letters or digits, stored uppercase and unique, so numbers can't collide between clients. With `{CLIENT}` in the format a client needs a code to be saved, and an invoice for a client without one can't be finalized (the confirmation page links to the client). A code is locked once the client has a finalized invoice, so issued numbers keep their meaning and a freed code can't be reused into a clash.
- **Per-project numbers:** `{PROJECT}` puts the project's code into the number (e.g. `{CLIENT}-{PROJECT}-{SEQ}` → `ACME-WEB-1`), and each project then has its own sequence (`project_id` = the project's ID). It requires `{CLIENT}`, because project codes are unique only within a client. An invoice without a project, or whose project has no code, can't be finalized; the confirmation page links to the draft or the project. Project codes lock like client codes. The project's name is frozen in the snapshot at finalize; the PO # is an invoice column, so it is fixed once the invoice is.
- Finalizing runs in a single `BEGIN IMMEDIATE` transaction: read `next_seq` for the scope (default 1), format the number, write the invoice, then increment. The `UNIQUE(number)` constraint is a last line of defense.
- Finalizing is refused for a draft with no lines or a total below zero. If the next number is already on an invoice (an imported one, since M14), finalizing moves on to the first free number, and the sequence continues after it.
- The PDF is rendered and written inside the transaction. If either fails, the transaction rolls back: the invoice stays a draft and the number stays unused. If the commit itself fails after the file is written, the file is removed.
- The "Next number" setting (S3) edits `next_seq` for the current scope (today's year, for a yearly format). Lowering it needs an explicit confirmation, and a value whose number is already on an invoice is refused. With `{CLIENT}` the setting moves to each client's edit page, with the same checks.

## 6. Gmail send flow (PRD E1/E2/E5)

The invoice page shows a **Send** panel once the invoice is finalized; finalizing lands on it. A draft has a single **Finalize…** action and no send options. Step 3's **Mark as sent** button is the only way to mark an invoice sent; delivering it some other way (PRD E3) uses the same button, after the "steps missing" warning.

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

**Step 1: Download PDF.** `GET /invoices/{id}/pdf?for=send` serves the frozen PDF as an attachment named `{number}.pdf` and sets `pdf_downloaded_at`. A plain `GET /invoices/{id}/pdf` (PRD E4) serves the same file without recording a step.

**Step 2: Open Gmail draft.** A `<form method="post" target="_blank">` posts the current to/cc/subject/body to `POST /invoices/{id}/send/compose`. The handler:
1. checks the recipients' email syntax,
2. sets `compose_opened_at` and saves the recipients (`sent_to`) and subject (`sent_subject`),
3. responds with `303 See Other` to:

```
https://mail.google.com/mail/?view=cm&fs=1&tf=1
    &to=<comma-separated>&cc=...&bcc=<business_email if bcc_self>
    &su=<subject>&body=<body>
```

Every value is query-escaped with `url.Values` (spaces become `+`). The M0 spike confirmed in Gmail that this works: multiple To addresses, Cc and Bcc are all filled in, and the subject and body keep `&`, `#`, `+`, `%`, line breaks and non-ASCII characters (`ë`, `€`, `—`, curly quotes) exactly. Using a form post means this step works and gets recorded without JavaScript; `target="_blank"` keeps tinvoice open in the original tab. If the finished URL is longer than about 8,000 characters, the page shows an error asking you to shorten the body (in practice an invoice email is around 500 characters).

**Step 3: Sent.** A single **Mark as sent** button submits `POST /invoices/{id}/send/confirm`; there's no checkbox, since this isn't something to toggle. If `pdf_downloaded_at` or `compose_opened_at` is empty, the page shows a confirmation ("You haven't downloaded the PDF / opened Gmail yet. Mark as sent anyway?") and re-submits with `force=1`. If both are set, the invoice is marked sent with `sent_method='checklist'`; sent with steps skipped, it's `'manual'` (delivered some other way, PRD E3) and the send record says "marked by hand".

**Checklist state** is just whether those three columns are set. Steps 1 and 2 can be repeated before step 3, and each repeat overwrites the time (and the recipients and subject). Once the invoice is sent, the send panel becomes a read-only **send record**: the step times, the recipients, the subject and the method. The PDF can still be downloaded (PRD E4) without changing the record. Re-sending isn't supported in v1; follow-ups are replies in the Gmail thread.

**Panel defaults:** To is the client's current email addresses, BCC me follows the setting (and is offered only when the business email is set), and the subject and body are rendered from the templates; all are editable. **Script (`app.js`):** steps 1 and 2 are ticked as soon as they're clicked, since step 2 answers in the new tab; ticking step 3 submits it. Without JavaScript, step 3 has a **Mark as sent** button. `app.js` checks the recipients, subject and length before opening Gmail and shows any problem next to the field, on the same page. The server checks again; if it still rejects the form (or without JavaScript), the new tab shows the invoice page with the problems marked. "BCC me" with no business email set shows a warning on Settings → Email (saving still works), and the send panel offers no BCC option.

**CSP:** `form-action` allows `https://mail.google.com` (the compose redirect) and `https://accounts.google.com` (where Gmail sends you if you're signed out), because browsers apply `form-action` to the redirects that follow a form post.

**Email templates** use `text/template` with a fixed data struct: `{{.Number}} {{.ClientName}} {{.ContactName}} {{.Total}} {{.Balance}} {{.DueDate}} {{.IssueDate}} {{.BusinessName}}`. Amounts come pre-formatted with the currency symbol, and dates as `YYYY-MM-DD`. Client and business names come from the invoice's snapshot. When the client has no contact name, `.ContactName` is the client's name, so "Hi {{.ContactName}}," still reads well. A template that won't parse is rejected when settings are saved. A template that fails to run shows an error inline on the send panel.

The compose window opens in the browser's default Google account. Choosing a different account isn't supported in v1.

## 7. PDF rendering

- `pdf.Render(snapshot InvoiceView, opts) ([]byte, error)` is a pure function of its input. It renders from the same view model the HTML page uses, so the PDF and the page never disagree.
- Page: US Letter (fixed in v1). Font: Go Regular and Go Bold (`golang.org/x/image/font/gofont`, BSD licence), embedded and subset. They cover Latin, Greek and Cyrillic, so accented names render correctly; a character they lack (CJK, emoji) prints as `?` rather than vanishing.
- Layout, top to bottom:
  1. Logo and business block (left); "INVOICE", number, issue/due dates (right).
  2. Bill-to block (left); an "Amount due" box with the total and due date (right).
  3. Line-item table (Description, Qty, Rate, Tax %, Amount). The Tax column is left out when every line is at 0%, on the invoice page as well as the PDF.
     - A `rate` line shows its quantity with the unit (e.g. `7.5 hrs`) and its unit price.
     - A `fixed` line leaves Qty and Rate blank and shows only the amount.
     - If every line on the invoice is `fixed`, the Qty and Rate columns are left out entirely, giving a clean fixed-price invoice.
     - Long descriptions wrap, and the table continues onto a second page with its header repeated.
  4. Totals block: subtotal, discount, a tax line per rate, total. No paid amount or balance: the PDF is what the client was sent.
  5. Notes and terms; payment instructions. The footer text sits at the foot of the last page.
  6. With more than one page, each page is numbered ("Page 2 of 3") with the invoice number.
- **One view model:** `view.Build` turns an invoice into what's printed. For a draft it uses the current settings and client; for a finalized invoice only its `snapshot_json` (business and client details, payment instructions, footer, logo file name and the per-rate tax lines) and frozen totals. The invoice page uses the same model, so the page and the PDF show the same names and figures.
- **Drafts:** rendered on demand with the number shown as "DRAFT" and a light diagonal "DRAFT" watermark (PRD I5), served inline as `draft-{id}.pdf`.
- **Finalized invoices:** rendered once when finalized and written to `/data/pdfs/{number}.pdf` (temp file then rename, for atomicity). Later downloads serve that file. The PDF deliberately doesn't show the current paid status, so it always matches what the client received. If the file has gone missing, the download shows an error asking you to restore it from a backup; it isn't silently re-rendered, since a new rendering might differ from what was sent.
- A logo file that has gone missing is logged and left out, rather than blocking a finalize.
- Logo: PNG or JPEG uploads only, up to 1 MB, resized to fit a 60 mm × 25 mm box. The type is detected from the file's bytes (not its name), the image must decode, and it may be at most 4000 pixels on each side. It's written to `/data/uploads/logo.png` or `logo.jpg` (temp file, then rename), replacing the other if present.

## 8. Web layer

### 8.1 Routes

| Method & path | Purpose |
|---|---|
| `GET /setup`, `POST /setup` | First-run account creation. Only available while `users` is empty. |
| `GET /login`, `POST /login`, `POST /logout` | Auth. |
| `GET /` | Dashboard (D1). |
| `GET /clients`, `GET /clients/new`, `POST /clients` | List (search, show archived), create. |
| `GET /clients/{id}`, `GET /clients/{id}/edit`, `POST /clients/{id}`, `POST /clients/{id}/archive` | Client detail with invoices and balance (C2), edit, archive or unarchive. |
| `GET /invoices` | List with filters: `status`, `client`, `from`, `to`, `q`, `sort` (D2/I8). |
| `GET /invoices/new?client=`, `POST /invoices` | New draft. |
| `GET /invoices/{id}` | Detail: lines, totals, payments, send panel (or the send record once sent). |
| `GET /invoices/{id}/edit`, `POST /invoices/{id}` | Edit draft only. |
| `POST /invoices/{id}/delete` | Delete draft only. |
| `POST /invoices/{id}/finalize`, `/void`, `/duplicate` | Lifecycle actions (§5.2). |
| `GET /invoices/{id}/finalize` | Confirmation page for finalizing a draft, showing the number it will get. |
| `GET /invoices/{id}/pdf[?for=send]` | PDF (draft preview or frozen file). |
| `POST /invoices/{id}/send/compose`, `/send/confirm` | Gmail checklist (§6). |
| `POST /invoices/{id}/payments`, `POST /payments/{id}/delete` | Payments. |
| `GET /export/invoices.csv`, `GET /export/payments.csv` | CSV (`from`, `to` params). |
| `GET /settings/{section}`, `POST /settings/{section}` | Sections: business, invoicing, email (with a preview button), about (read-only). `GET /settings` goes to business. |
| `GET /settings/account`, `POST /settings/account/password` | Account page, change password. |
| `GET /settings/logo`, `POST /settings/logo`, `POST /settings/logo/delete` | Serve, upload (multipart), remove the logo. |
| `GET /settings/backup` | Download backup zip (B2). |
| `GET /settings/tokens`, `POST /settings/tokens`, `POST /settings/tokens/{id}/revoke` | API tokens: list, create (the token is shown once on the response), revoke. |
| `GET /api/v1/...` | The read-only API (§8.4). Bearer tokens only. |
| `GET /healthz` | Liveness: `200 ok` if the DB answers a ping. No auth needed. |
| `GET /static/*` | Embedded assets, served with long cache headers and a content hash in the URL. |

Form posts follow post/redirect/get. Validation errors re-render the form with the values entered and a message next to each field.

### 8.2 Middleware chain

`recover` → `requestID + slog access log` → `security headers` → then, for the app, `http.CrossOriginProtection` (CSRF) → `session load` → `requireAuth` (everything except `/login`, `/setup`, `/healthz`, `/static`) → `setupGuard` (redirects to `/setup` while no user exists). Paths under `/api/` branch off after the security headers to their own chain: JSON `recover` → bearer-token auth → the API routes. The API never reads the session cookie, so it needs no CSRF check and a signed-in browser can't be used against it.

**Security headers:**
- `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; form-action 'self' https://mail.google.com`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: same-origin`

### 8.3 Front end

**Draft form rules (M6):**
- The invoice's currency always comes from its client (the client's override, or the default currency). It's set again on every draft save, so changing a client's currency carries over to their open drafts. To bill a one-off in another currency, change the client.
- An empty due date means "issue date + the client's payment terms"; with JavaScript the field fills in as you pick the client or change the issue date, until you edit it yourself.
- Dates are typed as `YYYY-MM-DD` text, not `<input type="date">`, whose display follows the browser's locale (PRD §11.2).
- Rows with no description, quantity or price are ignored. A fixed line's quantity and unit are discarded on save. Drafts may have no lines; finalizing will require at least one (M7).
- A rate line needs a quantity above 0 and a rate of 0 or more. A credit is a fixed line with a negative amount, so each discount or refund reads as one clear line.
- Pressing Enter in a field saves the draft.
- The unit box suggests units (an HTML `datalist`): the default unit, then the list in Settings → Invoicing → Units (`settings.units`, a JSON array, at most 100, compared case-insensitively). Migration 0003 seeds the list with the default unit and the units already on lines, most used first. Any other text can be typed; saving the draft adds it to the list, and units are removed by editing the list.
- Leaving the form with unsaved changes (a link, the back button, reload or closing the tab) asks the browser to confirm, via `beforeunload`. Browsers show their own wording. A form re-shown after a failed save or "Add 5 more rows" counts as unsaved from the start (`data-unsaved`). Without JavaScript there is no warning.
- Duplicating copies client, lines, discount, notes and terms into a draft dated today, with the due date from the client's current terms; a fixed-amount discount is dropped if the currency has changed.
- Live totals (`calc.js`) port `money` and `invoice.Calculate` to BigInt; `internal/invoice/testdata/calc_fixtures.json` is run by both the Go tests and `node --test` in CI.

- One layout with a top nav: Dashboard, Invoices, Clients, Settings.
- Responsive CSS: tables collapse into stacked cards on narrow screens, so it's usable on a phone (PRD §8).
- `app.js` (progressive enhancement only):
  - a per-row "Fixed / Rate" toggle that hides the quantity, unit and rate inputs for fixed lines (without JS, all inputs show, and a fixed line's quantity and unit are ignored);
  - add, remove and reorder line-item rows (without JS: a draft form shows 5 blank rows plus an "add more rows" button that posts back);
  - live totals preview, using the same rounding rules as the server, though the server's figure is always the one stored;
  - auto-ticking checklist items when steps 1 and 2 are clicked (the server records them either way).

### 8.4 API (M13–M14, issue #22)

Under `/api/v1` on the app's own port (so a reverse proxy in front of the app covers it too). Every request needs `Authorization: Bearer <token>`; tokens are made and revoked in Settings → API tokens, and only their sha256 is stored. Tokens look like `tinv_` + 43 base64url characters (256 random bits), so they're easy to spot in logs or by secret scanners. An unknown, expired or revoked token gets `401` with `WWW-Authenticate: Bearer`.

| Path | Answer |
|---|---|
| `GET /api/v1/token` | The calling token (name, scope, expiry) and the server version. `tinvoice login` checks a token with it. |
| `GET /api/v1/clients[?q=&archived=true]` | Clients. |
| `GET /api/v1/clients/{id}` | A client with its projects. |
| `GET /api/v1/projects[?client=&archived=true]`, `GET /api/v1/projects/{id}` | Projects, with `client_name`. |
| `GET /api/v1/invoices` | Filters as on the invoice list: `status` (a status, `unpaid` or `overdue`), `client`, `project`, `po`, `from`, `to`, `q`, `sort`. `client` and `project` take an id, a code or a name. |
| `GET /api/v1/invoices/{id}`, `GET /api/v1/invoices/by-number?number=` | An invoice with lines, totals and payments. |
| `GET /api/v1/invoices/{id}/pdf` | The PDF: the stored file for a finalized invoice, rendered for a draft. It doesn't tick the send checklist's download step. |
| `GET /api/v1/invoices/{id}/payments`, `GET /api/v1/payments[?from=&to=&client=]` | Payments. |
| `GET /api/v1/export/{table}.csv`, `GET /api/v1/export/all.zip` | The CSV exports (§11), `?from=&to=`. |
| `POST /api/v1/clients` | Create a client (M14). Same rules as the client form, e.g. a code when the number format has `{CLIENT}`. `201` with the client. |
| `POST /api/v1/projects` | Create a project under `client` (id, code or name). |
| `POST /api/v1/invoices` | Create a draft. Left out: issue date today, due date from the client's terms, PO # from the project or client, notes from the defaults. |
| `POST /api/v1/invoices/{id}/payments` | Record a payment on a finalized, non-void invoice. Overpaying is allowed (the web form only warns). |
| `POST /api/v1/invoices/import` | Import an issued invoice from another system (issue #21): see below. |

Conventions: lists are `{"data": [...]}` so paging can be added later; amounts are decimal strings in the invoice's currency (`"1234.50"`, never floats); dates are `YYYY-MM-DD` and moments RFC 3339 UTC; names travel beside ids (`client_id` with `client_name`); errors are `{"error": {"code", "message", "fields"}}` with codes `unauthorized`, `forbidden`, `not_found`, `bad_request`, `invalid`, `conflict`, `number_exists`, `method_not_allowed`, `pdf_missing`, `internal`; `fields` maps each bad field to its problem (`"lines[2].unit_price"`). Methods an endpoint doesn't take get `405`. The shapes live in `internal/api`, which the CLI shares.

**Writes (M14).** A token has a scope, chosen when it's made: `read` (GET only) or `write` (also the POSTs above; a read token gets `403 forbidden`). Bodies are one JSON object; unknown fields are refused (`400`) so a typo isn't silently dropped. Writes reuse the web forms' parsers: the handler turns the JSON into form values and calls the same `parseClient`, `parseProject`, `parseInvoiceForm` and `parsePayment`, so the API can't accept what the forms refuse.

**Imports.** `POST /api/v1/invoices/import` takes a draft's fields plus `number`, `currency` (default: the client's), `sent` (default true), `void_reason`, `payments`, `source` (e.g. `harvest`) and `expected_total`. `store.ImportInvoice` writes it in one transaction as an issued invoice: the number as given, totals frozen, the snapshot from today's business and client details, `finalized_at` and `sent_at` on the issue date (noon UTC), the payments, `imported_from` set (migration 0007), and a PDF rendered from it. The numbering sequences don't move. A number already used answers `409 number_exists`, so a re-run is safe. When `expected_total` is given and the lines come to a different total, nothing is imported. Archived clients and projects are accepted, since old invoices are often theirs. The invoice page says where an invoice was imported from.

**Numbers after an import.** Finalize skips numbers already on an invoice: with the format `{CLIENT}-{SEQ}` and imported `LF-1`…`LF-12`, the next `LF` invoice is `LF-13`. Before, a used number stopped finalizing with an error.

**Token exchange later:** the table already has `kind`, `parent_id` and per-token expiry, so a short-lived `access` token can be minted from a `personal` one (e.g. `POST /api/v1/token/exchange`) and dies with it when the parent is revoked. `APITokenByHash` already refuses a token whose parent is revoked.

**CLI.** Client commands are subcommands of the same binary (`tinvoice login`, `clients list`, `projects list`, `invoices list|get|pdf`, `payments list`, `import harvest`, `export`; tables, or `--json` for the API's JSON). The server is `tinvoice server`; `serve` and no arguments still start it, so the image's `CMD` is unchanged. The server URL and token come from `--url`/`--token`, else `TINVOICE_URL`/`TINVOICE_API_TOKEN`, else `~/.config/tinvoice/config.json` (on every OS; written by `tinvoice login` with mode 0600 after checking the token). An invoice reference is tried as a number first, then as an id (drafts have no number). Releases attach binaries for macOS (arm64, amd64), Linux (amd64, arm64) and Windows (amd64), built by `scripts/build-binaries.sh`.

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
- **Login throttling:** an in-memory per-IP limiter of 5 failures per 15 minutes, then a 15-minute lockout that doubles each time, **capped at 4 hours** so failed attempts by someone else can't lock you out for days. A successful login or an app restart clears it. The client IP is the connection address; `X-Forwarded-For` is ignored because it's easy to forge, so behind a proxy all logins share one throttle (fine for one user). A wrong username takes as long as a wrong password, using a dummy hash, so it doesn't reveal which was wrong.
- **API tokens:** 256-bit random, stored as sha256, shown once. Read-only unless made read-and-write. Expiry is chosen at creation (1 year by default; 90 or 30 days, or never); last use is recorded. The token page is `no-store` like every page. Over plain HTTP on a LAN a token is as exposed as the session cookie; use HTTPS (e.g. Tailscale) across untrusted networks.
- **Recovery:** `tinvoice reset-password` resets the password from the CLI (run with `docker exec -it`; `--password-stdin` for scripts), since there's no email-based reset. It signs out every session.
- **Caching:** every page response has `Cache-Control: no-store`, since pages contain client and invoice data. Static assets are served with a content-hash `?v=` and cached as `immutable`.
- **Uploads:** the content type is detected from the file bytes, never trusted from the browser, and the file is stored under a fixed name.
- **Output:** `html/template` escapes everything automatically, and the CSP blocks inline scripts.

## 11. Export & backup

### Harvest import (M14, issue #21)

`tinvoice import harvest [--dry-run] FILE...` reads Harvest's CSV exports in `internal/harvest` and sends each invoice to the import endpoint. Harvest has two invoice reports: the **invoice report** (one row per invoice: `Issue Date, Last Payment Date, ID, PO Number, Client, Subject, Invoice Amount, Paid Amount, Balance, Subtotal, Discount, Tax, Tax2, Currency, Currency Symbol, Document Type, Client Address`) and the **line item report** (one row per line: `Invoice ID, Client, Project, Item Type, Item Description, Item Quantity, Item Unit Price, Item Amount, Item Discount, Item Tax, Item Tax2, Currency, Invoice Type, Issue Date`). Files are recognised by their columns. The invoice report is required; without the line report each invoice gets one fixed line for its subtotal. Amounts look like `"18,900.0"`; the report's currency is `United States Dollar - USD`.

| Harvest | tinvoice |
|---|---|
| ID | The number, as is. |
| Client | Matched by name (any case), else created with the invoice currency, the client address, and a code: the prefix its numbers share (`LF` from `LF-1`), else its initials, made unique. |
| Project, on the lines (`[AO] Alpha-Omega`) | The invoice's project: the one its lines name most (others are reported). Matched by name within the client, else created with the bracketed code or its initials. |
| Subject | Notes. |
| Lines | Rate lines (quantity × unit price, no unit) when tinvoice's rounding gives Harvest's amount; otherwise, and for credits (negative amounts), fixed lines with Harvest's amount. |
| Paid Amount, Last Payment Date | One payment of the total paid, dated the last payment (the report has no individual payments). |
| Balance 0 with Paid < Amount | Closed in Harvest with money unpaid (e.g. transfer fees): a second payment for the rest, method `Write-off`, so it's paid. |
| Paid > Amount | Overpaid; the payment is kept as is (balance negative). |
| Unpaid | Sent, due after the client's payment terms (the report has no due date). |

Not imported yet, and listed so they can be added by hand: invoices with a discount or tax, and document types other than standard invoices (credit notes). An invoice is checked before its client or project is created, and every invoice is sent with `expected_total`, so a mismatch is refused, not imported wrong. `--dry-run` reads the server but changes nothing.

### CSV (PRD Goal 5, D3; per-table since M15, issue #21)

Files are UTF-8 with a BOM, so Excel opens them correctly (Google Sheets ignores the BOM). They are comma-separated with a header row. Dates are `YYYY-MM-DD`. Amounts are plain decimals with no currency symbol or thousands separator (`1234.50`), so Sheets reads them as numbers. There's one file per table, for an accountant or for moving to another app; rows refer to each other by names, codes and invoice numbers, never database ids.

- `clients.csv`: name, code, contact_name, emails (joined with `; `), billing_address, tax_id, currency, terms_days, default_po, notes, archived_date, created_date. Archived clients are included; a client without its own currency or terms gets the defaults, so every row is complete.
- `projects.csv`: client, client_code, name, code, default_po, archived_date, created_date; grouped by client.
- `invoices.csv`: number, status, client, issue_date, due_date, sent_date, currency, subtotal, discount, tax, total, paid, balance, voided_date, void_reason, po_number, project
- `invoice_lines.csv`: invoice_number, client, project, issue_date, currency, line (position, from 1), description, kind (`rate`/`fixed`), quantity (plain decimal, `12.5`), unit, unit_price, tax_rate (percent, `13`), amount
- `payments.csv`: invoice_number, client, paid_on, amount, currency, method, note

Drafts are excluded from invoices and lines. A `from`/`to` filter applies to the issue date (invoices, lines) or the payment date (payments); clients and projects are always complete. `all.zip` holds all five plus a README.txt describing them.

### Backup (PRD B2)

**Settings → Export & backup** (`GET /settings/data`) has one from/to range, a download button per table, "Download all (zip)", and the backup button. `GET /export/{table}.csv` and `/export/all.zip` answer with `attachment` files named after the range (e.g. `invoices-2026-03-01-to-2026-03-31.csv`, `invoice-lines-…`, `tinvoice-export-….zip`, or the export date with no range); a bad date shows the page again with the error. The same files are `GET /api/v1/export/{table}.csv` and `/api/v1/export/all.zip` (any token; a bad date is `400` with `fields`), and `tinvoice export TABLE [--from --to] [-o FILE]` saves them (`lines` is short for `invoice_lines`). Line endings are CRLF (RFC 4180). Free-text cells (client, number, method, note, void reason) that start with `= + - @`, a tab or CR get a leading apostrophe, so a spreadsheet shows them as text instead of running them as a formula.

`GET /settings/backup` streams `tinvoice-backup-YYYY-MM-DD.zip` containing:
- `tinvoice.db`, a consistent copy made with `VACUUM INTO` a temp file (safe while the app is running);
- `uploads/` and `pdfs/`.

The copy is made in a temporary folder inside the data directory (there's room there, unlike a container's `/tmp`) and deleted after the zip is sent. `backups/` (pre-migration copies) isn't included. A failure after the download has started can only end it early, which leaves a zip that won't open; it's logged.

**Restore** (RESTORE.md): stop the app, empty the data directory (including `-wal`/`-shm`), unzip into it, and start it again. The main backup plan is still TrueNAS periodic snapshots of the dataset. Because of WAL mode, a snapshot taken while the app is running is crash-consistent, which SQLite handles correctly.

## 12. Dependencies

| Module | Purpose |
|---|---|
| `modernc.org/sqlite` | SQLite driver (pure Go) |
| `github.com/signintech/gopdf` | PDF rendering (pulls in `phpdave11/gofpdi` and `pkg/errors`) |
| `golang.org/x/image` | The Go fonts (`font/gofont`, BSD licence), embedded in the PDF |
| `golang.org/x/crypto` | argon2id |

That is the whole list. Tests use only the standard library.

## 13. Deployment (TrueNAS SCALE)

### Image

The image is built by `deploy/Dockerfile` (multi-stage):

- **Build stage:** `golang:1.27-alpine` runs on the build machine's own platform and cross-compiles with `GOOS`/`GOARCH`, since the binary has no CGO. The arm64 image therefore needs no QEMU emulation. The version is set through `-X main.version`.
- **Final stage:** `gcr.io/distroless/static-debian12:nonroot` with only `/tinvoice` and an empty `/data` owned by 568:568 (Docker copies that ownership into a new named volume). It sets `USER 568:568`, `VOLUME /data` and `EXPOSE 8080`.
- **Health check:** `HEALTHCHECK` runs `/tinvoice healthcheck` with `--start-interval=2s`, so the app reports healthy a few seconds after starting instead of after the first 30 s interval.
- **Entrypoint:** `ENTRYPOINT ["/tinvoice"]` with `CMD ["serve"]`, so `docker exec … /tinvoice reset-password` and `docker run <image> version` both work.
- **Smoke test:** `scripts/smoke-image.sh` checks the image runs as 568:568, is under 30 MB, becomes healthy on a fresh volume, and answers `/healthz`. CI runs it on every push.

- The expected image size is about 15–20 MB. UID/GID 568 is TrueNAS's built-in `apps` user, so the dataset permissions match without extra setup.
- `tinvoice healthcheck` makes a GET request to `http://127.0.0.1:8080/healthz` and exits 0 or 1. Distroless images have no `curl`.
- Images are built for `linux/amd64` and `linux/arm64` with `docker buildx` in GitHub Actions and published to GHCR (`ghcr.io/<owner>/tinvoice`).

### Release process & image tags

**Rule: `latest` always means the most recent *stable release*, never the head of `main`.** No build from a branch can move `latest`.

| Trigger | Workflow | Tags pushed |
|---|---|---|
| Pull request / push to any branch | `ci.yml`: `go vet`, `go test -race`, `go build`, `docker build` (not pushed) | none |
| Push to `main` | `ci.yml` + `edge.yml` | `edge`, `sha-<7char>` only |
| Push of tag `vX.Y.Z` (stable) | `release.yml` | `X.Y.Z`, `X.Y`, `X`, **`latest`** |
| Push of tag `vX.Y.Z-rc.N` (pre-release) | `release.yml` | `X.Y.Z-rc.N` only (no `latest`, no `X.Y`/`X`) |

`release.yml`:
1. Checks the tag is valid semver and that the tagged commit is already on `main`, which blocks releases from feature branches.
2. Runs the full test suite again; nothing is published if it fails.
3. Builds the multi-arch image with `-X main.version=X.Y.Z` and pushes the tags above. Tags come from `docker/metadata-action` with `flavor: latest=false` plus an explicit `type=raw,value=latest,enable=<stable tag only>`, so `latest` is never added by accident.
4. Creates a GitHub Release whose notes are that version's section of `CHANGELOG.md`.

**Cutting a release** (the full runbook is `RELEASING.md`). `main` is protected, so the changelog change goes through a normal PR, and the scripts never push:
1. `scripts/release.sh prepare X.Y.Z` on an up-to-date `main` creates branch `release/vX.Y.Z` with one commit that moves the `## [Unreleased]` notes under `## [X.Y.Z] - YYYY-MM-DD`.
2. Push that branch, open a PR, and merge it once CI passes.
3. `scripts/release.sh tag X.Y.Z` on the updated `main` checks the changelog section exists and creates the annotated tag. Then `git push origin vX.Y.Z`.
4. Watch `release.yml` finish, then upgrade TrueNAS (below).

Pre-releases skip step 1: `scripts/release.sh tag X.Y.Z-rc.N`, and the GitHub pre-release notes come from the `Unreleased` section.

**Versioning:** SemVer. Bump the minor version for anything with a DB migration and the major version for breaking config changes. Pre-1.0 milestone builds are released as `v0.N.0`. The running version shows in Settings → About and in the startup log line.

**Which tag TrueNAS uses:**
- Recommended: pin an exact version (`:1.2.0`). To upgrade, edit the app YAML to the new version after reading the changelog. Every upgrade is a deliberate change you can roll back (restore the dataset snapshot and set the old tag back).
- Acceptable: `:latest` (or `:1`), where TrueNAS's "Update"/re-pull brings in the latest stable release. It never picks up unreleased `main` builds.
- `:edge` is only for testing.

**Registry access:** make the GHCR package public so TrueNAS can pull without credentials (the source repo can stay private). If you'd rather keep it private, add a GHCR read-only token as a registry credential in TrueNAS (Apps → Configuration → Docker registries).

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
| `gmail` | Encoding of the compose URL (commas, `&`, newlines and unicode in the body), the length limit, template rendering. |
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
| The PDF library becomes unmaintained | The renderer sits behind a small `pdf.Render` interface. Finalized PDFs are already saved as files, so swapping libraries never changes past invoices. |
| Wrong `TZ` makes overdue status off by a day | `TZ` is shown in Settings → About, and the TrueNAS compose example sets it explicitly. |
| Data loss on upgrade | Migrations only move forward. The release notes recommend taking a dataset snapshot before upgrading. The app writes a `VACUUM INTO` backup to `/data/backups/pre-migration-<ver>-<UTC timestamp>.db` before running any pending migration. |

## 16. Design decisions

| # | Question | Decision |
|---|---|---|
| 1 | PDF page size | US Letter, fixed. No setting in v1. |
| 2 | Image publishing | GitHub Actions → GHCR, with an explicit tag-based release process. `latest` = last stable release, never `main` (§13). |
| 3 | Payment receipt email | Not in v1. Moved to PRD §10 future candidates. |
