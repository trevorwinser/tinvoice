package invoice

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/date"
)

// NumberFormat is a parsed invoice number format such as
// "INV-{YYYY}-{SEQ:3}" (design §5.3). Tokens:
//
//	{YYYY} 4-digit year   {YY} 2-digit year   {MM} 2-digit month
//	{SEQ}  sequence       {SEQ:n} sequence zero-padded to n digits (1–9)
//	{CLIENT} the client's code; each client then has its own sequence
//	{PROJECT} the project's code; each of a client's projects then has its
//	         own sequence. It needs {CLIENT} too, since project codes are
//	         unique only within a client.
//
// Years come from the invoice's issue date. Everything else must be
// letters, digits, '-', '_' or '.', because the number is also the PDF's
// file name.
type NumberFormat struct {
	raw       string
	parts     []part
	yearly    bool
	perClient bool
	perProj   bool
	seqSeen   bool
}

type part struct {
	literal string
	token   string // "", "YYYY", "YY", "MM", "SEQ", "CLIENT", "PROJECT"
	pad     int
}

// MaxNumberFormatLength keeps numbers short enough for file names and PDFs.
const MaxNumberFormatLength = 40

// ParseNumberFormat checks and parses a format.
func ParseNumberFormat(s string) (NumberFormat, error) {
	f := NumberFormat{raw: s}
	if s == "" {
		return f, errors.New("enter a number format, e.g. INV-{YYYY}-{SEQ:3}")
	}
	if len(s) > MaxNumberFormatLength {
		return f, fmt.Errorf("keep it to %d characters or fewer", MaxNumberFormatLength)
	}
	rest := s
	for rest != "" {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			open = len(rest)
		}
		if lit := rest[:open]; lit != "" {
			if bad := strings.IndexFunc(lit, func(r rune) bool { return !literalOK(r) }); bad >= 0 {
				return f, fmt.Errorf("%q can't be used in a number; use letters, digits, '-', '_' or '.'", string([]rune(lit[bad:])[0]))
			}
			f.parts = append(f.parts, part{literal: lit})
		}
		rest = rest[open:]
		if rest == "" {
			break
		}
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return f, errors.New("a '{' has no matching '}'")
		}
		p, err := parseToken(rest[1:end])
		if err != nil {
			return f, err
		}
		switch p.token {
		case "YYYY", "YY":
			f.yearly = true
		case "CLIENT":
			if f.perClient {
				return f, errors.New("use {CLIENT} only once")
			}
			f.perClient = true
		case "PROJECT":
			if f.perProj {
				return f, errors.New("use {PROJECT} only once")
			}
			f.perProj = true
		case "SEQ":
			if f.seqSeen {
				return f, errors.New("use {SEQ} only once")
			}
			f.seqSeen = true
		}
		f.parts = append(f.parts, p)
		rest = rest[end+1:]
	}
	if !f.seqSeen {
		return f, errors.New("include {SEQ} (or {SEQ:3} etc.) so each invoice gets its own number")
	}
	if f.perProj && !f.perClient {
		return f, errors.New("{PROJECT} needs {CLIENT} too, e.g. {CLIENT}-{PROJECT}-{SEQ}, because project codes are unique only within a client")
	}
	return f, nil
}

func parseToken(tok string) (part, error) {
	switch tok {
	case "YYYY", "YY", "MM", "SEQ", "CLIENT", "PROJECT":
		return part{token: tok}, nil
	}
	if n, ok := strings.CutPrefix(tok, "SEQ:"); ok {
		pad, err := strconv.Atoi(n)
		if err != nil || pad < 1 || pad > 9 {
			return part{}, fmt.Errorf("{%s}: the padding must be a number from 1 to 9", tok)
		}
		return part{token: "SEQ", pad: pad}, nil
	}
	return part{}, fmt.Errorf("{%s} isn't a known token; use {CLIENT}, {PROJECT}, {YYYY}, {YY}, {MM}, {SEQ} or {SEQ:n}", tok)
}

func literalOK(r rune) bool {
	return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
}

// String is the format as written.
func (f NumberFormat) String() string { return f.raw }

// Yearly reports whether the sequence restarts every year (the format has
// {YYYY} or {YY}).
func (f NumberFormat) Yearly() bool { return f.yearly }

// PerClient reports whether numbers include the client's code ({CLIENT}),
// in which case each client has its own sequence.
func (f NumberFormat) PerClient() bool { return f.perClient }

// PerProject reports whether numbers include the project's code
// ({PROJECT}), in which case each project has its own sequence.
func (f NumberFormat) PerProject() bool { return f.perProj }

// Scope is the number_sequences key for an invoice issued on issue: its
// year when the format is yearly, otherwise 0 (one running sequence).
func (f NumberFormat) Scope(issue date.Date) int {
	if f.yearly {
		return issue.Year()
	}
	return 0
}

// Format renders the number for sequence value seq, issue date, and client
// and project codes (used only by {CLIENT} and {PROJECT}).
func (f NumberFormat) Format(seq int64, issue date.Date, clientCode, projectCode string) string {
	var b strings.Builder
	for _, p := range f.parts {
		switch p.token {
		case "":
			b.WriteString(p.literal)
		case "YYYY":
			fmt.Fprintf(&b, "%04d", issue.Year())
		case "YY":
			fmt.Fprintf(&b, "%02d", issue.Year()%100)
		case "MM":
			fmt.Fprintf(&b, "%02d", int(issue.Month()))
		case "SEQ":
			fmt.Fprintf(&b, "%0*d", p.pad, seq)
		case "CLIENT":
			b.WriteString(clientCode)
		case "PROJECT":
			b.WriteString(projectCode)
		}
	}
	return b.String()
}
