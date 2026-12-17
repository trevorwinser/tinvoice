package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/invoice"
)

// fakePDF stands in for pdf.Render: it records what it was given.
func fakePDF(inv Invoice) ([]byte, error) {
	return []byte("%PDF " + inv.Number + " " + inv.Snapshot.Client.Name), nil
}

func at(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t.Add(15 * time.Hour)
}

// issued makes a one-line draft issued on the given date.
func issued(t *testing.T, db *DB, clientID int64, issue string) int64 {
	t.Helper()
	d := Draft{ClientID: clientID, Currency: "USD", IssueDate: day(issue), DueDate: day(issue).AddDays(30),
		Lines: []Line{{Description: "Work", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 10000}}}
	id, err := db.CreateDraft(context.Background(), d, at(issue))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustFinalize(t *testing.T, db *DB, dir string, id int64, now time.Time) string {
	t.Helper()
	inv, err := db.Finalize(context.Background(), id, now, dir, fakePDF)
	if err != nil {
		t.Fatalf("finalize %d: %v", id, err)
	}
	return inv.Number
}

// TestFinalizeNumberingPRD replays the PRD I7 example step by step.
func TestFinalizeNumberingPRD(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, at("2026-01-01"))

	// 2026-01-05: create drafts A, B and C. No numbers.
	a, b, cc := issued(t, db, c.ID, "2026-01-05"), issued(t, db, c.ID, "2026-01-05"), issued(t, db, c.ID, "2026-01-05")
	// 2026-01-08: delete draft B. No number used.
	if err := db.DeleteDraft(ctx, b); err != nil {
		t.Fatal(err)
	}
	// 2026-01-12: finalize C → INV-2026-001.
	if n := mustFinalize(t, db, dir, cc, at("2026-01-12")); n != "INV-2026-001" {
		t.Errorf("C = %s", n)
	}
	// 2026-01-15: finalize A → INV-2026-002.
	if n := mustFinalize(t, db, dir, a, at("2026-01-15")); n != "INV-2026-002" {
		t.Errorf("A = %s", n)
	}
	// 2026-01-20: void INV-2026-002; it keeps its number.
	if err := db.Void(ctx, a, "Wrong client", at("2026-01-20")); err != nil {
		t.Fatal(err)
	}
	if inv, _ := db.GetInvoice(ctx, a); inv.Number != "INV-2026-002" || inv.VoidedAt == nil || inv.VoidReason != "Wrong client" {
		t.Errorf("voided A = %+v", inv)
	}
	// 2026-03-01: the next invoice → INV-2026-003 (void numbers aren't reused).
	if n := mustFinalize(t, db, dir, issued(t, db, c.ID, "2026-03-01"), at("2026-03-01")); n != "INV-2026-003" {
		t.Errorf("next = %s", n)
	}
	// Skip ahead: invoices 004–014 were issued during 2026.
	if err := db.SetNextSeq(ctx, SeqKey{Client: 0, Scope: 2026}, 15); err != nil {
		t.Fatal(err)
	}
	// 2027-01-04: finalize an invoice issued 2026-12-30 → INV-2026-015 (the year comes from the issue date).
	if n := mustFinalize(t, db, dir, issued(t, db, c.ID, "2026-12-30"), at("2027-01-04")); n != "INV-2026-015" {
		t.Errorf("late 2026 = %s", n)
	}
	// 2027-01-05: the first invoice issued in 2027 → INV-2027-001.
	if n := mustFinalize(t, db, dir, issued(t, db, c.ID, "2027-01-05"), at("2027-01-05")); n != "INV-2027-001" {
		t.Errorf("first 2027 = %s", n)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); n != 16 {
		t.Errorf("next 2026 = %d", n)
	}
	for _, f := range []string{"INV-2026-001.pdf", "INV-2026-002.pdf", "INV-2026-003.pdf", "INV-2026-015.pdf", "INV-2027-001.pdf"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
}

func TestFinalizeFreezes(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	st, _ := db.GetSettings(ctx)
	st.NumberFormat = "{SEQ}" // no year: one running sequence (scope 0)
	st.BusinessName = "Acme Consulting"
	db.UpdateSettings(ctx, st)
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic", ContactName: "Jane"}, tInv)
	id, _ := db.CreateDraft(ctx, prdDraft(c.ID), tInv)

	inv, err := db.Finalize(ctx, id, tInv, dir, fakePDF)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Number != "1" || inv.PDFPath != "1.pdf" || inv.FinalizedAt == nil {
		t.Errorf("finalized = %+v", inv)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "1.pdf")); string(b) != "%PDF 1 Lakeside Clinic" {
		t.Errorf("pdf = %q", b)
	}
	// PRD example totals: 4,925 − 492.50 + 573.30 = 5,005.80, frozen with the tax groups.
	if inv.Frozen == nil || inv.Frozen.Total != 500580 || len(inv.Frozen.TaxGroups) != 1 || inv.Frozen.TaxGroups[0].Tax != 57330 {
		t.Errorf("frozen = %+v", inv.Frozen)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 0}); n != 2 {
		t.Errorf("next = %d", n)
	}

	// Later edits to the client and settings don't reach the snapshot.
	c.Name, c.ContactName = "Renamed Clinic", "Someone Else"
	db.UpdateClient(ctx, c, tInv)
	st.BusinessName = "New Name Ltd"
	db.UpdateSettings(ctx, st)
	got, _ := db.GetInvoice(ctx, id)
	if got.Snapshot.Client.Name != "Lakeside Clinic" || got.Snapshot.Client.Contact != "Jane" ||
		got.Snapshot.Business.Name != "Acme Consulting" {
		t.Errorf("snapshot = %+v", got.Snapshot)
	}

	// Finalized means locked.
	if _, err := db.Finalize(ctx, id, tInv, dir, fakePDF); !errors.Is(err, ErrNotDraft) {
		t.Errorf("finalize twice: %v", err)
	}
	if err := db.UpdateDraft(ctx, id, prdDraft(c.ID), tInv); !errors.Is(err, ErrNotDraft) {
		t.Errorf("update: %v", err)
	}
	if err := db.DeleteDraft(ctx, id); !errors.Is(err, ErrNotDraft) {
		t.Errorf("delete: %v", err)
	}
}

func TestFinalizeRefusals(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)

	empty, _ := db.CreateDraft(ctx, Draft{ClientID: c.ID, Currency: "USD", IssueDate: day("2026-03-01"), DueDate: day("2026-03-31")}, tInv)
	if _, err := db.Finalize(ctx, empty, tInv, dir, fakePDF); !errors.Is(err, ErrNoLines) {
		t.Errorf("no lines: %v", err)
	}
	credit := Draft{ClientID: c.ID, Currency: "USD", IssueDate: day("2026-03-01"), DueDate: day("2026-03-31"),
		Lines: []Line{{Description: "Refund", Kind: invoice.Fixed, UnitPrice: -500}}}
	neg, _ := db.CreateDraft(ctx, credit, tInv)
	if _, err := db.Finalize(ctx, neg, tInv, dir, fakePDF); !errors.Is(err, ErrNegativeTotal) {
		t.Errorf("negative: %v", err)
	}
	if _, err := db.Finalize(ctx, 9999, tInv, dir, fakePDF); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}

	// "Next number" set back to a number already used.
	mustFinalize(t, db, dir, issued(t, db, c.ID, "2026-03-01"), tInv)
	db.SetNextSeq(ctx, SeqKey{Client: 0, Scope: 2026}, 1)
	id := issued(t, db, c.ID, "2026-03-02")
	_, err := db.Finalize(ctx, id, tInv, dir, fakePDF)
	var taken ErrNumberTaken
	if !errors.As(err, &taken) || taken.Number != "INV-2026-001" || !strings.Contains(err.Error(), "Settings") {
		t.Errorf("taken: %v", err)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); n != 1 {
		t.Errorf("a refused finalize moved the sequence to %d", n)
	}
}

// A failed render or write leaves a draft, with no number used and no file.
func TestFinalizeFailureRollsBack(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)
	id := issued(t, db, c.ID, "2026-03-01")

	boom := func(Invoice) ([]byte, error) { return nil, errors.New("font exploded") }
	if _, err := db.Finalize(ctx, id, tInv, dir, boom); err == nil || !strings.Contains(err.Error(), "font exploded") {
		t.Errorf("render failure: %v", err)
	}
	if _, err := db.Finalize(ctx, id, tInv, filepath.Join(dir, "missing"), fakePDF); err == nil {
		t.Error("write failure: no error")
	}
	inv, _ := db.GetInvoice(ctx, id)
	if inv.FinalizedAt != nil || inv.Number != "" || inv.Snapshot != nil {
		t.Errorf("invoice changed: %+v", inv)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); n != 1 {
		t.Errorf("next = %d", n)
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("files left: %v", files)
	}
	// It finalizes fine afterwards, with the number that was never used.
	if n := mustFinalize(t, db, dir, id, tInv); n != "INV-2026-001" {
		t.Errorf("then = %s", n)
	}
}

func TestFinalizeConcurrent(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)
	const n = 12
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = issued(t, db, c.ID, "2026-03-01")
	}
	numbers := make([]string, n)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			inv, err := db.Finalize(ctx, id, tInv, dir, fakePDF)
			if err != nil {
				t.Error(err)
			}
			numbers[i] = inv.Number
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, num := range numbers {
		if seen[num] || num == "" {
			t.Errorf("duplicate or missing number %q in %v", num, numbers)
		}
		seen[num] = true
	}
	if !seen["INV-2026-001"] || !seen["INV-2026-012"] {
		t.Errorf("numbers = %v", numbers)
	}
}

func TestVoidAndMarkSent(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)

	draft := issued(t, db, c.ID, "2026-03-01")
	if err := db.Void(ctx, draft, "x", tInv); !errors.Is(err, ErrIsDraft) {
		t.Errorf("void draft: %v", err)
	}
	if err := db.MarkSent(ctx, draft, "manual", tInv); !errors.Is(err, ErrIsDraft) {
		t.Errorf("send draft: %v", err)
	}
	if err := db.Void(ctx, 9999, "x", tInv); !errors.Is(err, ErrNotFound) {
		t.Errorf("void missing: %v", err)
	}

	id := issued(t, db, c.ID, "2026-03-01")
	mustFinalize(t, db, dir, id, tInv)
	if err := db.MarkSent(ctx, id, "manual", tInv.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	inv, _ := db.GetInvoice(ctx, id)
	if inv.SentAt == nil || inv.SentMethod != "manual" {
		t.Errorf("sent = %+v", inv)
	}
	if err := db.MarkSent(ctx, id, "manual", tInv); !errors.Is(err, ErrAlreadySent) {
		t.Errorf("send twice: %v", err)
	}

	pay(t, db, id, 100)
	if err := db.Void(ctx, id, "x", tInv); !errors.Is(err, ErrHasPayments) {
		t.Errorf("void with payment: %v", err)
	}
	exec(t, db, "DELETE FROM payments WHERE invoice_id = ?", id)
	if err := db.Void(ctx, id, "Duplicate of another invoice", tInv); err != nil {
		t.Fatal(err)
	}
	if err := db.Void(ctx, id, "again", tInv); !errors.Is(err, ErrVoided) {
		t.Errorf("void twice: %v", err)
	}
	other := issued(t, db, c.ID, "2026-03-01")
	mustFinalize(t, db, dir, other, tInv)
	db.Void(ctx, other, "x", tInv)
	if err := db.MarkSent(ctx, other, "manual", tInv); !errors.Is(err, ErrVoided) {
		t.Errorf("send void: %v", err)
	}
}
