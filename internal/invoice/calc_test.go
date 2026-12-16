package invoice

import (
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/money"
)

func calc(t *testing.T, lines []Line, d Discount) Totals {
	t.Helper()
	tot, err := Calculate(lines, d)
	if err != nil {
		t.Fatal(err)
	}
	return tot
}

// PRD I1–I3 example, exactly as written there.
//
//	Website redesign (fixed)          13%  $4,000.00
//	Support 7.5 hrs × $120.00         13%    $900.00
//	Domain registration 2 × $12.50     0%     $25.00
//	Subtotal $4,925.00 · Discount (10%) −$492.50 · Tax 13% $573.30 · Total $5,005.80
func TestPRDExampleMixedLinesDiscountTwoRates(t *testing.T) {
	tot := calc(t, []Line{
		FixedLine(400000, 1300),
		RateLine(7500, 12000, 1300),
		RateLine(2000, 1250, 0),
	}, Discount{PercentDiscount, 1000})

	if !reflect.DeepEqual(tot.LineAmounts, []money.Minor{400000, 90000, 2500}) {
		t.Errorf("line amounts %v", tot.LineAmounts)
	}
	if tot.Subtotal != 492500 || tot.Discount != 49250 || tot.Tax != 57330 || tot.Total != 500580 {
		t.Errorf("subtotal %d discount %d tax %d total %d; want 492500 49250 57330 500580",
			tot.Subtotal, tot.Discount, tot.Tax, tot.Total)
	}
	// "The 13% lines total $4,900.00, their share of the discount is $490.00,
	// and 13% of the remaining $4,410.00 is $573.30. The 0% line has no tax
	// line printed."
	want := []TaxGroup{{RateBP: 1300, Base: 441000, Tax: 57330}}
	if !reflect.DeepEqual(tot.TaxGroups, want) {
		t.Errorf("tax groups %+v, want %+v", tot.TaxGroups, want)
	}
	if !reflect.DeepEqual(tot.DiscountShares, []money.Minor{40000, 9000, 250}) {
		t.Errorf("discount shares %v", tot.DiscountShares)
	}
}

// PRD I2 example: "2.125 hrs × $85.00 = $180.625, which becomes $180.63".
func TestPRDExampleRounding(t *testing.T) {
	tot := calc(t, []Line{RateLine(2125, 8500, 0)}, Discount{})
	if tot.LineAmounts[0] != 18063 || tot.Total != 18063 {
		t.Errorf("got %d, want 18063", tot.LineAmounts[0])
	}
}

// PRD P1/P2 example invoice: $1,000.00, no tax.
func TestPRDExampleSimpleInvoice(t *testing.T) {
	tot := calc(t, []Line{FixedLine(100000, 0)}, Discount{})
	if tot.Total != 100000 || tot.Tax != 0 || len(tot.TaxGroups) != 0 {
		t.Errorf("%+v", tot)
	}
}

func TestNoLines(t *testing.T) {
	tot := calc(t, nil, Discount{PercentDiscount, 1000})
	if tot.Subtotal != 0 || tot.Discount != 0 || tot.Total != 0 {
		t.Errorf("%+v", tot)
	}
}

func TestFullDiscount(t *testing.T) {
	tot := calc(t, []Line{FixedLine(100000, 1300), RateLine(3000, 3333, 500)}, Discount{PercentDiscount, 10000})
	if tot.Discount != tot.Subtotal || tot.Tax != 0 || tot.Total != 0 {
		t.Errorf("100%% discount: %+v", tot)
	}
}

func TestFixedDiscountCappedAtSubtotal(t *testing.T) {
	tot := calc(t, []Line{FixedLine(5000, 1300)}, Discount{FixedDiscount, 9999999})
	if tot.Discount != 5000 || tot.Total != 0 {
		t.Errorf("%+v", tot)
	}
}

// A fixed discount across two tax rates is shared by amount, and each
// group's tax is on its discounted base.
func TestFixedDiscountAcrossRates(t *testing.T) {
	// $300 at 13% and $100 at 5%, $100 off: shares $75 / $25.
	tot := calc(t, []Line{FixedLine(30000, 1300), FixedLine(10000, 500)}, Discount{FixedDiscount, 10000})
	want := []TaxGroup{{500, 7500, 375}, {1300, 22500, 2925}}
	if !reflect.DeepEqual(tot.TaxGroups, want) {
		t.Errorf("groups %+v, want %+v", tot.TaxGroups, want)
	}
	if tot.Total != 40000-10000+375+2925 {
		t.Errorf("total %d", tot.Total)
	}
}

// Three equal lines and a 1¢ remainder: the leftover cent goes to the first
// line (largest remainder, earliest wins ties), never lost or duplicated.
func TestDiscountRemainderCents(t *testing.T) {
	tot := calc(t, []Line{FixedLine(100, 0), FixedLine(100, 0), FixedLine(100, 0)}, Discount{FixedDiscount, 100})
	if !reflect.DeepEqual(tot.DiscountShares, []money.Minor{34, 33, 33}) {
		t.Errorf("shares %v", tot.DiscountShares)
	}
}

// A credit line (negative amount) reduces the subtotal; the discount
// shrinks it proportionally too.
func TestCreditLine(t *testing.T) {
	tot := calc(t, []Line{FixedLine(100000, 1300), FixedLine(-20000, 1300)}, Discount{PercentDiscount, 1000})
	if tot.Subtotal != 80000 || tot.Discount != 8000 {
		t.Fatalf("%+v", tot)
	}
	if !reflect.DeepEqual(tot.DiscountShares, []money.Minor{10000, -2000}) {
		t.Errorf("shares %v", tot.DiscountShares)
	}
	if tot.Tax != 9360 || tot.Total != 80000-8000+9360 { // 13% of 72000
		t.Errorf("tax %d total %d", tot.Tax, tot.Total)
	}
	// A negative subtotal gets no discount at all.
	neg := calc(t, []Line{FixedLine(-5000, 0)}, Discount{PercentDiscount, 1000})
	if neg.Discount != 0 || neg.Total != -5000 {
		t.Errorf("negative subtotal: %+v", neg)
	}
}

// Many small lines: each is rounded on its own, so the sum of rounded lines
// can differ from rounding the sum. The total must equal the visible lines.
func TestManySmallLines(t *testing.T) {
	var lines []Line
	for i := 0; i < 100; i++ {
		lines = append(lines, RateLine(333, 100, 1300)) // 0.333 × $1.00 = 33.3¢ → 33¢
	}
	tot := calc(t, lines, Discount{})
	if tot.Subtotal != 3300 {
		t.Errorf("subtotal %d, want 3300 (100 × 33¢)", tot.Subtotal)
	}
	if tot.Tax != 429 || tot.Total != 3729 { // 13% of 33.00 = 4.29
		t.Errorf("tax %d total %d", tot.Tax, tot.Total)
	}
}

func TestTaxGroupsSortedAndZeroOmitted(t *testing.T) {
	tot := calc(t, []Line{FixedLine(1000, 1300), FixedLine(1000, 0), FixedLine(1000, 500), FixedLine(1000, 1300)}, Discount{})
	if len(tot.TaxGroups) != 2 || tot.TaxGroups[0].RateBP != 500 || tot.TaxGroups[1].RateBP != 1300 || tot.TaxGroups[1].Base != 2000 {
		t.Errorf("%+v", tot.TaxGroups)
	}
}

func TestInvalidInput(t *testing.T) {
	bad := map[string]struct {
		lines []Line
		d     Discount
	}{
		"fixed with quantity 2": {[]Line{{Kind: Fixed, QuantityMilli: 2000, UnitPrice: 100}}, Discount{}},
		"unknown kind":          {[]Line{{Kind: "hourly", QuantityMilli: 1000}}, Discount{}},
		"tax over 100%":         {[]Line{FixedLine(100, 10001)}, Discount{}},
		"negative tax":          {[]Line{FixedLine(100, -1)}, Discount{}},
		"discount over 100%":    {[]Line{FixedLine(100, 0)}, Discount{PercentDiscount, 10001}},
		"negative discount":     {[]Line{FixedLine(100, 0)}, Discount{FixedDiscount, -5}},
		"unknown discount":      {[]Line{FixedLine(100, 0)}, Discount{"bogo", 1}},
		"huge price":            {[]Line{FixedLine(money.MaxAbs+1, 0)}, Discount{}},
	}
	for name, c := range bad {
		if _, err := Calculate(c.lines, c.d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Property: for random invoices, the shares sum to the discount, every
// share is within a cent of its exact proportion, and the total adds up.
func TestCalculateProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	rates := []int64{0, 500, 825, 1300, 1500}
	for n := 0; n < 2000; n++ {
		var lines []Line
		for i := 0; i < 1+rng.IntN(8); i++ {
			price := money.Minor(rng.Int64N(500000))
			if rng.IntN(10) == 0 {
				price = -price / 5 // occasional credit line
			}
			if rng.IntN(2) == 0 {
				lines = append(lines, FixedLine(price, rates[rng.IntN(len(rates))]))
			} else {
				lines = append(lines, RateLine(1+rng.Int64N(50000), price, rates[rng.IntN(len(rates))]))
			}
		}
		d := Discount{PercentDiscount, rng.Int64N(10001)}
		if rng.IntN(2) == 0 {
			d = Discount{FixedDiscount, rng.Int64N(1000000)}
		}
		tot, err := Calculate(lines, d)
		if err != nil {
			t.Fatal(err)
		}
		var sumShares, sumTax money.Minor
		for i, s := range tot.DiscountShares {
			sumShares += s
			if tot.Subtotal > 0 {
				// |share − amount×discount/subtotal| < 1
				exact := float64(tot.LineAmounts[i]) * float64(tot.Discount) / float64(tot.Subtotal)
				if diff := float64(s) - exact; diff <= -1 || diff >= 1 {
					t.Fatalf("share %d off its exact %f by %f", s, exact, diff)
				}
			}
		}
		for _, g := range tot.TaxGroups {
			sumTax += g.Tax
		}
		if sumShares != tot.Discount {
			t.Fatalf("shares sum %d ≠ discount %d", sumShares, tot.Discount)
		}
		if sumTax != tot.Tax || tot.Total != tot.Subtotal-tot.Discount+tot.Tax {
			t.Fatalf("totals don't add up: %+v", tot)
		}
		if tot.Discount < 0 || (tot.Subtotal > 0 && tot.Discount > tot.Subtotal) {
			t.Fatalf("discount %d out of range for subtotal %d", tot.Discount, tot.Subtotal)
		}
	}
}
