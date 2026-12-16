// Package date is a calendar date without a time or zone: issue dates, due
// dates and payment dates. It is stored and shown as YYYY-MM-DD (PRD §11.2).
package date

import (
	"fmt"
	"time"
)

// Date is a calendar day. The zero value is "no date".
type Date struct {
	t time.Time // midnight UTC; only Y/M/D are meaningful
}

const layout = "2006-01-02"

// New returns the date y-m-d. Out-of-range values normalise (Jan 32 → Feb 1).
func New(year int, month time.Month, day int) Date {
	return Date{time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// Parse reads a strict YYYY-MM-DD string.
func Parse(s string) (Date, error) {
	t, err := time.Parse(layout, s)
	if err != nil {
		return Date{}, fmt.Errorf("%q is not a date in YYYY-MM-DD form", s)
	}
	return Date{t}, nil
}

// Today is the current date in loc (the configured TZ decides when "today"
// starts, which matters for overdue status).
func Today(now time.Time, loc *time.Location) Date {
	y, m, d := now.In(loc).Date()
	return New(y, m, d)
}

func (d Date) String() string {
	if d.IsZero() {
		return ""
	}
	return d.t.Format(layout)
}

func (d Date) IsZero() bool                 { return d.t.IsZero() }
func (d Date) Year() int                    { return d.t.Year() }
func (d Date) Month() time.Month            { return d.t.Month() }
func (d Date) Day() int                     { return d.t.Day() }
func (d Date) AddDays(n int) Date           { return Date{d.t.AddDate(0, 0, n)} }
func (d Date) Before(o Date) bool           { return d.t.Before(o.t) }
func (d Date) After(o Date) bool            { return d.t.After(o.t) }
func (d Date) Equal(o Date) bool            { return d.t.Equal(o.t) }
func (d Date) Time() time.Time              { return d.t }
func (d Date) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// UnmarshalText accepts YYYY-MM-DD, or empty for the zero date.
func (d *Date) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		*d = Date{}
		return nil
	}
	p, err := Parse(string(b))
	if err != nil {
		return err
	}
	*d = p
	return nil
}
