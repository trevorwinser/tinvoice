package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
)

func TestAPITokens(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	tok, prefix, hash, err := auth.NewAPIToken()
	if err != nil || len(tok) != 48 || prefix != tok[:11] || tok[:5] != "tinv_" {
		t.Fatalf("NewAPIToken = %q %q %v", tok, prefix, err)
	}
	if _, err := db.CreateAPIToken(ctx, "  ", ScopeRead, prefix, hash, nil, now); err == nil {
		t.Error("blank name accepted")
	}
	never, err := db.CreateAPIToken(ctx, " Laptop ", ScopeRead, prefix, hash, nil, now)
	if err != nil || never.Name != "Laptop" || never.Kind != "personal" || never.Scope != "read" || never.ExpiresAt != nil {
		t.Fatalf("create = %+v %v", never, err)
	}
	if _, err := db.CreateAPIToken(ctx, "dup", ScopeRead, prefix, hash, nil, now); err == nil {
		t.Error("duplicate hash accepted")
	}

	// Found by hash while active; a wrong hash isn't.
	got, err := db.APITokenByHash(ctx, hash, now.Add(1000*24*time.Hour))
	if err != nil || got.ID != never.ID {
		t.Fatalf("by hash = %+v %v", got, err)
	}
	if _, err := db.APITokenByHash(ctx, auth.HashToken("tinv_other"), now); !errors.Is(err, ErrNotFound) {
		t.Errorf("wrong hash: %v", err)
	}

	// Expiry.
	_, _, h2, _ := auth.NewAPIToken()
	exp := now.Add(30 * 24 * time.Hour)
	short, err := db.CreateAPIToken(ctx, "CI", ScopeRead, "tinv_x", h2, &exp, now)
	if err != nil || short.ExpiresAt == nil || !short.ExpiresAt.Equal(exp) {
		t.Fatalf("create expiring = %+v %v", short, err)
	}
	if _, err := db.APITokenByHash(ctx, h2, exp.Add(-time.Second)); err != nil {
		t.Errorf("before expiry: %v", err)
	}
	if _, err := db.APITokenByHash(ctx, h2, exp); !errors.Is(err, ErrNotFound) {
		t.Errorf("at expiry: %v", err)
	}

	// Last used.
	if err := db.TouchAPIToken(ctx, never.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetAPIToken(ctx, never.ID)
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(now.Add(time.Hour)) {
		t.Errorf("last used = %v", got.LastUsedAt)
	}

	// Revoking ends it (twice is fine) and ends tokens minted from it.
	_, _, h3, _ := auth.NewAPIToken()
	exec(t, db, `INSERT INTO api_tokens (name, token_hash, prefix, kind, parent_id, created_at)
VALUES ('exchanged', ?, 'tinv_y', 'access', ?, '2026-12-15T12:00:00Z')`, h3, never.ID)
	if _, err := db.APITokenByHash(ctx, h3, now); err != nil {
		t.Errorf("child before revoke: %v", err)
	}
	if err := db.RevokeAPIToken(ctx, never.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.RevokeAPIToken(ctx, never.ID, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetAPIToken(ctx, never.ID)
	if got.RevokedAt == nil || !got.RevokedAt.Equal(now.Add(2*time.Hour)) {
		t.Errorf("revoked at = %v", got.RevokedAt)
	}
	for _, h := range [][]byte{hash, h3} {
		if _, err := db.APITokenByHash(ctx, h, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("after revoke: %v", err)
		}
	}
	if err := db.RevokeAPIToken(ctx, 999, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke unknown: %v", err)
	}

	// The list: personal tokens only, active first, newest first.
	list, err := db.ListAPITokens(ctx)
	if err != nil || len(list) != 2 || list[0].ID != short.ID || list[1].ID != never.ID {
		t.Errorf("list = %+v %v", list, err)
	}
}
