package digest

import (
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestSelectAndRenderIncludesDeferBudgetRankedAheadOfBelowFloor(t *testing.T) {
	now := time.Date(2026, 10, 18, 16, 0, 0, 0, time.UTC)
	mk := func(id, title string, st posting.Status, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:       posting.Key("gh:acme:" + id),
			Status:    st,
			FirstSeen: now.Add(-2 * time.Hour),
			LastEvent: now.Add(-time.Hour),
			Posting: posting.Posting{
				Key:         posting.Key("gh:acme:" + id),
				Company:     "Acme",
				Title:       title,
				Location:    "Remote, US",
				URL:         "https://x.example/" + id,
				Description: "Distributed systems role.",
			},
			Annotations: ann,
		}
	}

	highBudget := mk("high-budget", "Senior Distributed Systems Engineer", posting.Scored, map[string]string{
		ledger.AnnRank:            "88",
		ledger.AnnCoverage:        "88",
		"triage.role_fit":         "strong",
		"triage.sponsorship":      "yes",
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	})
	lowExplained := mk("low-explained", "Junior Support Engineer", posting.Explained, map[string]string{
		ledger.AnnRank:           "15",
		ledger.AnnCoverage:       "15",
		"triage.role_fit":        "weak",
		pipeline.AnnNotesSkipped: "relevance 15.0 below notes floor 32.0",
	})
	unknownRel := mk("unknown-rel", "Mystery Engineer", posting.Scored, map[string]string{
		ledger.AnnRank:            "95",
		ledger.AnnCoverage:        "95",
		pipeline.AnnNotesDeferred: pipeline.DeferUnknownRelevance,
	})
	hiddenBudget := mk("hidden-budget", "Hidden Top Engineer", posting.Scored, map[string]string{
		ledger.AnnRank:            "99",
		ledger.AnnCoverage:        "99",
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	})
	alreadyDigested := mk("digested-budget", "Yesterday Top Engineer", posting.Digested, map[string]string{
		ledger.AnnRank:            "92",
		ledger.AnnCoverage:        "92",
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	})

	recs := []ledger.Record{lowExplained, unknownRel, highBudget, hiddenBudget, alreadyDigested}
	mkMap := map[posting.Key]marks.Mark{
		hiddenBudget.Key: marks.Hidden,
	}

	md, keys := Render(recs, mkMap, now, Counts{NotesPending: 1, NotesDeferred: 1})

	if len(keys) != 2 {
		t.Fatalf("returned keys = %v, want 2 (high-budget, low-explained)", keys)
	}
	if keys[0] != highBudget.Key || keys[1] != lowExplained.Key {
		t.Fatalf("keys order = %v, want [%s, %s] (high-relevance DeferBudget must rank ahead of below-floor Explained)",
			keys, highBudget.Key, lowExplained.Key)
	}

	highIdx := strings.Index(md, "https://x.example/high-budget")
	lowIdx := strings.Index(md, "https://x.example/low-explained")
	if highIdx < 0 || lowIdx < 0 || highIdx > lowIdx {
		t.Fatalf("high-budget (%d) should appear before low-explained (%d) in digest:\n%s", highIdx, lowIdx, md)
	}
	if strings.Contains(md, "https://x.example/unknown-rel") {
		t.Errorf("DeferUnknownRelevance record should be excluded from digest:\n%s", md)
	}
	if strings.Contains(md, "https://x.example/hidden-budget") {
		t.Errorf("Hidden DeferBudget record should be excluded from digest:\n%s", md)
	}
	if strings.Contains(md, "https://x.example/digested-budget") {
		t.Errorf("Digested DeferBudget record should not be re-listed as new:\n%s", md)
	}
	if !strings.Contains(md, "- Note: pending daily notes budget (will backfill after reset)") {
		t.Errorf("DeferBudget role missing note-pending indicator:\n%s", md)
	}
	if !strings.Contains(md, "Notes pending budget: 1 role(s)") {
		t.Errorf("footer missing Notes pending budget count:\n%s", md)
	}
	if !strings.Contains(md, "Notes deferred: 1 scored posting(s)") {
		t.Errorf("footer missing Notes deferred count:\n%s", md)
	}
}
