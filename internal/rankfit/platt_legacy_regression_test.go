package rankfit

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Regression test: legacy OpenRouter annotations ("jev") and canonical
// "d1-ultra" annotations must normalize into the same calibration bucket
// matching eval.BuildReport, rather than splitting across two buckets.
func TestPlattSamplesMergesLegacyOpenRouterBucket(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": eval.LegacyOpenRouterName,
			"triage.role_fit.p":       "0.8500",
		}),
		rec("gh:a:2", map[string]string{
			"triage.role_fit":         "adjacent",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": eval.LegacyOpenRouterModel,
			"triage.role_fit.p":       "0.7500",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:2": {Labels: map[string]string{"role_fit": "adjacent"}},
	}

	got := PlattSamples(recs, labels, eval.Names{OpenRouter: "d1-3-ultra"})
	if got.LegacyPrimary != 1 {
		t.Fatalf("LegacyPrimary = %d, want 1", got.LegacyPrimary)
	}
	if len(got.ByBackend[eval.LegacyOpenRouterModel]) != 2 {
		t.Fatalf("d1-ultra bucket has %d samples, want 2 (legacy jev bucket has %d)",
			len(got.ByBackend[eval.LegacyOpenRouterModel]),
			len(got.ByBackend[eval.LegacyOpenRouterName]))
	}
	if _, split := got.ByBackend[eval.LegacyOpenRouterName]; split {
		t.Fatalf("legacy %q split into separate bucket: %+v", eval.LegacyOpenRouterName, got.ByBackend)
	}
}
