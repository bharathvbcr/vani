package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
)

// Charges add up exactly in the ledger vani reads, with nothing left in flight.
func TestChargeLLMAddsUpInManvisLedger(t *testing.T) {
	l := layout{root: t.TempDir()}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, usd := range []float64{0.42, 0.004} {
		if err := chargeLLM(t.Context(), l, now, usd); err != nil {
			t.Fatal(err)
		}
	}
	led, err := budget.Open(t.Context(), filepath.Join(l.state(), "budget", "llm-2026-12-24.json"), 1000*1e9)
	if err != nil {
		t.Fatal(err)
	}
	s, err := led.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s.SpentNanoUSD != 424_000_000 || s.Settled != 2 || s.Overruns != 0 || len(s.InFlight) != 0 || s.RetainedNanoUSD != 0 {
		t.Errorf("ledger holds %+v", s)
	}
	if err := chargeLLM(t.Context(), l, now, 0); err == nil {
		t.Error("a charge of nothing was recorded")
	}
}
