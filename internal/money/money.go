// Package money is exact arithmetic for invoices (design §5.1): amounts are
// integer minor units of a currency (cents), quantities are thousandths, and
// rates are basis points (1300 = 13%). Nothing here uses floating point.
package money

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// Minor is an amount in a currency's minor unit (cents for USD).
type Minor int64

// MaxAbs bounds any single amount: 10^15 minor units is $10 trillion, far
// beyond any invoice, and keeps sums of many amounts well inside int64.
const MaxAbs Minor = 1_000_000_000_000_000

// ErrOverflow means a value is too large to be a real invoice amount.
var ErrOverflow = errors.New("amount is too large")

// Currency describes how a currency's amounts are written.
type Currency struct {
	Code     string // ISO 4217
	Name     string
	Exponent int    // digits after the decimal point
	Symbol   string // written before the amount
}

// The fixed list of supported currencies (design §5.1). Symbols ending in a
// space are codes used as prefixes where there's no unambiguous symbol.
var currencies = []Currency{
	{"AUD", "Australian dollar", 2, "$"},
	{"BRL", "Brazilian real", 2, "R$"},
	{"CAD", "Canadian dollar", 2, "$"},
	{"CHF", "Swiss franc", 2, "CHF "},
	{"DKK", "Danish krone", 2, "DKK "},
	{"EUR", "Euro", 2, "€"},
	{"GBP", "Pound sterling", 2, "£"},
	{"INR", "Indian rupee", 2, "₹"},
	{"JPY", "Japanese yen", 0, "¥"},
	{"MXN", "Mexican peso", 2, "$"},
	{"NOK", "Norwegian krone", 2, "NOK "},
	{"NZD", "New Zealand dollar", 2, "$"},
	{"SEK", "Swedish krona", 2, "SEK "},
	{"USD", "US dollar", 2, "$"},
}

var byCode = func() map[string]Currency {
	m := map[string]Currency{}
	for _, c := range currencies {
		m[c.Code] = c
	}
	return m
}()

// Lookup returns the currency with this ISO code.
func Lookup(code string) (Currency, bool) {
	c, ok := byCode[strings.ToUpper(strings.TrimSpace(code))]
	return c, ok
}

// Currencies lists the supported currencies, sorted by code.
func Currencies() []Currency {
	out := append([]Currency(nil), currencies...)
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// MulDivRound returns a×b÷d rounded half away from zero, the single rounding
// rule used everywhere (design §5.1). It works on big integers, so a large
// quantity times a large price can't silently overflow.
func MulDivRound(a, b, d int64) (int64, error) {
	if d == 0 {
		return 0, errors.New("division by zero")
	}
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	den := big.NewInt(d)
	neg := (num.Sign() < 0) != (den.Sign() < 0)
	num.Abs(num)
	den.Abs(den)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	// Round half up on the magnitude: 2r >= d.
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	if !q.IsInt64() || q.CmpAbs(big.NewInt(int64(MaxAbs))) > 0 {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// ---------- amounts ----------

// ParseAmount reads an amount typed by a person: "1234.5", "1,234.50",
// "$1,234.50", "-25". It rejects more decimal places than the currency has.
func ParseAmount(s string, c Currency) (Minor, error) {
	s = strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, strings.TrimSpace(s[1:])
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, strings.TrimSpace(c.Symbol)))
	if strings.HasPrefix(s, "-") && !neg { // "$-25"
		neg, s = true, strings.TrimSpace(s[1:])
	}
	n, err := parseFixed(s, c.Exponent, "amount")
	if err != nil {
		return 0, err
	}
	if neg {
		n = -n
	}
	return Minor(n), nil
}

// parseFixed reads an unsigned decimal with at most places fractional
// digits, ignoring thousands commas, as an integer scaled by 10^places.
func parseFixed(s string, places int, what string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("enter an %s", what)
	}
	intPart, frac, hasDot := strings.Cut(s, ".")
	intPart = strings.ReplaceAll(intPart, ",", "")
	if intPart == "" {
		intPart = "0"
	}
	if !allDigits(intPart) || (hasDot && !allDigits(frac)) || (hasDot && frac == "" && intPart == "0") {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	if len(frac) > places {
		if places == 0 {
			return 0, fmt.Errorf("%q: this %s can't have decimals", s, what)
		}
		return 0, fmt.Errorf("%q: use at most %d decimal places", s, places)
	}
	digits := intPart + frac + strings.Repeat("0", places-len(frac))
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0, nil
	}
	if len(digits) > 18 {
		return 0, ErrOverflow
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || Minor(n) > MaxAbs {
		return 0, ErrOverflow
	}
	return n, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Format writes an amount for people: "$1,234.50", "-$25.00", "¥1,200".
func Format(m Minor, c Currency) string {
	sign := ""
	if m < 0 {
		sign = "-"
	}
	return sign + c.Symbol + groupThousands(plain(abs(m), c.Exponent))
}

// Plain writes an amount for spreadsheets: "1234.50", "-25.00", no symbol
// or grouping, so Google Sheets reads it as a number (PRD D3).
func Plain(m Minor, c Currency) string {
	if m < 0 {
		return "-" + plain(-m, c.Exponent)
	}
	return plain(m, c.Exponent)
}

// Input writes an amount for an editable form field: like Plain.
func Input(m Minor, c Currency) string { return Plain(m, c) }

func plain(n Minor, exp int) string {
	s := strconv.FormatInt(int64(n), 10)
	if exp == 0 {
		return s
	}
	if len(s) <= exp {
		s = strings.Repeat("0", exp-len(s)+1) + s
	}
	return s[:len(s)-exp] + "." + s[len(s)-exp:]
}

func groupThousands(s string) string {
	intPart, frac, hasDot := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if hasDot {
		b.WriteString("." + frac)
	}
	return b.String()
}

func abs(m Minor) Minor {
	if m < 0 {
		return -m
	}
	return m
}

// ---------- quantities (thousandths) ----------

// MaxQuantityMilli bounds quantities to one million units.
const MaxQuantityMilli = 1_000_000_000

// ParseQuantity reads "7.5" as 7500 thousandths. Up to 3 decimals; may be
// negative (a credit line).
func ParseQuantity(s string) (int64, error) {
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = strings.TrimSpace(s[1:])
	}
	n, err := parseFixed(s, 3, "quantity")
	if err != nil {
		return 0, err
	}
	if n > MaxQuantityMilli {
		return 0, errors.New("quantity is too large")
	}
	if neg {
		n = -n
	}
	return n, nil
}

// FormatQuantity writes thousandths without trailing zeros: 7500 → "7.5",
// 1000 → "1", 1333 → "1.333".
func FormatQuantity(milli int64) string {
	sign := ""
	if milli < 0 {
		sign, milli = "-", -milli
	}
	s := plain(Minor(milli), 3)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return sign + groupThousands(s)
}

// ---------- rates (basis points) ----------

// ParsePercent reads a tax or discount rate: "13", "13.5", "13%" → 1300,
// 1350. Up to 2 decimals, 0–100%.
func ParsePercent(s string) (int64, error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	if s == "" {
		return 0, nil
	}
	n, err := parseFixed(s, 2, "rate")
	if err != nil {
		return 0, err
	}
	if n > 10000 {
		return 0, errors.New("a rate can't be more than 100%")
	}
	return n, nil
}

// FormatPercent writes basis points as a percentage: 1300 → "13%",
// 1350 → "13.5%", 825 → "8.25%".
func FormatPercent(bp int64) string {
	s := plain(Minor(bp), 2)
	return strings.TrimRight(strings.TrimRight(s, "0"), ".") + "%"
}

// PercentInput writes basis points for a form field, without the % sign.
func PercentInput(bp int64) string { return strings.TrimSuffix(FormatPercent(bp), "%") }
