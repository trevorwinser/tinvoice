package money

import (
	"errors"
	"math"
	"testing"
)

var usd, _ = Lookup("USD")
var jpy, _ = Lookup("JPY")

func TestMulDivRound(t *testing.T) {
	cases := []struct{ a, b, d, want int64 }{
		{2125, 8500, 1000, 18063}, // PRD: 2.125 h × $85.00 = $180.625 → $180.63
		{7500, 12000, 1000, 90000},
		{1500, 12000, 1000, 18000},
		{-2125, 8500, 1000, -18063}, // half away from zero, also when negative
		{1, 1, 2, 1},
		{-1, 1, 2, -1},
		{1, 1, 3, 0},
		{2, 1, 3, 1},
		{441000, 1300, 10000, 57330}, // PRD I1–I3 tax
		{1, 4999, 10000, 0},
		{1, 5000, 10000, 1},
	}
	for _, c := range cases {
		got, err := MulDivRound(c.a, c.b, c.d)
		if err != nil || got != c.want {
			t.Errorf("%d×%d÷%d = %d, %v; want %d", c.a, c.b, c.d, got, err, c.want)
		}
	}
	if _, err := MulDivRound(math.MaxInt64, math.MaxInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Errorf("overflow not detected: %v", err)
	}
	// A huge intermediate product that divides back to a normal amount is fine.
	if got, err := MulDivRound(1_000_000_000, 100_000_000_000, 1_000_000_000_000); err != nil || got != 100_000_000 {
		t.Errorf("big intermediate: %d, %v", got, err)
	}
}

func TestParseAmount(t *testing.T) {
	ok := map[string]Minor{
		"1234.5": 123450, "1,234.50": 123450, "$1,234.50": 123450, " 25 ": 2500,
		"-25": -2500, "-$25.00": -2500, "$-25": -2500, "0": 0, ".5": 50, "0.05": 5,
		"4000": 400000, "1,000,000.00": 100000000,
	}
	for in, want := range ok {
		if got, err := ParseAmount(in, usd); err != nil || got != want {
			t.Errorf("%q → %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "1.234", "1.2.3", "$", "1e5", "12 34", "--5", "."} {
		if got, err := ParseAmount(in, usd); err == nil {
			t.Errorf("%q parsed as %d", in, got)
		}
	}
	if got, err := ParseAmount("¥1,200", jpy); err != nil || got != 1200 {
		t.Errorf("JPY: %d, %v", got, err)
	}
	if _, err := ParseAmount("1200.5", jpy); err == nil {
		t.Error("JPY accepted decimals")
	}
	if _, err := ParseAmount("99999999999999999999", usd); !errors.Is(err, ErrOverflow) {
		t.Errorf("huge: %v", err)
	}
}

func TestFormat(t *testing.T) {
	cases := []struct {
		m    Minor
		c    Currency
		want string
	}{
		{500580, usd, "$5,005.80"}, // PRD I1–I3 total
		{100000, usd, "$1,000.00"},
		{5, usd, "$0.05"},
		{0, usd, "$0.00"},
		{-2500, usd, "-$25.00"},
		{100000000, usd, "$1,000,000.00"},
		{1200, jpy, "¥1,200"},
	}
	for _, c := range cases {
		if got := Format(c.m, c.c); got != c.want {
			t.Errorf("Format(%d, %s) = %q, want %q", c.m, c.c.Code, got, c.want)
		}
	}
	chf, _ := Lookup("chf")
	if got := Format(123450, chf); got != "CHF 1,234.50" {
		t.Errorf("CHF: %q", got)
	}
}

// CSV form: plain numbers that Google Sheets reads as numbers (PRD D3).
func TestPlain(t *testing.T) {
	for m, want := range map[Minor]string{500580: "5005.80", 49250: "492.50", 0: "0.00", 5: "0.05", -2500: "-25.00"} {
		if got := Plain(m, usd); got != want {
			t.Errorf("Plain(%d) = %q, want %q", m, got, want)
		}
	}
	if got := Plain(1200, jpy); got != "1200" {
		t.Errorf("JPY plain: %q", got)
	}
}

// Formatting and parsing are inverses.
func TestAmountRoundTrip(t *testing.T) {
	for _, m := range []Minor{0, 1, 99, 100, 123456789, -42, -100000} {
		for _, s := range []string{Format(m, usd), Plain(m, usd)} {
			if got, err := ParseAmount(s, usd); err != nil || got != m {
				t.Errorf("%d → %q → %d, %v", m, s, got, err)
			}
		}
	}
}

func TestQuantity(t *testing.T) {
	ok := map[string]int64{"7.5": 7500, "1": 1000, "0.125": 125, "1.333": 1333, "2": 2000, "-1": -1000, "1,000": 1000000}
	for in, want := range ok {
		if got, err := ParseQuantity(in); err != nil || got != want {
			t.Errorf("%q → %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1.2345", "x", "1000001"} {
		if _, err := ParseQuantity(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	for milli, want := range map[int64]string{7500: "7.5", 1000: "1", 125: "0.125", 1333: "1.333", 2000: "2", -1500: "-1.5", 1000000: "1,000"} {
		if got := FormatQuantity(milli); got != want {
			t.Errorf("FormatQuantity(%d) = %q, want %q", milli, got, want)
		}
	}
}

func TestPercent(t *testing.T) {
	ok := map[string]int64{"13": 1300, "13%": 1300, " 13.5 % ": 1350, "8.25": 825, "0": 0, "": 0, "100": 10000, "10": 1000}
	for in, want := range ok {
		if got, err := ParsePercent(in); err != nil || got != want {
			t.Errorf("%q → %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"100.01", "13.125", "-5", "abc"} {
		if _, err := ParsePercent(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	for bp, want := range map[int64]string{1300: "13%", 1350: "13.5%", 825: "8.25%", 0: "0%", 10000: "100%", 5: "0.05%"} {
		if got := FormatPercent(bp); got != want {
			t.Errorf("FormatPercent(%d) = %q, want %q", bp, got, want)
		}
	}
	if PercentInput(1350) != "13.5" {
		t.Error("PercentInput")
	}
}

func TestCurrencies(t *testing.T) {
	list := Currencies()
	for i := 1; i < len(list); i++ {
		if list[i-1].Code >= list[i].Code {
			t.Fatal("not sorted")
		}
	}
	if c, ok := Lookup(" cad "); !ok || c.Exponent != 2 {
		t.Error("CAD lookup")
	}
	if _, ok := Lookup("XXX"); ok {
		t.Error("unknown currency found")
	}
}
