package cli

import (
	"fmt"
	"strings"
)

// Overview lists the client commands, for `tinvoice help`.
const Overview = `Client commands (use your tinvoice server over its API):
  login            save your server's address and an API token
  logout           forget the saved token
  clients list     list clients
  projects list    list projects
  invoices list    list invoices, with filters
  invoices get     show one invoice: lines, totals and payments
  invoices pdf     download an invoice's PDF
  payments list    list payments
  import harvest   import past invoices from Harvest's CSV exports
  export           save a table as CSV (clients, invoices, …) or all as a zip
`

// Examples are a few commands to start from, for `tinvoice help`.
const Examples = `Examples:
  tinvoice login --url http://nas.local:8080
  tinvoice invoices list --status unpaid
  tinvoice invoices get ACME-2026-1
  tinvoice invoices pdf ACME-2026-1 -o acme.pdf
  tinvoice payments list --from 2026-01-01 --json
  tinvoice export all --from 2026-01-01 --to 2026-12-31
`

const commonFlags = `Flags every client command takes:
  --url URL      your server's address (else TINVOICE_URL, else the one
                 saved by login)
  --token TOKEN  an API token (else TINVOICE_API_TOKEN, else the one saved
                 by login)
  --json         print the API's JSON instead of a table
`

const refs = `CLIENT and PROJECT are an id, a code or a name, e.g. 3, ACME or "Acme Corp".
DATE is YYYY-MM-DD.
`

// topics is the help for each command, by "command" or "command sub".
var topics = map[string]string{
	"login": `Usage: tinvoice login [--url URL] [--token-stdin]

Saves your server's address and an API token so the other commands don't
need them. The token is checked with the server first; nothing is saved if
the server refuses it.

  1. In tinvoice, open Settings → API tokens and create a token.
  2. Run tinvoice login with your server's address: the one you open in
     the browser.
  3. Paste the token when asked and press Enter. What you paste isn't
     shown on screen.

Flags:
  --url URL       your server's address; asked for if you leave it out
  --token-stdin   read the token from standard input instead of asking,
                  for scripts

The address and token are saved in ~/.config/tinvoice/config.json (on
Windows, %USERPROFILE%\.config\tinvoice\config.json), readable only by you.

Examples:
  tinvoice login --url http://nas.local:8080
  tinvoice login --url https://invoices.example.com
  echo "$TOKEN" | tinvoice login --url http://nas.local:8080 --token-stdin
`,
	"logout": `Usage: tinvoice logout

Forgets the saved token. The token keeps working until you revoke it in
tinvoice under Settings → API tokens.

Example:
  tinvoice logout
`,
	"clients list": `Usage: tinvoice clients list [--archived] [--q TEXT]

Lists your clients: id, name, code, contact, email and default PO #.
Archived clients are left out unless you ask for them.

Flags:
  --archived   include archived clients
  --q TEXT     only clients whose name, contact or email contains TEXT

Examples:
  tinvoice clients list
  tinvoice clients list --q acme
  tinvoice clients list --archived --json
`,
	"projects list": `Usage: tinvoice projects list [--client CLIENT] [--archived]

Lists your projects: id, client, name, code and default PO #. Archived
projects are left out unless you ask for them.

Flags:
  --client CLIENT   only this client's projects
  --archived        include archived projects

Examples:
  tinvoice projects list
  tinvoice projects list --client ACME
`,
	"invoices list": `Usage: tinvoice invoices list [FLAGS]

Lists invoices: number, status, client, project, PO #, dates, total and
balance. Drafts have no number yet and show as "(draft #ID)".

Flags:
  --status STATUS   draft, finalized, sent, partially_paid, paid or void;
                    or unpaid (finalized, sent or partially paid, with
                    money owing) or overdue (sent, money owing and past
                    its due date)
  --client CLIENT   only this client's invoices
  --project PROJECT only this project's invoices
  --po TEXT         PO # contains TEXT
  --from DATE       issued on or after DATE
  --to DATE         issued on or before DATE
  --q TEXT          number, client, project or PO # contains TEXT
  --sort KEY        newest (the default), oldest, due, number, client or
                    amount

Examples:
  tinvoice invoices list --status unpaid
  tinvoice invoices list --client ACME --from 2026-01-01 --to 2026-03-31
  tinvoice invoices list --status overdue --sort due
  tinvoice invoices list --project WEB --json
`,
	"invoices get": `Usage: tinvoice invoices get NUMBER|ID

Shows one invoice: its details, lines, totals and payments. Give its
number (e.g. ACME-2026-1) or, for a draft, its id.

Examples:
  tinvoice invoices get ACME-2026-1
  tinvoice invoices get 12
  tinvoice invoices get ACME-2026-1 --json
`,
	"invoices pdf": `Usage: tinvoice invoices pdf NUMBER|ID [-o FILE]

Downloads a finalized invoice's PDF, exactly as it was issued. Drafts have
no PDF yet. Downloading doesn't mark the invoice as sent.

Flags:
  -o FILE   where to save it; - writes it to standard output. By default
            it's saved in the current folder under the invoice's file name.

Examples:
  tinvoice invoices pdf ACME-2026-1
  tinvoice invoices pdf ACME-2026-1 -o acme.pdf
  tinvoice invoices pdf ACME-2026-1 -o - > acme.pdf
`,
	"payments list": `Usage: tinvoice payments list [--from DATE] [--to DATE] [--client CLIENT]
       tinvoice payments list --invoice NUMBER|ID

Lists payments: date, invoice, client, amount, method and note.

Flags:
  --from DATE       paid on or after DATE
  --to DATE         paid on or before DATE
  --client CLIENT   only this client's payments
  --invoice NUMBER  only this invoice's payments (not with the flags above)

Examples:
  tinvoice payments list --from 2026-01-01
  tinvoice payments list --client ACME --json
  tinvoice payments list --invoice ACME-2026-1
`,
}

func init() {
	topics["import harvest"] = `Usage: tinvoice import harvest [--dry-run] FILE...

Imports past invoices from Harvest. In Harvest, export the invoice report
and the line item report as CSV (same dates and filters for both), then
give both files. The invoice report alone works too, but then each
invoice gets a single line for its subtotal.

Each invoice keeps its number, dates, PO #, subject (as its notes), lines
and payments, and is marked as sent and as imported from Harvest:

  - Clients are matched by name, or created, with a code from their
    invoice numbers (LF from LF-1) or their initials.
  - Projects come from the lines ("[AO] Alpha-Omega" is the project
    Alpha-Omega, code AO), matched by name within the client or created.
  - Harvest's report has the total paid and the last payment's date, so
    that's one payment on that date. An invoice closed in Harvest with
    money unpaid (e.g. transfer fees) gets a "Write-off" payment for the
    rest, so it shows as paid.
  - Invoices already in tinvoice, by number, are skipped: it's safe to
    run again. Your own numbering carries on unaffected.
  - Invoices with a discount, tax or credit note aren't imported yet;
    they're listed so you can add them by hand.

It needs a read-and-write token (Settings → API tokens). Try --dry-run
first: it shows what would happen and changes nothing.

Flags:
  --dry-run   show what would be imported, and change nothing

Examples:
  tinvoice import harvest --dry-run harvest_invoice_report.csv harvest_invoice_line_item_report.csv
  tinvoice import harvest harvest_invoice_report.csv harvest_invoice_line_item_report.csv
`
}

func init() {
	topics["export"] = `Usage: tinvoice export TABLE [--from DATE] [--to DATE] [-o FILE]

Saves one table as a CSV file, the same files as Settings → Export &
backup: for your accountant, or to move your data to another app. The
files open in Google Sheets or Excel; they refer to each other by name and
invoice number, not by id. Drafts are left out.

TABLE is one of:
  clients    every client, archived ones included
  projects   every project, with its client
  invoices   one row per invoice: totals, paid, balance, status
  lines      every line of those invoices (invoice_lines.csv)
  payments   one row per payment
  all        all five in one zip, with a README

--from and --to filter invoices and lines by issue date, and payments by
the date paid. They don't apply to clients and projects.

Flags:
  --from DATE   first date
  --to DATE     last date
  -o FILE       where to save it (default: the server's file name, e.g.
                invoices-2026-01-01-to-2026-03-31.csv; - for standard
                output)

Examples:
  tinvoice export invoices --from 2026-01-01 --to 2026-03-31
  tinvoice export all
  tinvoice export payments --from 2026-01-01 -o - > payments.csv
`
}

// groups lists each command's subcommands, in order.
var groups = map[string][]string{
	"clients":  {"clients list"},
	"projects": {"projects list"},
	"invoices": {"invoices list", "invoices get", "invoices pdf"},
	"payments": {"payments list"},
	"import":   {"import harvest"},
}

// Help returns the help for a client command ("invoices", "invoices
// list", …), and false when there's no such command.
func Help(topic string) (string, bool) {
	topic = strings.Join(strings.Fields(topic), " ")
	var parts []string
	if t, ok := topics[topic]; ok {
		parts = []string{t}
	} else if subs, ok := groups[topic]; ok {
		for _, s := range subs {
			parts = append(parts, topics[s])
		}
	} else {
		return "", false
	}
	if topic != "logout" {
		tail := commonFlags
		if topic != "login" {
			tail += "\n" + refs
		}
		parts = append(parts, tail)
	}
	return strings.Join(parts, "\n"), true
}

// wantsHelp reports whether args ask for help: -h, -help or --help before
// any "--".
func wantsHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// helpTopic is the topic for cmd and its arguments: "cmd sub" when sub is
// one of cmd's subcommands, else cmd.
func helpTopic(cmd string, args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if _, ok := topics[cmd+" "+a]; ok {
			return cmd + " " + a
		}
		break
	}
	return cmd
}

// helpHint points to a command's help.
func helpHint(topic string) string {
	if topic == "" {
		return `Run "tinvoice help" to see the commands.`
	}
	return fmt.Sprintf(`Run "tinvoice help %s" to see its flags and examples.`, topic)
}
