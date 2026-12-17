package invoice

import (
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/money"
)

func d(s string) date.Date {
	v, err := date.Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// Every row of the design §5.2 rules.
func TestStatusRules(t *testing.T) {
	cases := []struct {
		name string
		f    Facts
		want Status
	}{
		{"draft", Facts{}, StatusDraft},
		{"void wins over everything", Facts{Finalized: true, Sent: true, Voided: true, Total: 100, Paid: 100}, StatusVoid},
		{"finalized, unsent", Facts{Finalized: true, Total: 100}, StatusFinalized},
		{"sent, unpaid", Facts{Finalized: true, Sent: true, Total: 100}, StatusSent},
		{"sent, part paid", Facts{Finalized: true, Sent: true, Total: 100, Paid: 40}, StatusPartiallyPaid},
		{"sent, paid", Facts{Finalized: true, Sent: true, Total: 100, Paid: 100}, StatusPaid},
		{"overpaid", Facts{Finalized: true, Sent: true, Total: 100, Paid: 150}, StatusPaid},
		{"paid before sending", Facts{Finalized: true, Total: 100, Paid: 100}, StatusPaid},
		{"part paid before sending", Facts{Finalized: true, Total: 100, Paid: 40}, StatusFinalized},
		{"zero total stays sent", Facts{Finalized: true, Sent: true, Total: 0}, StatusSent},
	}
	for _, c := range cases {
		if got := c.f.Status(); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if StatusPartiallyPaid.Label() != "partially paid" || StatusSent.Label() != "sent" {
		t.Error("labels")
	}
}

// PRD P2 example: INV-2026-003, issued 2026-03-01, Net 30, due 2026-03-31,
// total $1,000.00. Each row is checked on its date.
func TestPRDExampleInvoiceLife(t *testing.T) {
	type row struct {
		on              string
		finalized, sent bool
		paid            money.Minor
		wantStatus      Status
		wantOverdue     bool
	}
	rows := []row{
		{"2026-02-27", false, false, 0, StatusDraft, false},          // draft created
		{"2026-03-01", true, false, 0, StatusFinalized, false},       // PDF downloaded → finalized
		{"2026-03-01", true, true, 0, StatusSent, false},             // sent confirmed
		{"2026-03-31", true, true, 0, StatusSent, false},             // due date: not overdue yet
		{"2026-04-01", true, true, 0, StatusSent, true},              // day after: overdue
		{"2026-04-05", true, true, 40000, StatusPartiallyPaid, true}, // $400 received
		{"2026-04-20", true, true, 100000, StatusPaid, false},        // $600 more: paid, badge gone
	}
	for _, r := range rows {
		f := Facts{Finalized: r.finalized, Sent: r.sent, Total: 100000, Paid: r.paid, Due: d("2026-03-31")}
		if got := f.Status(); got != r.wantStatus {
			t.Errorf("%s: status %s, want %s", r.on, got, r.wantStatus)
		}
		if got := f.Overdue(d(r.on)); got != r.wantOverdue {
			t.Errorf("%s: overdue %v, want %v", r.on, got, r.wantOverdue)
		}
	}
}

// PRD P1 example balances: $1,000 invoice; $400, then $600; delete the $600;
// record $650 instead → paid with $50.00 overpaid.
func TestPRDExamplePayments(t *testing.T) {
	f := Facts{Finalized: true, Sent: true, Total: 100000, Due: d("2026-03-31")}
	steps := []struct {
		paid    money.Minor
		balance money.Minor
		status  Status
	}{
		{40000, 60000, StatusPartiallyPaid},
		{100000, 0, StatusPaid},
		{40000, 60000, StatusPartiallyPaid},
		{105000, -5000, StatusPaid},
	}
	for _, s := range steps {
		f.Paid = s.paid
		if f.Balance() != s.balance || f.Status() != s.status {
			t.Errorf("paid %d: balance %d status %s; want %d %s", s.paid, f.Balance(), f.Status(), s.balance, s.status)
		}
	}
}

func TestOverdueNeedsBalanceAndSent(t *testing.T) {
	late := d("2027-01-01")
	for name, f := range map[string]Facts{
		"draft":       {Due: d("2026-01-01")},
		"finalized":   {Finalized: true, Total: 100, Due: d("2026-01-01")},
		"paid":        {Finalized: true, Sent: true, Total: 100, Paid: 100, Due: d("2026-01-01")},
		"void":        {Finalized: true, Sent: true, Voided: true, Total: 100, Due: d("2026-01-01")},
		"zero total":  {Finalized: true, Sent: true, Total: 0, Due: d("2026-01-01")},
		"not due yet": {Finalized: true, Sent: true, Total: 100, Due: d("2027-01-01")},
	} {
		if f.Overdue(late) {
			t.Errorf("%s: overdue", name)
		}
	}
}

func TestNumberFormatParse(t *testing.T) {
	for _, ok := range []string{"INV-{YYYY}-{SEQ:3}", "{SEQ}", "A{YY}{MM}.{SEQ:5}", "inv_{SEQ:1}", "{CLIENT}-{YYYY}-{SEQ:3}", "{CLIENT}-{PROJECT}-{SEQ}"} {
		if _, err := ParseNumberFormat(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "INV-{YYYY}", "INV-{SEQ}-{SEQ}", "INV {SEQ}", "INV/{SEQ}", "{SEQ:0}", "{SEQ:10}", "{SEQ:x}",
		"{YEAR}-{SEQ}", "INV-{SEQ", "{CLIENT}{CLIENT}-{SEQ}", "{PROJECT}-{SEQ}", "{CLIENT}{PROJECT}{PROJECT}-{SEQ}", "INV-}{SEQ}", "ÄNV-{SEQ}", "INV-{SEQ}-0123456789012345678901234567890",
	} {
		if _, err := ParseNumberFormat(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestNumberFormatRender(t *testing.T) {
	f, _ := ParseNumberFormat("INV-{YYYY}-{SEQ:3}")
	cases := []struct {
		seq   int64
		issue string
		want  string
	}{
		{1, "2026-01-12", "INV-2026-001"},
		{14, "2026-12-20", "INV-2026-014"},
		{1000, "2026-12-20", "INV-2026-1000"}, // padding is a minimum, not a limit
	}
	for _, c := range cases {
		if got := f.Format(c.seq, d(c.issue), "", ""); got != c.want {
			t.Errorf("Format(%d, %s) = %q, want %q", c.seq, c.issue, got, c.want)
		}
	}
	g, _ := ParseNumberFormat("{YY}{MM}-{SEQ}")
	if got := g.Format(7, d("2027-03-05"), "", ""); got != "2703-7" {
		t.Errorf("YY/MM: %q", got)
	}
}

// PRD I7 example, scope part: the sequence follows the issue-date year.
// (The full replay with drafts, voids and finalize order is a store test in
// M7, where numbers are assigned.)
func TestNumberScope(t *testing.T) {
	yearly, _ := ParseNumberFormat("INV-{YYYY}-{SEQ:3}")
	if !yearly.Yearly() || yearly.Scope(d("2026-12-30")) != 2026 || yearly.Scope(d("2027-01-05")) != 2027 {
		t.Error("yearly scope")
	}
	// Issued 2026-12-30 but finalized 2027-01-04: still a 2026 number.
	if got := yearly.Format(15, d("2026-12-30"), "", ""); got != "INV-2026-015" {
		t.Errorf("got %q", got)
	}
	perClient, _ := ParseNumberFormat("{CLIENT}-{YYYY}-{SEQ:3}")
	if !perClient.PerClient() || yearly.PerClient() {
		t.Error("PerClient")
	}
	if got := perClient.Format(1, d("2026-03-01"), "ACME", ""); got != "ACME-2026-001" {
		t.Errorf("client code: %q", got)
	}
	perProject, _ := ParseNumberFormat("{CLIENT}-{PROJECT}-{YYYY}-{SEQ}")
	if !perProject.PerProject() || !perProject.PerClient() || perClient.PerProject() {
		t.Error("PerProject")
	}
	if got := perProject.Format(4, d("2026-03-01"), "LF", "AO"); got != "LF-AO-2026-4" {
		t.Errorf("project code: %q", got)
	}
	if _, err := ParseNumberFormat("{PROJECT}-{SEQ}"); err == nil || !strings.Contains(err.Error(), "needs {CLIENT}") {
		t.Errorf("{PROJECT} alone: %v", err)
	}
	running, _ := ParseNumberFormat("INV-{MM}-{SEQ}")
	if running.Yearly() || running.Scope(d("2026-12-30")) != 0 {
		t.Error("a format without a year has one running sequence")
	}
}
