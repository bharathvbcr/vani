package main

import (
	"fmt"
	"math"
	"math/bits"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
)

// newPricedProvider meters inner at the operator's rates for model, the model
// llm.model configures, and at the provider's own table for any other model
// (the cheaper llm.triage_model tier). in and out are nano-USD per token.
//
// The configured rates stay conservative on purpose: input and output are the
// operator's figures. A cache write is charged at the provider's own
// cache-write multiple of input (the table's CacheWrite over its Input) applied
// to the operator's input rate, never below it: Manvi's adapter always sends
// cache_control, so a write is billed above plain input. A cache read is
// charged at the provider's published cache-read rate when it has one and it is
// below the input rate, since a read at the full input price overstates what
// the ledger spends on every cached prompt. A model the provider does not
// price keeps both at the input rate.
func newPricedProvider(inner llm.Provider, model string, in, out int64) pricedProvider {
	t, ok := tablePrices(inner, model)
	return pricedProvider{Provider: inner, prices: configuredPrices(in, out, t, ok), model: model}
}

// configuredPrices is the operator's input and output rates with the cache
// rates taken from table, the provider's published entry for the same model,
// when ok. It is the one place the fallback's cache rates are decided, so the
// metered path and the teacher/auditor planners cannot disagree. The cache-write
// rate is clamped to config.MaxNanoUSDPerToken, the cap on any configured rate,
// so an input rate near that cap still gives prices the budget package accepts.
func configuredPrices(in, out int64, table budget.Prices, ok bool) budget.Prices {
	p := budget.Prices{Rates: budget.Rates{Input: in, Output: out, CacheWrite: in, CacheRead: in}}
	if !ok {
		return p
	}
	p.CacheWrite = min(max(in, scaleRate(in, table.CacheWrite, table.Input)), config.MaxNanoUSDPerToken)
	if table.CacheRead < in {
		p.CacheRead = table.CacheRead
	}
	return p
}

// scaleRate is rate*num/den rounded up, saturating at MaxInt64 instead of
// overflowing. den is positive for any table entry tablePrices accepts; a
// non-positive den or num returns rate unchanged.
func scaleRate(rate, num, den int64) int64 {
	if rate <= 0 || num <= 0 || den <= 0 {
		return rate
	}
	hi, lo := bits.Mul64(uint64(rate), uint64(num))
	if hi >= uint64(den) {
		return math.MaxInt64
	}
	q, r := bits.Div64(hi, lo, uint64(den))
	if r != 0 {
		q++
	}
	if q > math.MaxInt64 || q == 0 {
		return math.MaxInt64
	}
	return int64(q)
}

// PriceOf answers budget.Pricer. The configured model, and any model when none
// was configured (a pricedProvider built from prices alone), is metered at the
// configured prices. Another model is metered at the provider's table; a model
// the table does not know, or whose entry could not bound a charge, falls back
// to the configured prices. It never reports a zero rate: a free model would
// make the daily cap meaningless.
func (p pricedProvider) PriceOf(model string) (budget.Prices, bool) {
	if p.model == "" || model == p.model {
		return p.prices, true
	}
	if t, ok := tablePrices(p.Provider, model); ok {
		return t, true
	}
	return p.prices, true
}

// tablePrices is the provider's published price for model, only when the
// provider publishes one and it is usable: every rate positive and bounded
// (budget.Prices.Validate), so a zero or garbled entry reads as unknown. A Claude
// model the linked Manvi does not price yet is priced from vani's own preset
// (claudePresetPrices).
func tablePrices(p llm.Provider, model string) (budget.Prices, bool) {
	pr, ok := p.(budget.Pricer)
	if !ok {
		return budget.Prices{}, false
	}
	t, ok := pr.PriceOf(model)
	if !ok {
		t, ok = claudePresetPrices(p.Name(), model)
	}
	if !ok || t.Validate() != nil {
		return budget.Prices{}, false
	}
	return t, true
}

// claudePresetPrices is the list price of a Claude model vani offers but the
// linked Manvi does not know. Without it Sonnet 5.6 as llm.triage_model would be
// metered at llm.model's Opus price, twice its own, so the daily cap would stop
// at half the spend it names. Cache rates are the Claude 5.6 models': writes
// 1.25x input, reads 0.05x.
func claudePresetPrices(provider, model string) (budget.Prices, bool) {
	if provider != anthropic.Name {
		return budget.Prices{}, false
	}
	p, _ := config.Config{}.LookupProvider(provider)
	for _, m := range p.Models {
		if m.ID == model {
			return budget.Prices{
				Rates:             budget.Rates{Input: m.InputNanoUSD, Output: m.OutputNanoUSD, CacheWrite: m.InputNanoUSD * 5 / 4, CacheRead: m.InputNanoUSD / 20},
				ReasoningInOutput: true,
			}, true
		}
	}
	return budget.Prices{}, false
}

// providerDisplayName formats a provider identifier for user-facing price
// source labels (for example, "anthropic" -> "Anthropic", "gemini" -> "Gemini").
func providerDisplayName(name string) string {
	if name == "" {
		return "provider"
	}
	r, size := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(r)) + name[size:]
}

// resolvePrices resolves the per-token prices for model under cfg using the
// provider's published table (tablePrices) and pricedProvider, falling back to
// cfg.LLM.Prices(). fromTable is true when the provider's published table
// supplied the rates (model != cfg.LLM.Model and tablePrices succeeded).
func resolvePrices(cfg config.Config, model string) (prices budget.Prices, providerName string, fromTable bool, err error) {
	return resolvePricesWithProvider(metadataProvider(cfg.LLM.Provider), cfg, model)
}

func resolvePricesWithProvider(inner llm.Provider, cfg config.Config, model string) (prices budget.Prices, providerName string, fromTable bool, err error) {
	providerName = cfg.LLM.Provider
	if inner != nil && inner.Name() != "" {
		providerName = inner.Name()
	}
	if model != cfg.LLM.Model {
		if t, ok := tablePrices(inner, model); ok {
			return t, providerName, true, nil
		}
	}
	in, out, err := cfg.LLM.Prices()
	if err != nil {
		return budget.Prices{}, providerName, false, err
	}
	p, _ := newPricedProvider(inner, cfg.LLM.Model, in, out).PriceOf(model)
	return p, providerName, false, p.Validate()
}

// resumeProviderPrices resolves the metered prices and price-source label for
// model against an already-constructed provider p. It fails closed (ok == false)
// when p does not publish a valid price for model.
func resumeProviderPrices(p llm.Provider, cfg config.Config, model string) (budget.Prices, string, bool) {
	prices, ok := tablePrices(p, model)
	if !ok {
		return budget.Prices{}, "", false
	}
	if _, prov, fromTable, err := resolvePrices(cfg, model); err == nil {
		if fromTable {
			return prices, fmt.Sprintf("%s's published rates for %s", providerDisplayName(prov), model), true
		}
		return prices, "the configured llm prices", true
	}
	prov := cfg.LLM.Provider
	if prov == "" && p != nil {
		prov = p.Name()
	}
	return prices, fmt.Sprintf("%s's published rates for %s", providerDisplayName(prov), model), true
}
