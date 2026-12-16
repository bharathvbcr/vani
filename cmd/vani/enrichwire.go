package main

import (
	"context"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/enrich"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// enrichSummary is enrich.Report as run-record counts only (no posting keys,
// descriptions, or host lists).
type enrichSummary struct {
	Examined             int    `json:"examined,omitempty"`
	Enriched             int    `json:"enriched,omitempty"`
	AdzunaResolved       int    `json:"adzuna_resolved,omitempty"`
	ZipRecruiterEnriched int    `json:"ziprecruiter_enriched,omitempty"`
	CacheHits            int    `json:"cache_hits,omitempty"`
	Requests             int    `json:"requests,omitempty"`
	Failures             int    `json:"failures,omitempty"`
	Skipped              int    `json:"skipped,omitempty"`
	BudgetCapped         int    `json:"budget_capped,omitempty"`
	Note                 string `json:"note,omitempty"`
}

func summarizeEnrich(rep enrich.Report) *enrichSummary {
	s := &enrichSummary{
		Examined:             rep.Examined,
		Enriched:             rep.Enriched,
		AdzunaResolved:       rep.AdzunaResolved,
		ZipRecruiterEnriched: rep.ZipRecruiterEnriched,
		CacheHits:            rep.CacheHits,
		Requests:             rep.Requests,
		Failures:             rep.Failures,
		Skipped:              rep.Skipped,
		BudgetCapped:         rep.BudgetCapped,
	}
	if rep.CacheError != "" {
		s.Note = oneLine(rep.CacheError, maxStageNote)
	}
	return s
}

// enrichAggregators runs the opt-in post-listing enrichment stage between
// Boards and NearDups. When enrich.enabled is false (default), it is a no-op
// and sends zero HTTP requests. Failures fail open and are recorded in the run
// summary.
func (w *wired) enrichAggregators(ctx context.Context) {
	w.mu.Lock()
	cfg := w.cfg.Enrich
	allowedHosts := append([]string(nil), w.cfg.AllowedHosts...)
	w.mu.Unlock()

	if !cfg.Enabled || (!cfg.AdzunaRedirects && !cfg.ZipRecruiterFullText) {
		return
	}

	client, err := egress.New(egress.Config{
		AllowedHosts: allowedHosts,
		Timeout:      cfg.Timeout(),
		MaxBodyBytes: srcutil.MaxDetailBody,
		NoRedirects:  true,
	})
	if err != nil {
		w.warnf("enrich: egress client setup failed (continuing without enrichment): %v", err)
		w.mu.Lock()
		w.enrich = &enrichSummary{Failures: 1, Note: oneLine(err.Error(), maxStageNote)}
		w.mu.Unlock()
		return
	}

	var sec srcutil.Secrets
	if cfg.AdzunaRedirects {
		if id, key, cerr := w.adzunaCredentials(ctx); cerr == nil && (id != "" || key != "") {
			sec = srcutil.NewSecrets(id, key)
		}
	}

	rep := enrich.Run(ctx, w.led, enrich.Options{
		Enabled:              cfg.Enabled,
		AdzunaRedirects:      cfg.AdzunaRedirects,
		ZipRecruiterFullText: cfg.ZipRecruiterFullText,
		Doer:                 client,
		AllowedApplyHosts:    cfg.AllowedApplyHosts,
		AllowedFetchHosts:    allowedHosts,
		MaxRequests:          cfg.MaxRequests(),
		MaxHops:              cfg.Hops(),
		Timeout:              cfg.Timeout(),
		Concurrency:          cfg.Workers(),
		Secrets:              sec,
		CachePath:            filepath.Join(w.stateDir, "enrich", "cache.json"),
		Now:                  now,
		Warn:                 w.warnf,
	})
	w.mu.Lock()
	w.enrich = summarizeEnrich(rep)
	w.mu.Unlock()
}
