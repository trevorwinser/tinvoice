// Package invoice is tinvoice's domain logic: totals, status and numbering.
// It does no I/O, so every rule here is covered by plain unit tests.
package invoice

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"github.com/trevorwinser/tinvoice/internal/money"
)

// LineKind is how a line is priced (PRD I1).
type LineKind string

const (
	Fixed LineKind = "fixed" // a flat amount: quantity 1 × the amount
	Rate  LineKind = "rate"  // quantity × unit price
)

// Line is one invoice line, as far as the arithmetic is concerned.
type Line struct {
	Kind          LineKind
	QuantityMilli int64       // thousandths; always 1000 for Fixed
	UnitPrice     money.Minor // for Fixed, the line amount
	TaxBP         int64       // basis points
}

// FixedLine and RateLine build lines the way the forms will.
func FixedLine(amount money.Minor, taxBP int64) Line {
	return Line{Kind: Fixed, QuantityMilli: 1000, UnitPrice: amount, TaxBP: taxBP}
}

func RateLine(quantityMilli int64, unitPrice money.Minor, taxBP int64) Line {
	return Line{Kind: Rate, QuantityMilli: quantityMilli, UnitPrice: unitPrice, TaxBP: taxBP}
}

// DiscountKind is how an invoice-level discount is given (PRD I3).
type DiscountKind string

const (
	NoDiscount      DiscountKind = "none"
	PercentDiscount DiscountKind = "percent" // Value in basis points
	FixedDiscount   DiscountKind = "fixed"   // Value in minor units
)

// Discount is an optional invoice-level discount.
type Discount struct {
	Kind  DiscountKind
	Value int64
}

// TaxGroup is the tax for all lines sharing one rate.
type TaxGroup struct {
	RateBP int64
	Base   money.Minor // the lines' amounts after their share of the discount
	Tax    money.Minor
}

// Totals is the result of Calculate.
type Totals struct {
	LineAmounts    []money.Minor // per line, in input order
	DiscountShares []money.Minor // each line's part of the discount
	Subtotal       money.Minor
	Discount       money.Minor
	TaxGroups      []TaxGroup // rates above 0%, ascending
	Tax            money.Minor
	Total          money.Minor
}

// Calculate computes an invoice's totals (design §5.1). Rounding happens
// only where noted, half away from zero:
//
//  1. each line: amount = round(quantity × unit price)
//  2. subtotal = Σ amounts
//  3. discount: percent → round(subtotal × rate); fixed → min(value, subtotal)
//  4. the discount is shared across lines in proportion to their amounts,
//     by largest remainder, so the shares add up to it exactly
//  5. per tax rate: tax = round((Σ amounts − Σ shares) × rate)
//  6. total = subtotal − discount + Σ taxes
func Calculate(lines []Line, d Discount) (Totals, error) {
	t := Totals{
		LineAmounts:    make([]money.Minor, len(lines)),
		DiscountShares: make([]money.Minor, len(lines)),
	}
	for i, l := range lines {
		if err := l.validate(); err != nil {
			return Totals{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		amt, err := money.MulDivRound(l.QuantityMilli, int64(l.UnitPrice), 1000)
		if err != nil {
			return Totals{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		t.LineAmounts[i] = money.Minor(amt)
		t.Subtotal += money.Minor(amt)
	}
	if abs(t.Subtotal) > money.MaxAbs {
		return Totals{}, money.ErrOverflow
	}

	disc, err := discountAmount(t.Subtotal, d)
	if err != nil {
		return Totals{}, err
	}
	t.Discount = disc
	shareDiscount(t.LineAmounts, t.Subtotal, disc, t.DiscountShares)

	bases := map[int64]money.Minor{}
	for i, l := range lines {
		bases[l.TaxBP] += t.LineAmounts[i] - t.DiscountShares[i]
	}
	rates := make([]int64, 0, len(bases))
	for r := range bases {
		if r > 0 {
			rates = append(rates, r)
		}
	}
	sort.Slice(rates, func(i, j int) bool { return rates[i] < rates[j] })
	for _, r := range rates {
		tax, err := money.MulDivRound(int64(bases[r]), r, 10000)
		if err != nil {
			return Totals{}, err
		}
		t.TaxGroups = append(t.TaxGroups, TaxGroup{RateBP: r, Base: bases[r], Tax: money.Minor(tax)})
		t.Tax += money.Minor(tax)
	}
	t.Total = t.Subtotal - t.Discount + t.Tax
	return t, nil
}

func (l Line) validate() error {
	switch l.Kind {
	case Fixed:
		if l.QuantityMilli != 1000 {
			return errors.New("a fixed-price line has quantity 1")
		}
	case Rate:
	default:
		return fmt.Errorf("unknown line kind %q", l.Kind)
	}
	if l.TaxBP < 0 || l.TaxBP > 10000 {
		return errors.New("tax rate must be between 0% and 100%")
	}
	if abs(l.UnitPrice) > money.MaxAbs || l.QuantityMilli > money.MaxQuantityMilli || -l.QuantityMilli > money.MaxQuantityMilli {
		return money.ErrOverflow
	}
	return nil
}

// discountAmount is step 3. A discount never exceeds the subtotal, and
// there's nothing to discount when the subtotal isn't positive.
func discountAmount(subtotal money.Minor, d Discount) (money.Minor, error) {
	switch d.Kind {
	case NoDiscount, "":
		return 0, nil
	case PercentDiscount:
		if d.Value < 0 || d.Value > 10000 {
			return 0, errors.New("discount must be between 0% and 100%")
		}
		if subtotal <= 0 {
			return 0, nil
		}
		v, err := money.MulDivRound(int64(subtotal), d.Value, 10000)
		return money.Minor(v), err
	case FixedDiscount:
		if d.Value < 0 {
			return 0, errors.New("discount can't be negative")
		}
		if subtotal <= 0 {
			return 0, nil
		}
		return min(money.Minor(d.Value), subtotal), nil
	default:
		return 0, fmt.Errorf("unknown discount kind %q", d.Kind)
	}
}

// shareDiscount is step 4: shares[i] ≈ amounts[i] × discount ÷ subtotal.
// Each exact share is floored, then the cents left over go one each to the
// lines with the largest remainders (earlier lines win ties), so Σ shares
// equals the discount exactly. Credit lines (negative amounts) get negative
// shares, i.e. every line is reduced by the same fraction.
func shareDiscount(amounts []money.Minor, subtotal, discount money.Minor, shares []money.Minor) {
	if discount == 0 || subtotal <= 0 {
		return
	}
	type rem struct {
		i int
		r *big.Int
	}
	sub := big.NewInt(int64(subtotal))
	rems := make([]rem, len(amounts))
	var allotted money.Minor
	for i, a := range amounts {
		num := new(big.Int).Mul(big.NewInt(int64(a)), big.NewInt(int64(discount)))
		q, r := new(big.Int).DivMod(num, sub, new(big.Int)) // Euclidean: 0 <= r < sub
		shares[i] = money.Minor(q.Int64())
		allotted += shares[i]
		rems[i] = rem{i, r}
	}
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].r.Cmp(rems[b].r) > 0 })
	for k := 0; allotted < discount; k++ {
		shares[rems[k%len(rems)].i]++
		allotted++
	}
}

func abs(m money.Minor) money.Minor {
	if m < 0 {
		return -m
	}
	return m
}
