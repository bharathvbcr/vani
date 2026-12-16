package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/enrich"
	"github.com/bharathvbcr/Vani/internal/ledger"
)

func TestWiredEnrichDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	led, err := ledger.Open(filepath.Join(dir, "ledger"))
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer led.Close()

	w := &wired{
		cfg:      config.Config{Version: config.Version},
		stateDir: dir,
		led:      led,
		warn:     io.Discard,
	}
	w.enrichAggregators(context.Background())
	if w.enrich != nil {
		t.Fatalf("expected w.enrich to remain nil when disabled, got %+v", w.enrich)
	}
	if det := w.runReport(); det.Enrich != nil {
		t.Fatalf("expected runReport().Enrich to be nil when disabled, got %+v", det.Enrich)
	}
}

func TestSummarizeEnrich(t *testing.T) {
	s := summarizeEnrich(enrich.Report{
		Examined:             5,
		Enriched:             2,
		AdzunaResolved:       1,
		ZipRecruiterEnriched: 1,
		CacheHits:            1,
		Requests:             3,
		Failures:             1,
		Skipped:              1,
		BudgetCapped:         1,
		CacheError:           "cache read failed\nsecond line",
	})
	if s.Examined != 5 || s.Enriched != 2 || s.AdzunaResolved != 1 || s.ZipRecruiterEnriched != 1 ||
		s.CacheHits != 1 || s.Requests != 3 || s.Failures != 1 || s.Skipped != 1 || s.BudgetCapped != 1 {
		t.Fatalf("unexpected summary counts: %+v", s)
	}
	if s.Note != "cache read failed second line" {
		t.Fatalf("Note = %q, want single-line note", s.Note)
	}
}
