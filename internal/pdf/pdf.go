// Package pdf draws an invoice as a US Letter PDF (design §7). Render is a
// pure function of the view model: the same input gives the same page.
package pdf

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg" // logo formats (design §7)
	_ "image/png"
	"strings"
	"time"

	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"

	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
	"github.com/trevorwinser/tinvoice/internal/view"
)

// Options are inputs that aren't part of the invoice itself.
type Options struct {
	Logo []byte    // PNG or JPEG bytes; nil for no logo
	Time time.Time // the PDF's creation date; zero leaves it out
}

// Page geometry, in points (1/72 inch).
const (
	pageW    = 612.0 // US Letter
	pageH    = 792.0
	margin   = 54.0 // 0.75 in
	contentW = pageW - 2*margin
	footerY  = pageH - margin + 14 // page footer baseline area
	bottom   = pageH - margin      // content stops here
	logoMaxW = 60 / 25.4 * 72      // 60 mm × 25 mm box (design §7)
	logoMaxH = 25 / 25.4 * 72
)

type rgb struct{ r, g, b uint8 }

var (
	ink       = rgb{0x1F, 0x23, 0x28}
	muted     = rgb{0x6B, 0x72, 0x80}
	rule      = rgb{0xD0, 0xD7, 0xDE}
	shade     = rgb{0xF3, 0xF4, 0xF6}
	watermark = rgb{0xF5, 0xD7, 0xD7} // pale solid red; drawn under the content (design §2)
)

type doc struct {
	pdf  *gopdf.GoPdf
	v    view.Invoice
	y    float64
	cols []column
}

// Render draws v. A draft gets "DRAFT" as its number and a diagonal
// watermark on every page (PRD I5).
func Render(v view.Invoice, opts Options) ([]byte, error) {
	d := &doc{pdf: &gopdf.GoPdf{}, v: v}
	d.pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeLetter, Unit: gopdf.UnitPT})
	d.pdf.SetCompressLevel(6)
	if err := d.pdf.AddTTFFontData("regular", goregular.TTF); err != nil {
		return nil, err
	}
	if err := d.pdf.AddTTFFontData("bold", gobold.TTF); err != nil {
		return nil, err
	}
	title := "Invoice " + v.Number
	if v.Draft {
		title = "Draft invoice"
	}
	d.pdf.SetInfo(gopdf.PdfInfo{Title: title, Author: v.Business.Name, Creator: "tinvoice", CreationDate: opts.Time})

	d.newPage()
	if err := d.header(opts.Logo); err != nil {
		return nil, err
	}
	d.billTo()
	d.table()
	d.totals()
	d.section("Notes", v.Notes)
	d.section("Terms", v.Terms)
	d.section("Payment instructions", v.PaymentInstructions)
	d.footer()
	d.pageFooters()
	return d.pdf.GetBytesPdfReturnErr()
}

// ---------- drawing helpers ----------

func (d *doc) font(bold bool, size float64, c rgb) {
	family := "regular"
	if bold {
		family = "bold"
	}
	d.pdf.SetFont(family, "", size) // both fonts are registered in Render; this can't fail
	d.pdf.SetTextColor(c.r, c.g, c.b)
}

// cell draws one line of text with its top at y, aligned in a box of width w.
func (d *doc) cell(x, y, w float64, s string, align int) {
	d.pdf.SetXY(x, y)
	d.pdf.CellWithOption(&gopdf.Rect{W: w, H: 12}, d.clean(s), gopdf.CellOption{Align: align | gopdf.Top})
}

// clean replaces characters the font can't draw with "?", so nothing is
// dropped silently (Go fonts cover Latin, Greek and Cyrillic).
func (d *doc) clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if ok, err := d.pdf.IsCurrFontContainGlyph(r); err == nil && !ok {
			return '?'
		}
		return r
	}, s)
}

// fit shortens s with "…" until it's no wider than w in the current font,
// for one-line values such as a long project name.
func (d *doc) fit(s string, w float64) string {
	s = d.clean(s)
	if width, err := d.pdf.MeasureTextWidth(s); err != nil || width <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 1 {
		r = r[:len(r)-1]
		t := strings.TrimRight(string(r), " ") + "…"
		if width, err := d.pdf.MeasureTextWidth(t); err == nil && width <= w {
			return t
		}
	}
	return s
}

// wrap splits s into lines no wider than w in the current font, keeping its
// own line breaks.
func (d *doc) wrap(s string, w float64) []string {
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		para = strings.TrimRight(d.clean(para), " ")
		if para == "" {
			out = append(out, "")
			continue
		}
		lines, err := d.pdf.SplitTextWithWordWrap(para, w)
		if err != nil || len(lines) == 0 {
			lines = []string{para}
		}
		out = append(out, lines...)
	}
	return out
}

func (d *doc) hline(y float64, c rgb, width float64) {
	d.pdf.SetStrokeColor(c.r, c.g, c.b)
	d.pdf.SetLineWidth(width)
	d.pdf.Line(margin, y, pageW-margin, y)
}

func (d *doc) fill(x, y, w, h float64, c rgb) {
	d.pdf.SetFillColor(c.r, c.g, c.b)
	d.pdf.RectFromUpperLeftWithStyle(x, y, w, h, "F")
}

// newPage starts a page; on a draft the watermark goes down first, so the
// content sits on top of it.
func (d *doc) newPage() {
	d.pdf.AddPage()
	d.y = margin
	if !d.v.Draft {
		return
	}
	d.font(true, 150, watermark)
	const text = "DRAFT"
	w, _ := d.pdf.MeasureTextWidth(text)
	cx, cy := pageW/2, pageH/2
	d.pdf.Rotate(45, cx, cy)
	d.pdf.SetXY(cx-w/2, cy-75)
	d.pdf.Cell(nil, text)
	d.pdf.RotateReset()
}

// need starts a new page if h more points won't fit, reporting whether it did.
func (d *doc) need(h float64) bool {
	if d.y+h <= bottom {
		return false
	}
	d.newPage()
	return true
}

// ---------- blocks ----------

func (d *doc) header(logo []byte) error {
	v := d.v
	left := d.y
	if len(logo) > 0 {
		h, err := d.logo(logo)
		if err != nil {
			return err
		}
		left += h + 10
	}
	const leftW = 300.0
	d.font(true, 12, ink)
	d.cell(margin, left, leftW, v.Business.Name, gopdf.Left)
	left += 16
	d.font(false, 9.5, muted)
	for _, l := range d.partyLines(v.Business, leftW) {
		d.cell(margin, left, leftW, l, gopdf.Left)
		left += 12.5
	}

	right := d.y
	d.font(true, 24, ink)
	d.cell(margin, right, contentW, "INVOICE", gopdf.Right)
	right += 34
	const metaW = 200.0
	x := pageW - margin - metaW
	meta := [][2]string{{"Invoice no.", v.Number}}
	if v.PO != "" {
		meta = append(meta, [2]string{"PO #", v.PO})
	}
	if v.Project != "" {
		meta = append(meta, [2]string{"Project", v.Project})
	}
	meta = append(meta, [2]string{"Issue date", v.IssueDate}, [2]string{"Due date", v.DueDate})
	for _, m := range meta {
		d.font(false, 9.5, muted)
		d.cell(x, right, metaW, m[0], gopdf.Left)
		d.font(true, 9.5, ink)
		d.cell(x, right, metaW, d.fit(m[1], metaW-70), gopdf.Right)
		right += 14
	}
	d.y = max(left, right) + 22
	return nil
}

// logo draws the logo at the top left, fitted into its box without being
// enlarged, and returns its height.
func (d *doc) logo(b []byte) (float64, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return 0, fmt.Errorf("logo: %w", err)
	}
	w, h := float64(cfg.Width), float64(cfg.Height)
	scale := min(logoMaxW/w, logoMaxH/h, 1)
	w, h = w*scale, h*scale
	holder, err := gopdf.ImageHolderByBytes(b)
	if err != nil {
		return 0, fmt.Errorf("logo: %w", err)
	}
	if err := d.pdf.ImageByHolder(holder, margin, d.y, &gopdf.Rect{W: w, H: h}); err != nil {
		return 0, fmt.Errorf("logo: %w", err)
	}
	return h, nil
}

// partyLines are the lines under a business or client name: contact,
// address, email, phone and tax ID, each when present.
func (d *doc) partyLines(p store.Party, w float64) []string {
	var out []string
	if p.Contact != "" {
		out = append(out, d.wrap(p.Contact, w)...)
	}
	if a := strings.TrimSpace(p.Address); a != "" {
		out = append(out, d.wrap(a, w)...)
	}
	for _, s := range []string{p.Email, p.Phone} {
		if s != "" {
			out = append(out, d.wrap(s, w)...)
		}
	}
	if p.TaxID != "" {
		out = append(out, d.wrap("Tax ID: "+p.TaxID, w)...)
	}
	return out
}

func (d *doc) billTo() {
	v := d.v
	top := d.y
	const leftW = 300.0
	d.font(true, 8.5, muted)
	d.cell(margin, d.y, leftW, "BILL TO", gopdf.Left)
	d.y += 14
	d.font(true, 11, ink)
	for _, l := range d.wrap(v.Client.Name, leftW) {
		d.cell(margin, d.y, leftW, l, gopdf.Left)
		d.y += 14
	}
	d.font(false, 9.5, ink)
	for _, l := range d.partyLines(v.Client, leftW) {
		d.cell(margin, d.y, leftW, l, gopdf.Left)
		d.y += 12.5
	}

	// Amount due box on the right.
	const boxW, boxH = 200.0, 64.0
	x := pageW - margin - boxW
	d.fill(x, top, boxW, boxH, shade)
	d.font(true, 8.5, muted)
	d.cell(x+12, top+10, boxW-24, "AMOUNT DUE ("+v.Currency.Code+")", gopdf.Left)
	d.font(true, 18, ink)
	d.cell(x+12, top+24, boxW-24, money.Format(v.Total, v.Currency), gopdf.Left)
	d.font(false, 9, muted)
	d.cell(x+12, top+46, boxW-24, "Due "+v.DueDate, gopdf.Left)
	d.y = max(d.y, top+boxH) + 24
}

// ---------- line table ----------

type column struct {
	title string
	w     float64
	align int
	value func(view.Line) string
}

func (d *doc) columns() []column {
	v := d.v
	cur := v.Currency
	cols := []column{{title: "Description", align: gopdf.Left}}
	if v.HasRate {
		cols = append(cols,
			column{"Qty", 70, gopdf.Right, func(l view.Line) string { return l.Qty }},
			column{"Rate", 84, gopdf.Right, func(l view.Line) string {
				if !l.Rate {
					return ""
				}
				return money.Format(l.UnitPrice, cur)
			}})
	}
	if v.HasTax {
		cols = append(cols, column{"Tax", 50, gopdf.Right, func(l view.Line) string { return money.FormatPercent(l.TaxBP) }})
	}
	cols = append(cols, column{"Amount", 92, gopdf.Right, func(l view.Line) string { return money.Format(l.Amount, cur) }})
	used := 0.0
	for _, c := range cols[1:] {
		used += c.w
	}
	cols[0].w = contentW - used
	return cols
}

const pad = 6.0

func (d *doc) tableHeader() {
	d.fill(margin, d.y, contentW, 22, shade)
	d.font(true, 8.5, muted)
	x := margin
	for _, c := range d.cols {
		d.cell(x+pad, d.y+7, c.w-2*pad, strings.ToUpper(c.title), c.align)
		x += c.w
	}
	d.y += 22
}

func (d *doc) table() {
	d.cols = d.columns()
	d.need(22 + 30)
	d.tableHeader()
	const lineH = 13.0
	for _, l := range d.v.Lines {
		d.font(false, 10, ink)
		desc := d.wrap(l.Description, d.cols[0].w-2*pad)
		h := float64(len(desc))*lineH + 2*pad
		if d.need(h) {
			d.tableHeader() // the table continues with its header repeated
			d.font(false, 10, ink)
		}
		for i, s := range desc {
			d.cell(margin+pad, d.y+pad+float64(i)*lineH, d.cols[0].w-2*pad, s, gopdf.Left)
		}
		x := margin + d.cols[0].w
		for _, c := range d.cols[1:] {
			d.cell(x+pad, d.y+pad, c.w-2*pad, c.value(l), c.align)
			x += c.w
		}
		d.y += h
		d.hline(d.y, rule, 0.5)
	}
	if len(d.v.Lines) == 0 {
		d.font(false, 10, muted)
		d.cell(margin+pad, d.y+pad, contentW, "No lines yet.", gopdf.Left)
		d.y += 13 + 2*pad
	}
}

// ---------- totals and text ----------

func (d *doc) totals() {
	v := d.v
	cur := v.Currency
	type row struct{ label, value string }
	rows := []row{{"Subtotal", money.Format(v.Subtotal, cur)}}
	if v.Discount != 0 {
		rows = append(rows, row{v.DiscountLabel, "−" + money.Format(v.Discount, cur)})
	}
	for _, t := range v.Taxes {
		rows = append(rows, row{t.Label, money.Format(t.Amount, cur)})
	}
	const w, rowH = 240.0, 16.0
	d.y += 10
	d.need(float64(len(rows))*rowH + 30) // keep the totals together
	x := pageW - margin - w
	for _, r := range rows {
		d.font(false, 10, muted)
		d.cell(x, d.y, w/2, r.label, gopdf.Left)
		d.font(false, 10, ink)
		d.cell(x+w/2, d.y, w/2-pad, r.value, gopdf.Right)
		d.y += rowH
	}
	d.pdf.SetStrokeColor(ink.r, ink.g, ink.b)
	d.pdf.SetLineWidth(0.8)
	d.pdf.Line(x, d.y+2, pageW-margin, d.y+2)
	d.y += 8
	d.font(true, 12, ink)
	d.cell(x, d.y, w/2, "Total ("+cur.Code+")", gopdf.Left)
	d.cell(x+w/2, d.y, w/2-pad, money.Format(v.Total, cur), gopdf.Right)
	d.y += 30
}

// section draws a titled block of free text, continuing onto new pages as
// needed. Empty text draws nothing.
func (d *doc) section(title, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	d.font(false, 10, ink)
	lines := d.wrap(strings.TrimSpace(text), contentW)
	d.need(14 + 13*float64(min(len(lines), 3))) // don't strand the title at the foot of a page
	d.font(true, 8.5, muted)
	d.cell(margin, d.y, contentW, strings.ToUpper(title), gopdf.Left)
	d.y += 14
	d.font(false, 10, ink)
	for _, l := range lines {
		if d.need(13) {
			d.font(false, 10, ink)
		}
		d.cell(margin, d.y, contentW, l, gopdf.Left)
		d.y += 13
	}
	d.y += 14
}

// footer draws the settings footer at the foot of the last page, starting
// a page only if the content reaches down that far.
func (d *doc) footer() {
	text := strings.TrimSpace(d.v.Footer)
	if text == "" {
		return
	}
	const lineH = 12.0
	d.font(false, 8.5, muted)
	lines := d.wrap(text, contentW)
	h := float64(len(lines)) * lineH
	if d.y+h > bottom {
		d.newPage()
		d.font(false, 8.5, muted)
	}
	y := bottom - h
	for _, l := range lines {
		d.cell(margin, y, contentW, l, gopdf.Center)
		y += lineH
	}
}

// pageFooters numbers the pages once their count is known.
func (d *doc) pageFooters() {
	n := d.pdf.GetNumberOfPages()
	if n < 2 {
		return
	}
	for i := 1; i <= n; i++ {
		if err := d.pdf.SetPage(i); err != nil {
			return
		}
		d.font(false, 8.5, muted)
		d.cell(margin, footerY, contentW/2, d.v.Number, gopdf.Left)
		d.cell(margin+contentW/2, footerY, contentW/2, fmt.Sprintf("Page %d of %d", i, n), gopdf.Right)
	}
}
