package rankfit

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestBuildReadinessSeedsConfiguredAndObservedBackendsAndNormalizesLegacy(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		// Legacy jev reading (labeled).
		rec("gh:a:1", map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": eval.LegacyOpenRouterName,
			"triage.role_fit.p":       "0.9",
		}),
		// Canonical d1-ultra reading (labeled).
		rec("gh:a:2", map[string]string{
			"triage.role_fit":         "adjacent",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": eval.LegacyOpenRouterModel,
			"triage.role_fit.p":       "0.7",
		}),
		// Ledger-observed backend with zero owner labels ("lappi").
		rec("gh:a:3", map[string]string{
			"triage.work_mode":         "remote",
			"triage.work_mode.reading": "answered",
			"triage.work_mode.backend": "lappi",
			"triage.work_mode.p":       "0.8",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {
			Labels:  map[string]string{"role_fit": "strong_fit", eval.WouldApply: "yes"},
			Source:  "decile:1",
			PSelect: 0.5,
		},
		"gh:a:2": {
			Labels:  map[string]string{"role_fit": "adjacent", eval.WouldApply: "no"},
			Source:  "decile:2",
			PSelect: 0.5,
		},
		// Overlay judgment must not count toward MinJudged.
		"gh:a:3": {
			Labels:  map[string]string{eval.WouldApply: "yes"},
			Source:  eval.CellTeacherWants,
			PSelect: 0.5,
		},
	}

	got, err := BuildReadiness(recs, labels, ReadinessOptions{
		Names:              eval.Names{OpenRouter: "d1-3-ultra"},
		ConfiguredBackends: []string{"d1-3-ultra", "llm"},
	})
	if err != nil {
		t.Fatalf("BuildReadiness error: %v", err)
	}
	if got.LegacyPrimary != 1 {
		t.Errorf("LegacyPrimary = %d, want 1", got.LegacyPrimary)
	}
	if got.WeightFit.Have != 2 || got.WeightFit.Need != MinJudged || got.WeightFit.Deficit != MinJudged-2 || got.WeightFit.Ready {
		t.Errorf("WeightFit = %+v, want have=2 need=%d deficit=%d ready=false", got.WeightFit, MinJudged, MinJudged-2)
	}
	// Backends: d1-3-ultra (configured, 0), d1-ultra (merged jev+d1-ultra, 2), lappi (observed, 0), llm (configured, 0).
	byName := map[string]BackendReadiness{}
	for _, br := range got.Backends {
		byName[br.Backend] = br
	}
	if _, split := byName[eval.LegacyOpenRouterName]; split {
		t.Fatalf("legacy %q appeared in Backends: %+v", eval.LegacyOpenRouterName, got.Backends)
	}
	for _, want := range []struct {
		name    string
		have    int
		deficit int
	}{
		{"d1-3-ultra", 0, MinPlattPostings},
		{"d1-ultra", 2, MinPlattPostings - 2},
		{"lappi", 0, MinPlattPostings},
		{"llm", 0, MinPlattPostings},
	} {
		br, ok := byName[want.name]
		if !ok {
			t.Fatalf("backend %q missing from readiness: %+v", want.name, got.Backends)
		}
		if br.Have != want.have || br.Need != MinPlattPostings || br.Deficit != want.deficit || br.Ready {
			t.Errorf("%s: got %+v, want have=%d need=%d deficit=%d", want.name, br, want.have, MinPlattPostings, want.deficit)
		}
		if len(br.Slots) != len(jdtriage.AllSlots()) {
			t.Errorf("%s: got %d slots, want %d", want.name, len(br.Slots), len(jdtriage.AllSlots()))
		}
	}
	// Verify per-slot counts for d1-ultra: role_fit=2, all others=0.
	for _, sl := range byName["d1-ultra"].Slots {
		wantHave := 0
		if sl.Slot == "role_fit" {
			wantHave = 2
		}
		if sl.Have != wantHave || sl.Deficit != MinPlattPostings-wantHave {
			t.Errorf("d1-ultra/%s: got %+v, want have=%d deficit=%d", sl.Slot, sl, wantHave, MinPlattPostings-wantHave)
		}
	}

	// BlindView must omit backend names, per-slot counts, and legacy normalization.
	blind := got.BlindView()
	if !blind.Blind || len(blind.Backends) != 0 || blind.LegacyPrimary != 0 {
		t.Errorf("BlindView leaked fields: %+v", blind)
	}
	if blind.WeightFit != got.WeightFit {
		t.Errorf("BlindView WeightFit = %+v, want %+v", blind.WeightFit, got.WeightFit)
	}
	summary := blind.SummaryLines()
	for _, forbidden := range []string{"d1-ultra", "d1-3-ultra", "lappi", "llm", "role_fit", "jev"} {
		if strings.Contains(summary, forbidden) {
			t.Errorf("BlindView SummaryLines leaked %q:\n%s", forbidden, summary)
		}
	}
	if !strings.Contains(summary, fmt.Sprintf("2/%d", MinJudged)) {
		t.Errorf("BlindView SummaryLines missing weight fit quota:\n%s", summary)
	}
}

func TestBuildReadinessPooledReadyWithSparseSlots(t *testing.T) {
	t.Parallel()
	// 100 distinct postings: 60 labeled on role_fit, 40 labeled on work_mode.
	// Pooled clears 100, while both individual slots have deficits (40 and 60).
	recs := make([]ledger.Record, 0, MinPlattPostings)
	labels := make(map[posting.Key]eval.Entry, MinPlattPostings)
	for i := 0; i < MinPlattPostings; i++ {
		k := posting.Key(fmt.Sprintf("gh:a:%03d", i))
		if i < 60 {
			recs = append(recs, rec(string(k), map[string]string{
				"triage.role_fit":         "strong_fit",
				"triage.role_fit.reading": "answered",
				"triage.role_fit.backend": "d1-3-ultra",
				"triage.role_fit.p":       "0.8",
			}))
			labels[k] = eval.Entry{Labels: map[string]string{"role_fit": "strong_fit"}}
		} else {
			recs = append(recs, rec(string(k), map[string]string{
				"triage.work_mode":         "remote",
				"triage.work_mode.reading": "answered",
				"triage.work_mode.backend": "d1-3-ultra",
				"triage.work_mode.p":       "0.8",
			}))
			labels[k] = eval.Entry{Labels: map[string]string{"work_mode": "remote"}}
		}
	}
	got, err := BuildReadiness(recs, labels, ReadinessOptions{
		Names:              eval.Names{OpenRouter: "d1-3-ultra"},
		ConfiguredBackends: []string{"d1-3-ultra"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Backends) != 1 {
		t.Fatalf("backends = %+v, want 1", got.Backends)
	}
	br := got.Backends[0]
	if !br.Ready || br.Have != MinPlattPostings || br.Deficit != 0 {
		t.Errorf("pooled = %+v, want ready 100/100", br)
	}
	slotMap := map[string]SlotReadiness{}
	for _, sl := range br.Slots {
		slotMap[sl.Slot] = sl
	}
	if slotMap["role_fit"].Have != 60 || slotMap["role_fit"].Deficit != 40 || slotMap["role_fit"].Ready {
		t.Errorf("role_fit = %+v, want 60/100 deficit 40", slotMap["role_fit"])
	}
	if slotMap["work_mode"].Have != 40 || slotMap["work_mode"].Deficit != 60 || slotMap["work_mode"].Ready {
		t.Errorf("work_mode = %+v, want 40/100 deficit 60", slotMap["work_mode"])
	}
}
