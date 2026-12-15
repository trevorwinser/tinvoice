// Package store owns the SQLite database: opening it, migrations, and
// (in later milestones) the repositories.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registers "sqlite"
)

// DB holds two connection pools to the same SQLite file.
//
// SQLite allows one writer at a time. Funnelling every write through a pool
// with a single connection serialises writers inside the process instead of
// making them fight over the file lock. Write transactions start with BEGIN
// IMMEDIATE (_txlock=immediate), so a transaction that reads and then writes
// (e.g. invoice numbering) holds the write lock from its first statement.
// Reads use a separate pool and, thanks to WAL, never block on the writer.
type DB struct {
	W *sql.DB // writes and read-then-write transactions; 1 connection
	R *sql.DB // read-only queries; several connections
}

// pragmas applied to every connection (design §13 "Startup sequence").
var pragmas = []string{
	"journal_mode(WAL)",
	"foreign_keys(ON)",
	"busy_timeout(5000)",
	"synchronous(NORMAL)",
}

func dsn(path string, extra url.Values) string {
	q := url.Values{}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	for k, vs := range extra {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	return "file:" + path + "?" + q.Encode()
}

// Open opens (creating if needed) the database at path.
func Open(ctx context.Context, path string) (*DB, error) {
	w, err := sql.Open("sqlite", dsn(path, url.Values{"_txlock": {"immediate"}}))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)
	w.SetConnMaxIdleTime(0)

	// Ping the writer first: it creates the file and switches it to WAL
	// before any reader connects.
	if err := w.PingContext(ctx); err != nil {
		w.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}

	r, err := sql.Open("sqlite", dsn(path, url.Values{"_pragma": {"query_only(ON)"}}))
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	r.SetMaxOpenConns(4)
	if err := r.PingContext(ctx); err != nil {
		w.Close()
		r.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return &DB{W: w, R: r}, nil
}

// Ping checks that the database answers on the read pool.
func (db *DB) Ping(ctx context.Context) error {
	var one int
	return db.R.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// Close closes both pools.
func (db *DB) Close() error {
	return errors.Join(db.R.Close(), db.W.Close())
}
