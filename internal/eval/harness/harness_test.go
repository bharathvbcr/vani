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
	for _, want := range []string{"(FAIL)", "drop_recall", "role_fit_brier", "## Breached Gates", "egress.Doer"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown() missing %q:\n%s", want, md)
		}
	}
}

func TestScorecardCIBoundGatingAndMarkdown(t *testing.T) {
	sc := harness.Scorecard{
		SuiteName: "ci-bound-unit",
		Wire: harness.WireStats{
			ListenAddr: "127.0.0.1:12345",
		},
		Stages: []harness.StageResult{
			{
				Name: "stage1",
				Metrics: []harness.MetricResult{
					// Point value 0.875 >= 0.85, but ci_lo 0.529 < 0.85 -> FAIL.
					harness.NewCIBoundFloorMetric("stage1", "slot_accuracy_role_fit", 0.875, 0.5291, 0.9776, 8, harness.CIMethodWilson, 0.85, "7/8 correct"),
					// Point value 0.18 <= 0.20, but ci_hi 0.24 > 0.20 -> FAIL.
					harness.NewCIBoundCeilingMetric("stage1", "role_fit_brier", 0.18, 0.12, 0.24, 30, harness.CIMethodBootstrap, 0.20, "high variance"),
					// Passing CI-bound floor metric.
					harness.NewCIBoundFloorMetric("stage1", "drop_recall", 1.0, 0.88, 0.99, 56, harness.CIMethodJeffreysPosterior, 0.85, "ok"),
					// Zero sample size must fail conservatively.
					harness.NewCIBoundFloorMetric("stage1", "empty_metric", 1.0, 0.9, 1.0, 0, harness.CIMethodWilson, 0.85, "no data"),
				},
			},
		},
	}
	sc.Finalize()

	if sc.SchemaVersion != 2 {
		t.Fatalf("SchemaVersion = %d, want 2", sc.SchemaVersion)
	}
	if sc.Passed {
		t.Fatal("Scorecard.Passed = true, want false when CI bounds breach")
	}
	if sc.FailedMetrics != 3 {
		t.Fatalf("FailedMetrics = %d, want 3", sc.FailedMetrics)
	}
	breached := sc.Breached()
	if len(breached) != 3 {
		t.Fatalf("len(Breached()) = %d, want 3", len(breached))
	}
	if breached[0].Delta >= 0 || breached[1].Delta >= 0 || breached[2].Delta >= 0 {
		t.Errorf("breached deltas should all be negative: %+v", breached)
	}
	md := sc.Markdown()
	for _, want := range []string{"95% CI", "SampleN", "GateMode", "`ci_bound`", "ci_lo **0.5291**", "ci_hi **0.2400**", "[0.5291, 0.9776]"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown() missing %q:\n%s", want, md)
		}
	}
}
