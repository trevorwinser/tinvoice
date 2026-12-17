package store

import (
	"context"
	"errors"
	"io/fs"
	"reflect"
	"testing"
	"testing/fstest"
	"time"
)

func TestPerClientNumbering(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	st, _ := db.GetSettings(ctx)
	st.NumberFormat = "{CLIENT}-{YYYY}-{SEQ:3}"
	db.UpdateSettings(ctx, st)

	acme, _ := db.CreateClient(ctx, Client{Name: "Acme", Code: "acme"}, tInv) // stored uppercase
	beta, _ := db.CreateClient(ctx, Client{Name: "Beta", Code: "BETA"}, tInv)
	none, _ := db.CreateClient(ctx, Client{Name: "No Code"}, tInv)
	if acme.Code != "ACME" {
		t.Errorf("code = %q", acme.Code)
	}

	// Each client counts from 1 on its own (and per year).
	got := []string{
		mustFinalize(t, db, dir, issued(t, db, acme.ID, "2026-03-01"), tInv),
		mustFinalize(t, db, dir, issued(t, db, beta.ID, "2026-03-01"), tInv),
		mustFinalize(t, db, dir, issued(t, db, acme.ID, "2026-03-02"), tInv),
		mustFinalize(t, db, dir, issued(t, db, acme.ID, "2027-01-05"), tInv),
	}
	want := []string{"ACME-2026-001", "BETA-2026-001", "ACME-2026-002", "ACME-2027-001"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("number %d = %s, want %s", i, got[i], want[i])
		}
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: acme.ID, Scope: 2026}); n != 3 {
		t.Errorf("acme next = %d", n)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); n != 1 {
		t.Errorf("shared sequence moved to %d", n)
	}

	// A client without a code can't be finalized; nothing is used.
	id := issued(t, db, none.ID, "2026-03-01")
	if _, err := db.Finalize(ctx, id, tInv, dir, fakePDF); !errors.Is(err, ErrNoClientCode) {
		t.Errorf("no code: %v", err)
	}

	// A per-client next number.
	db.SetNextSeq(ctx, SeqKey{Client: beta.ID, Scope: 2026}, 40)
	if n := mustFinalize(t, db, dir, issued(t, db, beta.ID, "2026-04-01"), tInv); n != "BETA-2026-040" {
		t.Errorf("beta after next = %s", n)
	}
}

func TestClientCodeRules(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	acme, _ := db.CreateClient(ctx, Client{Name: "Acme", Code: "ACME"}, tInv)
	if _, err := db.CreateClient(ctx, Client{Name: "Acme 2", Code: "acme"}, tInv); !errors.Is(err, ErrCodeTaken) {
		t.Errorf("duplicate on create: %v", err)
	}
	beta, _ := db.CreateClient(ctx, Client{Name: "Beta"}, tInv)
	beta.Code = "ACME"
	if err := db.UpdateClient(ctx, beta, tInv); !errors.Is(err, ErrCodeTaken) {
		t.Errorf("duplicate on update: %v", err)
	}
	// Many clients may have no code.
	if _, err := db.CreateClient(ctx, Client{Name: "Gamma"}, tInv); err != nil {
		t.Error(err)
	}

	// Free to change until an invoice is issued, then locked.
	acme.Code = "ACM"
	if err := db.UpdateClient(ctx, acme, tInv); err != nil {
		t.Fatal(err)
	}
	mustFinalize(t, db, t.TempDir(), issued(t, db, acme.ID, "2026-03-01"), tInv)
	if locked, _ := db.ClientHasIssued(ctx, acme.ID); !locked {
		t.Error("ClientHasIssued = false")
	}
	acme.Code = "ACME"
	if err := db.UpdateClient(ctx, acme, tInv); !errors.Is(err, ErrCodeLocked) {
		t.Errorf("locked: %v", err)
	}
	acme.Code, acme.Name = "acm", "Acme Renamed" // same code, other edits fine
	if err := db.UpdateClient(ctx, acme, tInv); err != nil {
		t.Errorf("same code: %v", err)
	}
}

// Upgrading keeps the existing next numbers as the shared sequence.
func TestMigration2KeepsSequences(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	init1, _ := fs.ReadFile(Migrations, "0001_init.sql")
	if _, err := Migrate(ctx, db.W, fstest.MapFS{"0001_init.sql": {Data: init1}}, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.ExecContext(ctx, "INSERT INTO number_sequences (scope, next_seq) VALUES (2026, 8), (0, 3)"); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	for scope, want := range map[int]int64{2026: 8, 0: 3, 2027: 1} {
		if n, err := db.NextSeq(ctx, SeqKey{Client: 0, Scope: scope}); err != nil || n != want {
			t.Errorf("scope %d: %d %v, want %d", scope, n, err, want)
		}
	}
}

func TestMigration3SeedsUnits(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	old := fstest.MapFS{}
	for _, n := range []string{"0001_init.sql", "0002_client_codes.sql"} {
		b, _ := fs.ReadFile(Migrations, n)
		old[n] = &fstest.MapFile{Data: b}
	}
	if _, err := Migrate(ctx, db.W, old, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Raw SQL: CreateClient knows today's columns, not 0002's.
	if _, err := db.W.ExecContext(ctx, `INSERT INTO clients (id, name, created_at, updated_at) VALUES (1, 'Lake', '', '')`); err != nil {
		t.Fatal(err)
	}
	_, err := db.W.ExecContext(ctx, `INSERT INTO invoices (client_id, currency, issue_date, due_date, created_at, updated_at)
VALUES (1, 'USD', '2026-01-01', '2026-01-31', '', '')`)
	if err != nil {
		t.Fatal(err)
	}
	for i, u := range []string{"Days", "days", "days", "visits", "HRS", ""} {
		if _, err := db.W.ExecContext(ctx, `INSERT INTO invoice_lines (invoice_id, position, kind, description, unit, unit_price_minor, quantity_milli, tax_bp, amount_minor)
VALUES (1, ?, 'rate', 'x', ?, 100, 1000, 0, 100)`, i, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	st, err := db.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"hrs", "Days", "visits"}; !reflect.DeepEqual(st.Units, want) {
		t.Errorf("units = %q, want %q", st.Units, want)
	}
	if err := db.AddUnits(ctx, []string{"VISITS", " sessions ", ""}); err != nil {
		t.Fatal(err)
	}
	st, _ = db.GetSettings(ctx)
	if want := []string{"hrs", "Days", "visits", "sessions"}; !reflect.DeepEqual(st.Units, want) {
		t.Errorf("after add = %q, want %q", st.Units, want)
	}
}

func TestMigration4DefaultNumberFormat(t *testing.T) {
	old := fstest.MapFS{}
	for _, n := range []string{"0001_init.sql", "0002_client_codes.sql", "0003_units.sql"} {
		b, _ := fs.ReadFile(Migrations, n)
		old[n] = &fstest.MapFile{Data: b}
	}
	for _, tc := range []struct {
		name  string
		setUp bool
		want  string
	}{
		{"fresh install", false, "{CLIENT}-{YYYY}-{SEQ}"},
		{"install in use", true, "INV-{YYYY}-{SEQ:3}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := openTemp(t)
			ctx := context.Background()
			if _, err := Migrate(ctx, db.W, old, MigrateOptions{}); err != nil {
				t.Fatal(err)
			}
			if tc.setUp {
				if _, err := db.CreateUser(ctx, "me", "hash", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
				t.Fatal(err)
			}
			s, err := db.GetSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if s.NumberFormat != tc.want {
				t.Errorf("number format %q, want %q", s.NumberFormat, tc.want)
			}
		})
	}
}
