package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSendChecklist(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Harbor Cafe"}, tInv)

	draft := issued(t, db, c.ID, "2026-03-01")
	if err := db.RecordPDFDownload(ctx, draft, tInv); !errors.Is(err, ErrIsDraft) {
		t.Errorf("draft download: %v", err)
	}

	id := issued(t, db, c.ID, "2026-03-01")
	mustFinalize(t, db, dir, id, tInv)

	// Confirming before any step warns, naming both.
	err := db.ConfirmSent(ctx, id, false, tInv)
	var missing ErrStepsMissing
	if !errors.As(err, &missing) || !missing.PDF || !missing.Compose {
		t.Fatalf("no steps: %v", err)
	}
	if err.Error() != "You haven't downloaded the PDF or opened the Gmail draft yet." {
		t.Errorf("message = %q", err)
	}

	// Steps 1 and 2; repeating step 2 keeps only the latest (PRD E1).
	t1, t2, t3 := tInv.Add(2*time.Minute), tInv.Add(3*time.Minute), tInv.Add(4*time.Minute)
	if err := db.RecordPDFDownload(ctx, id, t1); err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmSent(ctx, id, false, tInv); !errors.As(err, &missing) || missing.PDF || !missing.Compose {
		t.Errorf("only step 2 missing: %v", err)
	}
	first := Recipients{To: []string{"old@example.com"}}
	db.RecordCompose(ctx, id, first, "Old subject", t2)
	latest := Recipients{To: []string{"ap@harborcafe.example"}, BCC: []string{"me@example.com"}}
	if err := db.RecordCompose(ctx, id, latest, "Invoice INV-2026-001 from Your Studio", t3); err != nil {
		t.Fatal(err)
	}
	inv, _ := db.GetInvoice(ctx, id)
	if !inv.PDFDownloadedAt.Equal(t1) || !inv.ComposeOpenedAt.Equal(t3) || !reflect.DeepEqual(inv.SentTo, &latest) ||
		inv.SentSubject != "Invoice INV-2026-001 from Your Studio" || inv.SentAt != nil {
		t.Errorf("record = %+v", inv)
	}

	// Step 3 with both done.
	t4 := t3.Add(2 * time.Minute)
	if err := db.ConfirmSent(ctx, id, false, t4); err != nil {
		t.Fatal(err)
	}
	inv, _ = db.GetInvoice(ctx, id)
	if !inv.SentAt.Equal(t4) || inv.SentMethod != "checklist" {
		t.Errorf("sent = %+v", inv)
	}

	// Once sent, the record is closed.
	if err := db.RecordPDFDownload(ctx, id, t4); !errors.Is(err, ErrAlreadySent) {
		t.Errorf("download after send: %v", err)
	}
	if err := db.RecordCompose(ctx, id, first, "x", t4); !errors.Is(err, ErrAlreadySent) {
		t.Errorf("compose after send: %v", err)
	}
	if err := db.ConfirmSent(ctx, id, true, t4); !errors.Is(err, ErrAlreadySent) {
		t.Errorf("confirm twice: %v", err)
	}
	if inv2, _ := db.GetInvoice(ctx, id); !inv2.ComposeOpenedAt.Equal(t3) {
		t.Error("record changed after sending")
	}

	// force skips the warning; void invoices can't be sent.
	other := issued(t, db, c.ID, "2026-03-01")
	mustFinalize(t, db, dir, other, tInv)
	if err := db.ConfirmSent(ctx, other, true, tInv); err != nil {
		t.Errorf("forced: %v", err)
	}
	void := issued(t, db, c.ID, "2026-03-01")
	mustFinalize(t, db, dir, void, tInv)
	db.Void(ctx, void, "x", tInv)
	if err := db.RecordCompose(ctx, void, first, "x", tInv); !errors.Is(err, ErrVoided) {
		t.Errorf("compose void: %v", err)
	}
}
