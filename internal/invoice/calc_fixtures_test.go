package invoice

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/money"
)

// calcFixtures are shared with the browser's live-totals code
// (internal/web/jstest/calc.test.cjs) so both compute the same figures.
type calcFixtures struct {
	Cases []struct {
		Name     string
		Exponent int
		Lines    []struct{ Kind, Qty, Price, Tax string }
		Discount struct{ Kind, Value string }
		Want     struct {
			LineAmounts []int64
			Subtotal    int64
			Discount    int64
			TaxGroups   [][2]int64
			Tax         int64
			Total       int64
		}
	}
}

func TestCalcFixtures(t *testing.T) {
	b, err := os.ReadFile("testdata/calc_fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f calcFixtures
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) < 10 {
		t.Fatalf("only %d cases loaded", len(f.Cases))
	}
	for _, c := range f.Cases {
		cur := money.Currency{Exponent: c.Exponent, Symbol: map[int]string{0: "¥", 2: "$"}[c.Exponent]}
		var lines []Line
		for _, l := range c.Lines {
			price, err := money.ParseAmount(l.Price, cur)
			if err != nil {
				t.Fatalf("%s: price %q: %v", c.Name, l.Price, err)
			}
			tax, err := money.ParsePercent(l.Tax)
			if err != nil {
				t.Fatalf("%s: tax: %v", c.Name, err)
			}
			if l.Kind == "fixed" {
				lines = append(lines, FixedLine(price, tax))
				continue
			}
			qty, err := money.ParseQuantity(l.Qty)
			if err != nil {
				t.Fatalf("%s: qty: %v", c.Name, err)
			}
			lines = append(lines, RateLine(qty, price, tax))
		}
		d := Discount{Kind: DiscountKind(c.Discount.Kind)}
		switch d.Kind {
		case PercentDiscount:
			d.Value, err = money.ParsePercent(c.Discount.Value)
		case FixedDiscount:
			var m money.Minor
			m, err = money.ParseAmount(c.Discount.Value, cur)
			d.Value = int64(m)
		}
		if err != nil {
			t.Fatalf("%s: discount: %v", c.Name, err)
		}

		got, err := Calculate(lines, d)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		amounts := []int64{}
		for _, a := range got.LineAmounts {
			amounts = append(amounts, int64(a))
		}
		groups := [][2]int64{}
		for _, g := range got.TaxGroups {
			groups = append(groups, [2]int64{g.RateBP, int64(g.Tax)})
		}
		w := c.Want
		if !reflect.DeepEqual(amounts, w.LineAmounts) || int64(got.Subtotal) != w.Subtotal || int64(got.Discount) != w.Discount ||
			!reflect.DeepEqual(groups, w.TaxGroups) || int64(got.Tax) != w.Tax || int64(got.Total) != w.Total {
			t.Errorf("%s:\n got lines %v sub %d disc %d groups %v tax %d total %d\nwant lines %v sub %d disc %d groups %v tax %d total %d",
				c.Name, amounts, got.Subtotal, got.Discount, groups, got.Tax, got.Total,
				w.LineAmounts, w.Subtotal, w.Discount, w.TaxGroups, w.Tax, w.Total)
		}
	}
}
