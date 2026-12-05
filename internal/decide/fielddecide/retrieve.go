package fielddecide

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/textsim"
	"github.com/bharathvbcr/decide"
)

// minScore is the least word overlap (Jaccard) between a field's label and an
// answer's wording for the answer to be a candidate. Retrieval is deliberately
// plain: the model chooses among what it returns, it does not widen it.
//
// Saved values are not embedded: internal/semantic keeps contact fields out of
// every Embedder. A label-only EmbeddingGemma re-rank of this shortlist is
// allowed by that rule but is not built (it needs the -tags tessl build).
const (
	minScore     = 0.3
	maxWordBytes = 512
)

var keyWords = strings.NewReplacer("_", " ", "-", " ", ".", " ")

// retrieve returns up to MaxCandidates bank values for label, best first, ties
// by key then value, so the same bank and label give the same list. An answer
// is skipped when it is multi-valued, a file or password, flagged for review,
// empty or too long to be an option, sensitive by key, wording or value, or a
// value an earlier candidate already holds.
func retrieve(label string, bank []autofill.Answer) []Candidate {
	want := textsim.TokenSet(textsim.Words(label, maxWordBytes))
	if len(want) == 0 {
		return nil
	}
	type scored struct {
		c Candidate
		s float64
	}
	var all []scored
	for i, a := range bank {
		if i >= autofill.MaxBank {
			break
		}
		if a.Review || len(a.Value) != 1 || a.Kind == "file" || a.Kind == "password" || a.Kind == "hidden" {
			continue
		}
		v := strings.TrimSpace(a.Value[0])
		if v == "" || len(v) > decide.MaxOptionBytes || !utf8.ValidString(v) {
			continue
		}
		s := textsim.Jaccard(want, textsim.TokenSet(textsim.Words(keyWords.Replace(a.Key), maxWordBytes)))
		for _, l := range a.Labels {
			s = max(s, textsim.Jaccard(want, textsim.TokenSet(textsim.Words(l, maxWordBytes))))
		}
		if s < minScore || sensitiveAnswer(a, v) {
			continue
		}
		all = append(all, scored{Candidate{Key: a.Key, Value: v}, s})
	}
	slices.SortFunc(all, func(x, y scored) int {
		switch {
		case x.s != y.s:
			if x.s > y.s {
				return -1
			}
			return 1
		case x.c.Key != y.c.Key:
			return strings.Compare(x.c.Key, y.c.Key)
		}
		return strings.Compare(x.c.Value, y.c.Value)
	})
	var out []Candidate
	seen := map[string]bool{}
	for _, s := range all {
		if seen[s.c.Value] {
			continue
		}
		seen[s.c.Value] = true
		if out = append(out, s.c); len(out) == MaxCandidates {
			break
		}
	}
	return out
}

// sensitiveAnswer reports whether an answer's key, wording or value is one a
// guard pattern pins (work authorization, self-identification, consent). The
// key and each wording are read as written and with their separators as
// spaces: the patterns anchor on words, so "work_authorization" is pinned only
// once its underscore is a space.
func sensitiveAnswer(a autofill.Answer, value string) bool {
	if fieldtriage.Sensitive(keyWords.Replace(a.Key)) != "" || fieldtriage.Sensitive(value) != "" {
		return true
	}
	for _, l := range a.Labels {
		if fieldtriage.Sensitive(l) != "" || fieldtriage.Sensitive(keyWords.Replace(l)) != "" {
			return true
		}
	}
	return false
}
