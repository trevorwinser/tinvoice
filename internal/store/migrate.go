package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Migrations is the app's migration set: files named NNNN_description.sql.
var Migrations, _ = fs.Sub(embedded, "migrations")

var migrationName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

type migration struct {
	version int
	name    string
	sql     string
}

// MigrateOptions configure Migrate.
type MigrateOptions struct {
	// BackupDir, if set, receives a VACUUM INTO copy of the database before
	// any pending migration runs (skipped for a brand-new database).
	BackupDir string
	// AppVersion is included in the backup file name.
	AppVersion string
	Logger     *slog.Logger
	Now        func() time.Time
}

// Migrate applies every pending migration from fsys in version order, each
// in its own transaction. It refuses to run against a database that has
// migrations this build doesn't know about (downgrades aren't supported).
// It returns the number of migrations applied.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS, opts MigrateOptions) (int, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	all, err := loadMigrations(fsys)
	if err != nil {
		return 0, err
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	) STRICT`); err != nil {
		return 0, fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return 0, err
	}

	known := make(map[int]bool, len(all))
	for _, m := range all {
		known[m.version] = true
	}
	for v := range applied {
		if !known[v] {
			return 0, fmt.Errorf("database has migration %04d, which this version of tinvoice doesn't know: "+
				"it was written by a newer version (downgrades aren't supported; restore a backup instead)", v)
		}
	}

	var pending []migration
	for _, m := range all {
		if !applied[m.version] {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return 0, nil
	}

	if len(applied) > 0 && opts.BackupDir != "" {
		name := fmt.Sprintf("pre-migration-%s-%s.db",
			sanitize(opts.AppVersion), opts.Now().UTC().Format("20060102T150405Z"))
		dest := filepath.Join(opts.BackupDir, name)
		if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
			return 0, fmt.Errorf("pre-migration backup to %s: %w", dest, err)
		}
		opts.Logger.Info("pre-migration backup written", "path", dest)
	}

	for i, m := range pending {
		if err := apply(ctx, db, m, opts.Now()); err != nil {
			return i, err
		}
		opts.Logger.Info("migration applied", "version", m.version, "name", m.name)
	}
	return len(pending), nil
}

func apply(ctx context.Context, db *sql.DB, m migration, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migration %s: begin: %w", m.name, err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
		m.version, m.name, now.UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("migration %s: record: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration %s: commit: %w", m.name, err)
	}
	return nil
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	seen := map[int]string{}
	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		match := migrationName.FindStringSubmatch(e.Name())
		if match == nil {
			return nil, fmt.Errorf("migration %q: name must look like 0001_description.sql", e.Name())
		}
		v, _ := strconv.Atoi(match[1])
		if prev, dup := seen[v]; dup {
			return nil, fmt.Errorf("migrations %q and %q share version %04d", prev, e.Name(), v)
		}
		seen[v] = e.Name()
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func appliedVersions(ctx context.Context, db *sql.DB) (map[int]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer rows.Close()
	applied := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		applied[v] = true
	}
	return applied, rows.Err()
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func sanitize(s string) string {
	if s == "" {
		return "unknown"
	}
	return unsafeChars.ReplaceAllString(s, "_")
}
