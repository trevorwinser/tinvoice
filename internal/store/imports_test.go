package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

func harvestImport(clientID int64, number, issue string, price money.Minor) Import {
	return Import{
		Draft: Draft{ClientID: clientID, Currency: "USD", PONumber: "PO-9", Notes: "Platform work",
			IssueDate: day(issue), DueDate: day(issue).AddDays(30),
			Lines: []Line{
				{Description: "Engineering", Kind: invoice.Rate, QuantityMilli: 2500, UnitPrice: price},
				{Description: "Credit", Kind: invoice.Fixed, UnitPrice: -1000},
			}},
		Number: number, Sent: true, Source: "harvest",
	}
}

func TestImportInvoice(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	now := at("2026-06-01")
	c, err := db.CreateClient(ctx, Client{Name: "Northwind", Code: "NW"}, now)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := db.GetSettings(ctx)
	st.NumberFormat = "{CLIENT}-{SEQ}"
	if err := db.UpdateSettings(ctx, st); err != nil {
		t.Fatal(err)
	}

	// Paid, with a write-off: frozen totals, sent on its issue date, its PDF written.
	im := harvestImport(c.ID, "NW-1", "2024-02-01", 20000)
	im.Payments = []Payment{
		{PaidOn: day("2024-02-20"), Amount: 48000, Note: "received"},
		{PaidOn: day("2024-02-20"), Amount: 1000, Method: "Write-off"},
	}
	inv, err := db.ImportInvoice(ctx, im, now, dir, fakePDF)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Number != "NW-1" || inv.ImportedFrom != "harvest" || inv.Frozen == nil || inv.Frozen.Total != 49000 ||
		inv.Paid != 49000 || inv.SentAt == nil || inv.SentAt.Format("2006-01-02 15:04") != "2024-02-01 12:00" ||
		inv.FinalizedAt == nil || inv.PONumber != "PO-9" || inv.Notes != "Platform work" || len(inv.Lines) != 2 ||
		inv.Lines[0].Amount != 50000 || inv.Snapshot == nil || inv.Snapshot.Client.Name != "Northwind" || inv.PDFPath != "NW-1.pdf" {
		t.Errorf("imported: %+v", inv)
	}
	if s := inv.Facts(inv.Frozen.Total).Status(); s != invoice.StatusPaid {
		t.Errorf("status %s", s)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "NW-1.pdf")); err != nil || string(b) != "%PDF NW-1 Northwind" {
		t.Errorf("PDF %q, %v", b, err)
	}
	pays, _ := db.ListPayments(ctx, inv.ID)
	if len(pays) != 2 || pays[1].Method != "Write-off" {
		t.Errorf("payments %+v", pays)
	}

	// Its number is taken: a second import of it is refused, unchanged.
	if _, err := db.ImportInvoice(ctx, im, now, dir, fakePDF); !errors.Is(err, ErrNumberExists) {
		t.Errorf("again: %v", err)
	}

	// Unsent, and void.
	draftish := harvestImport(c.ID, "NW-2", "2024-03-01", 20000)
	draftish.Sent = false
	inv2, err := db.ImportInvoice(ctx, draftish, now, dir, fakePDF)
	if err != nil || inv2.SentAt != nil || inv2.Facts(inv2.Frozen.Total).Status() != invoice.StatusFinalized {
		t.Errorf("unsent: %+v, %v", inv2, err)
	}
	void := harvestImport(c.ID, "NW-X", "2024-03-02", 20000)
	void.VoidReason = "Sent in error"
	if inv3, err := db.ImportInvoice(ctx, void, now, dir, fakePDF); err != nil || inv3.VoidedAt == nil || inv3.VoidReason != "Sent in error" {
		t.Errorf("void: %+v, %v", inv3, err)
	}
	void.Number, void.Payments = "NW-Y", []Payment{{PaidOn: day("2024-03-03"), Amount: 1}}
	if _, err := db.ImportInvoice(ctx, void, now, dir, fakePDF); !errors.Is(err, ErrHasPayments) {
		t.Errorf("void with payments: %v", err)
	}

	// Refusals.
	for name, mod := range map[string]func(*Import){
		"no number":   func(im *Import) { im.Number = " " },
		"tab":         func(im *Import) { im.Number = "A\tB" },
		"no lines":    func(im *Import) { im.Lines = nil },
		"negative":    func(im *Import) { im.Lines = im.Lines[1:] },
		"zero paid":   func(im *Import) { im.Payments = []Payment{{PaidOn: day("2024-01-01"), Amount: 0}} },
		"due earlier": func(im *Import) { im.DueDate = day("2023-01-01") },
	} {
		bad := harvestImport(c.ID, "NW-Z", "2024-04-01", 20000)
		mod(&bad)
		if _, err := db.ImportInvoice(ctx, bad, now, dir, fakePDF); err == nil {
			t.Errorf("%s: imported", name)
		}
	}
	if _, err := db.InvoiceIDByNumber(ctx, "NW-Z"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a refused import left NW-Z: %v", err)
	}

	// A failed render leaves nothing behind.
	boom := func(Invoice) ([]byte, error) { return nil, errors.New("font exploded") }
	if _, err := db.ImportInvoice(ctx, harvestImport(c.ID, "NW-B", "2024-04-01", 1), now, dir, boom); err == nil {
		t.Error("render failure ignored")
	}
	if _, err := db.InvoiceIDByNumber(ctx, "NW-B"); !errors.Is(err, ErrNotFound) {
		t.Errorf("failed import kept: %v", err)
	}

	// Numbering: the sequence didn't move, and finalizing skips the
	// imported numbers (NW-1, NW-2) to NW-3.
	if n, _ := db.NextSeq(ctx, SeqKey{Client: c.ID}); n != 1 {
		t.Errorf("next seq %d after imports", n)
	}
	if got := mustFinalize(t, db, dir, issued(t, db, c.ID, "2026-06-01"), now); got != "NW-3" {
		t.Errorf("first new number %s, want NW-3", got)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: c.ID}); n != 4 {
		t.Errorf("next seq %d, want 4", n)
	}
}

// Numbers that make the same file name get different PDFs.
func TestImportPDFNames(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	now := at("2026-06-01")
	c, _ := db.CreateClient(ctx, Client{Name: "Northwind"}, now)
	want := map[string]string{"A/1": "A_1.pdf", "A_1": "A_1-2.pdf", "../..": "invoice.pdf", "Thin Ice 1": "Thin_Ice_1.pdf"}
	for _, n := range []string{"A/1", "A_1", "../..", "Thin Ice 1"} {
		inv, err := db.ImportInvoice(ctx, harvestImport(c.ID, n, "2024-01-01", 20000), now, dir, fakePDF)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if inv.PDFPath != want[n] {
			t.Errorf("%s: PDF %q, want %q", n, inv.PDFPath, want[n])
		}
		if _, err := os.Stat(filepath.Join(dir, inv.PDFPath)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
}
