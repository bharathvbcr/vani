package main

import (
	"errors"
	"os"
	"slices"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// configuredBackends returns the canonical names of all triage backends
// configured in cfg, deduplicated and sorted.
func configuredBackends(cfg config.Config) []string {
	var out []string
	add := func(name string) {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if cfg.DecisionConfigured() {
		add(cfg.Decide.DecisionName())
	}
	if cfg.LLM.Provider != "" {
		add(llmbackend.DefaultName)
	}
	if cfg.Decide.Lappi != nil {
		add("lappi")
	}
	if cfg.Decide.Local != nil {
		add(cfg.Decide.Local.BackendName())
	}
	slices.Sort(out)
	return out
}

func readinessOptionsFromConfig(cfg config.Config) rankfit.ReadinessOptions {
	var n eval.Names
	if cfg.DecisionConfigured() {
		n.OpenRouter = cfg.Decide.DecisionName()
	}
	return rankfit.ReadinessOptions{
		Names:              n,
		ConfiguredBackends: configuredBackends(cfg),
	}
}

// readinessOptions loads workspace config to build rankfit.ReadinessOptions and
// reports cfg.Decide.UseDomainFit. A missing config file (os.ErrNotExist)
// yields empty options so commands that tolerate no config continue to work;
// an unreadable or malformed config file returns an error.
func (e *env) readinessOptions() (rankfit.ReadinessOptions, bool, error) {
	cfg, err := e.loadConfig()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rankfit.ReadinessOptions{}, false, nil
		}
		return rankfit.ReadinessOptions{}, false, err
	}
	return readinessOptionsFromConfig(cfg), cfg.Decide.UseDomainFit, nil
}

// buildReadiness builds the shared readiness report from recs and labels using
// the workspace config's backend names.
func (e *env) buildReadiness(recs []ledger.Record, labels map[posting.Key]eval.Entry) (rankfit.Readiness, error) {
	opts, _, err := e.readinessOptions()
	if err != nil {
		return rankfit.Readiness{}, err
	}
	return rankfit.BuildReadiness(recs, labels, opts)
}
