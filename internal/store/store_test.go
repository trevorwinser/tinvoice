package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trevorwinser/tinvoice/internal/gmail"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := Open(context.Background(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, dir
}

func TestOpenPragmas(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()

	for _, pool := range []struct {
		name string
		db   *sql.DB
	}{{"writer", db.W}, {"reader", db.R}} {
		var journal string
		var fk, busy, syncMode int
		pool.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal)
		pool.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk)
		pool.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy)
		pool.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode)
		if journal != "wal" || fk != 1 || busy != 5000 || syncMode != 1 {
			t.Errorf("%s: journal=%s foreign_keys=%d busy_timeout=%d synchronous=%d",
				pool.name, journal, fk, busy, syncMode)
		}
	}

	if _, err := db.R.ExecContext(ctx, "CREATE TABLE t (x INTEGER)"); err == nil {
		t.Error("reader pool accepted a write")
	}
	if err := db.Ping(ctx); err != nil {
		t.Errorf("ping: %v", err)
	}
}

func TestMigrateFreshDatabase(t *testing.T) {
	db, dir := openTemp(t)
	ctx := context.Background()
	backups := filepath.Join(dir, "backups")
	os.Mkdir(backups, 0o750)

	n, err := Migrate(ctx, db.W, Migrations, MigrateOptions{BackupDir: backups, AppVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("applied %d migrations, want at least 1", n)
	}

	// The settings row is seeded with the PRD E1 templates.
	var subject, body string
	if err := db.R.QueryRowContext(ctx,
		"SELECT email_subject_tmpl, email_body_tmpl FROM settings WHERE id = 1").Scan(&subject, &body); err != nil {
		t.Fatal(err)
	}
	// The seed must match the gmail package's defaults exactly.
	if subject != gmail.DefaultSubject || body != gmail.DefaultBody {
		t.Errorf("seeded templates differ from gmail defaults:\n%q\n%q", subject, body)
	}

	// No backup for a brand-new database.
	if entries, _ := os.ReadDir(backups); len(entries) != 0 {
		t.Errorf("backup written for a fresh database: %v", entries)
	}
}

func TestMigrateUpToDate(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	n, err := Migrate(ctx, db.W, Migrations, MigrateOptions{})
	if err != nil || n != 0 {
		t.Fatalf("second run: applied %d, err %v; want 0, nil", n, err)
	}
}

var (
	m1 = &fstest.MapFile{Data: []byte("CREATE TABLE a (x INTEGER) STRICT;")}
	m2 = &fstest.MapFile{Data: []byte("CREATE TABLE b (x INTEGER) STRICT; INSERT INTO b VALUES (1);")}
)

func TestMigratePartialRunWithBackup(t *testing.T) {
	db, dir := openTemp(t)
	ctx := context.Background()
	backups := filepath.Join(dir, "backups")
	os.Mkdir(backups, 0o750)
	now := func() time.Time { return time.Date(2026, 12, 15, 17, 30, 0, 0, time.UTC) }
	opts := MigrateOptions{BackupDir: backups, AppVersion: "v0.2.0", Now: now}

	if n, err := Migrate(ctx, db.W, fstest.MapFS{"0001_a.sql": m1}, opts); err != nil || n != 1 {
		t.Fatalf("first: %d, %v", n, err)
	}
	n, err := Migrate(ctx, db.W, fstest.MapFS{"0001_a.sql": m1, "0002_b.sql": m2}, opts)
	if err != nil || n != 1 {
		t.Fatalf("second: %d, %v", n, err)
	}

	// The backup is taken before 0002 ran: it has table a but not b.
	backup := filepath.Join(backups, "pre-migration-v0.2.0-20261215T173000Z.db")
	bdb, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	var tables string
	if err := bdb.QueryRow(`SELECT group_concat(name) FROM
		(SELECT name FROM sqlite_schema WHERE type='table' AND name IN ('a','b') ORDER BY name)`).Scan(&tables); err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if tables != "a" {
		t.Errorf("backup tables = %q, want %q", tables, "a")
	}
}

func TestMigrateFailureRollsBack(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	bad := &fstest.MapFile{Data: []byte("CREATE TABLE c (x INTEGER) STRICT; THIS IS NOT SQL;")}

	n, err := Migrate(ctx, db.W, fstest.MapFS{"0001_a.sql": m1, "0002_bad.sql": bad}, MigrateOptions{})
	if err == nil || !strings.Contains(err.Error(), "0002_bad.sql") {
		t.Fatalf("expected an error naming 0002_bad.sql, got %v", err)
	}
	if n != 1 {
		t.Errorf("applied = %d, want 1", n)
	}

	var count int
	db.R.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'c'").Scan(&count)
	if count != 0 {
		t.Error("table c exists: the failed migration was not rolled back")
	}
	db.R.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count)
	if count != 1 {
		t.Errorf("schema_migrations has %d rows, want 1", count)
	}
}

func TestMigrateRefusesDowngrade(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.W, fstest.MapFS{"0001_a.sql": m1, "0002_b.sql": m2}, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := Migrate(ctx, db.W, fstest.MapFS{"0001_a.sql": m1}, MigrateOptions{})
	if err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("expected a downgrade error, got %v", err)
	}
}

func TestMigrateRejectsBadNames(t *testing.T) {
	db, _ := openTemp(t)
	for name, fsys := range map[string]fstest.MapFS{
		"bad name":  {"1_a.sql": m1},
		"duplicate": {"0001_a.sql": m1, "0001_b.sql": m2},
	} {
		if _, err := Migrate(context.Background(), db.W, fsys, MigrateOptions{}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// The schema's CHECK constraints guard the invoice lifecycle invariants.
func TestSchemaInvariants(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ts := "2026-03-01T00:00:00Z"
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO clients (id, name, created_at, updated_at) VALUES (1, 'Harbor Cafe', ?, ?)`, ts, ts)
	mustExec(`INSERT INTO invoices (id, client_id, currency, issue_date, due_date, created_at, updated_at)
		VALUES (1, 1, 'USD', '2026-03-01', '2026-03-31', ?, ?)`, ts, ts)

	rejects := map[string]string{
		"number without finalize": `UPDATE invoices SET number = 'INV-2026-001' WHERE id = 1`,
		"sent before finalize":    `UPDATE invoices SET sent_at = '` + ts + `' WHERE id = 1`,
		"fixed line with qty 2": `INSERT INTO invoice_lines (invoice_id, position, description, kind, quantity_milli, unit_price_minor, amount_minor)
			VALUES (1, 1, 'x', 'fixed', 2000, 100, 200)`,
		"unknown client":  `INSERT INTO invoices (client_id, currency, issue_date, due_date, created_at, updated_at) VALUES (99, 'USD', '2026-03-01', '2026-03-31', 'x', 'x')`,
		"zero payment":    `INSERT INTO payments (invoice_id, paid_on, amount_minor, created_at) VALUES (1, '2026-03-01', 0, 'x')`,
		"text in int col": `UPDATE invoices SET discount_value = 'ten' WHERE id = 1`,
		"second settings": `INSERT INTO settings (id, email_subject_tmpl, email_body_tmpl) VALUES (2, '', '')`,
	}
	for name, q := range rejects {
		if _, err := db.W.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	mustExec(`UPDATE invoices SET number = 'INV-2026-001', finalized_at = ? WHERE id = 1`, ts)
}
