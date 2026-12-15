package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Timestamps are stored as UTC RFC 3339 text (design §4).
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parseTS(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }

// ErrNotFound is returned when a row doesn't exist.
var ErrNotFound = errors.New("not found")

// ErrUserExists is returned by CreateUser once the single account exists.
var ErrUserExists = errors.New("an account already exists")

// User is the app's single account.
type User struct {
	ID           int64
	Username     string
	PasswordHash string
	CreatedAt    time.Time
}

// HasUser reports whether setup has created the account.
func (db *DB) HasUser(ctx context.Context) (bool, error) {
	var n int
	err := db.R.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n > 0, err
}

// CreateUser creates the single account. It fails with ErrUserExists if one
// already exists, even under concurrent setup requests: the check and the
// insert run in one write transaction.
func (db *DB) CreateUser(ctx context.Context, username, passwordHash string, now time.Time) (User, error) {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
		return User{}, err
	}
	if n > 0 {
		return User{}, ErrUserExists
	}
	res, err := tx.ExecContext(ctx,
		"INSERT INTO users (username, password_hash, created_at) VALUES (?, ?, ?)",
		username, passwordHash, ts(now))
	if err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return User{ID: id, Username: username, PasswordHash: passwordHash, CreatedAt: now.UTC().Truncate(time.Second)}, nil
}

// UserByUsername looks up the account by username (case-sensitive).
func (db *DB) UserByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(db.R.QueryRowContext(ctx,
		"SELECT id, username, password_hash, created_at FROM users WHERE username = ?", username))
}

// TheUser returns the single account.
func (db *DB) TheUser(ctx context.Context) (User, error) {
	return scanUser(db.R.QueryRowContext(ctx,
		"SELECT id, username, password_hash, created_at FROM users ORDER BY id LIMIT 1"))
}

func scanUser(row *sql.Row) (User, error) {
	var u User
	var created string
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.CreatedAt, err = parseTS(created)
	return u, err
}

// SetPassword replaces the user's password hash and ends their sessions,
// except keepSession (the token hash of the session making the change; nil
// to end all of them).
func (db *DB) SetPassword(ctx context.Context, userID int64, passwordHash string, keepSession []byte) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", passwordHash, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM sessions WHERE user_id = ? AND token_hash IS NOT ?", userID, keepSession); err != nil {
		return err
	}
	return tx.Commit()
}

// Session is a logged-in browser.
type Session struct {
	TokenHash []byte
	User      User
	CreatedAt time.Time
	ExpiresAt time.Time
}

// CreateSession stores a new session.
func (db *DB) CreateSession(ctx context.Context, tokenHash []byte, userID int64, now, expires time.Time) error {
	_, err := db.W.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
		tokenHash, userID, ts(now), ts(expires))
	return err
}

// SessionByToken returns the unexpired session with this token hash, with
// its user, or ErrNotFound.
func (db *DB) SessionByToken(ctx context.Context, tokenHash []byte, now time.Time) (Session, error) {
	var s Session
	var created, expires, userCreated string
	err := db.R.QueryRowContext(ctx, `
		SELECT s.token_hash, s.created_at, s.expires_at,
		       u.id, u.username, u.password_hash, u.created_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, ts(now)).
		Scan(&s.TokenHash, &created, &expires, &s.User.ID, &s.User.Username, &s.User.PasswordHash, &userCreated)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if s.CreatedAt, err = parseTS(created); err != nil {
		return Session{}, err
	}
	if s.ExpiresAt, err = parseTS(expires); err != nil {
		return Session{}, err
	}
	s.User.CreatedAt, err = parseTS(userCreated)
	return s, err
}

// ExtendSession moves a session's expiry (sliding expiry).
func (db *DB) ExtendSession(ctx context.Context, tokenHash []byte, expires time.Time) error {
	_, err := db.W.ExecContext(ctx, "UPDATE sessions SET expires_at = ? WHERE token_hash = ?", ts(expires), tokenHash)
	return err
}

// DeleteSession ends one session (logout).
func (db *DB) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := db.W.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

// DeleteExpiredSessions removes expired sessions and returns how many.
func (db *DB) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := db.W.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", ts(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
