package eval

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// DefaultPrecisionKs are the k of the precision@k tables.
var DefaultPrecisionKs = []int{5, 10, 20}

// PositiveReadings are the role_fit / domain_fit readings that say "worth
// applying to": the reliability table scores a backend's probability of one of
// them against the owner's would_apply. A reading outside this set says nothing
// about how likely the owner is to want the posting, so it is counted but not
// scored.
var PositiveReadings = map[string]bool{"strong_fit": true, "partial_fit": true}

const (
	wilsonZ = 1.959964 // two-sided 95%
	// reliabilityBins is the number of equal-width p bins of the reliability table.
	reliabilityBins = 5
	// logLossPClamp matches internal/rankfit/platt.go's epsilon guard for binary log-loss.
	logLossPClamp = 1e-6
)

func binaryLogLoss(p, y float64) float64 {
	q := min(max(p, logLossPClamp), 1-logLossPClamp)
	if y >= 0.5 {
		return -math.Log(q)
	}
	return -math.Log(1 - q)
}

// Wilson is the 95% Wilson score interval for k successes in n trials. n <= 0
// has no interval: ok is false, never a 0% or 0-100% stand-in.
func Wilson(k, n int) (lo, hi float64, ok bool) {
	if n <= 0 || k < 0 || k > n {
		return 0, 0, false
	}
	nf, p := float64(n), float64(k)/float64(n)
	z2 := wilsonZ * wilsonZ
	den := 1 + z2/nf
	centre := (p + z2/(2*nf)) / den
	half := wilsonZ * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	return math.Max(0, centre-half), math.Min(1, centre+half), true
}

// Ordering is a ranked list of postings, best first, as one surface shows them:
// the caller builds it (the New view, the Top-open view).
type Ordering struct {
	Name string
	Keys []posting.Key
}

// Count is a raw count of wanted postings among judged ones.
type Count struct {
	Wanted int `json:"wanted"` // would_apply yes or maybe
	N      int `json:"n"`      // would_apply yes, maybe or no (skip is not judged)
}

// Interval returns the Wilson interval of c; ok is false when N is 0.
func (c Count) Interval() (lo, hi float64, ok bool) { return Wilson(c.Wanted, c.N) }

func (c Count) String() string {
	lo, hi, ok := c.Interval()
	if !ok {
		return "no data (n=0)"
	}
	return fmt.Sprintf("%d/%d = %.0f%% (95%% CI %.0f-%.0f%%)", c.Wanted, c.N, 100*float64(c.Wanted)/float64(c.N), 100*lo, 100*hi)
}

// PrecisionRow is precision@K of one ordering over the labelled postings in its
// top K. Shown is how many the ordering listed there; the rest of the top K is
// unlabelled and says nothing.
type PrecisionRow struct {
	Ordering string `json:"ordering"`
	K        int    `json:"k"`
	Shown    int    `json:"shown"`
	Count
}

// StratumRow is one sampling stratum's judged count.
type StratumRow struct {
	Source string `json:"source"`
	Count
}

// ReliabilityBin is one p bin of a backend's reliability table.
type ReliabilityBin struct {
	Lo float64 `json:"lo"`
	Hi float64 `json:"hi"`
	Count
	SumP float64 `json:"sum_p"`
}

// BackendRow is one backend's p against the owner's would_apply, over the
// postings where its fit reading (role_fit, or domain_fit when UseDomainFit is
// enabled) was a positive one with a recorded p.
type BackendRow struct {
	Backend string `json:"backend"`
	Slot    string `json:"slot,omitempty"`
	// Judged are the owner-judged postings this backend answered the fit slot for;
	// Positive of them read as PositiveReadings, and Scored of those carry a p.
	// MismatchSeniority, SparedSeniority, and MismatchDomain are tracked
	// separately so calibration starvation is visible without inflating
	// PositiveReadings or distorting Brier scores and Wilson intervals.
	Judged            int                             `json:"judged"`
	Positive          int                             `json:"positive"`
	MismatchSeniority int                             `json:"mismatch_seniority,omitempty"`
	SparedSeniority   int                             `json:"spared_seniority,omitempty"`
	MismatchDomain    int                             `json:"mismatch_domain,omitempty"`
	Scored            int                             `json:"scored"`
	Count                                             // would_apply among Scored
	SumP              float64                         `json:"sum_p"`
	SumSq             float64                         `json:"sum_sq"`       // sum of (p - wanted)^2
	SumLogLoss        float64                         `json:"sum_log_loss"` // sum of clamped binary log-loss
	Bins              [reliabilityBins]ReliabilityBin `json:"bins"`
}

// Brier is the mean squared error of p as a forecast of "wanted"; ok is false
// with nothing scored.
func (b BackendRow) Brier() (float64, bool) {
	if b.N == 0 {
		return 0, false
	}
	return b.SumSq / float64(b.N), true
}

// LogLoss is the mean binary log-loss (cross-entropy) of p as a forecast of
// "wanted", with p clamped to [1e-6, 1-1e-6]; ok is false with nothing scored.
func (b BackendRow) LogLoss() (float64, bool) {
	if b.N == 0 {
		return 0, false
	}
	return b.SumLogLoss / float64(b.N), true
}

// Relevance is what the would_apply labels measure, as raw counts.
type Relevance struct {
	Labels    int            `json:"labels"` // would_apply labels in the store
	Judged    int            `json:"judged"` // of those, yes/maybe/no
	Skipped   int            `json:"skipped"`
	Manual    int            `json:"manual"`              // judged outside a sample (no p_select): kept out of the strata
	Selected  int            `json:"selected_on_reading"` // drawn from the disagreement cells (SelectedOnReading): kept out of everything below
	Malformed int            `json:"malformed"`           // label lines the store could not read, set by the caller
	Precision []PrecisionRow `json:"precision"`
	Deciles   []StratumRow   `json:"deciles"`
	Drops     []StratumRow   `json:"drops"`
	// Closed are the closed-status strata (closed:dead, closed:duplicate:<method>):
	// postings the engine took out of every view without a drop rule.
	Closed   []StratumRow `json:"closed"`
	Backends []BackendRow `json:"backends"`
	// Engineering counts judged labels drawn by the engineering group: in
	// Judged, precision@k and the backends, but in no stratum row.
	Engineering int `json:"engineering"`
}

func wanted(v string) (hit, judged bool) {
	switch v {
	case "yes", "maybe":
		return true, true
	case "no":
		return false, true
	}
	return false, false
}

// BuildRelevance counts the would_apply labels in labels: precision@k of each
// ordering, the share wanted per score decile and per drop rule (strata come
// from each label's Source), and each backend's reliability against its
// recorded p. Nothing is weighted: the labels are a stratified sample, so a
// count is a count of postings the owner judged, not an estimate for the whole
// pool. recs supply backend readings; names files legacy backend names.
func BuildRelevance(labels map[posting.Key]Entry, recs []ledger.Record, orderings []Ordering, ks []int, names Names) Relevance {
	var out Relevance
	judged := map[posting.Key]bool{} // owner-judged: would_apply yes, maybe or no
	hit := map[posting.Key]bool{}
	dec, drop, shut := map[string]*Count{}, map[string]*Count{}, map[string]*Count{}
	add := func(m map[string]*Count, src string, h bool) {
		c := m[src]
		if c == nil {
			c = &Count{}
			m[src] = c
		}
		c.N++
		if h {
			c.Wanted++
		}
	}
	for k, e := range labels {
		v, ok := e.Labels[WouldApply]
		if !ok {
			continue
		}
		out.Labels++
		h, j := wanted(v)
		if !j {
			out.Skipped++
			continue
		}
		if SelectedOnReading(e.Source) {
			out.Selected++ // drawn because of a model's reading: not a sample of the score
			continue
		}
		out.Judged++
		judged[k], hit[k] = true, h
		switch {
		case e.Source == SourceManual:
			out.Manual++
		case EngineeringStratum(e.Source):
			out.Engineering++ // a sample of the engineering postings, not of a stratum here
		case strings.HasPrefix(e.Source, "decile:"):
			add(dec, e.Source, h)
		case strings.HasPrefix(e.Source, DroppedPrefix):
			add(drop, e.Source, h)
		case strings.HasPrefix(e.Source, ClosedPrefix):
			add(shut, e.Source, h)
		}
	}
	for _, o := range orderings {
		for _, k := range ks {
			if k < 1 {
				continue
			}
			row := PrecisionRow{Ordering: o.Name, K: k, Shown: min(k, len(o.Keys))}
			for _, key := range o.Keys[:row.Shown] {
				if judged[key] {
					row.N++
					if hit[key] {
						row.Wanted++
					}
				}
			}
			out.Precision = append(out.Precision, row)
		}
	}
	out.Deciles, out.Drops, out.Closed = strata(dec, true), strata(drop, false), strata(shut, false)
	out.Backends = backendRows(judged, hit, recs, names)
	return out
}

// strata lists counts by source: deciles from the top (decile:10 first), drop
// rules by name.
func strata(m map[string]*Count, byDecile bool) []StratumRow {
	var out []StratumRow
	for s, c := range m {
		out = append(out, StratumRow{Source: s, Count: *c})
	}
	n := func(s string) int { v, _ := strconv.Atoi(strings.TrimPrefix(s, "decile:")); return v }
	slices.SortFunc(out, func(a, b StratumRow) int {
		if byDecile {
			return cmp.Compare(n(b.Source), n(a.Source))
		}
		return cmp.Compare(a.Source, b.Source)
	})
	return out
}

// fitAnnotationSlot returns the active fit slot and ledger triage annotation
// prefix for a record. When useDomainFit is false it reads only role_fit. When
// useDomainFit is true it prefers an answered, valid domain_fit reading and
// falls back to an answered role_fit reading.
func fitAnnotationSlot(ann map[string]string, useDomainFit bool) (slot, pre string, ok bool) {
	if useDomainFit {
		dfPre := ledger.AnnTriagePrefix + jdtriage.SlotDomainFit
		if ann[dfPre+ledger.AnnTriageSuffixReading] == "answered" && jdtriage.ValidDomainFit(ann[dfPre]) {
			return jdtriage.SlotDomainFit, dfPre, true
		}
	}
	rfPre := ledger.AnnTriagePrefix + "role_fit"
	if ann[rfPre+ledger.AnnTriageSuffixReading] == "answered" {
		return "role_fit", rfPre, true
	}
	return "", "", false
}

func backendRows(judged, hit map[posting.Key]bool, recs []ledger.Record, names Names) []BackendRow {
	type bk struct{ backend, slot string }
	rows := map[bk]*BackendRow{}
	for _, r := range recs {
		if !judged[r.Key] {
			continue
		}
		slot, pre, ok := fitAnnotationSlot(r.Annotations, names.UseDomainFit)
		if !ok {
			continue
		}
		backend, _ := names.primary(r.Annotations[pre+ledger.AnnTriageSuffixBackend])
		if backend == "" {
			backend = UnknownBackend
		}
		key := bk{backend: backend, slot: slot}
		row := rows[key]
		if row == nil {
			row = &BackendRow{Backend: backend, Slot: slot}
			for i := range row.Bins {
				row.Bins[i].Lo, row.Bins[i].Hi = float64(i)/reliabilityBins, float64(i+1)/reliabilityBins
			}
			rows[key] = row
		}
		row.Judged++
		val := r.Annotations[pre]
		switch val {
		case "mismatch_seniority":
			row.MismatchSeniority++
			senPre := ledger.AnnTriagePrefix + "seniority"
			if r.Annotations[senPre+ledger.AnnTriageSuffixReading] == "answered" &&
				sparedLevel(names.SparedSeniority, r.Annotations[senPre]) {
				row.SparedSeniority++
			}
		case "mismatch_domain":
			row.MismatchDomain++
		}
		if !PositiveReadings[val] {
			continue
		}
		row.Positive++
		p, err := strconv.ParseFloat(r.Annotations[pre+ledger.AnnTriageSuffixP], 64)
		if err != nil || math.IsNaN(p) || p < 0 || p > 1 {
			continue
		}
		y := 0.0
		if hit[r.Key] {
			y = 1
		}
		row.Scored++
		row.N++
		row.Wanted += int(y)
		row.SumP += p
		row.SumSq += (p - y) * (p - y)
		row.SumLogLoss += binaryLogLoss(p, y)
		b := &row.Bins[min(int(p*reliabilityBins), reliabilityBins-1)]
		b.N++
		b.Wanted += int(y)
		b.SumP += p
	}
	var out []BackendRow
	for _, r := range rows {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b BackendRow) int {
		if c := cmp.Compare(a.Backend, b.Backend); c != 0 {
			return c
		}
		return cmp.Compare(a.Slot, b.Slot)
	})
	return out
}

// Markdown renders the report. Every figure is a count over a stated n with its
// Wilson interval; a table with no judged postings says "no data", never 0%.
func (r Relevance) Markdown() string {
	var b strings.Builder
	b.WriteString("# Vani relevance (owner would_apply labels)\n\n")
	fmt.Fprintf(&b, "- would_apply labels: %d (judged yes/maybe/no: %d, skipped: %d, manual outside any sample: %d)\n", r.Labels, r.Judged, r.Skipped, r.Manual)
	if r.Selected > 0 {
		fmt.Fprintf(&b, "- judged from the disagreement or yes-neighbour cells and left out of everything below: %d (see the yes yield)\n", r.Selected)
	}
	if r.Engineering > 0 {
		fmt.Fprintf(&b, "- judged from the engineering group: %d (in precision@k and the backends, in no stratum row)\n", r.Engineering)
	}
	if r.Malformed > 0 {
		fmt.Fprintf(&b, "- label lines skipped as unreadable: %d\n", r.Malformed)
	}
	b.WriteString("- wanted = yes or maybe. Raw counts with 95% Wilson intervals; nothing is weighted by p_select. The labelled postings are a stratified sample of the pool, so a rate here describes those postings, not the whole ledger.\n\n")
	if r.Judged == 0 {
		b.WriteString("no data: no judged would_apply labels yet (run `vani audit`)\n")
		return b.String()
	}

	b.WriteString("## Precision@k by ordering\n\nOver the judged postings in each ordering's top k; \"shown\" is how many it listed there.\n\n")
	b.WriteString("| ordering | k | shown | wanted among judged |\n|---|---|---|---|\n")
	for _, p := range r.Precision {
		fmt.Fprintf(&b, "| %s | %d | %d | %s |\n", p.Ordering, p.K, p.Shown, p.Count)
	}

	b.WriteString("\n## Wanted by score decile\n\n")
	writeStrata(&b, r.Deciles, "decile")

	b.WriteString("\n## Drop recall per rule: wanted among dropped\n\nEach wanted posting here is one the rule dropped that the owner would have applied to (a miss). These are raw counts; the drop recall estimate below weights them, and the kept side, to the pool.\n\n")
	writeStrata(&b, r.Drops, "drop rule")

	if len(r.Closed) > 0 {
		b.WriteString("\n## Wanted among closed postings\n\nPostings the engine closed (dead: absent from its board twice; duplicate: folded into another). A wanted one is worth opening: if it is still listed, liveness or the duplicate fold lost it.\n\n")
		writeStrata(&b, r.Closed, "closed as")
	}

	b.WriteString("\n## Backend reliability: p against would_apply\n\nOnly postings the backend read as strong_fit or partial_fit with a recorded p are scored: p is the backend's probability of that reading, the event is the owner wanting the posting. Brier is the mean of (p - wanted)^2 (lower is better, 0.25 is a constant guess of 0.5); Log-loss is the mean binary cross-entropy clamped to [1e-6, 1-1e-6] (lower is better, 0.693 is a constant guess of 0.5).\n\n")
	if len(r.Backends) == 0 {
		b.WriteString("no data: no judged posting has a backend role_fit reading\n")
		return b.String()
	}
	showSlot := false
	for _, row := range r.Backends {
		if row.Slot != "" && row.Slot != "role_fit" {
			showSlot = true
			break
		}
	}
	rowLabel := func(row BackendRow) string {
		if showSlot && row.Slot != "" {
			return row.Backend + " (" + row.Slot + ")"
		}
		return row.Backend
	}
	b.WriteString("| backend | judged | positive reading | with p | wanted among scored | mean p | Brier | Log-loss |\n|---|---|---|---|---|---|---|---|\n")
	for _, row := range r.Backends {
		meanP, brier, logLoss := "no data", "no data", "no data"
		if row.N > 0 {
			meanP = fmt.Sprintf("%.2f", row.SumP/float64(row.N))
		}
		if v, ok := row.Brier(); ok {
			brier = fmt.Sprintf("%.3f", v)
		}
		if v, ok := row.LogLoss(); ok {
			logLoss = fmt.Sprintf("%.3f", v)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %s | %s | %s | %s |\n", rowLabel(row), row.Judged, row.Positive, row.Scored, row.Count, meanP, brier, logLoss)
	}
	hasMismatch := false
	for _, row := range r.Backends {
		if row.MismatchSeniority > 0 || row.SparedSeniority > 0 || row.MismatchDomain > 0 {
			hasMismatch = true
			break
		}
	}
	if hasMismatch {
		b.WriteString("\nMismatch breakdown by backend (excluded from positive readings, Brier, and Wilson intervals above so calibration starvation stays visible):\n\n")
		b.WriteString("| backend | judged | positive | spared mismatch_seniority | unspared mismatch_seniority | mismatch_domain |\n|---|---|---|---|---|---|\n")
		for _, row := range r.Backends {
			unspared := row.MismatchSeniority - row.SparedSeniority
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n", rowLabel(row), row.Judged, row.Positive, row.SparedSeniority, unspared, row.MismatchDomain)
		}
	}
	for _, row := range r.Backends {
		if row.N == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s, by p:\n\n| p in | mean p | wanted |\n|---|---|---|\n", rowLabel(row))
		for _, bin := range row.Bins {
			if bin.N == 0 {
				continue
			}
			fmt.Fprintf(&b, "| [%.1f, %.1f) | %.2f | %s |\n", bin.Lo, bin.Hi, bin.SumP/float64(bin.N), bin.Count)
		}
	}
	return b.String()
}

func writeStrata(b *strings.Builder, rows []StratumRow, label string) {
	if len(rows) == 0 {
		b.WriteString("no data: no judged postings drawn from these strata\n")
		return
	}
	fmt.Fprintf(b, "| %s | wanted among judged |\n|---|---|\n", label)
	for _, s := range rows {
		fmt.Fprintf(b, "| %s | %s |\n", s.Source, s.Count)
	}
}
