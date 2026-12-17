package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func migrated(t *testing.T) *DB {
	t.Helper()
	db, _ := openTemp(t)
	if _, err := Migrate(context.Background(), db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	pinLegacyFormat(t, db)
	return db
}

// pinLegacyFormat sets the number format these tests were written against
// (INV-{YYYY}-{SEQ:3}, the default before 1.0). New installs start with
// {CLIENT}-{YYYY}-{SEQ}, which TestMigration4DefaultNumberFormat covers.
func pinLegacyFormat(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.W.Exec(`UPDATE settings SET number_format = 'INV-{YYYY}-{SEQ:3}'`); err != nil {
		t.Fatal(err)
	}
}

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func TestSingleUser(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()

	if has, _ := db.HasUser(ctx); has {
		t.Fatal("fresh database has a user")
	}
	if _, err := db.TheUser(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TheUser on empty db: %v", err)
	}
	u, err := db.CreateUser(ctx, "me", "hash1", t0)
	if err != nil {
		t.Fatal(err)
	}
	if has, _ := db.HasUser(ctx); !has {
		t.Fatal("HasUser false after create")
	}
	if _, err := db.CreateUser(ctx, "someone-else", "hash2", t0); !errors.Is(err, ErrUserExists) {
		t.Fatalf("second user: %v, want ErrUserExists", err)
	}
	got, err := db.UserByUsername(ctx, "me")
	if err != nil || got.ID != u.ID || got.PasswordHash != "hash1" || !got.CreatedAt.Equal(t0) {
		t.Fatalf("UserByUsername: %+v, %v", got, err)
	}
	if _, err := db.UserByUsername(ctx, "Me"); !errors.Is(err, ErrNotFound) {
		t.Errorf("usernames should be case-sensitive: %v", err)
	}
}

// Concurrent setup submissions must still produce exactly one account.
func TestCreateUserConcurrent(t *testing.T) {
	db := migrated(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := db.CreateUser(context.Background(), "me", "h", t0); err == nil {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("%d accounts created, want 1", created)
	}
}

func TestSessions(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	u, _ := db.CreateUser(ctx, "me", "h", t0)
	a, b := []byte("token-a-hash"), []byte("token-b-hash")

	if err := db.CreateSession(ctx, a, u.ID, t0, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	db.CreateSession(ctx, b, u.ID, t0, t0.Add(time.Hour))

	s, err := db.SessionByToken(ctx, a, t0.Add(time.Minute))
	if err != nil || s.User.Username != "me" || !s.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("SessionByToken: %+v, %v", s, err)
	}
	if _, err := db.SessionByToken(ctx, a, t0.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session returned: %v", err)
	}

	db.ExtendSession(ctx, a, t0.Add(3*time.Hour))
	if _, err := db.SessionByToken(ctx, a, t0.Add(2*time.Hour)); err != nil {
		t.Errorf("extended session not found: %v", err)
	}

	n, _ := db.DeleteExpiredSessions(ctx, t0.Add(2*time.Hour))
	if n != 1 { // b expired; a was extended
		t.Errorf("deleted %d expired sessions, want 1", n)
	}

	db.DeleteSession(ctx, a)
	if _, err := db.SessionByToken(ctx, a, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("logged-out session still valid: %v", err)
	}
}

func TestSetPasswordEndsOtherSessions(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	u, _ := db.CreateUser(ctx, "me", "old", t0)
	keep, other := []byte("keep"), []byte("other")
	db.CreateSession(ctx, keep, u.ID, t0, t0.Add(time.Hour))
	db.CreateSession(ctx, other, u.ID, t0, t0.Add(time.Hour))

	if err := db.SetPassword(ctx, u.ID, "new", keep); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.TheUser(ctx); got.PasswordHash != "new" {
		t.Errorf("hash = %q", got.PasswordHash)
	}
	if _, err := db.SessionByToken(ctx, keep, t0); err != nil {
		t.Errorf("current session ended: %v", err)
	}
	if _, err := db.SessionByToken(ctx, other, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("other session survived: %v", err)
	}

	// nil keeps none (CLI reset).
	db.SetPassword(ctx, u.ID, "newer", nil)
	if _, err := db.SessionByToken(ctx, keep, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("session survived a full reset: %v", err)
	}
	if err := db.SetPassword(ctx, 999, "x", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown user: %v", err)
	}
}
