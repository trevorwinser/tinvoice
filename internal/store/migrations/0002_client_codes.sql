-- Per-client invoice codes and number sequences.
--
-- A client can have a short code (e.g. ACME) that the {CLIENT} token puts
-- into invoice numbers. Codes are unique, stored uppercase.
ALTER TABLE clients ADD COLUMN code TEXT
  CHECK (code IS NULL OR (code = upper(code) AND length(code) BETWEEN 2 AND 10));
CREATE UNIQUE INDEX clients_code ON clients (code) WHERE code IS NOT NULL;

-- Sequences gain a client: with {CLIENT} in the format each client counts on
-- its own; otherwise client_id is 0, one shared sequence as before.
CREATE TABLE number_sequences_new (
  client_id  INTEGER NOT NULL DEFAULT 0,  -- 0 = the shared sequence
  scope      INTEGER NOT NULL,            -- issue year, or 0 if the format has no year
  next_seq   INTEGER NOT NULL CHECK (next_seq >= 1),
  PRIMARY KEY (client_id, scope)
) STRICT;
INSERT INTO number_sequences_new (client_id, scope, next_seq)
  SELECT 0, scope, next_seq FROM number_sequences;
DROP TABLE number_sequences;
ALTER TABLE number_sequences_new RENAME TO number_sequences;
