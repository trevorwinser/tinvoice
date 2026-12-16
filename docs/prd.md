# tinvoice — Product Requirements Document

| | |
|---|---|
| **Status** | v0.3 — open questions resolved |
| **Date** | 2026-12-15 |
| **Next step** | Design doc (`docs/design.md`) once this PRD is approved |

---

## 1. Summary

tinvoice is a small, self-hosted invoicing app for one freelancer. It runs as a single container on a TrueNAS server at home. You use it to manage clients, create professional invoices, email them to clients as PDFs, and track which invoices are paid, outstanding or overdue. All data stays on your own hardware.

## 2. Problem

- Hosted invoicing tools (FreshBooks, Wave, Zoho and others) charge a monthly fee, lock your data into their platform, and come with features a solo freelancer doesn't need.
- Making invoices by hand in a word processor or spreadsheet leads to mistakes: duplicate or skipped invoice numbers, wrong totals, no record of what was sent or paid, and no prompt when payment is late.
- Existing self-hosted options (Invoice Ninja, Crater and others) are heavy PHP/MySQL stacks that need several containers and regular maintenance. That is too much for one person on a NAS.

## 3. Goals

1. **Fast invoicing:** go from "new invoice" to a PDF in the client's inbox in under 2 minutes.
2. **Know where the money is:** see at a glance what is outstanding, what is overdue and what has been paid this year.
3. **Easy to own:** one container, one data folder, near-zero maintenance, and simple backups (snapshot the TrueNAS dataset).
4. **Trustworthy records:** invoice numbers are sequential and never reused, and an invoice that has been sent cannot be silently changed.
5. **Export as CSV:** into google sheets for personal formatting or accounting software for tax reasons.

## 4. Non-goals (v1)

These are left out on purpose. Some may come back later (see §10).

- Online payments (Stripe, PayPal or a client payment portal)
- Recurring invoices and automatic reminders
- Quotes/estimates, expenses, time tracking
- More than one user, user roles, or more than one business
- Accounting features (general ledger, bank sync, full tax reports)
- A native mobile app (the web UI should still be usable on a phone)

## 5. User & context

**Primary user:** one freelancer or consultant who sends roughly 1–10 invoices a month to fewer than 10 clients.

**Environment:**
- TrueNAS SCALE, deployed as a Custom App (Docker) with a mounted dataset for data
- Reached on the home LAN, and optionally from outside through a reverse proxy or a tunnel such as Tailscale or Cloudflare Tunnel
- Email is written and sent from the user's own Gmail. tinvoice opens a pre-filled Gmail compose window using a URL and stores no email credentials (see §6 Sending).

## 6. User stories

### Setup
- **S1.** On first run, I create my login (username + password).
- **S2.** I enter my business profile: name, address, email, phone, tax/VAT ID, logo, and payment instructions (bank details, accepted methods).
- **S3.** I set invoice defaults: number format (e.g. `INV-{YYYY}-{SEQ}`), next number, currency, payment terms (e.g. Net 30), default tax rate, and default notes/footer.

### Clients
- **C1.** I can create, edit, archive and search clients (name, contact person, one or more email addresses, billing address, tax ID, notes).
- **C2.** I can open a client and see all of their invoices and their outstanding balance.
- **C3.** I can set a currency and payment terms on a client that override my defaults.

### Invoices
- **I1.** I create an invoice for a client with an issue date, a due date (calculated from payment terms, can be changed), and line items. Each line is either:
  - **Fixed price:** a description and an amount (e.g. "Website redesign — $4,000.00"), or
  - **Quantity × rate:** a description, quantity, unit (e.g. hours, days, items) and unit price (e.g. "Support, 7.5 hrs × $120.00").

  Every line has a tax rate. One invoice can mix both kinds, for example a fixed project fee plus extra hours.
- **I2.** Subtotal, tax and total are calculated exactly, with no floating-point rounding errors.
- **I3.** I can add an optional invoice-level discount (percentage or fixed amount), notes and terms.

  **Example (I1–I3): mixed lines, a discount and two tax rates.** An invoice to Lakeside Clinic, issued 2026-03-10, Net 30, with a 10% discount:

  | Description | Qty | Rate | Tax | Amount |
  |---|---|---|---|---|
  | Website redesign | | | 13% | $4,000.00 |
  | Support | 7.5 hrs | $120.00 | 13% | $900.00 |
  | Domain registration (pass-through) | 2 items | $12.50 | 0% | $25.00 |

  | | |
  |---|---|
  | Subtotal | $4,925.00 |
  | Discount (10%) | −$492.50 |
  | Tax 13% | $573.30 |
  | **Total** | **$5,005.80** |
  | Due date | 2026-04-09 |

  - **The discount lowers the tax.** Tax is charged on the amounts *after* the discount. The 13% lines total $4,900.00, their share of the discount is $490.00, and 13% of the remaining $4,410.00 is $573.30. The 0% line has no tax line printed.
  - **Rounding happens once per line, to the nearest cent, with half a cent rounding up.** For example, 2.125 hrs × $85.00 = $180.625, which becomes **$180.63**.
- **I4.** I can save an invoice as a **draft** and edit it as often as I like.
- **I5.** I can preview the PDF before sending it. A draft's preview has a "DRAFT" watermark and no invoice number.
- **I6.** I can duplicate an existing invoice as a new draft.
- **I7.** An invoice gets its permanent number when it is **finalized**, not when the draft is created, so that no numbers are skipped. Finalizing is its own step, done before sending through the checklist (E1) or marking the invoice sent (E3).

  **Example (I7): numbering.** The format is `INV-{YYYY}-{SEQ:3}`, and it's the first invoice of 2026.

  | When | Action | Number |
  |---|---|---|
  | 2026-01-05 | Create drafts A, B and C | none (all show "DRAFT") |
  | 2026-01-08 | Delete draft B | none used |
  | 2026-01-12 | Finalize C | `INV-2026-001` |
  | 2026-01-15 | Finalize A | `INV-2026-002` |
  | 2026-01-20 | Void `INV-2026-002` | keeps `INV-2026-002`, marked void |
  | 2026-03-01 | Finalize the next invoice | `INV-2026-003` (void numbers are never reused) |
  | 2027-01-04 | Finalize an invoice issued 2026-12-30 | `INV-2026-015` (the year comes from the **issue date**, not the day it's finalized) |
  | 2027-01-05 | Finalize the first invoice issued in 2027 | `INV-2027-001` (the count restarts each year) |

  Numbers follow the order invoices are finalized, not the order they were created.
- **I8.** Invoices can be viewed globally or by client and filtered by date, and paid status

### Sending
- **E1.** I send an invoice through Gmail using a guided **send checklist** on the invoice page:
  1. **Download PDF:** downloads the finalized PDF, which is named after the invoice number (e.g. `INV-2026-007.pdf`).
  2. **Open Gmail draft:** opens a Gmail compose window in a new tab, already filled in with the recipients, subject and body (built from editable templates). I attach the downloaded PDF myself.
  3. **Sent:** a checkbox I tick after I've sent the email from Gmail. Ticking it marks the invoice **sent**.

  tinvoice records steps 1 and 2 automatically as I click them, and ticks each one off. It warns me, but does not stop me, if I tick "Sent" before both are done. The subject and body can be edited before I open Gmail.

  **Example (E1): email template.** In Settings → Email:

  ```
  Subject:  Invoice {{.Number}} from {{.BusinessName}}
  Body:     Hi {{.ContactName}},

            Please find attached invoice {{.Number}} for {{.Total}}, due {{.DueDate}}.

            Thank you,
            {{.BusinessName}}
  ```

  For `INV-2026-003` to Harbor Cafe (contact: Sam), that produces:

  ```
  Subject:  Invoice INV-2026-003 from Your Studio
  Body:     Hi Sam,

            Please find attached invoice INV-2026-003 for $1,000.00, due 2026-03-31.

            Thank you,
            Your Studio
  ```

  **Example (E1, E5): sending through the checklist.** On 2026-03-01, `INV-2026-003` is finalized and the send panel is open:
  1. **14:02:** I click **Download PDF**. `INV-2026-003.pdf` is saved and step 1 is ticked.
  2. **14:03:** I click **Open Gmail draft**. A new tab opens Gmail with *To:* `ap@harborcafe.example`, *Bcc:* my address, and the subject and body above. I drag in the PDF and press Send in Gmail. Step 2 is ticked.
  3. **14:05:** back in tinvoice, I tick **I've sent it from Gmail**. The status changes to **sent**.

  If I tick step 3 without having done step 2, tinvoice asks: *"You haven't opened the Gmail draft yet. Mark as sent anyway?"* I can choose **Mark sent** or **Cancel**.

  If I click **Open Gmail draft** twice (say I closed the first tab by mistake), only the latest time, recipients and subject are kept.

  The invoice's send record afterwards (read-only; the checklist is replaced by this):

  | | |
  |---|---|
  | PDF downloaded | 2026-03-01 14:02 |
  | Gmail draft opened | 2026-03-01 14:03 |
  | To / Bcc | ap@harborcafe.example / me |
  | Subject | Invoice INV-2026-003 from Your Studio |
  | Sent | 2026-03-01 14:05, via checklist |
- **E2.** I can choose the recipients (the client's addresses, plus CC) and optionally BCC myself. These are passed in the Gmail compose URL.
- **E3.** I can **mark an invoice as sent** without the checklist, for cases where I deliver it another way.
- **E4.** I can download the PDF at any time.
- **E5.** Each invoice keeps a **send record**: the time of each checklist step (PDF downloaded, Gmail draft opened, sent confirmed), the recipients, the subject, and whether the invoice was marked sent through the checklist or manually. tinvoice cannot see Gmail, so "sent" means I confirmed it. An invoice is sent once; follow-ups such as payment reminders are replies in the Gmail thread and aren't tracked in tinvoice (automatic reminders are a future candidate, §10).

### Payments & status
- **P1.** I record a payment against an invoice: date, amount, method and a note. Partial payments are allowed.

  **Example (P1): payments.** `INV-2026-003` totals $1,000.00.

  | Action | Paid | Balance | Status |
  |---|---|---|---|
  | Record $400.00 on 2026-04-05 (e-transfer) | $400.00 | $600.00 | partially paid |
  | Record $600.00 on 2026-04-20 (e-transfer) | $1,000.00 | $0.00 | paid |
  | Delete the $600.00 payment (entered by mistake) | $400.00 | $600.00 | partially paid |
  | Record $650.00 instead | | | Warning: *"This is $50.00 more than the balance."* I can still save it, and the invoice then shows as paid with $50.00 overpaid. |

- **P2.** An invoice's status follows from its data: `draft` → `finalized` (numbered and locked, not yet sent) → `sent` → `partially paid` → `paid`. It shows as **overdue** when the due date has passed and a balance remains.

  **Example (P2): an invoice's life.** `INV-2026-003`, issued 2026-03-01, Net 30, so due 2026-03-31:

  | Date | What happened | Status shown |
  |---|---|---|
  | 2026-02-27 | Draft created | draft |
  | 2026-03-01 | Download PDF clicked (this finalizes it and assigns the number) | finalized |
  | 2026-03-01 | Sent confirmed | sent |
  | 2026-03-31 | Due date; nothing paid yet | sent (not overdue yet) |
  | 2026-04-01 | Day after the due date | sent · **overdue** |
  | 2026-04-05 | $400.00 received | partially paid · **overdue** |
  | 2026-04-20 | $600.00 received | paid (overdue badge gone) |
- **P3.** I can **void** a finalized or sent invoice. It keeps its number and stays visible, marked void.
- **P4.** After an invoice is finalized, its financial fields (line items, amounts, client, dates) are locked. To correct it, I void it and issue a new invoice.

### Dashboard & lists
- **D1.** The dashboard shows totals for outstanding, overdue, and paid in the last 30 days and this year, plus recent activity.
- **D2.** The invoice list can be filtered by status, client and date range, sorted, and searched by number or client.
- **D3.** I can export invoices and payments to CSV for my accountant or tax return.

  **Example (D3): CSV export.** `invoices.csv` for March 2026, using the invoices from the examples above, as of 2026-04-20:

  ```csv
  number,status,client,issue_date,due_date,sent_date,currency,subtotal,discount,tax,total,paid,balance,voided_date,void_reason
  INV-2026-003,paid,Harbor Cafe,2026-03-01,2026-03-31,2026-03-01,USD,1000.00,0.00,0.00,1000.00,1000.00,0.00,,
  INV-2026-004,sent,Lakeside Clinic,2026-03-10,2026-04-09,2026-03-10,USD,4925.00,492.50,573.30,5005.80,0.00,5005.80,,
  ```

  `payments.csv` for April 2026:

  ```csv
  invoice_number,client,paid_on,amount,currency,method,note
  INV-2026-003,Harbor Cafe,2026-04-05,400.00,USD,e-transfer,
  INV-2026-003,Harbor Cafe,2026-04-20,600.00,USD,e-transfer,
  ```

  - **What Google Sheets sees:** dates are `YYYY-MM-DD`, amounts are plain numbers (no `$`, no thousands separator), so totals and `SUM()` work right away.
  - **What's left out:** drafts are never exported.
  - **Status and overdue:** `status` is the invoice's status as of the export date. Overdue is shown as a badge in the app, not as a status, so an overdue invoice exports as `sent` or `partially paid`.

### Data ownership
- **B1.** All data, uploaded logos included, lives in one mounted data directory.
- **B2.** I can download a consistent backup file from the UI, and restore it by replacing the data directory.

## 7. Functional requirements summary

| Area | Must (v1) | Should (v1 if cheap) |
|---|---|---|
| Auth | Single user, password login, secure session cookie | TOTP 2FA |
| Clients | CRUD, archive, search | Several contacts per client |
| Invoices | Draft/finalize/void, line items, tax, discount, sequential numbering | Per-line discounts |
| PDF | Clean, professional template with logo and payment instructions | Choice of 2–3 templates, accent color |
| Email | Gmail send checklist (PDF download, compose URL, sent checkbox), templated subject/body, send record | — |
| Payments | Manual payment recording, partial payments | — |
| Dashboard | Outstanding / overdue / paid totals | Simple monthly revenue chart |
| Export | CSV export of invoices and payments | JSON full export |
| Settings | Business profile, invoice defaults, email subject/body templates | Several tax rates kept as presets |
| Currency | One default currency, per-client override | — (no exchange-rate conversion) |

## 8. Non-functional requirements

- **Deployment:** a single Docker image (multi-arch, amd64 at minimum) that can be installed as a TrueNAS SCALE Custom App. Configuration comes from environment variables plus the settings saved in the UI.
- **Footprint:** idle memory under 50 MB, image under 50 MB, no outside services required (no separate database container).
- **Persistence:** everything lives in `/data` (database + uploads). Losing the container loses no data.
- **Security:**
  - Passwords hashed with argon2id or bcrypt; login is rate-limited
  - CSRF protection on every form that changes data; secure, HttpOnly, SameSite cookies
  - No email credentials are stored; sending goes through the user's own Gmail session in the browser
  - Designed to sit behind a TLS-terminating reverse proxy; the app can also run on plain HTTP on the LAN
- **Correctness:** money is stored as integers in minor units (cents), and rounding rules are documented and tested.
- **Performance:** pages render in under 200 ms and a PDF generates in under 1 s on modest NAS hardware.
- **Usability:** works in current desktop browsers and is usable on a phone browser. Works without JavaScript wherever practical.
- **Upgrades:** database migrations run automatically on startup; downgrades are not supported. Back up before upgrading.
- **Observability:** structured logs to stdout and a `/healthz` endpoint for the TrueNAS health check.

## 9. Success criteria

- Every real invoice from one month of freelance work is sent through tinvoice with no outside tool involved.
- Sending an invoice takes under 2 minutes, measured from opening the app.
- Restoring the app on a fresh container from a dataset snapshot works and loses no data.
- No manual maintenance is needed over 3 months of use, apart from optional image updates.

## 10. Future (post-v1) candidates

1. Recurring invoices + automatic overdue reminder emails
2. Online payments (Stripe Checkout link on a public invoice page)
3. Public "view invoice" link (a token URL) instead of or as well as the attachment
4. Quotes/estimates → convert to invoice
5. Expense tracking & simple profit report
6. Credit notes (a formal alternative to voiding)
7. Payment receipt email (using the same compose-URL flow)
8. Gmail drafts with the PDF already attached (IMAP with an app password, or the Gmail API), if attaching by hand becomes tedious

## 11. Decisions (resolved open questions)

| # | Question | Decision |
|---|---|---|
| 1 | Tax model | One tax rate per line item. No compound or stacked taxes. |
| 2 | Language / locale | English only. Every date (UI, PDF, CSV, email templates) uses `YYYY-MM-DD`. |
| 3 | Direct internet exposure | No. Access is on the LAN, or remotely through a tunnel or VPN. 2FA stays a "Should" and is the first thing to cut. |
| 4 | Importing existing data | No. The first invoice number is set with the "next number" setting (S3). |
| 5 | Email sending | Gmail compose URL with the send checklist (E1/E5). No SMTP and no stored credentials. |
