package pipeline

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
)

func testEngineeringProfile() semantic.Profile {
	return semantic.Profile{
		Target: "early-career backend, distributed systems, and ML infrastructure software engineering roles",
		Chunks: []semantic.Chunk{
			{Label: "skills", Text: "Skills: Go, Golang, Rust, Python, Kubernetes, gRPC, PostgreSQL, Redis, Linux, Distributed Systems", Weight: 1},
			{Label: "Backend Software Engineer", Text: "Built high-throughput Go microservices and distributed storage pipelines with gRPC and Kubernetes.", Weight: 1},
			{Label: "ML Systems Engineer", Text: "Designed low-latency inference serving pipelines and GPU scheduling infrastructure in Rust and Python.", Weight: 1},
		},
	}
}

type fakeTier1A struct {
	scores map[posting.Key]Tier1AResult
	unav   map[posting.Key]bool
}

func (f *fakeTier1A) Score(p posting.Posting) (Tier1AResult, bool) {
	if f.unav[p.Key] {
		return Tier1AResult{}, false
	}
	r, ok := f.scores[p.Key]
	return r, ok
}

type fakeTier1B struct {
	matches map[string]semantic.Match
}

func (f *fakeTier1B) Lookup(key string, _ string) (semantic.Match, bool) {
	m, ok := f.matches[key]
	return m, ok
}

type countingTriager struct {
	calls atomic.Int64
	fn    func(p posting.Posting) decide.Answer
}

func (c *countingTriager) Triage(_ context.Context, p posting.Posting) (decide.Answer, error) {
	c.calls.Add(1)
	if c.fn != nil {
		return c.fn(p), nil
	}
	return okAns("remote", 0.95), nil
}

func seedLivePosting(t *testing.T, l ledger.Ledger, p posting.Posting) {
	t.Helper()
	if err := l.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Key:     p.Key,
		Status:  posting.Live,
		Posting: &p,
		Reason:  "seed",
	}); err != nil {
		t.Fatal(err)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestBM25Tier1AScorerRelevanceAndSignals(t *testing.T) {
	scorer, err := NewBM25Tier1AScorer(testEngineeringProfile())
	if err != nil {
		t.Fatalf("NewBM25Tier1AScorer: %v", err)
	}

	onDomain := posting.Posting{
		Key:         "gh:acme:1",
		Title:       "Backend Software Engineer",
		Description: "Build distributed Go microservices using gRPC, Kubernetes, PostgreSQL, and Linux systems.",
	}
	offDomain := posting.Posting{
		Key:         "gh:acme:2",
		Title:       "Pastry Chef",
		Description: "Bake croissants, sourdough bread, and custom wedding cakes in a commercial bakery kitchen.",
	}
	execRole := posting.Posting{
		Key:         "gh:acme:3",
		Title:       "VP of Engineering",
		Description: "Lead global engineering organization, budget planning, and quarterly executive strategy.",
	}
	juniorRole := posting.Posting{
		Key:         "gh:acme:4",
		Title:       "Junior Backend Engineer",
		Description: "Write Go services and maintain PostgreSQL schemas on Linux containers.",
	}

	rOn, ok := scorer.Score(onDomain)
	if !ok {
		t.Fatal("on-domain posting should score")
	}
	rOff, ok := scorer.Score(offDomain)
	if !ok {
		t.Fatal("off-domain posting should score")
	}
	if rOn.Score <= 0.30 {
		t.Errorf("on-domain score = %.3f, want > 0.30", rOn.Score)
	}
	if rOff.Score >= DefaultTier1AConservativeFloor {
		t.Errorf("off-domain score = %.3f, want < conservative floor %.3f", rOff.Score, DefaultTier1AConservativeFloor)
	}
	if rOn.TrackMatch != 1 {
		t.Errorf("on-domain TrackMatch = %d, want 1", rOn.TrackMatch)
	}

	rExec, ok := scorer.Score(execRole)
	if !ok {
		t.Fatal("exec posting should score")
	}
	rJunior, ok := scorer.Score(juniorRole)
	if !ok {
		t.Fatal("junior posting should score")
	}
	if rJunior.Score <= rExec.Score {
		t.Errorf("junior backend score (%.3f) should exceed VP role (%.3f)", rJunior.Score, rExec.Score)
	}

	// Empty or degenerate profile must return an error.
	if _, err := NewBM25Tier1AScorer(semantic.Profile{}); err == nil {
		t.Fatal("expected error for empty profile")
	}
}

func TestStage1UnionRescueFusionAndEnforceSkip(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	pRescued := posting.Posting{
		Key:         "gh:acme:rescued",
		Title:       "Platform Builder",
		Description: "Craft resilient cloud services and scalable compute orchestration for large fleets.",
	}
	pScreened := posting.Posting{
		Key:         "gh:acme:screened",
		Title:       "Boutique Floral Designer",
		Description: "Arrange seasonal bouquets and manage retail storefront displays for local events.",
	}
	pPass1A := posting.Posting{
		Key:         "gh:acme:pass1a",
		Title:       "Backend Go Engineer",
		Description: "Develop Go microservices with gRPC and PostgreSQL on Kubernetes clusters.",
	}
	for _, p := range []posting.Posting{pRescued, pScreened, pPass1A} {
		seedLivePosting(t, l, p)
	}

	tr := &countingTriager{}
	fo := &FailOpen{}
	gate := &Stage1Gate{
		Mode:           ScreenEnforce,
		TesslAvailable: boolPtr(true),
		Tier1A: &fakeTier1A{scores: map[posting.Key]Tier1AResult{
			pRescued.Key:  {Score: 0.04}, // below Tier 1A floor (0.15)
			pScreened.Key: {Score: 0.03}, // below Tier 1A floor (0.15)
			pPass1A.Key:   {Score: 0.65}, // above Tier 1A floor (0.15)
		}},
		Tier1B: &fakeTier1B{matches: map[string]semantic.Match{
			string(pRescued.Key):  {Score: 0.72, Thin: false}, // rescues!
			string(pScreened.Key): {Score: 0.10, Thin: false}, // also below Tier 1B floor (0.25)
			string(pPass1A.Key):   {Score: 0.10, Thin: false}, // Tier 1A already passes
		}},
		Tier1AFloor: DefaultTier1AFloor,
		Tier1BFloor: DefaultTier1BFloor,
		HoldoutRate: 0,
	}

	r := newRunner(l, tr, Funnel{FailOpen: fo, Screen: gate})
	for _, k := range []posting.Key{pRescued.Key, pScreened.Key, pPass1A.Key} {
		if err := r.Advance(ctx, k); err != nil {
			t.Fatalf("Advance(%s): %v", k, err)
		}
	}

	if got := tr.calls.Load(); got != 2 {
		t.Fatalf("Triager calls = %d, want 2 (rescued + pass1a; screened skipped)", got)
	}
	recScreened, _ := l.Get(pScreened.Key)
	if recScreened.Status != posting.Dropped {
		t.Errorf("screened status = %s, want dropped", recScreened.Status)
	}
	if recScreened.Annotations[AnnTriageSkipped] != CauseStage1Screen {
		t.Errorf("screened AnnTriageSkipped = %q, want %q", recScreened.Annotations[AnnTriageSkipped], CauseStage1Screen)
	}
	if recScreened.Annotations[AnnScreenVerdict] != VerdictScreenOut {
		t.Errorf("screened verdict = %q, want %q", recScreened.Annotations[AnnScreenVerdict], VerdictScreenOut)
	}

	recRescued, _ := l.Get(pRescued.Key)
	if recRescued.Status == posting.Dropped {
		t.Errorf("rescued posting should not be dropped, got %s", recRescued.Status)
	}
	if recRescued.Annotations[AnnScreenVerdict] != VerdictRescue1B {
		t.Errorf("rescued verdict = %q, want %q", recRescued.Annotations[AnnScreenVerdict], VerdictRescue1B)
	}
	cal := gate.Calibration()
	if cal.Rescued1B != 1 || cal.Rescued1BTriaged != 1 || cal.ScreenedOut != 1 {
		t.Errorf("unexpected calibration: %+v", cal)
	}
	if fo.Counts().Total() != 0 {
		t.Errorf("expected zero fail-open counts when both tiers ran, got %+v", fo.Counts())
	}
}

func TestStage1NonTesslConservativeFallbackAndFailOpen(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	pUltraLow := posting.Posting{
		Key:         "gh:acme:offdomain",
		Title:       "Pastry Chef",
		Description: "Prepare croissants, bread dough, and dessert pastries for morning bakery service.",
	}
	pMarginal := posting.Posting{
		Key:         "gh:acme:marginal",
		Title:       "Technical Writer",
		Description: "Document API endpoints and developer workflows for cloud software products.",
	}
	seedLivePosting(t, l, pUltraLow)
	seedLivePosting(t, l, pMarginal)

	tr := &countingTriager{}
	fo := &FailOpen{}
	gate := &Stage1Gate{
		Mode:                    ScreenEnforce,
		TesslAvailable:          boolPtr(false),
		Tier1A:                  &fakeTier1A{scores: map[posting.Key]Tier1AResult{pUltraLow.Key: {Score: 0.02}, pMarginal.Key: {Score: 0.10}}},
		Tier1AFloor:             0.15,
		Tier1AConservativeFloor: 0.05,
		HoldoutRate:             0,
	}

	r := newRunner(l, tr, Funnel{FailOpen: fo, Screen: gate})
	if err := r.Advance(ctx, pUltraLow.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(ctx, pMarginal.Key); err != nil {
		t.Fatal(err)
	}

	// Only pMarginal should reach Triager; pUltraLow (< 0.05) skips triage.
	if got := tr.calls.Load(); got != 1 {
		t.Fatalf("Triager calls = %d, want 1", got)
	}
	recLow, _ := l.Get(pUltraLow.Key)
	if recLow.Status != posting.Dropped || recLow.Annotations[AnnTriageSkipped] != CauseStage1Screen {
		t.Errorf("ultra-low posting not screened out: status=%s skipped=%q", recLow.Status, recLow.Annotations[AnnTriageSkipped])
	}
	if recLow.Annotations[AnnScreenTier1BStatus] != Tier1BStatusTesslUnavailable {
		t.Errorf("tier1b_status = %q, want %q", recLow.Annotations[AnnScreenTier1BStatus], Tier1BStatusTesslUnavailable)
	}
	// FailOpen records Tier 1B unavailability on both postings without failing the run.
	if got := fo.Counts().ScreenTier1BUnavailable; got != 2 {
		t.Errorf("FailOpen.ScreenTier1BUnavailable = %d, want 2", got)
	}
}

func TestStage1ShadowModeCalibrationPrecisionRecall(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	// 4 postings:
	//   tp: predicted screen_out, model drops -> TP
	//   fp: predicted screen_out, model keeps -> FP
	//   tn: predicted pass, model keeps       -> TN
	//   fn: predicted pass, model drops       -> FN
	cases := []struct {
		key    posting.Key
		t1a    float64
		t1b    float64
		dropBy bool
	}{
		{"gh:acme:tp", 0.02, 0.05, true},
		{"gh:acme:fp", 0.02, 0.05, false},
		{"gh:acme:tn", 0.70, 0.80, false},
		{"gh:acme:fn", 0.70, 0.80, true},
	}
	t1aScores := map[posting.Key]Tier1AResult{}
	t1bMatches := map[string]semantic.Match{}
	dropSet := map[posting.Key]bool{}
	for _, tc := range cases {
		seedLivePosting(t, l, posting.Posting{
			Key:         tc.key,
			Title:       "Software Role",
			Description: "Detailed description with enough non-space characters to pass the description floor.",
		})
		t1aScores[tc.key] = Tier1AResult{Score: tc.t1a}
		t1bMatches[string(tc.key)] = semantic.Match{Score: tc.t1b}
		dropSet[tc.key] = tc.dropBy
	}

	tr := &countingTriager{fn: func(p posting.Posting) decide.Answer {
		if dropSet[p.Key] {
			return okAns("onsite", 0.99)
		}
		return okAns("remote", 0.99)
	}}
	gate := &Stage1Gate{
		Mode:           ScreenShadow,
		TesslAvailable: boolPtr(true),
		Tier1A:         &fakeTier1A{scores: t1aScores},
		Tier1B:         &fakeTier1B{matches: t1bMatches},
		Tier1AFloor:    0.15,
		Tier1BFloor:    0.25,
	}
	r := newRunner(l, tr, Funnel{Screen: gate})
	r.Policy.Rules = []DropRule{{Slot: "remote", Values: []string{"onsite"}, MinOpenRouterProb: 0.8}}

	for _, tc := range cases {
		if err := r.Advance(ctx, tc.key); err != nil {
			t.Fatalf("Advance(%s): %v", tc.key, err)
		}
	}

	// Shadow mode: ZERO postings skip triage.
	if got := tr.calls.Load(); got != 4 {
		t.Fatalf("shadow mode Triager calls = %d, want 4", got)
	}
	cal := gate.Calibration()
	if cal.ScreenedOut != 0 {
		t.Errorf("shadow mode ScreenedOut = %d, want 0", cal.ScreenedOut)
	}
	if cal.TruePositives != 1 || cal.FalsePositives != 1 || cal.TrueNegatives != 1 || cal.FalseNegatives != 1 {
		t.Fatalf("unexpected confusion matrix: %+v", cal)
	}
	if p, ok := cal.Precision(); !ok || math.Abs(p-0.5) > 1e-9 {
		t.Errorf("Precision = (%v, %v), want (0.5, true)", p, ok)
	}
	if rec, ok := cal.Recall(); !ok || math.Abs(rec-0.5) > 1e-9 {
		t.Errorf("Recall = (%v, %v), want (0.5, true)", rec, ok)
	}
	if kr, ok := cal.KeepRecall(); !ok || math.Abs(kr-0.5) > 1e-9 {
		t.Errorf("KeepRecall = (%v, %v), want (0.5, true)", kr, ok)
	}

	// Persisted ledger annotations summarize to the exact same metrics.
	fromLedger := SummarizeScreenAnnotations(l.All())
	if fromLedger != cal {
		t.Errorf("SummarizeScreenAnnotations = %+v, want %+v", fromLedger, cal)
	}
}

func TestStage1HoldoutAndBypasses(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	pProtected := posting.Posting{
		Key:         "gh:acme:protected",
		Title:       "Pastry Chef",
		Description: "Bake pastries and manage oven schedules in a busy restaurant kitchen.",
	}
	pIncluded := posting.Posting{
		Key:         "gh:acme:included",
		Title:       "Systems Engineer",
		Description: "Manage general operations with unusual wording that scores low lexically.",
	}
	pHoldout := posting.Posting{
		Key:         "gh:acme:holdout",
		Title:       "Pastry Chef",
		Description: "Bake pastries and manage oven schedules in a busy restaurant kitchen.",
	}
	for _, p := range []posting.Posting{pProtected, pIncluded, pHoldout} {
		seedLivePosting(t, l, p)
	}

	tr := &countingTriager{}
	gate := &Stage1Gate{
		Mode:           ScreenEnforce,
		TesslAvailable: boolPtr(true),
		Tier1A: &fakeTier1A{scores: map[posting.Key]Tier1AResult{
			pProtected.Key: {Score: 0.01},
			pIncluded.Key:  {Score: 0.01},
			pHoldout.Key:   {Score: 0.01},
		}},
		Tier1B: &fakeTier1B{matches: map[string]semantic.Match{
			string(pProtected.Key): {Score: 0.01},
			string(pIncluded.Key):  {Score: 0.01},
			string(pHoldout.Key):   {Score: 0.01},
		}},
		Tier1AFloor:  0.15,
		Tier1BFloor:  0.25,
		HoldoutRate:  1.0, // force holdout for pHoldout
		HoldoutSeed:  "test-seed",
		TitleInclude: func(title string) bool { return strings.Contains(title, "Systems Engineer") },
	}
	r := newRunner(l, tr, Funnel{Screen: gate})
	r.Protect = func(k posting.Key) bool { return k == pProtected.Key }

	for _, k := range []posting.Key{pProtected.Key, pIncluded.Key, pHoldout.Key} {
		if err := r.Advance(ctx, k); err != nil {
			t.Fatalf("Advance(%s): %v", k, err)
		}
	}

	if got := tr.calls.Load(); got != 3 {
		t.Fatalf("Triager calls = %d, want 3 (all bypassed or held out)", got)
	}
	if rec, _ := l.Get(pProtected.Key); rec.Annotations[AnnScreenVerdict] != VerdictBypassProtected {
		t.Errorf("protected verdict = %q, want %q", rec.Annotations[AnnScreenVerdict], VerdictBypassProtected)
	}
	if rec, _ := l.Get(pIncluded.Key); rec.Annotations[AnnScreenVerdict] != VerdictBypassTitleInclude {
		t.Errorf("included verdict = %q, want %q", rec.Annotations[AnnScreenVerdict], VerdictBypassTitleInclude)
	}
	if rec, _ := l.Get(pHoldout.Key); rec.Annotations[AnnScreenVerdict] != VerdictHoldout || rec.Annotations[AnnScreenHoldout] != "true" {
		t.Errorf("holdout annotations wrong: verdict=%q holdout=%q", rec.Annotations[AnnScreenVerdict], rec.Annotations[AnnScreenHoldout])
	}

	// Deterministic holdout sampling check: same key+seed always gives same result.
	detGate := &Stage1Gate{HoldoutRate: 0.25, HoldoutSeed: "fixed-seed"}
	sampled := 0
	for i := 0; i < 200; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:%04d", i))
		first := detGate.inHoldout(k)
		if detGate.inHoldout(k) != first {
			t.Fatalf("holdout not deterministic for %s", k)
		}
		if first {
			sampled++
		}
	}
	if sampled == 0 || sampled == 200 {
		t.Errorf("expected partial holdout sample around 25%%, got %d/200", sampled)
	}
}

func TestStage1AdversarialInputsAndFailOpen(t *testing.T) {
	ctx := context.Background()
	scorer, err := NewBM25Tier1AScorer(testEngineeringProfile())
	if err != nil {
		t.Fatal(err)
	}

	// Unreadable / punctuation / HTML-only descriptions must fail open (ok == false).
	for _, desc := range []string{
		"",
		"   \n\t  ",
		"!!! @@@ ### $$$ %%% ^^^ &&& *** ((( )))",
		"<div><p><br/></p></div>",
		"\xff\xfe\x00\x01\x02",
	} {
		if _, ok := scorer.Score(posting.Posting{Title: "Role", Description: desc}); ok {
			t.Errorf("expected ok=false for unreadable description %q", desc)
		}
	}

	// Oversized description (512 KiB) must be bounded and not panic.
	huge := strings.Repeat("Go Kubernetes distributed systems microservices ", 12000)
	if res, ok := scorer.Score(posting.Posting{Title: "Backend Engineer", Description: huge}); !ok || !isFinite(res.Score) {
		t.Errorf("oversized description failed: ok=%v score=%v", ok, res.Score)
	}

	// Tessl build with thin match, cache miss, and NaN score must all fail open.
	l := openLedger(t)
	pThin := posting.Posting{Key: "gh:acme:thin", Title: "Pastry Chef", Description: "Bake pastries and breads daily for morning customers."}
	pMiss := posting.Posting{Key: "gh:acme:miss", Title: "Pastry Chef", Description: "Bake pastries and breads daily for morning customers."}
	pNaN := posting.Posting{Key: "gh:acme:nan", Title: "Pastry Chef", Description: "Bake pastries and breads daily for morning customers."}
	for _, p := range []posting.Posting{pThin, pMiss, pNaN} {
		seedLivePosting(t, l, p)
	}

	tr := &countingTriager{}
	fo := &FailOpen{}
	gate := &Stage1Gate{
		Mode:           ScreenEnforce,
		TesslAvailable: boolPtr(true),
		Tier1A:         scorer,
		Tier1B: &fakeTier1B{matches: map[string]semantic.Match{
			string(pThin.Key): {Score: 0.01, Thin: true},
			string(pNaN.Key):  {Score: math.NaN(), Thin: false},
		}},
		HoldoutRate: 0,
	}
	r := newRunner(l, tr, Funnel{FailOpen: fo, Screen: gate})
	for _, k := range []posting.Key{pThin.Key, pMiss.Key, pNaN.Key} {
		if err := r.Advance(ctx, k); err != nil {
			t.Fatalf("Advance(%s): %v", k, err)
		}
	}
	if got := tr.calls.Load(); got != 3 {
		t.Fatalf("all 3 unavailable-Tier1B postings must fail open to triage, got %d calls", got)
	}
	if got := fo.Counts().ScreenTier1BUnavailable; got != 3 {
		t.Errorf("FailOpen.ScreenTier1BUnavailable = %d, want 3", got)
	}

	// Verify no posting text or PII leaks into triage.screen.* annotations.
	for _, rec := range l.All() {
		for k, v := range rec.Annotations {
			if strings.HasPrefix(k, AnnScreenPrefix) {
				if strings.Contains(strings.ToLower(v), "pastry") || strings.Contains(strings.ToLower(v), "bakery") {
					t.Errorf("posting text leaked into screen annotation %s=%q", k, v)
				}
			}
		}
	}
}

func TestStage1ConcurrentAdvanceRaceSafe(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	scorer, err := NewBM25Tier1AScorer(testEngineeringProfile())
	if err != nil {
		t.Fatal(err)
	}
	const n = 24
	keys := make([]posting.Key, n)
	matches := make(map[string]semantic.Match, n)
	for i := 0; i < n; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:c%02d", i))
		keys[i] = k
		p := posting.Posting{
			Key:         k,
			Title:       "Backend Software Engineer",
			Description: "Build distributed Go services with Kubernetes and gRPC in production.",
		}
		if i%2 == 0 {
			p.Title = "Pastry Chef"
			p.Description = "Bake croissants and cakes in a retail bakery kitchen daily."
			matches[string(k)] = semantic.Match{Score: 0.05}
		} else {
			matches[string(k)] = semantic.Match{Score: 0.80}
		}
		seedLivePosting(t, l, p)
	}

	tr := &countingTriager{}
	fo := &FailOpen{}
	gate := &Stage1Gate{
		Mode:           ScreenShadow,
		TesslAvailable: boolPtr(true),
		Tier1A:         scorer,
		Tier1B:         &fakeTier1B{matches: matches},
	}
	r := newRunner(l, tr, Funnel{FailOpen: fo, Screen: gate})

	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(1)
		go func(key posting.Key) {
			defer wg.Done()
			if err := r.Advance(ctx, key); err != nil {
				t.Errorf("Advance(%s): %v", key, err)
			}
		}(k)
	}
	wg.Wait()

	if got := gate.Calibration().Evaluated; got != n {
		t.Errorf("Evaluated = %d, want %d", got, n)
	}
}
