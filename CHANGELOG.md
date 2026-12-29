# Changelog

All notable changes to tinvoice are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.4.0] - 2026-12-29

### Added

- Per-table CSV exports (issue #21): clients, projects, invoices, invoice lines and payments, each a separate file that refers to the others by name and invoice number, or all five in one zip with a README. In Settings → Export & backup, from the API (`GET /api/v1/export/{table}.csv`, `/api/v1/export/all.zip`) and with `tinvoice export TABLE`.

### Changed

- Settings → Export & backup has one date range for all the files, instead of one per file.

## [1.3.0] - 2026-12-24

### Added

- Write API (issue #22): `POST /api/v1/clients`, `/projects`, `/invoices` (a draft) and `/invoices/{id}/payments`, with the same rules as the forms in the app. Errors name each bad field.
- API tokens can be read-only or read-and-write, chosen when the token is made. Existing tokens stay read-only.
- Importing past invoices (issue #21): `POST /api/v1/invoices/import` takes an issued invoice with its original number, dates, lines and payments, and `tinvoice import harvest` brings in Harvest's invoice report and line item report CSVs. It matches or creates clients and projects, records payments (and write-offs of small unpaid balances), skips invoices already imported so it's safe to run again, and has `--dry-run`. Imported invoices say so on their page.

### Changed

- Finalizing skips invoice numbers that are already used (for example by imported invoices) instead of refusing.

## [1.2.0] - 2026-12-18

### Added

- **API tokens** (#22): create and revoke tokens under Settings → API tokens. A token is shown once; tinvoice stores only a fingerprint of it, and lists when each was last used. Tokens expire after 1 year by default (or 90 or 30 days, or never).
- **Read-only API** under `/api/v1` on the app's own port, with `Authorization: Bearer <token>`: clients, projects, invoices (with the list filters, and lookup by number), invoice details with lines and payments, invoice PDFs, and payments. JSON, with names beside ids and amounts as exact decimal strings.
- **Command-line client** in the same program: `tinvoice login`, `clients list`, `projects list`, `invoices list|get|pdf`, `payments list`, as tables or `--json`. It reads the server and token from `--url`/`--token`, `TINVOICE_URL`/`TINVOICE_API_TOKEN`, or `~/.config/tinvoice/config.json`.
- **CLI help** (#28): `tinvoice help` lists every command with examples; `tinvoice help COMMAND` or `tinvoice COMMAND --help` shows a command's options, their accepted values and examples. Mistakes print a short message and where to find help.
- Each release now includes the program for macOS (Apple silicon and Intel), Linux (amd64, arm64) and Windows.

### Changed

- The server command is now `tinvoice server`. `tinvoice serve` and plain `tinvoice` still start it, so the container needs no change.

## [1.1.0] - 2026-12-17

### Added

- **PO numbers** (#20): a client can have a default PO #, and new invoices start with it. Change it on any draft. It's printed on the PDF under the invoice number, shown on the invoice page and in a new PO # column in the invoice lists, and locked once the invoice is finalized. Changing a default doesn't change existing invoices.
- **Projects** (#21): add projects to a client from the client page (**New project**) or straight from the invoice form, each with an optional code and default PO # (which wins over the client's). Pick a project on an invoice; it's printed on the PDF. Archive a project when the work ends.
- `{PROJECT}` in the number format puts the project's code into invoice numbers, e.g. `{CLIENT}-{PROJECT}-{SEQ}` → `ACME-WEB-1`, and each project counts on its own. It needs `{CLIENT}` too.
- Invoice list: filter by project and by PO #; search also matches them.
- Email templates: `{{.PO}}` and `{{.Project}}` placeholders.
- The invoices CSV export has `po_number` and `project` columns (added at the end).

## [1.0.0] - 2026-12-17

### Added

- Help in the menu: a user guide covering every feature, and a printable acceptance checklist (criteria with how to check each, a sign-off and feedback questions) for trying tinvoice out.

### Changed

- New installs number invoices per client: the default number format is now `{CLIENT}-{YYYY}-{SEQ}` (e.g. `ACME-2026-1`), so each client needs a code. Existing installs keep their format.
- Settings: leaving a page with unsaved changes asks whether to **Save**, **Undo changes** or **Keep editing**. Save carries on to the page you clicked.
- A draft's **Finalize** button (no longer "Finalize…") is at the bottom of the page, just above **Delete this draft**.
- Works properly on a phone: long email addresses and paths wrap instead of pushing the page sideways, the settings menu fits, invoice line fields are labelled (Qty, Unit, Rate, Tax %) when the column headings are hidden, and fixed lines no longer show empty Qty/Rate rows.
- The payment date is typed as YYYY-MM-DD like every other date, instead of the browser's date picker.
- Removing an invoice line with the keyboard keeps focus on the next line.
- README: what tinvoice does, screenshots, configuration and security notes; the TrueNAS example pins `1.0.0`.

### Fixed

- A backup download over a slow connection is no longer cut off after 60 seconds.

### Security

- CI checks dependencies and the Go standard library for known vulnerabilities (`govulncheck`).

## [0.8.0] - 2026-12-16

### Added

- Settings → Export & backup: download `invoices.csv` (by issue date) and `payments.csv` (by payment date) for your accountant. Dates are YYYY-MM-DD and amounts plain numbers, so Google Sheets and Excel can total them; drafts are left out.
- Download a backup zip of the database, your logo and every invoice PDF, safe to take while the app is running.
- RESTORE.md: restoring from a backup zip or a TrueNAS snapshot, and moving to a new machine.

## [0.7.0] - 2026-12-16

### Added

- Record payments on an invoice: date, amount, method and a note. The form starts with today's date and the balance, and suggests methods you've used. Partial payments move the invoice to partially paid, then paid.
- Recording more than the balance warns first ("This is $50.00 more than the balance") and can be saved anyway; the invoice then shows how much was overpaid.
- Delete a payment entered by mistake.
- The dashboard shows what's outstanding and overdue, and what was paid in the last 30 days and this year, in your default currency, with other currencies listed separately. Below are the overdue invoices and recent activity (finalized, sent, payments).

### Changed

- The invoice list's filters apply as you change them; there's no Apply button (it's still there if JavaScript is off).

## [0.6.0] - 2026-12-16

### Added

- Send through Gmail with a checklist on the invoice page: download the PDF, open a Gmail draft already filled in with the recipients, subject and body, then confirm you've sent it. The steps tick off as you click them, and each is recorded with its time.
- The recipients come from the client's emails, with CC and an option to BCC yourself; the subject and body come from your email templates and can be edited first.
- Confirming "sent" before downloading the PDF or opening Gmail asks first, but lets you go ahead.
- Once sent, the invoice shows its send record: the time of each step, the recipients, the subject, and whether it went through the checklist or was marked sent by hand.
- Finalizing takes you straight to the send panel.
- Per-client invoice numbers: give each client a unique code (e.g. ACME) and use `{CLIENT}` in the number format, such as `{CLIENT}-{YYYY}-{SEQ:3}`. Each client then counts from 1, and its next number is set on the client's page. A code can't change once it's on an issued invoice.
- Settings → Invoicing has a Units list, offered in the unit box on invoice lines. It starts with your default unit and the units you've already used; new units typed on a line are added when the draft is saved, and you can edit the list.
- Settings → Email warns when "BCC myself" is on but no business email is set.

### Changed

- Step 3 of the send checklist is a single "Mark as sent" button instead of a checkbox. It's the only Mark as sent button; for an invoice delivered another way it asks to confirm that the earlier steps were skipped.
- A draft has one action to finalize it; it can't be marked sent until it's finalized.
- The line price column is labelled "Rate".
- Problems with the recipients or subject are shown on the invoice page before Gmail opens, instead of in the new tab.

## [0.5.0] - 2026-12-16

### Added

- PDF invoices: US Letter, with your logo, business and client details, the lines, per-rate tax, totals, notes, terms and payment instructions. Long invoices continue onto more pages with the table header repeated. When every line is fixed-price the Qty and Rate columns are left out.
- Preview a draft's PDF at any time; it's marked with a DRAFT watermark and has no number.
- Finalize an invoice: it gets the next number, its totals and the business and client details are frozen, and its PDF is saved. A confirmation page shows the number first. Finalized invoices can't be edited.
- A rate line now needs a quantity above 0 and a rate that isn't negative; credits are fixed lines with a negative amount. The Tax column is left out when every line is at 0%.
- Mark an invoice as sent by hand (a draft is finalized first), and void an invoice with a reason. Void invoices keep their number, and their numbers are never reused.

## [0.4.0] - 2026-12-16

### Added

- Invoices: create and edit drafts with fixed-price and quantity × rate lines, a discount, notes and terms. Totals, including tax per rate, are worked out on the server when you save.
- Live totals in the browser while you type, using exactly the server's rounding. Lines can be added, removed and reordered, and a fixed-price line hides its quantity and unit. Without JavaScript the form still works, with blank rows and an "Add 5 more rows" button.
- The currency comes from the client, and an empty due date follows the client's payment terms.
- Invoice page with lines, per-rate tax, totals and status. Duplicate any invoice into a new draft dated today; delete drafts.
- Invoice list with filters for status (including unpaid and overdue), client, issue-date range and search by number or client, plus sorting. Filters are kept in the address, so a filtered list can be bookmarked.
- Client pages list the client's invoices and what they owe.
- The invoice form warns before you leave the page with unsaved changes.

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
