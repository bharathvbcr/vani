package eval

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// LegacyDropCell must resolve legacy exclusion-drop cells from record
// annotations and drop rules regardless of whether the posting is still
// Dropped, has since been closed (Dead/Duplicate), or was reopened.
func TestLegacyDropCellResolvesAcrossAllPostingStatuses(t *testing.T) {
	t.Parallel()
	rules := []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}},
		{Slot: "seniority", Values: []string{"staff_plus", "manager"}},
	}
	annExcl := map[string]string{
		"triage.backend":  ExcludeBackend,
		AnnExcludeMatched: `company is "Initech"`,
	}
	annModelExcl := map[string]string{
		"triage.backend":          "d1-ultra",
		"triage.role_fit":         "mismatch_domain",
		"triage.role_fit.backend": "d1-ultra",
		AnnExcludeMatched:         `title matches "sales"`,
	}
	for _, status := range []posting.Status{posting.Dropped, posting.Dead, posting.Duplicate, posting.Explained, posting.Digested} {
		r1 := ledger.Record{Key: "gh:a:1", Status: status, Annotations: annExcl}
		if got := LegacyDropCell(r1, rules); got != "dropped:model:other" {
			t.Errorf("status %s (triage exclude): LegacyDropCell = %q, want dropped:model:other", status, got)
		}
		if got := CanonicalDropCell(r1, rules); got != "dropped:exclude:company" {
			t.Errorf("status %s (triage exclude): CanonicalDropCell = %q, want dropped:exclude:company", status, got)
		}
		r2 := ledger.Record{Key: "gh:a:2", Status: status, Annotations: annModelExcl}
		if got := LegacyDropCell(r2, rules); got != "dropped:model:role_fit" {
			t.Errorf("status %s (model+exclude): LegacyDropCell = %q, want dropped:model:role_fit", status, got)
		}
		if got := CanonicalDropCell(r2, rules); got != "dropped:exclude:title" {
			t.Errorf("status %s (model+exclude): CanonicalDropCell = %q, want dropped:exclude:title", status, got)
		}
	}
}

// AuditDraw must populate AuditPick.DrawPool from AuditStratum.Pool, and
// LabelAudit + Store must round-trip DrawPool while keeping SchemaVersion == 1.
func TestAuditDrawPopulatesDrawPoolAndEntryRoundTrips(t *testing.T) {
	t.Parallel()
	var cands []AuditCandidate
	for i := range 30 {
		cands = append(cands, AuditCandidate{
			Key:   posting.Key(fmt.Sprintf("gh:sc:%02d", i)),
			Score: float64(i * 3),
		})
	}
	for i := range 12 {
		cands = append(cands, AuditCandidate{
			Key:     posting.Key(fmt.Sprintf("gh:dr:%02d", i)),
			Dropped: true,
			Class:   "title:role_fit",
		})
	}
	plan := AuditDraw(cands, nil, "2026-W43", AuditQuotas{Scored: 5, Dropped: 3})
	poolByStratum := map[string]int{}
	for _, st := range plan.Strata {
		poolByStratum[st.Source] = st.Pool
	}
	if len(plan.Picks) == 0 {
		t.Fatal("expected picks from AuditDraw")
	}
	for _, pk := range plan.Picks {
		wantPool := poolByStratum[pk.Source]
		if pk.DrawPool != wantPool || pk.DrawPool <= 0 {
			t.Errorf("pick %s (%s): DrawPool = %d, want %d", pk.Key, pk.Source, pk.DrawPool, wantPool)
		}
	}

	dir := t.TempDir()
	s, err := NewStore(dir+"/labels", dir+"/text")
	if err != nil {
		t.Fatal(err)
	}
	picks := plan.Picks[:2]
	recs := make([]ledger.Record, len(picks))
	for i, pk := range picks {
		recs[i] = ledger.Record{
			Key:     pk.Key,
			Posting: posting.Posting{Key: pk.Key, Title: "Engineer", Company: "Acme", Description: "Build systems."},
		}
	}
	var out bytes.Buffer
	n, err := LabelAudit(strings.NewReader("1\n3\n"), &out, picks, recs, s, Names{}, false)
	if err != nil || n != 2 {
		t.Fatalf("LabelAudit n=%d err=%v", n, err)
	}
	got, bad, err := s.Labels()
	if err != nil || bad != 0 {
		t.Fatalf("Labels bad=%d err=%v", bad, err)
	}
	for _, pk := range picks {
		e := got[pk.Key]
		if e.V != SchemaVersion || SchemaVersion != 1 {
			t.Errorf("%s: V=%d, want SchemaVersion=1", pk.Key, e.V)
		}
		if e.DrawPool != pk.DrawPool {
			t.Errorf("%s: DrawPool=%d, want %d", pk.Key, e.DrawPool, pk.DrawPool)
		}
	}
	// Merging triage slot labels onto an existing would_apply entry preserves DrawPool.
	if err := s.Put(Entry{Key: picks[0].Key, Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	got, bad, err = s.Labels()
	if err != nil || bad != 0 {
		t.Fatalf("Labels after merge bad=%d err=%v", bad, err)
	}
	if got[picks[0].Key].DrawPool != picks[0].DrawPool {
		t.Errorf("Merge lost DrawPool: got %d, want %d", got[picks[0].Key].DrawPool, picks[0].DrawPool)
	}

	// Validation rejects negative DrawPool and DrawPool on manual or triage-only entries.
	for name, badEntry := range map[string]Entry{
		"negative":    {Key: "gh:v:1", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:1", PSelect: 0.5, DrawPool: -1},
		"manual":      {Key: "gh:v:2", Labels: map[string]string{WouldApply: "yes"}, Source: SourceManual, DrawPool: 10},
		"triage-only": {Key: "gh:v:3", Labels: map[string]string{"role_fit": "strong_fit"}, DrawPool: 10},
	} {
		if err := badEntry.Validate(); err == nil {
			t.Errorf("%s: expected validation error, got nil", name)
		}
	}
}
