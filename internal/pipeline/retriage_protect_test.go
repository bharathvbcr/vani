package pipeline

import (
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestRetriagePolicyDropsRespectsProtect(t *testing.T) {
	t.Run("protected title drop reopens while unprotected stays dropped", func(t *testing.T) {
		l := openLedger(t)
		p := DropPolicy{
			Rules:     []DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
			ReadTitle: readsOn(map[string]TitleReading{"Manager": {Slot: "seniority", Value: "manager"}}),
			Exclude:   excludeTitle("Intern"),
		}
		markedKey := posting.Key("gh:acme:1")
		unmarkedKey := posting.Key("gh:acme:2")
		for _, k := range []posting.Key{markedKey, unmarkedKey} {
			post := posting.Posting{
				Key:         k,
				ATS:         posting.Greenhouse,
				Company:     "Acme",
				Title:       "Engineering Intern Manager",
				Description: "Lead an engineering team building distributed systems.",
			}
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &post}); err != nil {
				t.Fatal(err)
			}
			ans, reason, dropped := p.EvaluateTitle(post.Title, post.Description)
			if !dropped {
				t.Fatalf("expected title drop for %s", k)
			}
			if err := l.Append(ctx, ledger.Event{
				V:           ledger.SchemaVersion,
				At:          t0.Add(time.Minute),
				Key:         k,
				Status:      posting.Dropped,
				Reason:      reason,
				Annotations: triageAnnotations(ans),
			}); err != nil {
				t.Fatal(err)
			}
		}

		sc := reviewScope()
		sc.Protect = func(k posting.Key) bool { return k == markedKey }
		got, err := RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), p, sc, false)
		if err != nil {
			t.Fatalf("RetriagePolicyDrops: %v", err)
		}
		if !slices.Equal(got.Title, []posting.Key{markedKey}) {
			t.Fatalf("got.Title = %v, want [%s]", got.Title, markedKey)
		}
		if st := rec(t, l, markedKey).Status; st != posting.Live {
			t.Errorf("marked key status = %s, want Live", st)
		}
		if st := rec(t, l, unmarkedKey).Status; st != posting.Dropped {
			t.Errorf("unmarked key status = %s, want Dropped", st)
		}
	})

	t.Run("protected model drop matching exclusion or title rule reopens while unprotected stays dropped", func(t *testing.T) {
		l := openLedger(t)
		ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"seniority": {Reading: decide.Answered, Value: "staff_plus", Jev: &decide.JevCalib{Probability: 0.95}},
			"role_fit":  {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.95}},
		}}
		markedKey := posting.Key("gh:acme:10")
		unmarkedKey := posting.Key("gh:acme:11")
		for _, k := range []posting.Key{markedKey, unmarkedKey} {
			post := posting.Posting{
				Key:         k,
				ATS:         posting.Greenhouse,
				Company:     "Acme",
				Title:       "Engineering Intern Manager",
				Description: "Build distributed backend systems with Go and Kubernetes.",
			}
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &post}); err != nil {
				t.Fatal(err)
			}
			ann := triageAnnotations(ans)
			ann[AnnTriageModel] = reviewModelID
			if err := l.Append(ctx, ledger.Event{
				V:           ledger.SchemaVersion,
				At:          t0.Add(time.Minute),
				Key:         k,
				Status:      posting.Dropped,
				Reason:      "model dropped",
				Annotations: ann,
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Model rules no longer drop staff_plus, but both an exclusion ("Intern")
		// and a title rule ("Manager") match the posting's title.
		p := DropPolicy{
			Rules:      []DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
			OpenRouter: "d1-ultra",
			ReadTitle:  readsOn(map[string]TitleReading{"Manager": {Slot: "seniority", Value: "manager"}}),
			Exclude:    excludeTitle("Intern"),
		}
		sc := reviewScope()
		sc.Protect = func(k posting.Key) bool { return k == markedKey }
		got, err := RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), p, sc, false)
		if err != nil {
			t.Fatalf("RetriagePolicyDrops: %v", err)
		}
		if !slices.Equal(got.Model, []posting.Key{markedKey}) {
			t.Fatalf("got.Model = %v, want [%s]", got.Model, markedKey)
		}
		if st := rec(t, l, markedKey).Status; st == posting.Dropped {
			t.Errorf("marked key stayed Dropped")
		}
		if st := rec(t, l, unmarkedKey).Status; st != posting.Dropped {
			t.Errorf("unmarked key status = %s, want Dropped", st)
		}
	})

	t.Run("fail-open protect reopens all eligible title drops", func(t *testing.T) {
		l := openLedger(t)
		p := DropPolicy{
			Rules:     []DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
			ReadTitle: readsOn(map[string]TitleReading{"Manager": {Slot: "seniority", Value: "manager"}}),
		}
		k1 := posting.Key("gh:acme:20")
		k2 := posting.Key("gh:acme:21")
		for _, k := range []posting.Key{k1, k2} {
			post := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineering Manager", Description: "Lead team."}
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &post}); err != nil {
				t.Fatal(err)
			}
			ans, reason, _ := p.EvaluateTitle(post.Title, post.Description)
			if err := l.Append(ctx, ledger.Event{
				V:           ledger.SchemaVersion,
				At:          t0.Add(time.Minute),
				Key:         k,
				Status:      posting.Dropped,
				Reason:      reason,
				Annotations: triageAnnotations(ans),
			}); err != nil {
				t.Fatal(err)
			}
		}

		sc := reviewScope()
		sc.Protect = func(posting.Key) bool { return true }
		got, err := RetriageTitleDrops(ctx, l, t0.Add(time.Hour), p, sc, false)
		if err != nil {
			t.Fatalf("RetriageTitleDrops: %v", err)
		}
		if !slices.Equal(got, []posting.Key{k1, k2}) {
			t.Fatalf("RetriageTitleDrops = %v, want [%s %s]", got, k1, k2)
		}
	})
}
