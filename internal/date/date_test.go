package date

import (
	"testing"
	"time"
)

func TestParseAndString(t *testing.T) {
	d, err := Parse("2026-03-10")
	if err != nil || d.String() != "2026-03-10" || d.Year() != 2026 || d.Month() != time.March || d.Day() != 10 {
		t.Fatalf("got %v, %v", d, err)
	}
	for _, bad := range []string{"", "2026-3-10", "10/03/2026", "2026-02-30", "2026-13-01", "2026-03-10T00:00:00Z"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if (Date{}).String() != "" || !(Date{}).IsZero() {
		t.Error("zero date")
	}
}

// Due dates from the PRD examples: Net 30.
func TestAddDays(t *testing.T) {
	for issue, due := range map[string]string{
		"2026-03-01": "2026-03-31", // PRD P2
		"2026-03-10": "2026-04-09", // PRD I1–I3
		"2026-12-15": "2027-01-14", // year rollover
		"2028-02-01": "2028-03-02", // leap year
	} {
		if got := must(Parse(issue)).AddDays(30).String(); got != due {
			t.Errorf("%s + 30 = %s, want %s", issue, got, due)
		}
	}
}

func TestTodayUsesLocation(t *testing.T) {
	toronto, _ := time.LoadLocation("America/Toronto")
	now := time.Date(2026, 4, 1, 2, 30, 0, 0, time.UTC) // 22:30 on Mar 31 in Toronto
	if got := Today(now, toronto).String(); got != "2026-03-31" {
		t.Errorf("Toronto: %s", got)
	}
	if got := Today(now, time.UTC).String(); got != "2026-04-01" {
		t.Errorf("UTC: %s", got)
	}
}

func TestCompareAndText(t *testing.T) {
	a, b := must(Parse("2026-03-31")), must(Parse("2026-04-01"))
	if !a.Before(b) || !b.After(a) || a.Equal(b) || !a.Equal(New(2026, 3, 31)) {
		t.Error("comparisons")
	}
	var d Date
	if err := d.UnmarshalText([]byte("2026-03-31")); err != nil || !d.Equal(a) {
		t.Errorf("unmarshal: %v %v", d, err)
	}
	if err := d.UnmarshalText(nil); err != nil || !d.IsZero() {
		t.Error("empty text should give the zero date")
	}
}

func must(d Date, err error) Date {
	if err != nil {
		panic(err)
	}
	return d
}
