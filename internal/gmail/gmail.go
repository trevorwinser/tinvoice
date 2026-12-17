// Package gmail builds the Gmail compose URL for the send checklist and
// renders the email subject and body templates (design §6, PRD E1/E2).
package gmail

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"text/template"
)

// Default templates, seeded into settings by migration 0001 (PRD E1).
const (
	DefaultSubject = "Invoice {{.Number}} from {{.BusinessName}}"
	DefaultBody    = "Hi {{.ContactName}},\n\n" +
		"Please find attached invoice {{.Number}} for {{.Total}}, due {{.DueDate}}.\n\n" +
		"Thank you,\n{{.BusinessName}}"
)

// MaxURLLength is where the compose URL is refused (design §6). Browsers
// and Gmail handle more, but an invoice email is ~500 characters, so
// anything this long is almost certainly a mistake.
const MaxURLLength = 8000

// ErrTooLong means the compose URL would exceed MaxURLLength.
var ErrTooLong = errors.New("the email is too long to open in Gmail; shorten the body")

// Compose is what goes into the Gmail compose window.
type Compose struct {
	To, CC, BCC []string
	Subject     string
	Body        string
}

// URL returns the Gmail compose URL. Values are query-escaped by
// url.Values (spaces become '+'), which the M0 spike confirmed Gmail reads
// correctly, including '&', '#', '+', '%', newlines and non-ASCII text.
func (c Compose) URL() (string, error) {
	if len(c.To) == 0 {
		return "", errors.New("add at least one recipient")
	}
	v := url.Values{}
	v.Set("view", "cm")
	v.Set("fs", "1")
	v.Set("tf", "1")
	v.Set("to", strings.Join(c.To, ","))
	if len(c.CC) > 0 {
		v.Set("cc", strings.Join(c.CC, ","))
	}
	if len(c.BCC) > 0 {
		v.Set("bcc", strings.Join(c.BCC, ","))
	}
	v.Set("su", c.Subject)
	v.Set("body", c.Body)
	u := "https://mail.google.com/mail/?" + v.Encode()
	if len(u) > MaxURLLength {
		return "", ErrTooLong
	}
	return u, nil
}

// ParseRecipients reads addresses typed into a field, separated by commas,
// semicolons or new lines, and returns the bare addresses. "Sam
// <sam@example.com>" is accepted and reduced to the address. Duplicates are
// dropped (case-insensitively), keeping the first.
func ParseRecipients(s string) ([]string, error) {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' })
	var out []string
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		a, err := mail.ParseAddress(f)
		if err != nil || !strings.Contains(a.Address, ".") {
			return nil, fmt.Errorf("%q isn't a valid email address", f)
		}
		key := strings.ToLower(a.Address)
		if !seen[key] {
			seen[key] = true
			out = append(out, a.Address)
		}
	}
	return out, nil
}

// Data is what the templates can use. Amounts arrive formatted with the
// currency symbol and dates as YYYY-MM-DD (design §6).
type Data struct {
	Number       string
	PO           string // "" when the invoice has none
	Project      string // "" when the invoice has none
	ClientName   string
	ContactName  string
	Total        string
	Balance      string
	DueDate      string
	IssueDate    string
	BusinessName string
}

// Render executes the subject and body templates. Line breaks in the
// rendered subject become spaces, since a subject is one line.
func Render(subjectTmpl, bodyTmpl string, d Data) (subject, body string, err error) {
	subject, err = execute("subject", subjectTmpl, d)
	if err != nil {
		return "", "", err
	}
	body, err = execute("body", bodyTmpl, d)
	if err != nil {
		return "", "", err
	}
	subject = strings.Join(strings.Fields(subject), " ")
	return subject, body, nil
}

// Validate checks templates when they're saved in Settings: they must parse
// and run against sample data, so a typo such as {{.Totl}} is caught then
// rather than when sending.
func Validate(subjectTmpl, bodyTmpl string) error {
	_, _, err := Render(subjectTmpl, bodyTmpl, Sample)
	return err
}

// Sample is example data for template previews (the PRD E1 example).
var Sample = Data{
	Number:       "INV-2026-003",
	PO:           "PO-4471",
	Project:      "Menu redesign",
	ClientName:   "Harbor Cafe",
	ContactName:  "Sam",
	Total:        "$1,000.00",
	Balance:      "$1,000.00",
	DueDate:      "2026-03-31",
	IssueDate:    "2026-03-01",
	BusinessName: "Your Studio",
}

func execute(name, text string, d Data) (string, error) {
	t, err := template.New(name).Option("missingkey=error").Parse(text)
	if err != nil {
		return "", fmt.Errorf("%s template: %w", name, cleanErr(err))
	}
	var b strings.Builder
	if err := t.Execute(&b, d); err != nil {
		return "", fmt.Errorf("%s template: %w", name, cleanErr(err))
	}
	return b.String(), nil
}

// cleanErr trims text/template's prefix ("template: subject:1:12: ...") to
// the useful part, and names the available fields when one is unknown.
func cleanErr(err error) error {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && strings.HasPrefix(msg, "template: ") {
		msg = msg[i+2:]
	}
	if strings.Contains(msg, "can't evaluate field") {
		msg += " (available: .Number .PO .Project .ClientName .ContactName .Total .Balance .DueDate .IssueDate .BusinessName)"
	}
	return errors.New(msg)
}
