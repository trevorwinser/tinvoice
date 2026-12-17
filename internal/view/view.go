// Package view builds the invoice as it's shown: the one model behind both
// the invoice page and its PDF, so the two never disagree (design §7).
package view

import (
	"fmt"

	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// Invoice is an invoice ready to print. Amounts stay as money.Minor and are
// formatted with Currency by whoever draws them.
type Invoice struct {
	Draft     bool
	Number    string // "DRAFT" for drafts (PRD I5)
	IssueDate string
	DueDate   string
	Currency  money.Currency
	PO        string // PO #; "" for none
	Project   string // project name; "" for none

	Business            store.Party
	Client              store.Party
	PaymentInstructions string
	Footer              string
	Logo                string // logo file name under uploads, "" for none
	Notes               string
	Terms               string

	Lines   []Line
	HasRate bool // any quantity × rate line; if not, Qty and Rate columns are left out
	HasTax  bool // any line taxed above 0%; if not, the Tax column is left out

	Subtotal      money.Minor
	Discount      money.Minor
	DiscountLabel string // "Discount (10%)" or "Discount"
	Taxes         []Tax  // one per rate above 0%, ascending
	Total         money.Minor
}

// Line is one printed line.
type Line struct {
	Description string
	Rate        bool   // quantity × rate; a fixed line shows only its amount
	Qty         string // "7.5 hrs"; "" for fixed lines
	UnitPrice   money.Minor
	TaxBP       int64
	Amount      money.Minor
}

// Tax is one tax line of the totals.
type Tax struct {
	Label  string // "Tax 13%"
	Amount money.Minor
}

// Build makes the view of inv. For a finalized invoice it uses only what
// was frozen at finalize (inv.Snapshot and inv.Frozen), so later edits to the
// client or settings don't show. For a draft, live is the snapshot of the
// current settings and client (store.SnapshotOf), and totals are worked out
// from the lines.
func Build(inv store.Invoice, live store.Snapshot) (Invoice, error) {
	cur, ok := money.Lookup(inv.Currency)
	if !ok {
		return Invoice{}, fmt.Errorf("unknown currency %q", inv.Currency)
	}
	snap := live
	var t invoice.Totals
	if inv.FinalizedAt != nil {
		if inv.Snapshot == nil || inv.Frozen == nil {
			return Invoice{}, fmt.Errorf("invoice %d is finalized but has no snapshot", inv.ID)
		}
		snap, t = *inv.Snapshot, *inv.Frozen
	} else {
		var err error
		if t, err = inv.Totals(); err != nil {
			return Invoice{}, err
		}
	}

	v := Invoice{
		Draft: inv.FinalizedAt == nil, Number: inv.Number,
		IssueDate: inv.IssueDate.String(), DueDate: inv.DueDate.String(), Currency: cur,
		PO: inv.PONumber, Project: snap.Project,
		Business: snap.Business, Client: snap.Client, Logo: snap.Logo,
		PaymentInstructions: snap.PaymentInstructions, Footer: snap.Footer,
		Notes: inv.Notes, Terms: inv.Terms,
		Subtotal: t.Subtotal, Discount: t.Discount, Total: t.Total,
	}
	if v.Draft {
		v.Number = "DRAFT"
	}
	v.DiscountLabel = "Discount"
	if inv.Discount.Kind == invoice.PercentDiscount {
		v.DiscountLabel = "Discount (" + money.FormatPercent(inv.Discount.Value) + ")"
	}
	for _, g := range t.TaxGroups {
		v.Taxes = append(v.Taxes, Tax{Label: "Tax " + money.FormatPercent(g.RateBP), Amount: g.Tax})
	}
	for _, l := range inv.Lines {
		line := Line{Description: l.Description, Rate: l.Kind == invoice.Rate, UnitPrice: l.UnitPrice,
			TaxBP: l.TaxBP, Amount: l.Amount}
		v.HasTax = v.HasTax || l.TaxBP != 0
		if line.Rate {
			v.HasRate = true
			line.Qty = money.FormatQuantity(l.QuantityMilli)
			if l.Unit != "" {
				line.Qty += " " + l.Unit
			}
		}
		v.Lines = append(v.Lines, line)
	}
	return v, nil
}
