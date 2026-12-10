package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestStalePrefixesUncappedOver20AndEmptyBoardHealth(t *testing.T) {
	// Empty boardHealth returns no stale prefixes.
	var nilHealth *boardHealth
	if got := nilHealth.stalePrefixes([]sources.Board{bhBoard("a")}, bhNow); len(got) != 0 {
		t.Fatalf("nil boardHealth returned %v", got)
	}
	if got := staleBoardPrefixes(t.TempDir(), []sources.Board{bhBoard("a")}, bhNow); len(got) != 0 {
		t.Fatalf("missing boardHealth file returned %v", got)
	}
	emptyDoc := boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{}}
	if got := stalePrefixesOf(emptyDoc, []sources.Board{bhBoard("a")}, bhNow); len(got) != 0 {
		t.Fatalf("empty boardHealthDoc returned %v", got)
	}

	// Build 25 stale boards (> maxStaleListed = 20), including Workday and SmartRecruiters.
	doc := boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{}}
	watched := make([]sources.Board, 0, 26)
	for i := 0; i < 23; i++ {
		b := bhBoard(fmt.Sprintf("stale%02d", i))
		watched = append(watched, b)
		doc.Boards[boardHealthKey(string(b.ATS), b.Token)] = boardHealthRec{
			LastOK:  bhNow.Add(-time.Duration(48+i) * time.Hour),
			Outcome: boardFailed,
		}
	}
	wd := sources.Board{ATS: posting.Workday, Token: "Acme/External", Company: "Acme"}
	sr := sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}
	fresh := bhBoard("fresh")
	watched = append(watched, wd, sr, fresh)
	doc.Boards[boardHealthKey(string(wd.ATS), wd.Token)] = boardHealthRec{LastOK: bhNow.Add(-72 * time.Hour), Outcome: boardFailed}
	doc.Boards[boardHealthKey(string(sr.ATS), sr.Token)] = boardHealthRec{LastOK: bhNow.Add(-72 * time.Hour), Outcome: boardFailed}
	doc.Boards[boardHealthKey(string(fresh.ATS), fresh.Token)] = boardHealthRec{LastOK: bhNow.Add(-2 * time.Hour), Outcome: boardRead}

	capped, total := staleOf(doc, watched, bhNow)
	if total != 25 || len(capped) != maxStaleListed {
		t.Fatalf("staleOf = len %d total %d, want len %d total 25", len(capped), total, maxStaleListed)
	}

	prefixes := stalePrefixesOf(doc, watched, bhNow)
	if len(prefixes) != 25 {
		t.Fatalf("stalePrefixesOf returned %d prefixes, want all 25: %v", len(prefixes), prefixes)
	}
	for _, want := range []string{"gh:stale00:", "gh:stale22:", "wd:acme:external:", "sr:servicenow:"} {
		if !prefixes[want] {
			t.Errorf("missing expected stale prefix %q", want)
		}
	}
	if prefixes["gh:fresh:"] {
		t.Errorf("fresh board prefix unexpectedly marked stale")
	}
}

func TestPublishDigestPassesUncappedStaleBoardPrefixes(t *testing.T) {
	state := t.TempDir()
	l, err := ledger.Open(state + "/ledger.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	at := time.Date(2026, 11, 12, 16, 0, 0, 0, time.UTC)
	appendExplained := func(key, title string) {
		t.Helper()
		p := posting.Posting{
			Key: posting.Key(key), Company: "Co", Title: title,
			Location: "Remote", URL: "https://example.com/jobs/" + key, SeenAt: at,
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: at, Key: p.Key, Status: posting.Explained, Posting: &p,
			Annotations: map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendExplained("gh:stale24:1", "Beyond Cap Stale Role")
	appendExplained("gh:healthy:1", "Healthy Role")

	// 25 stale prefixes in boards.stalePrefixes, while boards.Stale is capped at 20 (omitting stale24).
	stalePrefixes := map[string]bool{}
	var capped []staleBoard
	for i := 0; i < 25; i++ {
		tok := fmt.Sprintf("stale%02d", i)
		stalePrefixes["gh:"+tok+":"] = true
		if i < maxStaleListed {
			capped = append(capped, staleBoard{ATS: "gh", Token: tok, Since: at.Add(-72 * time.Hour)})
		}
	}
	boards := &boardsReport{
		Stale:         capped,
		StaleCount:    25,
		stalePrefixes: stalePrefixes,
	}

	var out, errBuf bytes.Buffer
	e := &env{stateDir: state, stdout: &out, stderr: &errBuf}
	app := &App{
		Ledger:    l,
		RunReport: func() runDetail { return runDetail{Boards: boards} },
	}
	pub, err := e.publishDigest(context.Background(), app, at, time.UTC, digestOptionsForTest())
	if err != nil {
		t.Fatalf("publishDigest: %v", err)
	}
	if pub.roles == nil || *pub.roles != 1 {
		t.Fatalf("published roles = %v, want 1", pub.roles)
	}
	raw, err := os.ReadFile(pub.path)
	if err != nil {
		t.Fatal(err)
	}
	md := string(raw)
	if !strings.Contains(md, "Healthy Role") {
		t.Fatalf("digest missing healthy role:\n%s", md)
	}
	if strings.Contains(md, "Beyond Cap Stale Role") {
		t.Fatalf("digest included 25th stale board role:\n%s", md)
	}
	if !strings.Contains(md, "Suppressed unverified roles: 1 ") {
		t.Fatalf("digest footer missing suppressed count:\n%s", md)
	}
	// The suppressed role must stay Explained (not Digested) so it publishes if its board recovers.
	if r, ok := l.Get("gh:stale24:1"); !ok || r.Status != posting.Explained {
		t.Fatalf("suppressed role status = %v (ok=%v), want Explained", r.Status, ok)
	}
	if r, ok := l.Get("gh:healthy:1"); !ok || r.Status != posting.Digested {
		t.Fatalf("healthy role status = %v (ok=%v), want Digested", r.Status, ok)
	}
}
