package pipeline

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRetriagePolicyDropsRespectsProtection(t *testing.T) {
	l := openLedger(t)
	mgrRules := []DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}}
	p := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules:      mgrRules,
		ReadTitle:  readsOn(map[string]TitleReading{"Manager": {Slot: "seniority", Value: "manager"}}),
		Exclude:    excludeTitle("Intern"),
	}

	const (
		unmarkedTitle = posting.Key("gh:acme:1")
		markedTitle   = posting.Key("gh:acme:2")
		markedModel   = posting.Key("gh:acme:3")
		unmarkedModel = posting.Key("gh:acme:4")
	)
	seed := func(k posting.Key, title string, ann map[string]string) {
		t.Helper()
		post := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: title, Description: "Long enough description for retriage testing."}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &post}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Dropped, Annotations: ann, Reason: "dropped"}); err != nil {
			t.Fatal(err)
		}
	}

	titleAnn := map[string]string{
		ledger.AnnTriagePrefix + "backend":                                   TitleBackend,
		ledger.AnnTriagePrefix + "seniority":                                 "manager",
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixReading: "answered",
	}
	modelAnn := map[string]string{
		ledger.AnnTriagePrefix + "backend":   "d1-ultra",
		AnnTriageModel:                       "m1",
		ledger.AnnTriagePrefix + "seniority": "mid",
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixReading: "answered",
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixP:       "0.9500",
	}

	seed(unmarkedTitle, "Engineering Manager", titleAnn)
	seed(markedTitle, "Engineering Manager", titleAnn)
	seed(markedModel, "Software Engineer Intern", modelAnn)
	seed(unmarkedModel, "Software Engineer Intern", modelAnn)

	sc := ReopenScope{
		ModelID: "m1",
		Options: map[string][]string{"seniority": {"mid", "manager"}},
		Watched: func(posting.Key) bool { return true },
		Protect: func(k posting.Key) ProtectionMode {
			if k == markedTitle || k == markedModel {
				return ProtectionMarked
			}
			return ProtectionNone
		},
	}

	got, err := RetriagePolicyDrops(ctx, l, t0, p, sc, false)
	if err != nil {
		t.Fatalf("RetriagePolicyDrops: %v", err)
	}
	if len(got.Title) != 1 || got.Title[0] != markedTitle {
		t.Fatalf("got.Title = %v, want [%s]", got.Title, markedTitle)
	}
	if len(got.Model) != 1 || got.Model[0] != markedModel {
		t.Fatalf("got.Model = %v, want [%s]", got.Model, markedModel)
	}
	if len(got.Bypassed) != 2 {
		t.Fatalf("got.Bypassed = %+v, want 2", got.Bypassed)
	}
	byKey := map[posting.Key]PolicyBypass{}
	for _, b := range got.Bypassed {
		byKey[b.Key] = b
	}
	if b := byKey[markedTitle]; b.Protection != ProtectionMarked || b.Backend != TitleBackend || b.Reason == "" {
		t.Errorf("markedTitle bypass = %+v", b)
	}
	if b := byKey[markedModel]; b.Protection != ProtectionMarked || b.Backend != ExcludeBackend || !strings.HasPrefix(b.Reason, "excluded: ") {
		t.Errorf("markedModel bypass = %+v", b)
	}
	// Unmarked drops stay dropped; marked drops were reopened.
	if r := rec(t, l, unmarkedTitle); r.Status != posting.Dropped {
		t.Errorf("unmarkedTitle status = %s, want Dropped", r.Status)
	}
	if r := rec(t, l, unmarkedModel); r.Status != posting.Dropped {
		t.Errorf("unmarkedModel status = %s, want Dropped", r.Status)
	}
	if r := rec(t, l, markedTitle); r.Status != posting.Live {
		t.Errorf("markedTitle status = %s, want Live", r.Status)
	}
	if r := rec(t, l, markedModel); r.Status != posting.Triaged {
		t.Errorf("markedModel status = %s, want Triaged", r.Status)
	}

	// Fail-open protection also reopens remaining unmarked drops in dry-run and tags fail_open.
	scFailOpen := sc
	scFailOpen.Protect = func(posting.Key) ProtectionMode { return ProtectionFailOpen }
	dry, err := RetriagePolicyDrops(ctx, l, t0, p, scFailOpen, true)
	if err != nil {
		t.Fatalf("fail-open dry run: %v", err)
	}
	if dry.Returned() != 2 || len(dry.Bypassed) != 2 {
		t.Fatalf("fail-open dry Returned=%d Bypassed=%+v, want 2", dry.Returned(), dry.Bypassed)
	}
	for _, b := range dry.Bypassed {
		if b.Protection != ProtectionFailOpen {
			t.Errorf("expected ProtectionFailOpen, got %+v", b)
		}
	}
}
