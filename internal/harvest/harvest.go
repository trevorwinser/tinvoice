// Package harvest reads Harvest's invoice exports (issue #21) and turns
// each invoice into a tinvoice import (api.InvoiceImport).
//
// Harvest has two invoice reports, both CSV:
//
//   - the invoice report, one row per invoice, with its totals: "Issue Date,
//     Last Payment Date, ID, PO Number, Client, Subject, Invoice Amount, Paid
//     Amount, Balance, Subtotal, Discount, Tax, Tax2, Currency, Currency
//     Symbol, Document Type, Client Address";
//   - the line item report, one row per invoice line: "Invoice ID, Client,
//     Project, Item Type, Item Description, Item Quantity, Item Unit Price,
//     Item Amount, Item Discount, Item Tax, Item Tax2, Currency, Invoice Type,
//     Issue Date".
//
// The invoice report is required; the line item report adds the lines and
// the projects. Columns are found by name, so their order doesn't matter.
// Amounts look like "18,900.0"; dates are YYYY-MM-DD; the invoice report's
// currency is "United States Dollar - USD".
package harvest

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// Source is the name given to imported invoices.
const Source = "harvest"

// maxDescription is tinvoice's limit on a line description.
const maxDescription = 500

// Columns each report must have.
var (
	reportCols = []string{"Issue Date", "Last Payment Date", "ID", "PO Number", "Client", "Subject",
		"Invoice Amount", "Paid Amount", "Balance", "Subtotal", "Discount", "Tax", "Tax2", "Currency"}
	lineCols = []string{"Invoice ID", "Client", "Project", "Item Description", "Item Quantity",
		"Item Unit Price", "Item Amount", "Currency"}
)

// Invoice is one invoice from the invoice report, with its lines.
type Invoice struct {
	Number        string
	Client        string
	ClientAddress string
	Subject       string
	PO            string
	IssueDate     date.Date
	LastPayment   date.Date // zero when nothing was paid
	Currency      money.Currency
	Amount        money.Minor // the total
	Paid          money.Minor
	Balance       money.Minor
	Subtotal      money.Minor
	Discount      money.Minor
	Tax, Tax2     money.Minor
	DocumentType  string
	Lines         []Line // nil without a line item report
	Err           error  // why it can't be imported, if it can't
	where         string // "file, row n", for messages
}

// Line is one line from the line item report.
type Line struct {
	Project     string // as Harvest shows it, e.g. "[AO] Alpha-Omega"
	Kind        string // Harvest's item type, e.g. "Service" or "Product"
	Description string
	Quantity    string // as written, e.g. "0.5"
	UnitPrice   money.Minor
	Amount      money.Minor
	Discount    string
	Tax, Tax2   string
	where       string
}

// File is one export to read.
type File struct {
	Name string
	R    io.Reader
}

// Data is what the files hold.
type Data struct {
	Invoices []Invoice // in issue date order
	HasLines bool      // a line item report was read
	Warnings []string  // about the files as a whole
}

// Read reads Harvest exports: an invoice report, and optionally a line
// item report. Problems with one invoice are kept on it (Invoice.Err) so
// the others can still be imported; an error means the files themselves
// can't be used.
func Read(files []File) (*Data, error) {
	d := &Data{}
	byNumber := map[string]int{}
	var lines [][]string
	var lineHead map[string]int
	var lineFile string
	reports := 0
	for _, f := range files {
		rows, head, err := readCSV(f)
		if err != nil {
			return nil, err
		}
		switch {
		case hasCols(head, reportCols):
			reports++
			for i, row := range rows {
				inv := parseInvoice(row, head, fmt.Sprintf("%s, row %d", f.Name, i+2))
				if inv.Number == "" {
					d.Warnings = append(d.Warnings, inv.where+": no invoice number (ID); skipped")
					continue
				}
				if j, dup := byNumber[inv.Number]; dup {
					d.Invoices[j].Err = fmt.Errorf("invoice %s appears more than once in the invoice report", inv.Number)
					continue
				}
				byNumber[inv.Number] = len(d.Invoices)
				d.Invoices = append(d.Invoices, inv)
			}
		case hasCols(head, lineCols):
			if lines != nil {
				return nil, fmt.Errorf("%s: give only one line item report (%s is one too)", f.Name, lineFile)
			}
			lines, lineHead, lineFile = rows, head, f.Name
			if lines == nil {
				lines = [][]string{}
			}
		default:
			return nil, fmt.Errorf("%s isn't a Harvest invoice report or line item report: its first row should name columns such as %q or %q",
				f.Name, strings.Join(reportCols[:4], ","), strings.Join(lineCols[:4], ","))
		}
	}
	if reports == 0 {
		return nil, errors.New("give the Harvest invoice report (one row per invoice); the line item report alone has no totals or payments")
	}
	if lines != nil {
		d.HasLines = true
		missing := map[string]bool{}
		for i, row := range lines {
			number := field(row, lineHead, "Invoice ID")
			j, ok := byNumber[number]
			if !ok {
				if !missing[number] {
					missing[number] = true
					d.Warnings = append(d.Warnings, fmt.Sprintf("%s: lines for invoice %q, which isn't in the invoice report; skipped", lineFile, number))
				}
				continue
			}
			inv := &d.Invoices[j]
			l, err := parseLine(row, lineHead, inv.Currency, fmt.Sprintf("%s, row %d", lineFile, i+2))
			if err != nil && inv.Err == nil {
				inv.Err = err
			}
			inv.Lines = append(inv.Lines, l)
		}
	}
	sort.SliceStable(d.Invoices, func(i, j int) bool { return d.Invoices[i].IssueDate.Before(d.Invoices[j].IssueDate) })
	return d, nil
}

// readCSV reads a whole CSV file, returning its rows after the header and
// the header's column positions.
func readCSV(f File) ([][]string, map[string]int, error) {
	r := csv.NewReader(f.R)
	r.FieldsPerRecord = -1
	all, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: not a readable CSV file: %w", f.Name, err)
	}
	if len(all) == 0 {
		return nil, nil, fmt.Errorf("%s is empty", f.Name)
	}
	head := map[string]int{}
	for i, h := range all[0] {
		h = strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
		if _, dup := head[h]; !dup {
			head[h] = i
		}
	}
	return all[1:], head, nil
}

func hasCols(head map[string]int, cols []string) bool {
	for _, c := range cols {
		if _, ok := head[c]; !ok {
			return false
		}
	}
	return true
}

func field(row []string, head map[string]int, col string) string {
	i, ok := head[col]
	if !ok || i >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[i])
}

// currency reads "United States Dollar - USD" or "USD".
func currency(s string) (money.Currency, error) {
	code := s
	if i := strings.LastIndex(s, "-"); i >= 0 {
		code = s[i+1:]
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	c, ok := money.Lookup(code)
	if !ok {
		return money.Currency{}, fmt.Errorf("currency %q isn't one tinvoice knows", s)
	}
	return c, nil
}

func parseInvoice(row []string, head map[string]int, where string) Invoice {
	get := func(col string) string { return field(row, head, col) }
	inv := Invoice{
		Number: get("ID"), Client: get("Client"), ClientAddress: strings.ReplaceAll(get("Client Address"), "\r\n", "\n"),
		Subject: strings.ReplaceAll(get("Subject"), "\r\n", "\n"), PO: get("PO Number"),
		DocumentType: get("Document Type"), where: where,
	}
	fail := func(err error) Invoice {
		if inv.Err == nil {
			inv.Err = fmt.Errorf("%s: %w", where, err)
		}
		return inv
	}
	var err error
	if inv.Client == "" {
		return fail(errors.New("no client"))
	}
	if inv.IssueDate, err = date.Parse(get("Issue Date")); err != nil {
		return fail(fmt.Errorf("issue date %q isn't a date", get("Issue Date")))
	}
	if s := get("Last Payment Date"); s != "" {
		if inv.LastPayment, err = date.Parse(s); err != nil {
			return fail(fmt.Errorf("last payment date %q isn't a date", s))
		}
	}
	if inv.Currency, err = currency(get("Currency")); err != nil {
		return fail(err)
	}
	for _, a := range []struct {
		col string
		dst *money.Minor
	}{{"Invoice Amount", &inv.Amount}, {"Paid Amount", &inv.Paid}, {"Balance", &inv.Balance}, {"Subtotal", &inv.Subtotal},
		{"Discount", &inv.Discount}, {"Tax", &inv.Tax}, {"Tax2", &inv.Tax2}} {
		if *a.dst, err = amount(get(a.col), inv.Currency); err != nil {
			return fail(fmt.Errorf("%s: %w", a.col, err))
		}
	}
	return inv
}

// amount reads "18,900.0", "-200.0" or "" (zero).
func amount(s string, c money.Currency) (money.Minor, error) {
	if s == "" {
		return 0, nil
	}
	return money.ParseAmount(s, c)
}

func parseLine(row []string, head map[string]int, cur money.Currency, where string) (Line, error) {
	get := func(col string) string { return field(row, head, col) }
	l := Line{
		Project: get("Project"), Kind: get("Item Type"),
		Description: strings.TrimSpace(strings.ReplaceAll(get("Item Description"), "\r\n", "\n")),
		Quantity:    get("Item Quantity"),
		Discount:    get("Item Discount"), Tax: get("Item Tax"), Tax2: get("Item Tax2"),
		where: where,
	}
	if c := get("Currency"); c != "" && cur.Code != "" && !strings.EqualFold(c, cur.Code) {
		return l, fmt.Errorf("%s: the line is in %s but the invoice is in %s", where, c, cur.Code)
	}
	var err error
	if l.UnitPrice, err = amount(get("Item Unit Price"), cur); err != nil {
		return l, fmt.Errorf("%s: unit price: %w", where, err)
	}
	if l.Amount, err = amount(get("Item Amount"), cur); err != nil {
		return l, fmt.Errorf("%s: amount: %w", where, err)
	}
	return l, nil
}

// ---------- projects and codes ----------

var projectCode = regexp.MustCompile(`^\[([^\]]+)\]\s*(.+)$`)

// Project splits Harvest's "[AO] Alpha-Omega" into the name "Alpha-Omega"
// and the code "AO". A code tinvoice can't use (2–10 letters or digits)
// is dropped; a project without one is just its name.
func Project(s string) (name, code string) {
	s = strings.TrimSpace(s)
	m := projectCode.FindStringSubmatch(s)
	if m == nil {
		return s, ""
	}
	code = strings.ToUpper(strings.TrimSpace(m[1]))
	if !validCode(code) {
		code = ""
	}
	return strings.TrimSpace(m[2]), code
}

func validCode(c string) bool {
	if n := len(c); n < 2 || n > 10 {
		return false
	}
	for _, r := range c {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Project is the invoice's project: the one its lines name most, or ""
// when they name none. Harvest puts projects on lines; tinvoice has one
// per invoice, so the second value lists the others, if any.
func (inv Invoice) Project() (project string, others []string) {
	count := map[string]int{}
	var order []string
	for _, l := range inv.Lines {
		if l.Project == "" {
			continue
		}
		if count[l.Project] == 0 {
			order = append(order, l.Project)
		}
		count[l.Project]++
	}
	for _, p := range order {
		if project == "" || count[p] > count[project] {
			project = p
		}
	}
	for _, p := range order {
		if p != project {
			others = append(others, p)
		}
	}
	return project, others
}

var numberPrefix = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-_ ]?[0-9]`)

// ClientCode suggests a code for a new client (or project): the prefix its invoice
// numbers share ("LF" from LF-1, LF-2), else its initials ("TIM" for Thin
// Ice Management), else the start of its name. taken reports codes in use;
// a digit is added until the code is free.
func ClientCode(name string, numbers []string, taken func(string) bool) string {
	code := ""
	for _, n := range numbers {
		m := numberPrefix.FindStringSubmatch(n)
		if m == nil {
			code = ""
			break
		}
		p := strings.ToUpper(m[1])
		if code != "" && p != code {
			code = ""
			break
		}
		code = p
	}
	if !validCode(code) {
		code = ""
		var initials, letters strings.Builder
		for _, w := range strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			r, _ := utf8.DecodeRuneInString(w)
			if r < utf8.RuneSelf {
				initials.WriteRune(unicode.ToUpper(r))
			}
			for _, r := range w {
				if r < utf8.RuneSelf && letters.Len() < 4 {
					letters.WriteRune(unicode.ToUpper(r))
				}
			}
		}
		switch {
		case validCode(initials.String()):
			code = initials.String()
		case validCode(letters.String()):
			code = letters.String()
		default:
			code = "CL"
		}
		if len(code) > 8 {
			code = code[:8]
		}
	}
	if !taken(code) {
		return code
	}
	base := code
	if len(base) > 8 {
		base = base[:8]
	}
	for i := 2; ; i++ {
		c := fmt.Sprintf("%s%d", base, i)
		if !taken(c) {
			return c
		}
	}
}

// ---------- to a tinvoice import ----------

// Status is what the invoice will be in tinvoice: "paid", "partially
// paid" or "sent".
func (inv Invoice) Status() string {
	switch {
	case inv.Amount > 0 && inv.Paid >= inv.Amount, inv.writtenOff():
		return "paid"
	case inv.Paid > 0:
		return "partially paid"
	default:
		return "sent"
	}
}

// writtenOff reports an invoice closed in Harvest with money unpaid:
// a balance of zero though less than the total was paid (e.g. bank fees
// taken from a transfer).
func (inv Invoice) writtenOff() bool {
	return inv.Balance == 0 && inv.Paid > 0 && inv.Paid < inv.Amount
}

// Import turns the invoice into a tinvoice import for client and project
// (as their names or codes, which must exist by the time it's sent), with
// notes on anything that didn't carry over exactly.
func (inv Invoice) Import(client, project string) (api.InvoiceImport, []string, error) {
	if inv.Err != nil {
		return api.InvoiceImport{}, nil, inv.Err
	}
	cur := inv.Currency
	plain := func(m money.Minor) string { return money.Plain(m, cur) }
	var notes []string
	switch {
	case inv.DocumentType != "" && !strings.HasPrefix(strings.ToLower(inv.DocumentType), "standard"):
		return api.InvoiceImport{}, nil, fmt.Errorf("it's a %s; only standard invoices can be imported", strings.ToLower(inv.DocumentType))
	case inv.Discount != 0 || inv.Tax != 0 || inv.Tax2 != 0:
		return api.InvoiceImport{}, nil, errors.New("it has a discount or tax, which the import doesn't handle yet; add it by hand")
	}
	for _, l := range inv.Lines {
		for _, v := range []string{l.Discount, l.Tax, l.Tax2} {
			if m, err := amount(v, cur); err != nil || m != 0 {
				return api.InvoiceImport{}, nil, fmt.Errorf("%s: the line has a discount or tax, which the import doesn't handle yet", l.where)
			}
		}
	}

	po := inv.PO
	subject := inv.Subject
	im := api.InvoiceImport{
		DraftInput: api.DraftInput{
			Client: client, Project: project, PONumber: &po, IssueDate: inv.IssueDate.String(),
			Notes: &subject, Lines: []api.LineInput{},
		},
		Number: inv.Number, Currency: cur.Code, Source: Source, ExpectedTotal: plain(inv.Amount),
	}

	// Lines: as they were, or one line for the subtotal without the line report.
	if inv.Lines == nil {
		desc := inv.Subject
		if desc == "" {
			desc = "Invoice " + inv.Number
		}
		im.Lines = append(im.Lines, api.LineInput{Description: firstLine(desc), Kind: "fixed", UnitPrice: plain(inv.Subtotal)})
		notes = append(notes, "no line items; imported as one line for the subtotal")
	}
	var sum money.Minor
	for _, l := range inv.Lines {
		sum += l.Amount
		desc := l.Description
		if desc == "" {
			desc = l.Kind
			if desc == "" {
				desc = "Item"
			}
		}
		if utf8.RuneCountInString(desc) > maxDescription {
			desc = string([]rune(desc)[:maxDescription-1]) + "…"
			notes = append(notes, fmt.Sprintf("a line description was cut to %d characters", maxDescription))
		}
		in := api.LineInput{Description: desc, Kind: "rate", Quantity: l.Quantity, UnitPrice: plain(l.UnitPrice)}
		if !rateMatches(l) {
			// Credits (negative amounts), and anything tinvoice would round
			// differently, keep Harvest's amount as a fixed line.
			in = api.LineInput{Description: desc, Kind: "fixed", UnitPrice: plain(l.Amount)}
		}
		im.Lines = append(im.Lines, in)
	}
	if inv.Lines != nil && sum != inv.Subtotal {
		return api.InvoiceImport{}, nil, fmt.Errorf("its lines add up to %s but its subtotal is %s; is the line item report from the same export?",
			plain(sum), plain(inv.Subtotal))
	}

	// Payments: Harvest's report has the total paid and the last payment's
	// date, so they come in as one payment on that date.
	paidOn := inv.LastPayment
	if paidOn.IsZero() {
		paidOn = inv.IssueDate
	}
	if inv.Paid > 0 {
		if inv.LastPayment.IsZero() {
			notes = append(notes, "no last payment date; the payment is dated the issue date")
		}
		im.Payments = append(im.Payments, api.PaymentInput{PaidOn: paidOn.String(), Amount: plain(inv.Paid),
			Note: "Imported from Harvest: the total received, dated the last payment."})
	}
	switch {
	case inv.writtenOff():
		left := inv.Amount - inv.Paid
		im.Payments = append(im.Payments, api.PaymentInput{PaidOn: paidOn.String(), Amount: plain(left), Method: "Write-off",
			Note: "Not received: the invoice was closed in Harvest with this unpaid (e.g. transfer fees)."})
		notes = append(notes, fmt.Sprintf("closed in Harvest with %s unpaid; recorded as a write-off payment", plain(left)))
	case inv.Paid > inv.Amount:
		notes = append(notes, fmt.Sprintf("overpaid by %s", plain(inv.Paid-inv.Amount)))
	case inv.Balance != inv.Amount-inv.Paid:
		notes = append(notes, fmt.Sprintf("Harvest's balance is %s, but the total less payments is %s", plain(inv.Balance), plain(inv.Amount-inv.Paid)))
	}
	if inv.Paid < 0 {
		return api.InvoiceImport{}, nil, errors.New("its paid amount is negative")
	}
	return im, notes, nil
}

// rateMatches reports whether quantity × unit price comes out to Harvest's
// amount when tinvoice works it out.
func rateMatches(l Line) bool {
	if l.Amount < 0 || l.UnitPrice < 0 {
		return false
	}
	q, err := money.ParseQuantity(l.Quantity)
	if err != nil || q <= 0 {
		return false
	}
	t, err := invoice.Calculate([]invoice.Line{{Kind: invoice.Rate, QuantityMilli: q, UnitPrice: l.UnitPrice}},
		invoice.Discount{Kind: invoice.NoDiscount})
	return err == nil && t.LineAmounts[0] == l.Amount
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimSpace(s)
}
