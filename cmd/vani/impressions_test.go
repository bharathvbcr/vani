package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func readImpressions(t *testing.T, stateDir string) feedback.Read {
	t.Helper()
	got, err := feedback.ReadImpressions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skipped != 0 {
		t.Fatalf("impressions skipped %d lines", got.Skipped)
	}
	return got
}

func withStdin(t *testing.T, s string) {
	t.Helper()
	old := stdin
	t.Cleanup(func() { stdin = old })
	stdin = strings.NewReader(s)
}

// A run's digest records what it listed, with sections, positions, scores and
// the digest's date as the slate, and never a title: the impressions are what
// lets an unmarked role count as seen-and-passed.
func TestRunRecordsDigestImpressions(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l, n := fixture(), &fakeNotifier{}
	wire(t, l, n, nil)
	at := time.Date(2026, 10, 18, 14, 0, 0, 0, time.UTC)
	if _, err := marks.SetMark(marks.Dir(stateDir), "gh:a:2", marks.Saved, at); err != nil {
		t.Fatal(err)
	}
	mustCode(t, 0, "run-once")

	got := readImpressions(t, stateDir)
	if len(got.Rows) == 0 {
		t.Fatal("the digest recorded nothing")
	}
	sections := map[string]int{}
	for i, r := range got.Rows {
		if r.Surface != feedback.SurfaceDigest || r.Position != i+1 || r.SlateID == "" {
			t.Fatalf("row %d: %+v", i, r)
		}
		sections[r.Section]++
	}
	logged := map[posting.Key]bool{}
	for _, r := range got.Rows {
		logged[r.Key] = true
	}
	if !logged["gh:a:1"] || !logged["gh:a:2"] || logged["gh:a:3"] {
		t.Fatalf("logged %v (sections %v): want the listed roles (the dropped one only as Explore), never the dead one", logged, sections)
	}
	raw, err := os.ReadFile(filepath.Join(feedback.Dir(stateDir), feedback.ImpressionsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range l.All() {
		for _, text := range []string{r.Posting.Title, r.Posting.Company, r.Posting.Description} {
			if text != "" && strings.Contains(string(raw), text) {
				t.Fatalf("posting text reached the impression log: %q", text)
			}
		}
	}
}

// Nothing shown records nothing; the same slate recorded twice counts once; a
// log that cannot be written is an error the caller reports, never a silent pass.
func TestRecordImpressions(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	if err := recordImpressions(ctx, dir, time.Now(), "2026-10-20", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(feedback.Dir(dir)); !os.IsNotExist(err) {
		t.Fatalf("an empty digest created the feedback dir: %v", err)
	}
	shown := make([]digest.Shown, feedback.MaxAppend+5)
	for i := range shown {
		shown[i] = digest.Shown{Key: posting.Key(fmt.Sprintf("gh:a:%04d", i)), Section: digest.SectionRanked, Position: i + 1,
			Result: jobinsight.Result{Score: 50, Relevance: 60, Match: 0.5, Gate: 1, Fresh: 1, Company: 1}}
	}
	shown[3].Section, shown[3].Source, shown[3].PSelect = digest.SectionExplore, digest.ExploreSourceDropped, 0.25
	if err := recordImpressions(ctx, dir, time.Now(), "2026-10-20", shown); err != nil {
		t.Fatalf("a digest longer than one append: %v", err)
	}
	if err := recordImpressions(ctx, dir, time.Now(), "2026-10-20", shown); err != nil {
		t.Fatal(err)
	}
	got, _ := feedback.ReadImpressions(dir)
	if len(got.Rows) != len(shown) {
		t.Fatalf("logged %d of %d (a second recording of the slate must add nothing)", len(got.Rows), len(shown))
	}
	if r := got.Rows[3]; r.Source != digest.ExploreSourceDropped || r.PSelect != 0.25 {
		t.Fatalf("an Explore row lost its stratum or p_select: %+v", r)
	}
	blocked := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil { // a file where the state dir should be
		t.Fatal(err)
	}
	if err := recordImpressions(ctx, blocked, time.Now(), "2026-10-20", shown[:1]); err == nil {
		t.Fatal("an unwritable log reported success")
	}
}

// A saved role later dropped by ApplyExclusions keeps prior model triage
// annotations, yet both digest.RenderShown and recordImpressions must persist
// exclude:<field> as DropReason instead of blaming the prior model.
func TestRecordImpressionsPersistsExclusionDropReason(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rec := ledger.Record{
		Key:       "gh:a:excluded-saved",
		Status:    posting.Dropped,
		FirstSeen: at.Add(-24 * time.Hour),
		Posting:   posting.Posting{Key: "gh:a:excluded-saved", Title: "Staff Engineer", Company: "Initech", PostedAt: at.Add(-24 * time.Hour)},
		Annotations: map[string]string{
			"triage.backend":          "liquid/d1-ultra",
			"triage.role_fit":         "mismatch_domain",
			"triage.role_fit.backend": "liquid/d1-ultra",
			pipeline.AnnExcluded:      `excluded: company is "Initech"`,
		},
	}
	m := map[posting.Key]marks.Mark{rec.Key: marks.Saved}
	rules := []jobinsight.DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}}}
	_, _, shown := digest.RenderShown([]ledger.Record{rec}, m, at, digest.Counts{}, digest.Options{RankContext: &jobinsight.RankContext{DropRules: rules}})
	if len(shown) != 1 || shown[0].DropClass != "exclude:company" {
		t.Fatalf("shown = %+v, want 1 row with DropClass exclude:company", shown)
	}
	if err := recordImpressions(context.Background(), dir, at, "2026-10-20", shown); err != nil {
		t.Fatal(err)
	}
	got := readImpressions(t, dir)
	if len(got.Rows) != 1 || got.Rows[0].DropReason != "exclude:company" {
		t.Fatalf("impressions = %+v, want DropReason exclude:company", got.Rows)
	}
}

// `impressions log` is what the app calls with the rows it shows: keys and
// positions on stdin, once per slate, nothing else kept.
func TestImpressionsLogCommand(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	req := `{"rows":[{"key":"gh:a:1","position":1},{"key":"gh:a:2","position":2}]}`

	withStdin(t, req)
	o, _ := mustCode(t, 0, "impressions", "log", "--surface", "jobs", "--slate", "all-1", "--section", "all", "--json")
	if !strings.Contains(o, `"logged":2`) {
		t.Fatalf("first report: %s", o)
	}
	// A refresh of the same slate adds only what is new.
	withStdin(t, `{"rows":[{"key":"gh:a:1","position":1},{"key":"gh:a:3","position":2}]}`)
	o, _ = mustCode(t, 0, "impressions", "log", "--surface", "jobs", "--slate", "all-1", "--section", "all", "--json")
	if !strings.Contains(o, `"logged":1`) {
		t.Fatalf("refresh: %s", o)
	}
	// A new slate is a new impression.
	withStdin(t, req)
	o, _ = mustCode(t, 0, "impressions", "log", "--surface", "jobs", "--slate", "all-2", "--json")
	if !strings.Contains(o, `"logged":2`) {
		t.Fatalf("new slate: %s", o)
	}
	got := readImpressions(t, state)
	if len(got.Rows) != 5 {
		t.Fatalf("%d rows, want 5", len(got.Rows))
	}
	for _, r := range got.Rows {
		if r.Surface != feedback.SurfaceJobs || r.SlateID == "" || r.Priority != 0 || r.Source != "" || r.PSelect != 0 {
			t.Errorf("row %+v", r)
		}
	}
}

// Sampled audit impressions from the Mac app carry source and p_select; source
// is normalized with slateToken, persisted on the impression, and picked up by
// `audit answer --shown` if the card is later answered from Jobs.
func TestImpressionsLogSamplingMetadata(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedAudit(t, state, 10, 2, 2)

	req := fmt.Sprintf(
		`{"rows":[{"key":"gh:k:001","position":1,"source":"DECILE:1","p_select":0.5},{"key":"gh:k:002","position":2,"source":"Disagree:Teacher_Wants","p_select":%g},{"key":"gh:k:003","position":3,"source":"closed:dead","p_select":1}]}`,
		eval.MinInclusionProbability,
	)
	withStdin(t, req)
	o, _ := mustCode(t, 0, "impressions", "log", "--surface", "audit", "--slate", "2026-w43", "--section", "decile:1", "--json")
	if !strings.Contains(o, `"logged":3`) {
		t.Fatalf("sampled report: %s", o)
	}

	got := readImpressions(t, state)
	if len(got.Rows) != 3 {
		t.Fatalf("%d rows, want 3", len(got.Rows))
	}
	want := []struct {
		key     posting.Key
		source  string
		pSelect float64
	}{
		{"gh:k:001", "decile:1", 0.5},
		{"gh:k:002", "disagree:teacher_wants", eval.MinInclusionProbability},
		{"gh:k:003", "closed:dead", 1},
	}
	for i, w := range want {
		r := got.Rows[i]
		if r.Surface != feedback.SurfaceAudit || r.Key != w.key || r.Source != w.source || r.PSelect != w.pSelect {
			t.Errorf("row %d: got %+v, want key=%s source=%s p_select=%g", i, r, w.key, w.source, w.pSelect)
		}
	}

	// Answering the unanswered Mac audit card later via --shown must inherit its
	// stratum and p_select instead of falling back to manual.
	o, _ = mustCode(t, 0, "audit", "answer", "--json", "--shown", "--key=gh:k:001", "--verdict=yes")
	var ans auditAnswerJSON
	if err := json.Unmarshal([]byte(o), &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Stratum != "decile:1" || ans.PSelect != 0.5 || ans.Verdict != "yes" {
		t.Errorf("audit answer --shown on Mac audit impression: got %+v, want stratum=decile:1 p_select=0.5 verdict=yes", ans)
	}
}

// Malformed, oversized, over-long and personal-looking requests are refused
// with nothing written; a usage mistake exits 2.
func TestImpressionsLogRefusesBadRequests(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	rows := strings.Repeat(`{"key":"gh:a:1","position":1},`, maxImpressionRows+1)
	for name, req := range map[string]string{
		"not json":                "nope",
		"empty":                   "",
		"unknown field":           `{"rows":[{"key":"gh:a:1","position":1,"title":"Staff Engineer at Acme"}]}`,
		"extra field":             `{"rows":[],"name":"x"}`,
		"bad position":            `{"rows":[{"key":"gh:a:1","position":0}]}`,
		"empty key":               `{"rows":[{"key":"","position":1}]}`,
		"source without p_select": `{"rows":[{"key":"gh:a:1","position":1,"source":"decile:1"}]}`,
		"source with zero p":      `{"rows":[{"key":"gh:a:1","position":1,"source":"decile:1","p_select":0}]}`,
		"p_select without source": `{"rows":[{"key":"gh:a:1","position":1,"p_select":0.5}]}`,
		"p_select below min":      `{"rows":[{"key":"gh:a:1","position":1,"source":"decile:1","p_select":1e-10}]}`,
		"p_select negative":       `{"rows":[{"key":"gh:a:1","position":1,"source":"decile:1","p_select":-0.1}]}`,
		"p_select over 1":         `{"rows":[{"key":"gh:a:1","position":1,"source":"decile:1","p_select":1.01}]}`,
		"too many rows":           `{"rows":[` + strings.TrimSuffix(rows, ",") + `]}`,
		"oversized":               `{"rows":[],"pad":"` + strings.Repeat("x", maxImpressionsStdin) + `"}`,
	} {
		withStdin(t, req)
		code, _, e := do(t, "impressions", "log", "--surface", "jobs", "--slate", "s1")
		if code != 1 {
			t.Errorf("%s: exit %d, want 1 (%s)", name, code, e)
		}
	}
	if _, err := os.Stat(feedback.Dir(state)); !os.IsNotExist(err) {
		t.Errorf("a refused request created the feedback dir: %v", err)
	}
	for _, args := range [][]string{
		{"impressions"},
		{"impressions", "wat"},
		{"impressions", "log", "--slate", "s1"},
		{"impressions", "log", "--surface", "digest", "--slate", "s1"},
		{"impressions", "log", "--surface", "jobs"},
		{"impressions", "log", "--surface", "jobs", "--slate", "s1", "extra"},
	} {
		withStdin(t, `{"rows":[]}`)
		mustCode(t, 2, args...)
	}
}

// The audit session records the cards it showed: each answered card and the
// one it stopped on, as one slate named by the draw's seed; --list and --json
// write nothing.
func TestAuditRecordsTheCardsShown(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedAudit(t, state, 30, 6, 6)
	mustCode(t, 0, "audit", "--list", "--seed", "W1")
	mustCode(t, 0, "audit", "--json", "--seed", "W1")
	if _, err := os.Stat(feedback.Dir(state)); !os.IsNotExist(err) {
		t.Fatalf("--list or --json wrote impressions: %v", err)
	}
	withStdin(t, "1\ns\nq\n") // two answered, quit on the third card
	mustCode(t, 0, "audit", "--seed", "W1")
	got := readImpressions(t, state)
	if len(got.Rows) != 3 {
		t.Fatalf("%d cards recorded, want 3", len(got.Rows))
	}
	for i, r := range got.Rows {
		if r.Surface != feedback.SurfaceAudit || r.SlateID != "w1" || r.Position != i+1 || r.Source == "" || !(r.PSelect > 0 && r.PSelect <= 1) {
			t.Errorf("row %d: %+v", i, r)
		}
	}
}
