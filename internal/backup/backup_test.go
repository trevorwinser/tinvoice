package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/store"
)

func TestBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(data, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for _, n := range []string{"Harbor Cafe", "Lakeside Clinic", "Thin Ice"} {
		if _, err := db.CreateClient(ctx, store.Client{Name: n}, now); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(data, "uploads"), 0o755)
	os.MkdirAll(filepath.Join(data, "pdfs", "nested"), 0o755)
	os.WriteFile(filepath.Join(data, "uploads", "logo.png"), []byte("png"), 0o644)
	os.WriteFile(filepath.Join(data, "pdfs", "INV-2026-001.pdf"), []byte("%PDF 1"), 0o644)
	os.WriteFile(filepath.Join(data, "pdfs", "nested", "x.pdf"), []byte("%PDF 2"), 0o644)

	var buf bytes.Buffer
	err = Write(ctx, &buf, Options{DB: db.W, TempDir: data, Now: now, Dirs: map[string]string{
		"uploads": filepath.Join(data, "uploads"), "pdfs": filepath.Join(data, "pdfs"),
		"missing": filepath.Join(data, "nope"),
	}})
	if err != nil {
		t.Fatal(err)
	}

	// The temp copy is gone.
	if m, _ := filepath.Glob(filepath.Join(data, ".backup-*")); len(m) != 0 {
		t.Errorf("left behind: %v", m)
	}

	// Unzip into a fresh directory, open the database, compare.
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		p := filepath.Join(restored, filepath.FromSlash(f.Name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, b, 0o644)
	}
	sort.Strings(names)
	want := []string{"pdfs/INV-2026-001.pdf", "pdfs/nested/x.pdf", "tinvoice.db", "uploads/logo.png"}
	if len(names) != len(want) {
		t.Fatalf("zip = %q", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("zip = %q, want %q", names, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(restored, "pdfs", "nested", "x.pdf")); string(b) != "%PDF 2" {
		t.Errorf("pdf = %q", b)
	}

	db2, err := store.Open(ctx, filepath.Join(restored, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	for _, table := range []string{"clients", "settings", "schema_migrations"} {
		var a, b int
		db.R.QueryRow("SELECT count(*) FROM " + table).Scan(&a)
		db2.R.QueryRow("SELECT count(*) FROM " + table).Scan(&b)
		if a != b || a == 0 {
			t.Errorf("%s: %d rows, restored %d", table, a, b)
		}
	}
	// Migrating the restored copy finds nothing to do.
	if n, err := store.Migrate(ctx, db2.W, store.Migrations, store.MigrateOptions{}); err != nil || n != 0 {
		t.Errorf("restored migrate: %d %v", n, err)
	}
}
