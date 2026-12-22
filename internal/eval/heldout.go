package eval

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Split is a pre-registered held-out split: labelled postings ranked by
// sha256(Salt || 0x00 || posting.Key), ascending, of which the first Size are
// held out and the rest are fit. Neither the salt nor the size is a free
// parameter: a split is chosen by its registration name from Splits, so the
// held-out set cannot be re-drawn until a result reads well.
type Split struct {
	Name string `json:"name"`
	Salt string `json:"salt"`
	Size int    `json:"size"`
}

// Splits are the registered held-out splits, by registration name.
var Splits = map[string]Split{
	// Lappi-decision campaign/d1-vani-jdtriage-eval-preregistered.json,
	// "split": rank labelled postings by
	// sha256('d1-vani-jdtriage-2026-10-18' || 0x00 || posting.Key), ascending;
	// the first 30 are held out, all others are fit.
	"d1-vani-jdtriage-2026-10-18": {Name: "d1-vani-jdtriage-2026-10-18", Salt: "d1-vani-jdtriage-2026-10-18", Size: 30},
}

// HeldOutAllowedSkips is how many of a split's held-out postings may go
// unasked or unpaired in a row (a "skip" label on the slot, or no shadow
// reading recorded for it) before the held-out table says "insufficient". The
// all-labels floor, MinPromotionLabels, equals the registered Size, so with no
// allowance one skip would make the held-out verdict insufficient for good: the
// split cannot grow (it is pre-registered) and a skipped slot cannot be
// relabelled into an answer. A tenth of the split (3 of 30) leaves the
// statistical guard where it was: the discordant floor and the lower bound
// below are not scaled.
const HeldOutAllowedSkips = 3

// PromotionFloor is the fewest postings the held-out table needs asked, and
// paired, before it gives a verdict: the split's size less HeldOutAllowedSkips
// (at least 1).
func (sp Split) PromotionFloor() int { return max(sp.Size-HeldOutAllowedSkips, 1) }

// SplitNames lists the registered split names, sorted.
func SplitNames() []string {
	out := make([]string, 0, len(Splits))
	for n := range Splits {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Rank is the split's ranking value for k: sha256 over the salt's bytes, one
// 0x00 byte, then the key's bytes, with no length prefix or terminator.
func (sp Split) Rank(k posting.Key) [sha256.Size]byte {
	b := make([]byte, 0, len(sp.Salt)+1+len(k))
	b = append(b, sp.Salt...)
	b = append(b, 0)
	b = append(b, k...)
	return sha256.Sum256(b)
}

// Assign ranks the given keys and returns the held-out keys (the first Size,
// in rank order) and the fit keys (the rest, in rank order). Duplicate keys
// are ranked once. Equal digests, which sha256 makes impossible in practice,
// fall back to key order so the result never depends on input order.
func (sp Split) Assign(keys []posting.Key) (heldOut, fit []posting.Key) {
	type ranked struct {
		key  posting.Key
		rank [sha256.Size]byte
	}
	seen := make(map[posting.Key]bool, len(keys))
	rs := make([]ranked, 0, len(keys))
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		rs = append(rs, ranked{k, sp.Rank(k)})
	}
	slices.SortFunc(rs, func(a, b ranked) int {
		if c := bytes.Compare(a.rank[:], b.rank[:]); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	for i, r := range rs {
		if i < sp.Size {
			heldOut = append(heldOut, r.key)
		} else {
			fit = append(fit, r.key)
		}
	}
	return heldOut, fit
}

// HeldOut is the Promotion table over a registered split's held-out postings.
type HeldOut struct {
	Split   Split         `json:"split"`
	Ranked  int           `json:"ranked"`   // labelled postings ranked: every distinct key whose label line carries a triage slot (a would_apply-only line is not ranked)
	HeldOut []posting.Key `json:"held_out"` // in rank order
	Fit     int           `json:"fit"`
	// Promotions is BuildReport's uniform Promotion table computed over the
	// held-out postings' labels only, with the same arithmetic and the same Names.
	Promotions []Promotion `json:"promotions"`
	// EscalatePromotions and DropCandidatePromotions hold conditioned shadow
	// subsets over the held-out postings, kept separate from Promotions.
	EscalatePromotions      []Promotion `json:"escalate_promotions,omitempty"`
	DropCandidatePromotions []Promotion `json:"drop_candidate_promotions,omitempty"`
	SelectedOnReading       int         `json:"selected_on_reading,omitempty"`
	Engineering             int         `json:"engineering,omitempty"`
}

// BuildHeldOut reads the label set in s once and returns both the all-labels
// report (what BuildReport returns) and sp's split with the Promotion rows
// over its held-out postings. Every distinct key whose latest label line
// carries at least one triage slot is a labelled posting and is ranked, whether
// or not it has a ledger record or any non-skip label. A key whose line holds
// only the audit's would_apply labels (triageLabels drops it, as the all-labels
// report does) is not ranked. So the split is a function of the label file
// alone: no ledger or shadow state can move a posting between the halves.
//
// It refuses, rather than reporting, when the label file cannot be read or
// has any line it skipped as unreadable: a skipped line may be a key missing
// from the ranking, which would move which postings are held out.
func BuildHeldOut(recs []ledger.Record, s *Store, names Names, sp Split) (Report, HeldOut, error) {
	if sp.Size < 1 {
		return Report{}, HeldOut{}, fmt.Errorf("eval: split %q has no held-out size", sp.Name)
	}
	labels, bad, err := s.Labels()
	if err != nil {
		return Report{}, HeldOut{}, fmt.Errorf("eval: held-out split needs the labels: %w", err)
	}
	if bad > 0 {
		return Report{}, HeldOut{}, fmt.Errorf("eval: %d label lines are unreadable; a held-out split over a partial label file could hold out the wrong postings (plain `vani eval` reports them)", bad)
	}
	all := buildReport(recs, labels, bad, nil, names)
	unbiased, selectedOut, engineeringOut := unbiasedTriageLabels(labels)
	keys := make([]posting.Key, 0, len(unbiased))
	for k := range unbiased {
		keys = append(keys, k)
	}
	held, fit := sp.Assign(keys)
	sub := make(map[posting.Key]Entry, len(held))
	for _, k := range held {
		sub[k] = unbiased[k]
	}
	rep := buildReport(recs, sub, 0, nil, names)
	return all, HeldOut{
		Split:                   sp,
		Ranked:                  len(keys),
		HeldOut:                 held,
		Fit:                     len(fit),
		Promotions:              rep.Promotions,
		EscalatePromotions:      rep.EscalatePromotions,
		DropCandidatePromotions: rep.DropCandidatePromotions,
		SelectedOnReading:       selectedOut,
		Engineering:             engineeringOut,
	}, nil
}

// LookupSplit returns the registered split named name.
func LookupSplit(name string) (Split, error) {
	sp, ok := Splits[name]
	if !ok {
		return Split{}, fmt.Errorf("unknown held-out split %q; registered: %s", name, strings.Join(SplitNames(), ", "))
	}
	return sp, nil
}

// Verdict is p's verdict with the held-out floor: Promotion.Verdict with
// Split.PromotionFloor in place of MinPromotionLabels.
func (h HeldOut) Verdict(p Promotion) string { return p.verdict(h.Split.PromotionFloor()) }

// Insufficiency says why the held-out row p cannot yet give a verdict and what
// would change that, or "" when its asked, paired and discordant counts clear
// their floors. The registered split size is not a parameter here: the advice
// is about the labels, or about what size a split would have needed.
func (h HeldOut) Insufficiency(p Promotion) string {
	floor := h.Split.PromotionFloor()
	switch {
	case p.Asked < floor:
		return fmt.Sprintf("%d asked, needs %d (the split holds out %d and allows %d skips); label or record readings for %d more held-out postings, %s",
			p.Asked, floor, h.Split.Size, HeldOutAllowedSkips, floor-p.Asked, smallerSplitAdvice(p.Asked, "asked"))
	case p.ShadowAnswered > 0 && p.PrimaryAnswered > 0 && p.coverageFailure() == "" && p.Paired < floor:
		return fmt.Sprintf("%d paired, needs %d; %d more held-out postings both answered, %s",
			p.Paired, floor, floor-p.Paired, smallerSplitAdvice(p.Paired, "paired"))
	case p.ShadowAnswered > 0 && p.PrimaryAnswered > 0 && p.coverageFailure() == "" && p.Paired >= floor && p.Discordant() < MinDiscordant && !p.meetsHighAgreementGate():
		why := fmt.Sprintf("%d discordant, needs %d; no split size lowers that threshold", p.Discordant(), MinDiscordant)
		if d := p.Discordant(); d > 0 && len(h.HeldOut) > 0 {
			// At the rate seen here (d per held-out posting) this many held-out
			// postings would be expected to hold MinDiscordant of them.
			why += fmt.Sprintf("; at this rate (%d in %d held-out postings) a split of about %d would hold %d", d, len(h.HeldOut), (MinDiscordant*len(h.HeldOut)+d-1)/d, MinDiscordant)
		}
		return why
	}
	return ""
}

// smallerSplitAdvice names the largest split the count would clear. A split of
// size s needs max(s-HeldOutAllowedSkips, 1) answered, so a count of n >= 1
// clears sizes up to n+HeldOutAllowedSkips, and a count of 0 clears none: no
// split size is cleared by nothing.
func smallerSplitAdvice(n int, what string) string {
	if n < 1 {
		return fmt.Sprintf("and no split size would be cleared by the %d %s", n, what)
	}
	return fmt.Sprintf("or a split of size %d or less would be cleared by the %d %s", n+HeldOutAllowedSkips, n, what)
}

// Markdown renders the held-out section: the split's facts, then the
// Promotion rows over the held-out postings, with the same columns and
// verdicts as the all-labels table.
func (h HeldOut) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Held-out promotion: %s\n\n", h.Split.Name)
	fmt.Fprintf(&b, "- split: every distinct key whose label line has a triage slot (would_apply-only lines are not ranked), ranked by sha256(%q || 0x00 || posting key) ascending; the first %d are held out\n",
		h.Split.Salt, h.Split.Size)
	fmt.Fprintf(&b, "- labelled postings ranked: %d, held out: %d, fit: %d\n", h.Ranked, len(h.HeldOut), h.Fit)
	b.WriteString("- the Promotion table above is over all labelled postings and is in-sample; this table is over the held-out postings only\n\n")
	if len(h.Promotions) == 0 {
		b.WriteString("No held-out posting has a shadow reading on a labelled slot: n/a\n")
	} else {
		writePromotions(&b, h.Promotions, h.Split.PromotionFloor())
		fmt.Fprintf(&b, "\nThe held-out table's floors scale to the split: at least %d of the %d held-out postings asked, and %d paired (%d skips allowed), with the same %d discordant postings and the same lower bound as the all-labels table.\n",
			h.Split.PromotionFloor(), h.Split.Size, h.Split.PromotionFloor(), HeldOutAllowedSkips, MinDiscordant)
		for _, p := range h.Promotions {
			if why := h.Insufficiency(p); why != "" {
				fmt.Fprintf(&b, "- %s / %q vs %q: %s\n", p.Slot, formatShadowDisplay(p.Shadow, p.ShadowModel), p.Primary, why)
			}
		}
	}
	if len(h.EscalatePromotions) > 0 {
		b.WriteString("\n### Held-out conditioned shadow: escalate (low-p subset)\n\n")
		writePromotions(&b, h.EscalatePromotions, h.Split.PromotionFloor())
	}
	if len(h.DropCandidatePromotions) > 0 {
		b.WriteString("\n### Held-out conditioned shadow: drop_candidates\n\n")
		writePromotions(&b, h.DropCandidatePromotions, h.Split.PromotionFloor())
	}
	// Keys come from the label file, which a hand edit can fill with anything,
	// so each is quoted: a newline in one cannot forge a line of this report.
	b.WriteString("\nHeld-out keys, in rank order:\n\n")
	for i, k := range h.HeldOut {
		fmt.Fprintf(&b, "%d. %q\n", i+1, string(k))
	}
	return b.String()
}
