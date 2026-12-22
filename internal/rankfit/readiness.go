package rankfit

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Quota summarizes owner-label progress against a single fit threshold
// (MinPlattPostings or MinJudged).
type Quota struct {
	Have    int  `json:"have"`
	Need    int  `json:"need"`
	Deficit int  `json:"deficit"`
	Ready   bool `json:"ready"`
}

func newQuota(have, need int) Quota {
	deficit := max(0, need-have)
	return Quota{
		Have:    have,
		Need:    need,
		Deficit: deficit,
		Ready:   have >= need,
	}
}

// SlotReadiness is one triage slot's Platt calibration readiness for a backend.
type SlotReadiness struct {
	Slot    string `json:"slot"`
	Have    int    `json:"have"`
	Need    int    `json:"need"`
	Deficit int    `json:"deficit"`
	Ready   bool   `json:"ready"`
}

// BackendReadiness is one backend's pooled and per-slot Platt calibration
// readiness against MinPlattPostings.
type BackendReadiness struct {
	Backend string          `json:"backend"`
	Have    int             `json:"have"`
	Need    int             `json:"need"`
	Deficit int             `json:"deficit"`
	Ready   bool            `json:"ready"`
	Slots   []SlotReadiness `json:"slots"`
}

// ReadinessOptions configures how BuildReadiness normalizes legacy primary
// backend names and seeds zero-label configured backends.
type ReadinessOptions struct {
	Names              eval.Names
	ConfiguredBackends []string
}

// Readiness is the shared, read-only owner-label readiness report rendered by
// `vani rankfit`, `vani eval`, `vani relevance`, and `vani audit`.
type Readiness struct {
	Labels        int                `json:"labels,omitempty"`
	Missing       int                `json:"missing,omitempty"`
	Inherited     int                `json:"inherited,omitempty"`
	LegacyPrimary int                `json:"legacy_primary,omitempty"`
	Blind         bool               `json:"blind,omitempty"`
	Backends      []BackendReadiness `json:"backends,omitempty"`
	WeightFit     Quota              `json:"weight_fit"`
}

// BuildReadiness computes the shared readiness report from ledger records and
// owner labels without mutating any state. It validates audit sampling
// probabilities identically to Targets, normalizes legacy primary backend
// names via opts.Names.Primary, and seeds every configured backend plus any
// primary backend observed in recs so zero-label backends appear with 0/100.
func BuildReadiness(recs []ledger.Record, labels map[posting.Key]eval.Entry, opts ReadinessOptions) (Readiness, error) {
	_, tc, err := Targets(labels, nil, nil)
	if err != nil {
		return Readiness{}, err
	}
	sampleSet := PlattSamples(recs, labels, opts.Names)
	return BuildReadinessFrom(recs, sampleSet, len(labels), tc.Judged(), opts), nil
}

// BuildReadinessFrom constructs a Readiness report from a precomputed
// PlattSampleSet and usable weight-fit judgment count.
func BuildReadinessFrom(recs []ledger.Record, sampleSet PlattSampleSet, labelCount, weightJudged int, opts ReadinessOptions) Readiness {
	backendSet := map[string]struct{}{}
	addBackend := func(raw string) {
		b := strings.TrimSpace(raw)
		if b == "" {
			return
		}
		b, _ = opts.Names.Primary(b)
		if b != "" {
			backendSet[b] = struct{}{}
		}
	}
	for _, b := range opts.ConfiguredBackends {
		addBackend(b)
	}
	allSlots := jdtriage.AllSlots()
	for i := range recs {
		a := recs[i].Annotations
		for _, sl := range allSlots {
			addBackend(a[ledger.AnnTriagePrefix+sl.Name+ledger.AnnTriageSuffixBackend])
		}
	}
	for b := range sampleSet.ByBackend {
		addBackend(b)
	}

	backends := make([]BackendReadiness, 0, len(backendSet))
	for _, b := range slices.Sorted(maps.Keys(backendSet)) {
		pooled := newQuota(PlattUsable(sampleSet.ByBackend[b]), MinPlattPostings)
		slots := make([]SlotReadiness, 0, len(allSlots))
		for _, sl := range allSlots {
			sq := newQuota(PlattUsable(sampleSet.BySlot[b][sl.Name]), MinPlattPostings)
			slots = append(slots, SlotReadiness{
				Slot:    sl.Name,
				Have:    sq.Have,
				Need:    sq.Need,
				Deficit: sq.Deficit,
				Ready:   sq.Ready,
			})
		}
		backends = append(backends, BackendReadiness{
			Backend: b,
			Have:    pooled.Have,
			Need:    pooled.Need,
			Deficit: pooled.Deficit,
			Ready:   pooled.Ready,
			Slots:   slots,
		})
	}

	return Readiness{
		Labels:        labelCount,
		Missing:       sampleSet.Missing,
		Inherited:     sampleSet.Inherited,
		LegacyPrimary: sampleSet.LegacyPrimary,
		Backends:      backends,
		WeightFit:     newQuota(weightJudged, MinJudged),
	}
}

// BlindView returns a blind-audit-safe copy of r that omits backend names,
// per-slot backend counts, and legacy backend normalization details so blind
// audit sessions never leak model readings or strata.
func (r Readiness) BlindView() Readiness {
	return Readiness{
		Blind:     true,
		WeightFit: r.WeightFit,
	}
}

// Markdown formats r as a concise Markdown section for `vani eval` and
// `vani relevance`.
func (r Readiness) Markdown() string {
	var b strings.Builder
	b.WriteString("\n## Label readiness\n\n")
	if r.WeightFit.Ready {
		fmt.Fprintf(&b, "Weight fit: %d/%d usable audit judgments (ready)\n", r.WeightFit.Have, r.WeightFit.Need)
	} else {
		fmt.Fprintf(&b, "Weight fit: %d/%d usable audit judgments (deficit %d)\n", r.WeightFit.Have, r.WeightFit.Need, r.WeightFit.Deficit)
	}
	if r.Blind {
		return b.String()
	}
	if r.LegacyPrimary > 0 {
		fmt.Fprintf(&b, "Legacy primary readings normalized (%s -> %s): %d\n", eval.LegacyOpenRouterName, eval.LegacyOpenRouterModel, r.LegacyPrimary)
	}
	if len(r.Backends) == 0 {
		b.WriteString("Platt calibration: no configured or observed backends\n")
		return b.String()
	}
	b.WriteString("\n| Backend | Pooled | Deficit | Slot readiness (need 100 each) |\n")
	b.WriteString("| --- | ---: | ---: | --- |\n")
	for _, br := range r.Backends {
		fmt.Fprintf(&b, "| %s | %d/%d | %d | %s |\n", br.Backend, br.Have, br.Need, br.Deficit, formatSlotsInline(br.Slots))
	}
	return b.String()
}

// SummaryLines formats r as concise plain-text lines for `vani audit`.
func (r Readiness) SummaryLines() string {
	var b strings.Builder
	if r.Blind {
		if r.WeightFit.Ready {
			fmt.Fprintf(&b, "readiness (blind): weight fit %d/%d usable audit judgments (ready)\n", r.WeightFit.Have, r.WeightFit.Need)
		} else {
			fmt.Fprintf(&b, "readiness (blind): weight fit %d/%d usable audit judgments (deficit %d)\n", r.WeightFit.Have, r.WeightFit.Need, r.WeightFit.Deficit)
		}
		return b.String()
	}
	if r.WeightFit.Ready {
		fmt.Fprintf(&b, "readiness: weight fit %d/%d usable audit judgments (ready)\n", r.WeightFit.Have, r.WeightFit.Need)
	} else {
		fmt.Fprintf(&b, "readiness: weight fit %d/%d usable audit judgments (deficit %d)\n", r.WeightFit.Have, r.WeightFit.Need, r.WeightFit.Deficit)
	}
	if r.LegacyPrimary > 0 {
		fmt.Fprintf(&b, "  legacy primary readings normalized (%s -> %s): %d\n", eval.LegacyOpenRouterName, eval.LegacyOpenRouterModel, r.LegacyPrimary)
	}
	for _, br := range r.Backends {
		status := fmt.Sprintf("deficit %d", br.Deficit)
		if br.Ready {
			status = "ready"
		}
		fmt.Fprintf(&b, "  platt %s: %d/%d pooled (%s); slots: %s\n", br.Backend, br.Have, br.Need, status, formatSlotsInline(br.Slots))
	}
	return b.String()
}

func formatSlotsInline(slots []SlotReadiness) string {
	parts := make([]string, 0, len(slots))
	for _, sl := range slots {
		if sl.Ready {
			parts = append(parts, fmt.Sprintf("%s %d/%d (ready)", sl.Slot, sl.Have, sl.Need))
		} else {
			parts = append(parts, fmt.Sprintf("%s %d/%d (deficit %d)", sl.Slot, sl.Have, sl.Need, sl.Deficit))
		}
	}
	return strings.Join(parts, ", ")
}
