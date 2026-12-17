package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

func pinTesslBuilt(t *testing.T, v bool) {
	t.Helper()
	old := tesslBuilt
	tesslBuilt = v
	t.Cleanup(func() { tesslBuilt = old })
}

func pinFakeModelPrefix(t *testing.T) {
	t.Helper()
	old := semanticModelPrefix
	semanticModelPrefix = func(config.Config) string { return "" }
	t.Cleanup(func() { semanticModelPrefix = old })
}

func synthSemanticProfile(generic bool) semantic.Profile {
	return semantic.Profile{
		Target:        "Backend and distributed systems software engineering in Go and Kubernetes",
		GenericTarget: generic,
		Chunks: []semantic.Chunk{
			{Label: "systems", Text: "Distributed Go services, Kubernetes operators, gRPC APIs, low-latency inference infrastructure."},
			{Label: "storage", Text: "High-throughput storage engines, PostgreSQL performance tuning, observability and reliability."},
		},
	}
}

func warmTestScoreCache(t *testing.T, stateDir string, prof semantic.Profile, docs []semantic.Doc) {
	t.Helper()
	emb := semantic.NewFakeEmbedder(32, nil)
	m, err := semantic.NewMatcher(emb, prof, semanticDir(stateDir))
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	if _, err := m.Warm(context.Background(), docs, len(docs)); err != nil {
		t.Fatalf("Warm: %v", err)
	}
}

func TestPromoteStarvedExcludesBelowFloorPostings(t *testing.T) {
	pinStarveClock(t)
	var recs []ledger.Record
	for i := 0; i < 10; i++ {
		recs = append(recs, freshRec(i))
	}
	// Oldest -> newest among starved postings:
	// old000: waited 10d, below floor -> MUST be excluded from starvation slice
	// old001: waited 9d, above floor  -> MUST be promoted
	// old002: waited 8d, unscreened   -> MUST be promoted
	// old003: waited 7d, thin         -> still eligible (3rd in line; share=2)
	waits := []time.Duration{10 * 24 * time.Hour, 9 * 24 * time.Hour, 8 * 24 * time.Hour, 7 * 24 * time.Hour}
	for i, d := range waits {
		recs = append(recs, starvedRec(i, d))
	}

	belowFloor := map[posting.Key]bool{
		"gh:acme:old000": true,
	}
	orderAdvance(recs, recs, nil, withSlots(8), withStarveExclude(func(r ledger.Record) bool {
		return belowFloor[r.Key]
	}))
	got := starveKeys(recs)
	want := []posting.Key{"gh:acme:old001", "gh:acme:old002"}
	if !slices.Equal(got[:2], want) {
		t.Fatalf("promoted = %v, want %v (below-floor old000 must be excluded)", got[:2], want)
	}
	if slices.Contains(got[:8], posting.Key("gh:acme:old000")) {
		t.Fatalf("below-floor posting old000 entered the 8 advance slots: %v", got[:8])
	}
}

func TestSemanticStarveExcludeRespectsFloorThinUnscreenedProtectedTitleAndShadow(t *testing.T) {
	pinTesslBuilt(t, true)
	pinFakeModelPrefix(t)
	stateDir := t.TempDir()
	prof := synthSemanticProfile(false)

	lowRec := ledger.Record{
		Key: "gh:acme:low",
		Posting: posting.Posting{
			Key:         "gh:acme:low",
			Title:       "Pastry Chef",
			Description: "Bake croissants, sourdough bread, tarts, and seasonal desserts in an artisan bakery kitchen. Manage morning oven schedules, pastry dough lamination, and cafe display cases.",
		},
	}
	highRec := ledger.Record{
		Key: "gh:acme:high",
		Posting: posting.Posting{
			Key:         "gh:acme:high",
			Title:       "Senior Distributed Systems Engineer",
			Description: "Build distributed Go services, Kubernetes operators, gRPC APIs, and low-latency inference infrastructure. Improve PostgreSQL performance and observability.",
		},
	}
	thinRec := ledger.Record{
		Key: "gh:acme:thin",
		Posting: posting.Posting{
			Key:         "gh:acme:thin",
			Title:       "Bakery Helper",
			Description: "Help in kitchen.",
		},
	}
	unscreenedRec := ledger.Record{
		Key: "gh:acme:unscreened",
		Posting: posting.Posting{
			Key:         "gh:acme:unscreened",
			Title:       "Account Executive",
			Description: "Manage enterprise SaaS accounts and quarterly sales quotas.",
		},
	}
	titleMatchRec := ledger.Record{
		Key: "gh:acme:titlematch",
		Posting: posting.Posting{
			Key:         "gh:acme:titlematch",
			Title:       "ML Platform Engineer",
			Description: "Bake croissants, sourdough bread, tarts, and seasonal desserts in an artisan bakery kitchen. Manage morning oven schedules, pastry dough lamination, and cafe display cases.",
		},
	}

	warmTestScoreCache(t, stateDir, prof, []semantic.Doc{
		{Key: string(lowRec.Key), Title: lowRec.Posting.Title, Description: lowRec.Posting.Description},
		{Key: string(highRec.Key), Title: highRec.Posting.Title, Description: highRec.Posting.Description},
		{Key: string(thinRec.Key), Title: thinRec.Posting.Title, Description: thinRec.Posting.Description},
		{Key: string(titleMatchRec.Key), Title: titleMatchRec.Posting.Title, Description: titleMatchRec.Posting.Description},
	})

	// Pick a floor strictly between lowRec and highRec scores.
	m, err := semantic.OpenLookup(prof, semanticDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	lowMatch, okLow := semanticScore(m, lowRec)
	highMatch, okHigh := semanticScore(m, highRec)
	thinMatch, okThin := semanticScore(m, thinRec)
	if !okLow || !okHigh || !okThin {
		t.Fatalf("expected cached scores: low=%v high=%v thin=%v", okLow, okHigh, okThin)
	}
	if lowMatch.Thin || !thinMatch.Thin || !(lowMatch.Score < highMatch.Score) {
		t.Fatalf("unexpected fixture scores: low=%+v high=%+v thin=%+v", lowMatch, highMatch, thinMatch)
	}
	floor := (lowMatch.Score + highMatch.Score) / 2

	cfg := config.Default()
	cfg.Semantic.Snapshot = "/tmp/fake-snapshot"
	cfg.KB.Bank = "/tmp/fake-bank.json"
	cfg.TitleSignals.Include = []string{"ML Platform"}
	cfg.Funnel.SemanticGate = config.SemanticGate{Enabled: true, Floor: &floor}

	profFn := func() (semantic.Profile, error) { return prof, nil }
	protect := func(k posting.Key) bool { return k == lowRec.Key }

	// Without protect: lowRec is excluded; high, thin, unscreened, and positive-title are NOT excluded.
	excl := semanticStarveExcludeWith(cfg, stateDir, nil, profFn)
	if excl == nil {
		t.Fatal("expected non-nil starvation exclude predicate")
	}
	if !excl(lowRec) {
		t.Errorf("below-floor non-thin posting should be excluded from starvation promotion")
	}
	if excl(highRec) {
		t.Errorf("above-floor posting must not be excluded")
	}
	if excl(thinRec) {
		t.Errorf("thin posting must not be excluded")
	}
	if excl(unscreenedRec) {
		t.Errorf("unscreened posting must not be excluded")
	}
	if excl(titleMatchRec) {
		t.Errorf("positive-title posting must not be excluded")
	}

	// With protect: protected lowRec is NOT excluded.
	exclProt := semanticStarveExcludeWith(cfg, stateDir, protect, profFn)
	if exclProt(lowRec) {
		t.Errorf("protected posting must not be excluded from starvation promotion")
	}

	// Shadow mode: returns nil (does not exclude).
	shadowCfg := cfg
	shadowCfg.Funnel.SemanticGate.Shadow = true
	if semanticStarveExcludeWith(shadowCfg, stateDir, nil, profFn) != nil {
		t.Errorf("shadow mode must not exclude starved postings")
	}

	// Disabled mode: returns nil.
	offCfg := cfg
	offCfg.Funnel.SemanticGate.Enabled = false
	if semanticStarveExcludeWith(offCfg, stateDir, nil, profFn) != nil {
		t.Errorf("disabled gate must not exclude starved postings")
	}
}

func TestBuildSemanticGateWiringAndFailOpen(t *testing.T) {
	cfg := config.Default()
	cfg.Semantic.Snapshot = "/tmp/fake-snapshot"
	cfg.KB.Bank = "/tmp/fake-bank.json"
	floor := 0.50
	holdout := 0.0
	cfg.Funnel.SemanticGate = config.SemanticGate{Enabled: true, Floor: &floor, HoldoutPct: &holdout}
	rec := ledger.Record{Key: "gh:acme:1", Posting: posting.Posting{Key: "gh:acme:1", Title: "Role", Description: "Some description text."}}

	t.Run("disabled returns nil", func(t *testing.T) {
		off := cfg
		off.Funnel.SemanticGate.Enabled = false
		if g := buildSemanticGateWith(off, t.TempDir(), nil); g != nil {
			t.Fatalf("expected nil gate when disabled, got %+v", g)
		}
	})

	t.Run("TesslBuilt false fails open with CauseSemanticUnavailable", func(t *testing.T) {
		pinTesslBuilt(t, false)
		g := buildSemanticGateWith(cfg, t.TempDir(), func() (semantic.Profile, error) {
			return synthSemanticProfile(false), nil
		})
		_, _, cause := g.Lookup(rec)
		if cause != pipeline.CauseSemanticUnavailable {
			t.Fatalf("cause = %q, want %q", cause, pipeline.CauseSemanticUnavailable)
		}
	})

	t.Run("GenericTarget true fails open with CauseSemanticGenericTarget", func(t *testing.T) {
		pinTesslBuilt(t, true)
		g := buildSemanticGateWith(cfg, t.TempDir(), func() (semantic.Profile, error) {
			return synthSemanticProfile(true), nil
		})
		_, _, cause := g.Lookup(rec)
		if cause != pipeline.CauseSemanticGenericTarget {
			t.Fatalf("cause = %q, want %q", cause, pipeline.CauseSemanticGenericTarget)
		}
	})

	t.Run("unreadable score cache fails open with CauseSemanticCacheUnreadable", func(t *testing.T) {
		pinTesslBuilt(t, true)
		stateDir := t.TempDir()
		dir := semanticDir(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "semantic-scores.json"), []byte("{not valid json"), 0o600); err != nil {
			t.Fatal(err)
		}
		g := buildSemanticGateWith(cfg, stateDir, func() (semantic.Profile, error) {
			return synthSemanticProfile(false), nil
		})
		_, _, cause := g.Lookup(rec)
		if cause != pipeline.CauseSemanticCacheUnreadable {
			t.Fatalf("cause = %q, want %q", cause, pipeline.CauseSemanticCacheUnreadable)
		}
	})
}
