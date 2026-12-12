package eval

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestTeacherIdentIsolationBetweenV2AndV3(t *testing.T) {
	summary := "Senior systems and ML infrastructure engineering roles"
	fx2, err := FixtureSHAFor(jdtriage.FixtureVersionV2)
	if err != nil {
		t.Fatal(err)
	}
	fx3, err := FixtureSHAFor(jdtriage.FixtureVersionV3)
	if err != nil {
		t.Fatal(err)
	}
	if fx2 != FixtureSHA() {
		t.Fatalf("FixtureSHAFor(2) = %s, want %s", fx2, FixtureSHA())
	}
	if fx2 == fx3 {
		t.Fatal("v2 and v3 fixture hashes must differ")
	}
	if got := FixtureVersionOfSHA(fx2); got != jdtriage.FixtureVersionV2 {
		t.Errorf("FixtureVersionOfSHA(v2) = %d, want 2", got)
	}
	if got := FixtureVersionOfSHA(fx3); got != jdtriage.FixtureVersionV3 {
		t.Errorf("FixtureVersionOfSHA(v3) = %d, want 3", got)
	}
	if got := FixtureVersionOfSHA("deadbeef"); got != 0 {
		t.Errorf("FixtureVersionOfSHA(unknown) = %d, want 0", got)
	}

	ph2, err := PromptHashFor(jdtriage.FixtureVersionV2, summary)
	if err != nil {
		t.Fatal(err)
	}
	ph3, err := PromptHashFor(jdtriage.FixtureVersionV3, summary)
	if err != nil {
		t.Fatal(err)
	}
	if ph2 != PromptHash(summary) {
		t.Errorf("PromptHashFor(2) = %s, want %s", ph2, PromptHash(summary))
	}
	if ph2 == ph3 {
		t.Fatal("v2 and v3 prompt hashes must differ")
	}
	if _, err := JDTriageTaskFor(99, summary); err == nil {
		t.Error("invalid fixture version accepted by JDTriageTaskFor")
	}

	task2, err := JDTriageTaskFor(jdtriage.FixtureVersionV2, summary)
	if err != nil {
		t.Fatal(err)
	}
	task3, err := JDTriageTaskFor(jdtriage.FixtureVersionV3, summary)
	if err != nil {
		t.Fatal(err)
	}

	p := posting.Posting{Key: "gh:acme:1", Title: "Senior Distributed Systems Engineer", Description: "Design and build distributed storage."}
	id2 := task2.Ident(p, "claude-haiku")
	id3 := task3.Ident(p, "claude-haiku")
	if id2 == id3 {
		t.Fatal("v2 and v3 TeacherIdent must differ")
	}

	store, err := OpenTeacherStore(filepath.Join(t.TempDir(), TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	ans2 := decide.Answer{Slots: map[string]decide.SlotReading{
		"role_fit":    {Reading: decide.Answered, Value: "mismatch_seniority"},
		"sponsorship": {Reading: decide.Answered, Value: "not_stated"},
		"work_mode":   {Reading: decide.Answered, Value: "remote"},
		"seniority":   {Reading: decide.Answered, Value: "senior"},
	}}
	ans3 := decide.Answer{Slots: map[string]decide.SlotReading{
		"role_fit":    {Reading: decide.Answered, Value: "strong_fit"},
		"sponsorship": {Reading: decide.Answered, Value: "not_stated"},
		"work_mode":   {Reading: decide.Answered, Value: "remote"},
		"seniority":   {Reading: decide.Answered, Value: "senior"},
	}}

	var q2, q3 decide.Question
	_, err = task2.Ask(context.Background(), stubDecider{fn: func(_ context.Context, q decide.Question) (decide.Answer, error) {
		q2 = q
		return ans2, nil
	}}, p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = task3.Ask(context.Background(), stubDecider{fn: func(_ context.Context, q decide.Question) (decide.Answer, error) {
		q3 = q
		return ans3, nil
	}}, p)
	if err != nil {
		t.Fatal(err)
	}
	if q2.Prompt == q3.Prompt {
		t.Fatal("v2 and v3 questions sent identical prompts")
	}

	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if err := store.Append(task2.Row(p, "claude-haiku", q2, ans2, t0)); err != nil {
		t.Fatal(err)
	}
	if !store.Has(p.Key, id2) {
		t.Error("store missing v2 row")
	}
	if store.Has(p.Key, id3) {
		t.Error("v2 row satisfied v3 TeacherIdent")
	}

	if err := store.Append(task3.Row(p, "claude-haiku", q3, ans3, t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if !store.Has(p.Key, id3) {
		t.Error("store missing v3 row")
	}

	cur2, err := store.CurrentFor("claude-haiku", summary, jdtriage.FixtureVersionV2)
	if err != nil {
		t.Fatal(err)
	}
	cur3, err := store.CurrentFor("claude-haiku", summary, jdtriage.FixtureVersionV3)
	if err != nil {
		t.Fatal(err)
	}
	r2, ok := cur2.Reading(string(p.Key))
	if !ok || r2["role_fit"] != "mismatch_seniority" {
		t.Errorf("v2 reading = %v (%v), want mismatch_seniority", r2, ok)
	}
	r3, ok := cur3.Reading(string(p.Key))
	if !ok || r3["role_fit"] != "strong_fit" {
		t.Errorf("v3 reading = %v (%v), want strong_fit", r3, ok)
	}

	byPrompt := store.LatestByPrompt("")
	if len(byPrompt) != 2 {
		t.Fatalf("LatestByPrompt returned %d cohorts, want 2", len(byPrompt))
	}
}

func TestV3PositiveReadingsPopulateBrierAndRecoverCellTeacherWants(t *testing.T) {
	// Verify BuildRelevance populates Brier scores and reliability bins when
	// role_fit reads strong_fit / partial_fit (v3) vs mismatch_seniority (v2).
	labels := map[posting.Key]Entry{
		"gh:acme:1": {Source: "decile:9", Labels: map[string]string{WouldApply: "yes"}},
		"gh:acme:2": {Source: "decile:8", Labels: map[string]string{WouldApply: "maybe"}},
		"gh:acme:3": {Source: "decile:5", Labels: map[string]string{WouldApply: "no"}},
	}
	makeRec := func(key posting.Key, roleFit, p string) ledger.Record {
		return ledger.Record{
			Key: key,
			Annotations: map[string]string{
				ledger.AnnTriagePrefix + "role_fit":                              roleFit,
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend: "openrouter:liquid/d1.3-ultra",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:       p,
			},
		}
	}
	v2Recs := []ledger.Record{
		makeRec("gh:acme:1", "mismatch_seniority", "0.92"),
		makeRec("gh:acme:2", "mismatch_seniority", "0.88"),
		makeRec("gh:acme:3", "mismatch_domain", "0.95"),
	}
	repV2 := BuildRelevance(labels, v2Recs, nil, DefaultPrecisionKs, Names{})
	if len(repV2.Backends) != 1 || repV2.Backends[0].Positive != 0 || repV2.Backends[0].Scored != 0 {
		t.Fatalf("v2 backends = %+v, want 0 positive and 0 scored", repV2.Backends)
	}
	if _, ok := repV2.Backends[0].Brier(); ok {
		t.Error("v2 should have no Brier score with 0 positive readings")
	}

	v3Recs := []ledger.Record{
		makeRec("gh:acme:1", "strong_fit", "0.90"),
		makeRec("gh:acme:2", "partial_fit", "0.70"),
		makeRec("gh:acme:3", "mismatch_domain", "0.95"),
	}
	repV3 := BuildRelevance(labels, v3Recs, nil, DefaultPrecisionKs, Names{})
	if len(repV3.Backends) != 1 {
		t.Fatalf("v3 backends = %d, want 1", len(repV3.Backends))
	}
	br := repV3.Backends[0]
	if br.Positive != 2 || br.Scored != 2 {
		t.Errorf("v3 positive=%d scored=%d, want 2, 2", br.Positive, br.Scored)
	}
	brier, ok := br.Brier()
	if !ok || brier <= 0 || brier >= 0.25 {
		t.Errorf("v3 Brier = (%v, %v), want well-calibrated positive score < 0.25", brier, ok)
	}
	nonEmptyBins := 0
	for _, bin := range br.Bins {
		if bin.N > 0 {
			nonEmptyBins++
		}
	}
	if nonEmptyBins != 2 {
		t.Errorf("v3 populated reliability bins = %d, want 2", nonEmptyBins)
	}

	// Verify TeacherViewOf and AuditDraw recover CellTeacherWants volume with v3 positive readings.
	v2Row := TeacherRow{Slots: map[string]TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: "mismatch_seniority"}}}
	v3Row := TeacherRow{Slots: map[string]TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: "strong_fit"}}}
	if got := TeacherViewOf(v2Row); got != TeacherRejects {
		t.Errorf("TeacherViewOf(v2 mismatch_seniority) = %v, want TeacherRejects", got)
	}
	if got := TeacherViewOf(v3Row); got != TeacherWants {
		t.Errorf("TeacherViewOf(v3 strong_fit) = %v, want TeacherWants", got)
	}

	candsV2 := []AuditCandidate{
		{Key: "gh:acme:d1", Dropped: true, Class: "model:role_fit", Teacher: TeacherViewOf(v2Row)},
		{Key: "gh:acme:d2", Dropped: true, Class: "model:role_fit", Teacher: TeacherViewOf(v2Row)},
	}
	candsV3 := []AuditCandidate{
		{Key: "gh:acme:d1", Dropped: true, Class: "model:role_fit", Teacher: TeacherViewOf(v3Row)},
		{Key: "gh:acme:d2", Dropped: true, Class: "model:role_fit", Teacher: TeacherViewOf(v3Row)},
	}
	planV2 := AuditDraw(candsV2, nil, "2026-W50", AuditQuotas{Disagree: 2})
	planV3 := AuditDraw(candsV3, nil, "2026-W50", AuditQuotas{Disagree: 2})
	wantsPool := func(p AuditPlan) int {
		for _, s := range p.Strata {
			if s.Source == CellTeacherWants {
				return s.Pool
			}
		}
		return 0
	}
	if got := wantsPool(planV2); got != 0 {
		t.Errorf("v2 CellTeacherWants pool = %d, want 0", got)
	}
	if got := wantsPool(planV3); got != 2 {
		t.Errorf("v3 CellTeacherWants pool = %d, want 2", got)
	}
}

type stubDecider struct {
	fn func(context.Context, decide.Question) (decide.Answer, error)
}

func (s stubDecider) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	return s.fn(ctx, q)
}
