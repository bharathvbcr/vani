package digest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func w4aEvicted(key string) ledger.Record {
	d := dropped(key, "title", "role_fit", "mismatch_domain")
	d.BodyEvicted = true
	d.Posting.Description = ""
	return d
}

// kbSeen records the description of every record the ranking asks the
// knowledge-base match about.
type w4aSeen struct{ texts map[posting.Key][]string }

func (s *w4aSeen) kb(r ledger.Record) (jobinsight.Slot, bool) {
	s.texts[r.Key] = append(s.texts[r.Key], r.Posting.Description)
	return jobinsight.Slot{}, false
}

// A pick whose text reads back is scored on that text.
func TestW4aExploreHydratesEvictedPick(t *testing.T) {
	s := &w4aSeen{texts: map[posting.Key][]string{}}
	var asked []posting.Key
	o := Options{Rank: jobinsight.RankInputs{DropRules: rules, KBMatch: s.kb}, ExploreDropped: 1,
		Hydrate: func(r ledger.Record) (ledger.Record, bool) {
			asked = append(asked, r.Key)
			r.Posting.Description, r.BodyEvicted = "real text", false
			return r, true
		}}
	md, _, shown := RenderShown([]ledger.Record{w4aEvicted("gh:d:one")}, nil, day, Counts{}, o)
	if len(asked) != 1 || asked[0] != "gh:d:one" {
		t.Fatalf("hydrate asked for %v", asked)
	}
	if got := s.texts["gh:d:one"]; len(got) == 0 || slicesContain(got, "") {
		t.Fatalf("scored on %q, want only the real text", got)
	}
	if strings.Contains(md, "not scored") || len(shown) != 1 || shown[0].NotScored {
		t.Fatalf("a hydrated pick was shown unscored:\n%s", md)
	}
	if !strings.Contains(md, "Relevance") {
		t.Fatalf("no score on the row:\n%s", md)
	}
}

// A pick whose text cannot be read back is listed unscored, never scored.
func TestW4aExploreUnreadablePickIsNotScored(t *testing.T) {
	for name, hook := range map[string]func(ledger.Record) (ledger.Record, bool){
		"nil hook":      nil,
		"read failed":   func(r ledger.Record) (ledger.Record, bool) { return r, false },
		"still evicted": func(r ledger.Record) (ledger.Record, bool) { return r, true },
	} {
		t.Run(name, func(t *testing.T) {
			s := &w4aSeen{texts: map[posting.Key][]string{}}
			o := Options{Rank: jobinsight.RankInputs{DropRules: rules, KBMatch: s.kb}, ExploreDropped: 1, Hydrate: hook}
			md, _, shown := RenderShown([]ledger.Record{w4aEvicted("gh:d:gone")}, nil, day, Counts{}, o)
			if len(s.texts) != 0 {
				t.Fatalf("an unreadable pick was scored: KBMatch saw %v", s.texts)
			}
			if !strings.Contains(md, "not scored: text not loaded") || strings.Contains(md, "Relevance") {
				t.Fatalf("digest:\n%s", md)
			}
			if len(shown) != 1 || !shown[0].NotScored || shown[0].Source != ExploreSourceDropped || shown[0].PSelect <= 0 {
				t.Fatalf("shown %+v", shown)
			}
		})
	}
}

// The reads are bounded by the Explore limits however many records are evicted,
// and a resident pick is never hydrated.
func TestW4aExploreHydrationIsBounded(t *testing.T) {
	var recs []ledger.Record
	for i := 0; i < 60; i++ {
		recs = append(recs, w4aEvicted(fmt.Sprintf("gh:d:%02d", i)))
	}
	recs = append(recs, dropped("gh:d:resident", "title", "role_fit", "mismatch_domain"))
	calls := 0
	o := Options{Rank: jobinsight.RankInputs{DropRules: rules}, ExploreDropped: 1000, Hydrate: func(r ledger.Record) (ledger.Record, bool) {
		calls++
		if !r.BodyEvicted {
			t.Errorf("hydrate asked about the resident %s", r.Key)
		}
		r.Posting.Description, r.BodyEvicted = "text", false
		return r, true
	}}
	_, _, shown := RenderShown(recs, nil, day, Counts{}, o)
	if len(shown) != MaxExplore || calls > MaxExplore {
		t.Fatalf("%d rows shown, %d hydrations; each at most %d", len(shown), calls, MaxExplore)
	}
}

// A saved closed role whose body could not be read back is listed under Saved
// without a recorded score; a resident one keeps its score. (The order within
// Saved still sorts on the ranking, which has no text for the evicted one.)
func TestW4aSavedEvictedRowIsNotScored(t *testing.T) {
	lost := w4aEvicted("gh:d:lost")
	kept := dropped("gh:d:kept", "title", "role_fit", "mismatch_domain")
	m := map[posting.Key]marks.Mark{"gh:d:lost": marks.Saved, "gh:d:kept": marks.Saved}
	_, _, shown := RenderShown([]ledger.Record{lost, kept}, m, day, Counts{}, Options{Rank: jobinsight.RankInputs{DropRules: rules}})
	got := map[posting.Key]Shown{}
	for _, s := range shown {
		if s.Section == SectionSaved {
			got[s.Key] = s
		}
	}
	if len(got) != 2 || !got["gh:d:lost"].NotScored || got["gh:d:kept"].NotScored {
		t.Fatalf("saved rows: %+v", got)
	}
}

// Options.Rank.BelowStaff applies to BodyEvicted Saved roles so a staff_plus
// role whose stored jobfacts level is "senior" is not penalized relative to
// an unpenalized peer in Saved order.
func TestSavedEvictedOrderRespectsRankBelowStaff(t *testing.T) {
	staffRules := []jobinsight.DropRule{{Slot: "seniority", Values: []string{"staff_plus"}}}
	evictedStaff := ledger.Record{
		Key: "gh:a:evicted-staff", Status: posting.Digested, BodyEvicted: true,
		FirstSeen: day,
		Posting:   posting.Posting{Key: "gh:a:evicted-staff", Company: "Acme", Title: "Staff Engineer"},
		Annotations: map[string]string{
			ledger.AnnRank:             "80",
			ledger.AnnCoverage:         "80",
			"triage.role_fit":          "strong_fit",
			"triage.role_fit.reading":  "answered",
			"triage.role_fit.p":        "0.90",
			"triage.seniority":         "staff_plus",
			"triage.seniority.reading": "answered",
			"triage.seniority.p":       "0.90",
		},
	}
	peer := ledger.Record{
		Key: "gh:a:peer", Status: posting.Digested, FirstSeen: day,
		Posting: posting.Posting{Key: "gh:a:peer", Company: "Beta", Title: "Senior Engineer"},
		Annotations: map[string]string{
			ledger.AnnRank:             "65",
			ledger.AnnCoverage:         "65",
			"triage.role_fit":          "partial_fit",
			"triage.role_fit.reading":  "answered",
			"triage.role_fit.p":        "0.90",
			"triage.seniority":         "senior",
			"triage.seniority.reading": "answered",
			"triage.seniority.p":       "0.90",
		},
	}
	m := map[posting.Key]marks.Mark{evictedStaff.Key: marks.Saved, peer.Key: marks.Saved}
	recs := []ledger.Record{peer, evictedStaff}

	// Without BelowStaff, the evicted staff_plus role takes the full penalty and falls behind peer.
	_, _, shownNoHook := RenderShown(recs, m, day, Counts{}, Options{
		Rank: jobinsight.RankInputs{DropRules: staffRules},
	})
	if got := sectionKeys(shownNoHook, SectionSaved); len(got) != 2 || got[0] != string(peer.Key) {
		t.Fatalf("without BelowStaff saved order = %v, want [%s %s]", got, peer.Key, evictedStaff.Key)
	}

	// With BelowStaff returning "senior", evictedStaff leads peer.
	_, _, shownWithHook := RenderShown(recs, m, day, Counts{}, Options{
		Rank: jobinsight.RankInputs{
			DropRules: staffRules,
			BelowStaff: func(r ledger.Record) (string, bool) {
				if r.Key == evictedStaff.Key {
					return "senior", true
				}
				return "", false
			},
		},
	})
	if got := sectionKeys(shownWithHook, SectionSaved); len(got) != 2 || got[0] != string(evictedStaff.Key) {
		t.Fatalf("with BelowStaff saved order = %v, want [%s %s]", got, evictedStaff.Key, peer.Key)
	}
}

func slicesContain(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
