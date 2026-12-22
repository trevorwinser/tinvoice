package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// APIToken is a bearer token for /api/v1. Only its hash is stored.
type APIToken struct {
	ID         int64
	Name       string
	Prefix     string // the token's first characters, shown to recognise it
	Kind       string // "personal" (made in Settings); "access" is reserved for token exchange
	Scope      string // "read" for now
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time // nil = never
	RevokedAt  *time.Time
}

// Active reports whether the token can be used at now.
func (t APIToken) Active(now time.Time) bool {
	return t.RevokedAt == nil && (t.ExpiresAt == nil || now.Before(*t.ExpiresAt))
}

// Expired reports whether the token has passed its expiry.
func (t APIToken) Expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

const apiTokenCols = "id, name, prefix, kind, scope, created_at, last_used_at, expires_at, revoked_at"

func scanAPIToken(row interface{ Scan(...any) error }) (APIToken, error) {
	var t APIToken
	var created string
	var used, expires, revoked sql.NullString
	err := row.Scan(&t.ID, &t.Name, &t.Prefix, &t.Kind, &t.Scope, &created, &used, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	if err != nil {
		return APIToken{}, err
	}
	if t.CreatedAt, err = parseTS(created); err != nil {
		return APIToken{}, err
	}
	for _, f := range []struct {
		s   sql.NullString
		dst **time.Time
	}{{used, &t.LastUsedAt}, {expires, &t.ExpiresAt}, {revoked, &t.RevokedAt}} {
		if f.s.Valid {
			v, err := parseTS(f.s.String)
			if err != nil {
				return APIToken{}, err
			}
			*f.dst = &v
		}
	}
	return t, nil
}

// Token scopes: what a token may do.
const (
	ScopeRead  = "read"  // GET requests only
	ScopeWrite = "write" // also create clients, projects, drafts, payments and imports
)

// CreateAPIToken stores a personal token with scope ScopeRead or
// ScopeWrite. expires may be nil (never).
func (db *DB) CreateAPIToken(ctx context.Context, name, scope, prefix string, hash []byte, expires *time.Time, now time.Time) (APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return APIToken{}, errors.New("token name is required")
	}
	if scope != ScopeRead && scope != ScopeWrite {
		return APIToken{}, fmt.Errorf("unknown token scope %q", scope)
	}
	var exp any
	if expires != nil {
		exp = ts(*expires)
	}
	res, err := db.W.ExecContext(ctx,
		`INSERT INTO api_tokens (name, token_hash, prefix, kind, scope, created_at, expires_at)
		 VALUES (?, ?, ?, 'personal', ?, ?, ?)`, name, hash, prefix, scope, ts(now), exp)
	if err != nil {
		return APIToken{}, fmt.Errorf("create API token: %w", err)
	}
	id, _ := res.LastInsertId()
	return db.GetAPIToken(ctx, id)
}

// GetAPIToken returns one token by id.
func (db *DB) GetAPIToken(ctx context.Context, id int64) (APIToken, error) {
	return scanAPIToken(db.R.QueryRowContext(ctx, "SELECT "+apiTokenCols+" FROM api_tokens WHERE id = ?", id))
}

// APITokenByHash returns the token with this hash if it's usable at now
// (not revoked, not expired, and its parent, if any, not revoked), or
// ErrNotFound.
func (db *DB) APITokenByHash(ctx context.Context, hash []byte, now time.Time) (APIToken, error) {
	t, err := scanAPIToken(db.R.QueryRowContext(ctx, "SELECT "+apiTokenCols+` FROM api_tokens t
		WHERE token_hash = ? AND revoked_at IS NULL
		  AND (parent_id IS NULL OR NOT EXISTS (
		        SELECT 1 FROM api_tokens p WHERE p.id = t.parent_id AND p.revoked_at IS NOT NULL))`, hash))
	if err != nil {
		return APIToken{}, err
	}
	if !t.Active(now) {
		return APIToken{}, ErrNotFound
	}
	return t, nil
}

// TouchAPIToken records a use. Callers skip it when the last use is recent,
// so reads don't each cost a write.
func (db *DB) TouchAPIToken(ctx context.Context, id int64, now time.Time) error {
	_, err := db.W.ExecContext(ctx, "UPDATE api_tokens SET last_used_at = ? WHERE id = ?", ts(now), id)
	return err
}

// ListAPITokens returns personal tokens, newest first; revoked ones last.
func (db *DB) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := db.R.QueryContext(ctx, "SELECT "+apiTokenCols+
		" FROM api_tokens WHERE kind = 'personal' ORDER BY revoked_at IS NOT NULL, id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeAPIToken revokes a token (and so any token minted from it).
// Revoking twice is not an error.
func (db *DB) RevokeAPIToken(ctx context.Context, id int64, now time.Time) error {
	res, err := db.W.ExecContext(ctx,
		"UPDATE api_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE id = ?", ts(now), id)
	if err != nil {
		return err
	}
	return oneRow(res)
}
