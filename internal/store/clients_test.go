package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSettingsRoundTrip(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	s, err := db.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.NumberFormat != "INV-{YYYY}-{SEQ:3}" || s.DefaultCurrency != "USD" || s.DefaultTermsDays != 30 ||
		s.DefaultLineKind != "rate" || s.DefaultUnit != "hrs" || !s.BCCSelf || s.LogoPath != "" {
		t.Errorf("defaults: %+v", s)
	}
	s.BusinessName = "Your Studio"
	s.BusinessAddress = "1 Main St\nToronto"
	s.LogoPath = "logo.png"
	s.DefaultTaxBP = 1300
	s.BCCSelf = false
	if err := db.UpdateSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetSettings(ctx)
	if err != nil || !reflect.DeepEqual(got, s) {
		t.Errorf("round trip:\n got %+v\nwant %+v (%v)", got, s, err)
	}
	got.LogoPath = ""
	if err := db.UpdateSettings(ctx, got); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.GetSettings(ctx); again.LogoPath != "" {
		t.Error("logo not cleared")
	}
	// The schema's CHECK constraints back up the form validation.
	bad := got
	bad.DefaultLineKind = "hourly"
	if err := db.UpdateSettings(ctx, bad); err == nil {
		t.Error("invalid line kind stored")
	}
}

func TestNextSeq(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	if n, err := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); err != nil || n != 1 {
		t.Fatalf("default: %d %v", n, err)
	}
	if err := db.SetNextSeq(ctx, SeqKey{Client: 0, Scope: 2026}, 15); err != nil {
		t.Fatal(err)
	}
	if err := db.SetNextSeq(ctx, SeqKey{Client: 0, Scope: 2026}, 20); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2026}); n != 20 {
		t.Errorf("got %d", n)
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: 0, Scope: 2027}); n != 1 {
		t.Errorf("other scope: %d", n)
	}
	if err := db.SetNextSeq(ctx, SeqKey{Client: 0, Scope: 2026}, 0); err == nil {
		t.Error("0 accepted")
	}
	if used, err := db.InvoiceNumberUsed(ctx, "INV-2026-001"); err != nil || used {
		t.Errorf("%v %v", used, err)
	}
}

func TestClientsCRUD(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	net15 := 15

	harbor, err := db.CreateClient(ctx, Client{
		Name: "Harbor Cafe", ContactName: "Sam", Emails: []string{"ap@harborcafe.example", "sam@harborcafe.example"},
		BillingAddress: "12 Pier Rd", Currency: "CAD", TermsDays: &net15,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if harbor.ID == 0 || harbor.Currency != "CAD" || *harbor.TermsDays != 15 || len(harbor.Emails) != 2 || !harbor.CreatedAt.Equal(now) {
		t.Errorf("created: %+v", harbor)
	}
	lake, _ := db.CreateClient(ctx, Client{Name: "lakeside Clinic", ContactName: "Dr. Patel"}, now)
	if lake.Emails == nil || len(lake.Emails) != 0 || lake.Currency != "" || lake.TermsDays != nil {
		t.Errorf("defaults: %+v", lake)
	}
	db.CreateClient(ctx, Client{Name: "100% Pure_Juice", Emails: []string{"hi@pure.example"}}, now)

	// Search by name, contact, email; case-insensitive; % and _ are literal.
	for q, want := range map[string][]string{
		"":       {"100% Pure_Juice", "Harbor Cafe", "lakeside Clinic"},
		"harbor": {"Harbor Cafe"},
		"PATEL":  {"lakeside Clinic"},
		"sam@":   {"Harbor Cafe"},
		"100%":   {"100% Pure_Juice"},
		"e_j":    {"100% Pure_Juice"},
		"%":      {"100% Pure_Juice"},
		"nobody": nil,
	} {
		list, err := db.ListClients(ctx, ClientFilter{Q: q})
		if err != nil {
			t.Fatal(err)
		}
		if got := names(list); !reflect.DeepEqual(got, want) {
			t.Errorf("q=%q: %v, want %v", q, got, want)
		}
	}

	// Edit: clear the overrides.
	later := now.Add(time.Hour)
	harbor.Name = "Harbour Cafe"
	harbor.Currency = ""
	harbor.TermsDays = nil
	if err := db.UpdateClient(ctx, harbor, later); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetClient(ctx, harbor.ID)
	if got.Name != "Harbour Cafe" || got.Currency != "" || got.TermsDays != nil || !got.UpdatedAt.Equal(later) || !got.CreatedAt.Equal(now) {
		t.Errorf("updated: %+v", got)
	}

	// Archive hides from the default list; restore brings it back.
	if err := db.SetClientArchived(ctx, harbor.ID, true, later); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.ListClients(ctx, ClientFilter{}); len(list) != 2 {
		t.Errorf("archived still listed: %v", names(list))
	}
	all, _ := db.ListClients(ctx, ClientFilter{IncludeArchived: true})
	if len(all) != 3 {
		t.Errorf("include archived: %v", names(all))
	}
	if got, _ := db.GetClient(ctx, harbor.ID); !got.Archived() {
		t.Error("not archived")
	}
	db.SetClientArchived(ctx, harbor.ID, false, later)
	if got, _ := db.GetClient(ctx, harbor.ID); got.Archived() {
		t.Error("not restored")
	}

	// Missing rows.
	if _, err := db.GetClient(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	if err := db.UpdateClient(ctx, Client{ID: 999, Name: "x"}, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("update: %v", err)
	}
	if err := db.SetClientArchived(ctx, 999, true, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("archive: %v", err)
	}
}

func names(cs []Client) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}
