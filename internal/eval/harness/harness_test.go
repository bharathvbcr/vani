package harness_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/eval/harness"
)

func TestMockTransportLoopbackAndDoerEnforcement(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	mt, err := harness.NewMockTransport()
	if err != nil {
		t.Fatalf("NewMockTransport: %v", err)
	}
	defer mt.Close()

	stats := mt.Stats()
	if !strings.HasPrefix(stats.ListenAddr, "127.0.0.1:") {
		t.Fatalf("MockTransport listen addr = %q, want 127.0.0.1:*", stats.ListenAddr)
	}

	// Non-loopback host must be refused by egress.Doer and counted as external attempt.
	req, err := http.NewRequest(http.MethodGet, "https://openrouter.ai/api/alpha/decisions", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := mt.Doer().Do(context.Background(), req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, egress.ErrNotLoopback) {
		t.Fatalf("non-loopback Do err = %v, want egress.ErrNotLoopback", err)
	}
	if got := mt.Stats().ExternalRequests; got != 1 {
		t.Fatalf("ExternalRequests = %d, want 1", got)
	}
}

func TestPersonalDataHygieneRejectsUnsafeFixtures(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "email", raw: `{"note":"reach jane.doe@example.com"}`},
		{name: "phone", raw: `{"note":"call 555-234-5678"}`},
		{name: "ssn", raw: `{"note":"id 123-45-6789"}`},
		{name: "real_url", raw: `{"url":"https://boards.greenhouse.io/acme/1"}`},
		{name: "non_invalid_url", raw: `{"url":"https://example.com/jobs/1"}`},
		{name: "forbidden_field", raw: `{"candidate_name":"synthetic"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := harness.CheckPersonalDataHygiene([]byte(tc.raw)); err == nil {
				t.Errorf("CheckPersonalDataHygiene(%s) = nil, want error", tc.name)
			}
		})
	}

	clean := `{"url":"https://example.invalid/jobs/gh:syn:1","company":"Alder Cloud"}`
	if err := harness.CheckPersonalDataHygiene([]byte(clean)); err != nil {
		t.Errorf("CheckPersonalDataHygiene(clean) = %v, want nil", err)
	}
}

func TestScorecardFormattingAndDeltas(t *testing.T) {
	sc := harness.Scorecard{
		SuiteName: "unit-suite",
		Wire: harness.WireStats{
			ListenAddr:         "127.0.0.1:12345",
			DoerRequests:       10,
			OpenRouterRequests: 6,
			ManviLLMRequests:   4,
			ExternalRequests:   0,
		},
		Stages: []harness.StageResult{
			{
				Name: "stage1",
				Metrics: []harness.MetricResult{
					harness.NewFloorMetric("stage1", "drop_recall", 1.0, 0.95, "ok"),
					harness.NewCeilingMetric("stage1", "role_fit_brier", 0.28, 0.20, "high brier"),
				},
			},
		},
	}
	sc.Finalize()

	if sc.Passed {
		t.Fatal("Scorecard.Passed = true, want false when ceiling is breached")
	}
	if sc.TotalMetrics != 2 || sc.FailedMetrics != 1 {
		t.Fatalf("counts = (%d total, %d failed), want (2, 1)", sc.TotalMetrics, sc.FailedMetrics)
	}
	breached := sc.Breached()
	if len(breached) != 1 || breached[0].Name != "role_fit_brier" {
		t.Fatalf("Breached() = %+v, want [role_fit_brier]", breached)
	}
	if breached[0].Delta >= 0 {
		t.Fatalf("breached Delta = %.4f, want < 0", breached[0].Delta)
	}

	raw, err := sc.JSON()
	if err != nil {
		t.Fatalf("Scorecard.JSON: %v", err)
	}
	var decoded harness.Scorecard
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal scorecard: %v", err)
	}
	if decoded.SchemaVersion != harness.ScorecardSchemaVersion {
		t.Fatalf("decoded SchemaVersion = %d, want %d", decoded.SchemaVersion, harness.ScorecardSchemaVersion)
	}

	md := sc.Markdown()
	for _, want := range []string{"(FAIL)", "drop_recall", "role_fit_brier", "## Breached Gates", "egress.Doer", "95% CI", "SampleN"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown() missing %q:\n%s", want, md)
		}
	}
}

func TestScorecardSchemaV2ConfidenceIntervals(t *testing.T) {
	if harness.ScorecardSchemaVersion != 2 {
		t.Fatalf("ScorecardSchemaVersion = %d, want 2", harness.ScorecardSchemaVersion)
	}
	lo, hi := 0.5655, 1.0
	m := harness.NewFloorMetric("listing_prefilter", "prefilter_recall", 1.0, 1.0, "5/5")
	m.CILo = &lo
	m.CIHi = &hi
	m.SampleN = 5
	m.CIMethod = "wilson"

	sc := harness.Scorecard{
		SuiteName: "ci-unit-suite",
		Stages:    []harness.StageResult{{Name: "listing_prefilter", Metrics: []harness.MetricResult{m}}},
	}
	sc.Finalize()
	if !sc.Passed {
		t.Fatal("Scorecard.Passed = false, want true (gating must remain on scalar Value vs Threshold)")
	}
	raw, err := sc.JSON()
	if err != nil {
		t.Fatalf("Scorecard.JSON: %v", err)
	}
	var decoded harness.Scorecard
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	got := decoded.Stages[0].Metrics[0]
	if got.CILo == nil || got.CIHi == nil || *got.CILo != lo || *got.CIHi != hi || got.SampleN != 5 || got.CIMethod != "wilson" {
		t.Fatalf("decoded CI fields = %+v, want [%.4f, %.4f] n=5 method=wilson", got, lo, hi)
	}
	md := sc.Markdown()
	if !strings.Contains(md, "[0.5655, 1.0000]") {
		t.Errorf("Markdown() missing formatted CI:\n%s", md)
	}
}
