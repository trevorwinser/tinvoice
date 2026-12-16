package view

import (
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/store"
)

func lines() []store.Line {
	return []store.Line{
		{Description: "Website redesign", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 400000, TaxBP: 1300, Amount: 400000},
		{Description: "Support", Kind: invoice.Rate, QuantityMilli: 7500, Unit: "hrs", UnitPrice: 12000, TaxBP: 1300, Amount: 90000},
	}
}

func draft() store.Invoice {
	d, _ := date.Parse("2026-03-10")
	return store.Invoice{ID: 1, Currency: "USD", IssueDate: d, DueDate: d.AddDays(30),
		Discount: invoice.Discount{Kind: invoice.PercentDiscount, Value: 1000}, Notes: "Thanks", Lines: lines()}
}

var live = store.Snapshot{
	Business: store.Party{Name: "Acme Consulting (today)"},
	Client:   store.Party{Name: "Lakeside Clinic (today)"},
	Footer:   "current footer",
}

func TestDraftUsesLiveData(t *testing.T) {
	v, err := Build(draft(), live)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Draft || v.Number != "DRAFT" || v.Client.Name != "Lakeside Clinic (today)" || v.Footer != "current footer" {
		t.Errorf("view = %+v", v)
	}
	// 4,900 − 490 = 4,410; tax 13% = 573.30.
	if v.Subtotal != 490000 || v.Discount != 49000 || v.Total != 498330 || v.DiscountLabel != "Discount (10%)" {
		t.Errorf("totals: %+v", v)
	}
	if len(v.Taxes) != 1 || v.Taxes[0].Label != "Tax 13%" || v.Taxes[0].Amount != 57330 {
		t.Errorf("taxes = %+v", v.Taxes)
	}
	if !v.HasRate || !v.HasTax || v.Lines[0].Rate || v.Lines[0].Qty != "" || v.Lines[1].Qty != "7.5 hrs" {
		t.Errorf("lines = %+v", v.Lines)
	}
}

// 7.1: the view of a finalized invoice ignores later client and settings
// edits: only its snapshot and frozen totals count.
func TestFinalizedUsesSnapshot(t *testing.T) {
	inv := draft()
	now := time.Now()
	inv.FinalizedAt, inv.Number = &now, "INV-2026-001"
	inv.Snapshot = &store.Snapshot{
		Business: store.Party{Name: "Acme Consulting"}, Client: store.Party{Name: "Lakeside Clinic", Contact: "Jane"},
		Footer: "old footer", TaxGroups: []invoice.TaxGroup{{RateBP: 1300, Base: 441000, Tax: 57330}},
	}
	// Frozen figures deliberately differ from what the lines would give now.
	inv.Frozen = &invoice.Totals{Subtotal: 490000, Discount: 49000, Tax: 57330, Total: 498331,
		TaxGroups: inv.Snapshot.TaxGroups}
	v, err := Build(inv, live)
	if err != nil {
		t.Fatal(err)
	}
	if v.Draft || v.Number != "INV-2026-001" || v.Client.Name != "Lakeside Clinic" || v.Client.Contact != "Jane" ||
		v.Business.Name != "Acme Consulting" || v.Footer != "old footer" {
		t.Errorf("view = %+v", v)
	}
	if v.Total != 498331 {
		t.Errorf("total = %d, want the frozen figure", v.Total)
	}

	inv.Snapshot = nil
	if _, err := Build(inv, live); err == nil {
		t.Error("a finalized invoice without a snapshot should be an error")
	}
}
