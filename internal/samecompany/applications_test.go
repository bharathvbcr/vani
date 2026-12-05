package samecompany

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestApplicationsGathersEveryApplicationAtTheCompany(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	ago := func(d int) time.Time { return now.Add(-time.Duration(d) * 24 * time.Hour) }
	rec := func(k, co, title string) ledger.Record {
		return ledger.Record{Key: posting.Key(k), FirstSeen: ago(400), Posting: posting.Posting{Key: posting.Key(k), Company: co, Title: title}}
	}
	recs := []ledger.Record{
		rec("gh:acme:1", "Acme", "Backend Engineer"),
		rec("ab:acme:2", "ACME, Inc.", "Data Engineer"),        // another board, one company by name
		rec("lv:acmeco:3", "Acme Corp Careers", "ML Engineer"), // one company by the watchlist domain
		rec("gh:acme:4", "Acme", "Platform Engineer"),
		rec("gh:zen:1", "Zenith", "Backend Engineer"),
		rec("gh:none:1", "", "No Company"),
	}
	m := map[posting.Key]marks.Entry{
		"gh:acme:1":   {Mark: marks.Applied, MarkedAt: ago(300)},
		"ab:acme:2":   {Mark: marks.Applied, MarkedAt: ago(10)},
		"lv:acmeco:3": {Mark: marks.Applied, MarkedAt: ago(10)},
		"gh:acme:4":   {Mark: marks.Saved, MarkedAt: ago(1)},
		"gh:zen:1":    {Mark: marks.Applied, MarkedAt: ago(1)},
		"gh:none:1":   {Mark: marks.Applied, MarkedAt: ago(1)},
	}
	co := NewCompanies([]sources.Board{{ATS: posting.Greenhouse, Token: "acme", Company: "Acme", Domain: "acme.com"},
		{ATS: posting.Lever, Token: "acmeco", Company: "Acme Corp Careers", Domain: "acme.com"}})
	ix := New(recs, m, co, now)

	id, apps := ix.Applications("gh:acme:4", "Acme")
	if id == "" || len(apps) != 3 {
		t.Fatalf("id %q apps %+v, want three at Acme", id, apps)
	}
	// Newest first, a tie by key; k's own application is included.
	if apps[0].Key != "ab:acme:2" || apps[1].Key != "lv:acmeco:3" || apps[2].Key != "gh:acme:1" {
		t.Fatalf("order %+v", apps)
	}
	if _, own := ix.Applications("gh:acme:1", "Acme"); len(own) != 3 {
		t.Fatalf("an applied posting's own application is left out: %+v", own)
	}
	apps[0].Title = "changed"
	if _, again := ix.Applications("gh:acme:4", "Acme"); again[0].Title == "changed" {
		t.Fatal("the caller's copy aliases the index")
	}
	if got := ix.Company("lv:acmeco:3", "Acme Corp Careers"); got != id {
		t.Fatalf("Company = %q, want the Applications id %q", got, id)
	}
	if id, apps := ix.Applications("gh:none:1", ""); id != "" || apps != nil {
		t.Fatalf("no company: %q %+v", id, apps)
	}
	if _, apps := (*Index)(nil).Applications("gh:acme:4", "Acme"); apps != nil {
		t.Fatal("nil index answered")
	}
}

func TestSameRole(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Senior Backend Engineer", "Senior Backend Engineer", true},
		{"Backend Engineer", "Frontend Engineer", false},
		{"", "", false},
	} {
		if got := SameRole(c.a, c.b); got != c.want {
			t.Errorf("SameRole(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
