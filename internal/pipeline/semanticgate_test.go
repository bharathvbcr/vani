package pipeline

import (
	"fmt"
	"math"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
)

func TestSemanticGateDisabledByDefault(t *testing.T) {
	l := openLedger(t)
	p := dupPost(t, "1", "Remote", longDesc)
	reconcileFunnel(t, l, p)
	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	fo := &FailOpen{}
	r := newRunner(l, tr, Funnel{
		FailOpen: fo,
		SemanticGate: &SemanticGate{
			Enabled: false,
			Floor:   0.9,
			Lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{Score: 0.01}, true, ""
			},
		},
	})
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 1 {
		t.Fatalf("disabled gate skipped triage: calls = %d, want 1", tr.calls)
	}
	got := rec(t, l, p.Key)
	if got.Annotations[AnnSemanticGate] != "" || got.Annotations[AnnTriageSkipped] != "" {
		t.Fatalf("disabled gate wrote annotations: %v", got.Annotations)
	}
	if fo.Counts().Total() != 0 {
		t.Fatalf("disabled gate counted fail-open: %+v", fo.Counts())
	}
}

func TestSemanticGateBoundaryThresholds(t *testing.T) {
	const floor = 0.25
	cases := []struct {
		name      string
		score     float64
		wantCalls int
		wantSkip  bool
		wantGate  string
	}{
		{"below floor skips triage", 0.2499, 0, true, SemanticGateScreened},
		{"zero score skips triage", 0.0, 0, true, SemanticGateScreened},
		{"equal to floor passes", 0.25, 1, false, ""},
		{"above floor passes", 0.80, 1, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := dupPost(t, "1", "Remote", longDesc)
			reconcileFunnel(t, l, p)
			tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
			ex := &countExplainer{}
			fo := &FailOpen{}
			r := newRunner(l, tr, Funnel{
				FailOpen: fo,
				SemanticGate: &SemanticGate{
					Enabled:    true,
					Floor:      floor,
					HoldoutPct: 0,
					Lookup: func(ledger.Record) (semantic.Match, bool, string) {
						return semantic.Match{Score: tc.score, Thin: false}, true, ""
					},
				},
			})
			r.Explainer = ex
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatal(err)
			}
			if tr.calls != tc.wantCalls {
				t.Fatalf("triager calls = %d, want %d", tr.calls, tc.wantCalls)
			}
			got := rec(t, l, p.Key)
			if tc.wantSkip {
				if ex.calls != 0 {
					t.Fatalf("screened posting called paid explainer %d times", ex.calls)
				}
				if got.Status != posting.Explained {
					t.Fatalf("status = %s, want %s", got.Status, posting.Explained)
				}
				if got.Annotations[AnnTriageSkipped] != SemanticGateSkipCause {
					t.Fatalf("triage.skipped = %q, want %q", got.Annotations[AnnTriageSkipped], SemanticGateSkipCause)
				}
				if got.Annotations[AnnSemanticGate] != tc.wantGate {
					t.Fatalf("semantic_gate = %q, want %q", got.Annotations[AnnSemanticGate], tc.wantGate)
				}
				if got.Annotations[AnnSemanticGateScore] == "" || got.Annotations[AnnSemanticGateFloor] != "0.2500" {
					t.Fatalf("missing score/floor annotations: %v", got.Annotations)
				}
				if got.Annotations[ledger.AnnTriageUnsure] != "" {
					t.Fatalf("screened posting must not set triage.unsure: %v", got.Annotations)
				}
				if got.Annotations[AnnNotesSkipped] != SemanticGateSkipCause {
					t.Fatalf("notes.skipped = %q, want %q", got.Annotations[AnnNotesSkipped], SemanticGateSkipCause)
				}
			} else {
				if got.Annotations[AnnTriageSkipped] != "" || got.Annotations[AnnSemanticGate] != "" {
					t.Fatalf("above-floor posting got gate annotations: %v", got.Annotations)
				}
			}
			if fo.Counts().Total() != 0 {
				t.Fatalf("unexpected fail-open counts: %+v", fo.Counts())
			}
		})
	}
}

func TestSemanticGateHoldoutDeterminismAndRouting(t *testing.T) {
	// Determinism and boundary rates.
	for i := 0; i < 200; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:%04d", i))
		if InSemanticHoldout(k, 0) || InSemanticHoldout(k, -5) || InSemanticHoldout(k, math.NaN()) {
			t.Fatalf("key %s selected at <=0/NaN holdout", k)
		}
		if !InSemanticHoldout(k, 100) || !InSemanticHoldout(k, 150) {
			t.Fatalf("key %s not selected at >=100 holdout", k)
		}
		a := InSemanticHoldout(k, 15)
		b := InSemanticHoldout(k, 15)
		if a != b {
			t.Fatalf("InSemanticHoldout is not deterministic for %s", k)
		}
	}

	// Distribution sanity at 20% over 500 keys.
	selected := 0
	const total = 500
	var holdoutKey, screenedKey posting.Key
	for i := 0; i < total; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:job-%04d", i))
		if InSemanticHoldout(k, 20) {
			selected++
			if holdoutKey == "" {
				holdoutKey = k
			}
		} else if screenedKey == "" {
			screenedKey = k
		}
	}
	if selected < 60 || selected > 140 {
		t.Fatalf("20%% holdout selected %d/%d keys (outside expected 12%%..28%% range)", selected, total)
	}
	if holdoutKey == "" || screenedKey == "" {
		t.Fatalf("need both a holdout key and a screened key")
	}

	// End-to-end: holdout key reaches Triager.Triage with holdout annotation;
	// non-holdout key skips triage.
	l := openLedger(t)
	pHold := posting.Posting{Key: holdoutKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Operations Specialist", Location: "Remote", Description: longDesc}
	pSkip := posting.Posting{Key: screenedKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Operations Specialist", Location: "Remote", Description: longDesc}
	reconcileFunnel(t, l, pHold, pSkip)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	r := newRunner(l, tr, Funnel{
		FailOpen: &FailOpen{},
		SemanticGate: &SemanticGate{
			Enabled:    true,
			Floor:      0.30,
			HoldoutPct: 20,
			Lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{Score: 0.05}, true, ""
			},
		},
	})
	if err := r.Advance(ctx, pHold.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(ctx, pSkip.Key); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 1 {
		t.Fatalf("triager calls = %d, want 1 (holdout only)", tr.calls)
	}
	gotHold := rec(t, l, pHold.Key)
	if gotHold.Annotations[AnnSemanticGate] != SemanticGateHoldout {
		t.Fatalf("holdout annotation = %q, want %q", gotHold.Annotations[AnnSemanticGate], SemanticGateHoldout)
	}
	if gotHold.Annotations[AnnTriageSkipped] != "" {
		t.Fatalf("holdout posting must not set triage.skipped: %v", gotHold.Annotations)
	}
	gotSkip := rec(t, l, pSkip.Key)
	if gotSkip.Annotations[AnnSemanticGate] != SemanticGateScreened || gotSkip.Annotations[AnnTriageSkipped] != SemanticGateSkipCause {
		t.Fatalf("non-holdout posting not screened: %v", gotSkip.Annotations)
	}
}

func TestSemanticGateShadowModeAnnotatesWithoutSkipping(t *testing.T) {
	l := openLedger(t)
	p1 := dupPost(t, "1", "Remote", longDesc)
	p2 := dupPost(t, "2", "Remote", longDesc) // identical text hits ReadCache
	reconcileFunnel(t, l, p1, p2)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	r := newRunner(l, tr, Funnel{
		FailOpen: &FailOpen{},
		Cache:    NewReadCache(),
		ModelID:  "test-model",
		SemanticGate: &SemanticGate{
			Enabled:    true,
			Floor:      0.30,
			HoldoutPct: 0,
			Shadow:     true,
			Lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{Score: 0.10}, true, ""
			},
		},
	})
	if err := r.Advance(ctx, p1.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(ctx, p2.Key); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 1 {
		t.Fatalf("triager calls = %d, want 1 (p1 triaged, p2 inherited from ReadCache)", tr.calls)
	}
	for _, k := range []posting.Key{p1.Key, p2.Key} {
		got := rec(t, l, k)
		if got.Annotations[AnnSemanticGate] != SemanticGateShadow {
			t.Errorf("%s: semantic_gate = %q, want %q", k, got.Annotations[AnnSemanticGate], SemanticGateShadow)
		}
		if got.Annotations[AnnSemanticGateScore] != "0.1000" || got.Annotations[AnnSemanticGateFloor] != "0.3000" {
			t.Errorf("%s: score/floor annotations = %v", k, got.Annotations)
		}
		if got.Annotations[AnnTriageSkipped] != "" {
			t.Errorf("%s: shadow mode must not set triage.skipped: %v", k, got.Annotations)
		}
	}
}

func TestSemanticGateBypassesProtectedAndPositiveTitle(t *testing.T) {
	t.Run("protected posting bypasses gate", func(t *testing.T) {
		l := openLedger(t)
		p := dupPost(t, "1", "Remote", longDesc)
		reconcileFunnel(t, l, p)
		tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
		fo := &FailOpen{}
		r := newRunner(l, tr, Funnel{
			FailOpen: fo,
			SemanticGate: &SemanticGate{
				Enabled:    true,
				Floor:      0.50,
				HoldoutPct: 0,
				Lookup: func(ledger.Record) (semantic.Match, bool, string) {
					return semantic.Match{Score: 0.01}, true, ""
				},
			},
		})
		r.Protect = func(k posting.Key) bool { return k == p.Key }
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		if tr.calls != 1 {
			t.Fatalf("protected posting was screened out: calls = %d", tr.calls)
		}
		got := rec(t, l, p.Key)
		if got.Annotations[AnnSemanticGate] != "" || got.Annotations[AnnTriageSkipped] != "" {
			t.Fatalf("protected posting got gate annotations: %v", got.Annotations)
		}
		if fo.Counts().Total() != 0 {
			t.Fatalf("protected bypass incremented fail-open: %+v", fo.Counts())
		}
	})

	t.Run("positive user title signal bypasses gate", func(t *testing.T) {
		l := openLedger(t)
		p := dupPost(t, "2", "Remote", longDesc)
		p.Title = "Senior ML Systems Engineer"
		reconcileFunnel(t, l, p)
		tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
		fo := &FailOpen{}
		r := newRunner(l, tr, Funnel{
			FailOpen: fo,
			SemanticGate: &SemanticGate{
				Enabled:    true,
				Floor:      0.50,
				HoldoutPct: 0,
				Lookup: func(ledger.Record) (semantic.Match, bool, string) {
					return semantic.Match{Score: 0.01}, true, ""
				},
				BypassTitle: func(title string) bool { return title == "Senior ML Systems Engineer" },
			},
		})
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		if tr.calls != 1 {
			t.Fatalf("positive-title posting was screened out: calls = %d", tr.calls)
		}
		got := rec(t, l, p.Key)
		if got.Annotations[AnnSemanticGate] != "" || got.Annotations[AnnTriageSkipped] != "" {
			t.Fatalf("positive-title posting got gate annotations: %v", got.Annotations)
		}
		if fo.Counts().Total() != 0 {
			t.Fatalf("positive-title bypass incremented fail-open: %+v", fo.Counts())
		}
	})
}

func TestSemanticGateFailOpenCauses(t *testing.T) {
	cases := []struct {
		name      string
		lookup    func(ledger.Record) (semantic.Match, bool, string)
		wantCount func(FailOpenCounts) int
	}{
		{
			name:      "nil lookup fails open as unavailable",
			lookup:    nil,
			wantCount: func(c FailOpenCounts) int { return c.SemanticUnavailable },
		},
		{
			name: "Tessl unavailable fails open",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{}, false, CauseSemanticUnavailable
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticUnavailable },
		},
		{
			name: "unreadable cache fails open",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{}, false, CauseSemanticCacheUnreadable
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticCacheUnreadable },
		},
		{
			name: "generic target fails open",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{}, false, CauseSemanticGenericTarget
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticGenericTarget },
		},
		{
			name: "thin posting fails open even with zero score",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{Score: 0.0, Thin: true}, true, ""
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticThin },
		},
		{
			name: "uncached posting fails open",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{}, false, ""
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticUncached },
		},
		{
			name: "NaN score fails open as unreadable cache",
			lookup: func(ledger.Record) (semantic.Match, bool, string) {
				return semantic.Match{Score: math.NaN()}, true, ""
			},
			wantCount: func(c FailOpenCounts) int { return c.SemanticCacheUnreadable },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := dupPost(t, "1", "Remote", longDesc)
			reconcileFunnel(t, l, p)
			tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
			fo := &FailOpen{}
			r := newRunner(l, tr, Funnel{
				FailOpen: fo,
				SemanticGate: &SemanticGate{
					Enabled:    true,
					Floor:      0.50,
					HoldoutPct: 0,
					Lookup:     tc.lookup,
				},
			})
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatal(err)
			}
			if tr.calls != 1 {
				t.Fatalf("fail-open case skipped triage: calls = %d, want 1", tr.calls)
			}
			got := rec(t, l, p.Key)
			if got.Annotations[AnnTriageSkipped] != "" || got.Annotations[AnnSemanticGate] != "" {
				t.Fatalf("fail-open posting got screening annotations: %v", got.Annotations)
			}
			c := fo.Counts()
			if tc.wantCount(c) != 1 || c.Total() != 1 {
				t.Fatalf("FailOpenCounts = %+v, want specific counter = 1 and Total = 1", c)
			}
		})
	}
}
