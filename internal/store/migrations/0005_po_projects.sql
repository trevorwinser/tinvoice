-- PO numbers and projects (issues #20, #21).
--
-- A client has a default PO #; a project (under a client) can have its own,
-- which wins when set. A new invoice copies the default; the invoice's own
-- po_number is what's printed, and it's locked once finalized.
ALTER TABLE clients ADD COLUMN default_po TEXT NOT NULL DEFAULT '';

CREATE TABLE projects (
  id           INTEGER PRIMARY KEY,
  client_id    INTEGER NOT NULL REFERENCES clients(id),
  name         TEXT    NOT NULL,
  code         TEXT CHECK (code IS NULL OR (code = upper(code) AND length(code) BETWEEN 2 AND 10)),
  default_po   TEXT    NOT NULL DEFAULT '',
  archived_at  TEXT,
  created_at   TEXT    NOT NULL,
  updated_at   TEXT    NOT NULL
) STRICT;
-- Names and codes are unique within a client ({PROJECT} always comes with
-- {CLIENT}, so numbers can't collide between clients).
CREATE UNIQUE INDEX projects_name ON projects (client_id, name COLLATE NOCASE);
CREATE UNIQUE INDEX projects_code ON projects (client_id, code) WHERE code IS NOT NULL;

ALTER TABLE invoices ADD COLUMN po_number TEXT NOT NULL DEFAULT '';
ALTER TABLE invoices ADD COLUMN project_id INTEGER REFERENCES projects(id);
CREATE INDEX invoices_project_id ON invoices (project_id);

-- Sequences gain a project: with {PROJECT} in the format each project counts
-- on its own; otherwise project_id is 0.
CREATE TABLE number_sequences_new (
  client_id   INTEGER NOT NULL DEFAULT 0,  -- 0 = the shared sequence
  project_id  INTEGER NOT NULL DEFAULT 0,  -- 0 = not per project
  scope       INTEGER NOT NULL,            -- issue year, or 0 if the format has no year
  next_seq    INTEGER NOT NULL CHECK (next_seq >= 1),
  PRIMARY KEY (client_id, project_id, scope)
) STRICT;
INSERT INTO number_sequences_new (client_id, project_id, scope, next_seq)
  SELECT client_id, 0, scope, next_seq FROM number_sequences;
DROP TABLE number_sequences;
ALTER TABLE number_sequences_new RENAME TO number_sequences;
