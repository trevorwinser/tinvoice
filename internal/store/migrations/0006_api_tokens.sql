-- API tokens (issue #22): bearer tokens for /api/v1 and the CLI.
--
-- Only the SHA-256 of a token is stored; the token itself is shown once.
-- Shaped for a later short-lived token exchange: kind 'access' tokens would
-- be minted from a 'personal' one (parent_id) with a short expires_at, and
-- revoking the parent ends them too.
CREATE TABLE api_tokens (
  id            INTEGER PRIMARY KEY,
  name          TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  token_hash    BLOB    NOT NULL UNIQUE,
  prefix        TEXT    NOT NULL,                  -- the token's first characters, to recognise it
  kind          TEXT    NOT NULL DEFAULT 'personal' CHECK (kind IN ('personal', 'access')),
  scope         TEXT    NOT NULL DEFAULT 'read' CHECK (scope IN ('read', 'write')),
  parent_id     INTEGER REFERENCES api_tokens(id),
  created_at    TEXT    NOT NULL,
  last_used_at  TEXT,
  expires_at    TEXT,                              -- NULL = never
  revoked_at    TEXT
) STRICT;
CREATE INDEX api_tokens_parent_id ON api_tokens (parent_id);
