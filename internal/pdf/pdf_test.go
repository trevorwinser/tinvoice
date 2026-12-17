package pdf

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
	"github.com/trevorwinser/tinvoice/internal/view"
)

func cad() money.Currency { c, _ := money.Lookup("CAD"); return c }

func sample(draft bool, lines ...view.Line) view.Invoice {
	v := view.Invoice{
		Draft: draft, Number: "INV-2026-007", IssueDate: "2026-12-01", DueDate: "2026-12-31", Currency: cad(),
		Business: store.Party{Name: "Acme Consulting", Address: "12 King St W\nToronto ON  M5H 1A1",
			Email: "billing@example.com", Phone: "+1 416 555 0100", TaxID: "123456789 RT0001"},
		Client: store.Party{Name: "Lakeside Clinic — Hélène Côté", Contact: "Accounts payable",
			Address: "400 Lakeshore Rd\nOakville ON  L6J 1H8"},
		PaymentInstructions: "E-transfer to billing@example.com\nor cheque payable to Acme Consulting.",
		Notes:               "Thank you for your business!",
		Terms:               "Net 30. 2% per month on overdue balances.",
		Footer:              "Acme Consulting · example.com",
		Lines:               lines,
	}
	if draft {
		v.Number = "DRAFT"
	}
	for _, l := range lines {
		v.HasRate = v.HasRate || l.Rate
		v.HasTax = v.HasTax || l.TaxBP != 0
		v.Subtotal += l.Amount
	}
	v.Discount = v.Subtotal / 10
	v.DiscountLabel = "Discount (10%)"
	tax := (v.Subtotal - v.Discount) * 13 / 100
	v.Taxes = []view.Tax{{Label: "Tax 13%", Amount: tax}}
	v.Total = v.Subtotal - v.Discount + tax
	return v
}

func rateLine(desc string, qty string, price, amount money.Minor) view.Line {
	return view.Line{Description: desc, Rate: true, Qty: qty, UnitPrice: price, TaxBP: 1300, Amount: amount}
}

func fixedLine(desc string, amount money.Minor) view.Line {
	return view.Line{Description: desc, UnitPrice: amount, TaxBP: 1300, Amount: amount}
}

func testLogo(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 400, 120))
	for x := range 400 {
		for y := range 120 {
			img.Set(x, y, color.RGBA{uint8(40 + x/4), 90, 160, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var pageRe = regexp.MustCompile(`/Type\s*/Page\b`)

func pages(b []byte) int { return len(pageRe.FindAll(b, -1)) }

// TestRender covers the design §14 smoke cases. Set TINVOICE_PDF_SAMPLES to
// a folder to keep the files for a visual check.
func TestRender(t *testing.T) {
	long := strings.Repeat("Migration of the patient booking system, including data cleanup and staff training. ", 4)
	many := make([]view.Line, 60)
	for i := range many {
		many[i] = rateLine(fmt.Sprintf("Support ticket #%d", 1000+i), "1.25 hrs", 12000, 15000)
	}
	many[7].Description = long
	cases := []struct {
		name  string
		v     view.Invoice
		logo  bool
		pages int
	}{
		{"hourly", sample(false,
			rateLine("Website maintenance — November", "7.5 hrs", 12000, 90000),
			rateLine("Emergency call-out (weekend)", "2 hrs", 18000, 36000),
			rateLine(long, "12.25 hrs", 9500, 116375)), true, 1},
		{"fixed", sample(false,
			fixedLine("Logo design package", 250000),
			fixedLine("Brand guidelines (PDF)", 80000)), false, 1},
		{"mixed-draft", sample(true,
			fixedLine("Discovery workshop", 150000),
			rateLine("Development", "32.5 hrs", 11000, 357500),
			rateLine("Hosting setup", "1 items", 25000, 25000)), true, 1},
		{"60-lines", sample(false, many...), false, 4},
		{"po-project", func() view.Invoice {
			v := sample(false, fixedLine("Security audit, phase 2", 1200000))
			v.PO, v.Project = "PO-2026-4471", "Alpha-Omega: open-source supply-chain security assessment, phase two"
			return v
		}(), true, 1},
		{"no-lines-unicode", func() view.Invoice {
			v := sample(true)
			v.Notes = "Merci — ça coûte 100 € « net ». Ελληνικά, Кириллица, 日本語, 🙂"
			return v
		}(), false, 1},
	}
	dir := os.Getenv("TINVOICE_PDF_SAMPLES")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var opts Options
			if c.logo {
				opts.Logo = testLogo(t)
			}
			b, err := Render(c.v, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(b, []byte("%PDF")) {
				t.Fatalf("not a PDF: %q", b[:min(len(b), 20)])
			}
			if n := pages(b); n != c.pages {
				t.Errorf("%d pages, want %d", n, c.pages)
			}
			if dir != "" {
				if err := os.WriteFile(filepath.Join(dir, c.name+".pdf"), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRenderBadLogo(t *testing.T) {
	if _, err := Render(sample(false, fixedLine("Fee", 100)), Options{Logo: []byte("not an image")}); err == nil {
		t.Error("a broken logo should be an error")
	}
}
