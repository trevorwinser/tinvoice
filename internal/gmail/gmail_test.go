package gmail

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// PRD E1 example: the default templates render exactly as written there.
func TestPRDExampleTemplate(t *testing.T) {
	subject, body, err := Render(DefaultSubject, DefaultBody, Sample)
	if err != nil {
		t.Fatal(err)
	}
	if subject != "Invoice INV-2026-003 from Your Studio" {
		t.Errorf("subject %q", subject)
	}
	want := "Hi Sam,\n\nPlease find attached invoice INV-2026-003 for $1,000.00, due 2026-03-31.\n\nThank you,\nYour Studio"
	if body != want {
		t.Errorf("body:\n%s\nwant:\n%s", body, want)
	}
}

func TestComposeURL(t *testing.T) {
	c := Compose{
		To:      []string{"ap@harborcafe.example", "sam@harborcafe.example"},
		BCC:     []string{"me@studio.example"},
		Subject: "Invoice INV-2026-003 from Your Studio & Co. #1 (1+1=2)",
		Body:    "Hi Zoë,\n\n€920 + 13% tax. Q&A: 100% sure? #yes\n— “Owner”",
	}
	raw, err := c.URL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "https://mail.google.com/mail/?") {
		t.Fatalf("url %q", raw)
	}
	u, _ := url.Parse(raw)
	q := u.Query()
	for k, want := range map[string]string{
		"view": "cm", "fs": "1", "tf": "1",
		"to":  "ap@harborcafe.example,sam@harborcafe.example",
		"bcc": "me@studio.example",
		"su":  c.Subject, "body": c.Body,
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if q.Has("cc") {
		t.Error("empty cc should be omitted")
	}
	// The raw URL never contains characters that would split the query, and
	// a literal '+' is escaped so Gmail doesn't read it as a space.
	for _, bad := range []string{" ", "\n", "#", "&Co", "1+1"} {
		if strings.Contains(raw, bad) {
			t.Errorf("raw URL contains unescaped %q", bad)
		}
	}
	if !strings.Contains(raw, "1%2B1") {
		t.Error("literal + not escaped as %2B")
	}
}

func TestComposeURLLimits(t *testing.T) {
	if _, err := (Compose{Subject: "x"}).URL(); err == nil {
		t.Error("no recipients accepted")
	}
	long := Compose{To: []string{"a@b.example"}, Body: strings.Repeat("é", 3000)} // 6 escaped bytes each
	if _, err := long.URL(); !errors.Is(err, ErrTooLong) {
		t.Errorf("got %v, want ErrTooLong", err)
	}
}

func TestParseRecipients(t *testing.T) {
	got, err := ParseRecipients(" ap@harborcafe.example, Sam <sam@harborcafe.example>;\nAP@harborcafe.example\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ap@harborcafe.example", "sam@harborcafe.example"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, err := ParseRecipients("  "); err != nil || len(got) != 0 {
		t.Errorf("blank: %v %v", got, err)
	}
	for _, bad := range []string{"not-an-email", "a@b", "a@b.example, oops"} {
		if _, err := ParseRecipients(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTemplateErrors(t *testing.T) {
	if err := Validate(DefaultSubject, DefaultBody); err != nil {
		t.Errorf("defaults invalid: %v", err)
	}
	err := Validate("Invoice {{.Numbr}}", DefaultBody)
	if err == nil || !strings.Contains(err.Error(), "subject template") || !strings.Contains(err.Error(), "available: .Number") {
		t.Errorf("unknown field: %v", err)
	}
	if err := Validate(DefaultSubject, "Hi {{.ContactName"); err == nil || !strings.Contains(err.Error(), "body template") {
		t.Errorf("unclosed action: %v", err)
	}
}

func TestSubjectIsOneLine(t *testing.T) {
	subject, _, err := Render("Invoice {{.Number}}\n  from\t{{.BusinessName}}  ", "x", Sample)
	if err != nil || subject != "Invoice INV-2026-003 from Your Studio" {
		t.Errorf("%q %v", subject, err)
	}
}
