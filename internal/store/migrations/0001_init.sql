-- tinvoice initial schema (design §4).
-- Timestamps: UTC RFC 3339 text. Calendar dates: YYYY-MM-DD text.
-- Money: integer minor units. Quantities: thousandths. Rates: basis points.
-- STRICT tables make SQLite enforce the declared column types.

-- Single row (id = 1): business profile, invoice defaults, email templates.
CREATE TABLE settings (
  id                    INTEGER PRIMARY KEY CHECK (id = 1),
  business_name         TEXT    NOT NULL DEFAULT '',
  business_address      TEXT    NOT NULL DEFAULT '',
  business_email        TEXT    NOT NULL DEFAULT '',
  business_phone        TEXT    NOT NULL DEFAULT '',
  business_tax_id       TEXT    NOT NULL DEFAULT '',
  payment_instructions  TEXT    NOT NULL DEFAULT '',
  logo_path             TEXT,
  number_format         TEXT    NOT NULL DEFAULT 'INV-{YYYY}-{SEQ:3}',
  default_currency      TEXT    NOT NULL DEFAULT 'USD',
  default_terms_days    INTEGER NOT NULL DEFAULT 30 CHECK (default_terms_days >= 0),
  default_tax_bp        INTEGER NOT NULL DEFAULT 0  CHECK (default_tax_bp >= 0),
  default_line_kind     TEXT    NOT NULL DEFAULT 'rate' CHECK (default_line_kind IN ('fixed', 'rate')),
  default_unit          TEXT    NOT NULL DEFAULT 'hrs',
  default_notes         TEXT    NOT NULL DEFAULT '',
  default_footer        TEXT    NOT NULL DEFAULT '',
  email_subject_tmpl    TEXT    NOT NULL,
  email_body_tmpl       TEXT    NOT NULL,
  bcc_self              INTEGER NOT NULL DEFAULT 1 CHECK (bcc_self IN (0, 1))
) STRICT;

-- Exactly one row once setup has run.
CREATE TABLE users (
  id             INTEGER PRIMARY KEY,
  username       TEXT NOT NULL UNIQUE,
  password_hash  TEXT NOT NULL,           -- PHC-format argon2id string
  created_at     TEXT NOT NULL
) STRICT;

CREATE TABLE sessions (
  token_hash  BLOB    PRIMARY KEY,        -- sha256 of the cookie token
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TEXT    NOT NULL,
  expires_at  TEXT    NOT NULL
) STRICT;
CREATE INDEX sessions_expires_at ON sessions (expires_at);

CREATE TABLE clients (
  id               INTEGER PRIMARY KEY,
  name             TEXT    NOT NULL,
  contact_name     TEXT    NOT NULL DEFAULT '',
  emails           TEXT    NOT NULL DEFAULT '[]',   -- JSON array of strings
  billing_address  TEXT    NOT NULL DEFAULT '',
  tax_id           TEXT    NOT NULL DEFAULT '',
  notes            TEXT    NOT NULL DEFAULT '',
  currency         TEXT,                            -- NULL = use default
  terms_days       INTEGER CHECK (terms_days >= 0), -- NULL = use default
  archived_at      TEXT,
  created_at       TEXT    NOT NULL,
  updated_at       TEXT    NOT NULL
) STRICT;

-- One row per issue-date year, or scope 0 when the format has no year token.
CREATE TABLE number_sequences (
  scope     INTEGER PRIMARY KEY,
  next_seq  INTEGER NOT NULL CHECK (next_seq >= 1)
) STRICT;

CREATE TABLE invoices (
  id                 INTEGER PRIMARY KEY,
  client_id          INTEGER NOT NULL REFERENCES clients(id),
  number             TEXT    UNIQUE,                -- NULL while draft
  currency           TEXT    NOT NULL,
  issue_date         TEXT    NOT NULL,
  due_date           TEXT    NOT NULL,
  discount_kind      TEXT    NOT NULL DEFAULT 'none' CHECK (discount_kind IN ('none', 'percent', 'fixed')),
  discount_value     INTEGER NOT NULL DEFAULT 0 CHECK (discount_value >= 0),
  notes              TEXT    NOT NULL DEFAULT '',
  terms              TEXT    NOT NULL DEFAULT '',
  -- frozen at finalize (NULL while draft):
  subtotal_minor     INTEGER,
  discount_minor     INTEGER,
  tax_minor          INTEGER,
  total_minor        INTEGER,
  snapshot_json      TEXT,
  pdf_path           TEXT,
  -- lifecycle:
  finalized_at       TEXT,
  -- send checklist (design §6); one send per invoice in v1:
  pdf_downloaded_at  TEXT,
  compose_opened_at  TEXT,
  sent_to            TEXT,                          -- JSON {to, cc, bcc}
  sent_subject       TEXT,
  sent_at            TEXT,
  sent_method        TEXT CHECK (sent_method IN ('checklist', 'manual')),
  voided_at          TEXT,
  void_reason        TEXT    NOT NULL DEFAULT '',
  created_at         TEXT    NOT NULL,
  updated_at         TEXT    NOT NULL,
  -- a number exists exactly when the invoice is finalized
  CHECK ((number IS NULL) = (finalized_at IS NULL)),
  -- sending and voiding only happen after finalizing
  CHECK (sent_at IS NULL OR finalized_at IS NOT NULL),
  CHECK (voided_at IS NULL OR finalized_at IS NOT NULL)
) STRICT;
CREATE INDEX invoices_client_id ON invoices (client_id);
CREATE INDEX invoices_issue_date ON invoices (issue_date);

CREATE TABLE invoice_lines (
  id                INTEGER PRIMARY KEY,
  invoice_id        INTEGER NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
  position          INTEGER NOT NULL,
  description       TEXT    NOT NULL,
  kind              TEXT    NOT NULL DEFAULT 'rate' CHECK (kind IN ('fixed', 'rate')),
  quantity_milli    INTEGER NOT NULL,              -- thousandths; 1000 for 'fixed'
  unit              TEXT    NOT NULL DEFAULT '',   -- '' for 'fixed'
  unit_price_minor  INTEGER NOT NULL,              -- the line amount for 'fixed'
  tax_bp            INTEGER NOT NULL DEFAULT 0 CHECK (tax_bp >= 0),
  amount_minor      INTEGER NOT NULL,
  CHECK (kind = 'rate' OR (quantity_milli = 1000 AND unit = '')),
  UNIQUE (invoice_id, position)
) STRICT;

CREATE TABLE payments (
  id            INTEGER PRIMARY KEY,
  invoice_id    INTEGER NOT NULL REFERENCES invoices(id),
  paid_on       TEXT    NOT NULL,
  amount_minor  INTEGER NOT NULL CHECK (amount_minor > 0),
  method        TEXT    NOT NULL DEFAULT '',
  note          TEXT    NOT NULL DEFAULT '',
  created_at    TEXT    NOT NULL
) STRICT;
CREATE INDEX payments_invoice_id ON payments (invoice_id);
CREATE INDEX payments_paid_on ON payments (paid_on);

-- Default settings, including the email templates from PRD E1.
INSERT INTO settings (id, email_subject_tmpl, email_body_tmpl) VALUES (
  1,
  'Invoice {{.Number}} from {{.BusinessName}}',
  'Hi {{.ContactName}},

Please find attached invoice {{.Number}} for {{.Total}}, due {{.DueDate}}.

Thank you,
{{.BusinessName}}'
);
