package fielddecide

import (
	"context"
	"math"
	"regexp"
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
// Saved values are never embedded: internal/semantic keeps contact fields out of
// every Embedder. The optional EmbeddingGemma re-rank (retrieveRanked, behind
// decide.embed_rerank) embeds only the key and label wordings of allowed answers.
const (
	minScore     = 0.3
	maxWordBytes = 512
)

var keyWords = strings.NewReplacer("_", " ", "-", " ", ".", " ")

// poolEntry is one answer that may be offered for a field: its candidate, its
// word-overlap score against the label, the wordings an embedder may see for it
// and whether it may be embedded at all.
type poolEntry struct {
	c        Candidate
	lex      float64
	wordings []string
	embed    bool
}

// maxLabelWordings bounds how many of an answer's labels are embedded beside
// its key, so a bank of MaxBank answers stays within semantic.MaxSimilarTexts.
const maxLabelWordings = 4

// answerPool returns every answer of bank that may be offered for label, in bank
// order, each with its word-overlap score and no minimum on it. An answer is
// left out when it is multi-valued, a file or password, flagged for review,
// empty or too long to be an option, or sensitive by key, wording or value.
func answerPool(label string, bank []autofill.Answer) []poolEntry {
	want := textsim.TokenSet(textsim.Words(label, maxWordBytes))
	var out []poolEntry
	for i, a := range bank {
		if i >= autofill.MaxBank {
			break
		}
		if a.Review || len(a.Value) != 1 || a.Kind == "file" || a.Kind == "password" || a.Kind == "hidden" {
			continue
		}
		v := strings.TrimSpace(a.Value[0])
		if v == "" || len(v) > decide.MaxOptionBytes || !utf8.ValidString(v) || sensitiveAnswer(a, v) {
			continue
		}
		key := keyWords.Replace(a.Key)
		wordings := []string{key}
		s := textsim.Jaccard(want, textsim.TokenSet(textsim.Words(key, maxWordBytes)))
		for _, l := range a.Labels {
			s = max(s, textsim.Jaccard(want, textsim.TokenSet(textsim.Words(l, maxWordBytes))))
			if len(wordings) <= maxLabelWordings {
				wordings = append(wordings, l)
			}
		}
		out = append(out, poolEntry{c: Candidate{Key: a.Key, Value: v}, lex: s, wordings: wordings, embed: embeddable(a)})
	}
	return out
}

// orderLex sorts by word overlap, best first, ties by key then value, so the
// same bank and label give the same list.
func orderLex(all []poolEntry) {
	slices.SortFunc(all, func(x, y poolEntry) int {
		switch {
		case x.lex != y.lex:
			if x.lex > y.lex {
				return -1
			}
			return 1
		case x.c.Key != y.c.Key:
			return strings.Compare(x.c.Key, y.c.Key)
		}
		return strings.Compare(x.c.Value, y.c.Value)
	})
}

// firstDistinct returns the first MaxCandidates entries whose value is new.
func firstDistinct(all []poolEntry) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	for _, e := range all {
		if seen[e.c.Value] {
			continue
		}
		seen[e.c.Value] = true
		if out = append(out, e.c); len(out) == MaxCandidates {
			break
		}
	}
	return out
}

// retrieve returns up to MaxCandidates bank values for label, best first by
// word overlap (at least minScore), ties by key then value. Answers are
// filtered as answerPool does, and a value an earlier candidate already holds is
// skipped.
func retrieve(label string, bank []autofill.Answer) []Candidate {
	if len(textsim.TokenSet(textsim.Words(label, maxWordBytes))) == 0 {
		return nil
	}
	var all []poolEntry
	for _, e := range answerPool(label, bank) {
		if e.lex >= minScore {
			all = append(all, e)
		}
	}
	orderLex(all)
	return firstDistinct(all)
}

// retrieveRanked is retrieve with an embedding re-rank, and the second return
// is Proposal.Rank. The pool is every answer answerPool allows, not only those
// that clear minScore, so the re-rank can offer an answer word overlap cannot
// see ("degree" for "Level of education"); the list is that pool re-ordered
// and cut, never anything outside it. Only the key and label wordings of
// answers embeddable() allows reach the Ranker, never a saved value. An answer
// that may not be embedded (contact, identity, organisation, date, location)
// is still found by word overlap and listed ahead of the ranked ones. A field
// label that names a barred word is never embedded either: that field gets the
// word-overlap list and no re-rank. When the embedder cannot rank, the
// word-overlap list is returned with the reason.
func retrieveRanked(ctx context.Context, rr *Rerank, label string, bank []autofill.Answer) ([]Candidate, string) {
	if rr == nil || len(textsim.TokenSet(textsim.Words(label, maxWordBytes))) == 0 || barredWording(label) {
		return retrieve(label, bank), ""
	}
	var barred, ranked []poolEntry
	var docs []string
	var owner []int // owner[d] is the index in ranked of docs[d]
	for _, e := range answerPool(label, bank) {
		switch {
		case e.embed:
			for _, w := range e.wordings {
				docs = append(docs, w)
				owner = append(owner, len(ranked))
			}
			ranked = append(ranked, e)
		case e.lex >= minScore:
			barred = append(barred, e)
		}
	}
	// The re-ranked list is these entries' distinct values. Fewer than two is a
	// field that will not be asked, so nothing is embedded for it.
	if len(docs) == 0 || distinctValues(barred, ranked) < 2 {
		return retrieve(label, bank), ""
	}
	scores, tok := rr.Scores(ctx, label, docs)
	if tok != "" {
		return retrieve(label, bank), tok
	}
	cos := make([]float64, len(ranked))
	for i := range cos {
		cos[i] = math.Inf(-1)
	}
	for d, s := range scores {
		cos[owner[d]] = max(cos[owner[d]], s)
	}
	idx := make([]int, len(ranked))
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int {
		x, y := ranked[a], ranked[b]
		switch {
		case cos[a] != cos[b]:
			if cos[a] > cos[b] {
				return -1
			}
			return 1
		case x.lex != y.lex:
			if x.lex > y.lex {
				return -1
			}
			return 1
		case x.c.Key != y.c.Key:
			return strings.Compare(x.c.Key, y.c.Key)
		}
		return strings.Compare(x.c.Value, y.c.Value)
	})
	orderLex(barred)
	all := barred
	for _, i := range idx {
		all = append(all, ranked[i])
	}
	return firstDistinct(all), RankEmbedding
}

// distinctValues counts the distinct candidate values across the lists, up to 2.
func distinctValues(lists ...[]poolEntry) int {
	seen := map[string]bool{}
	for _, l := range lists {
		for _, e := range l {
			if seen[e.c.Value] = true; len(seen) >= 2 {
				return 2
			}
		}
	}
	return len(seen)
}

// embedBarred names the wordings an Embedder never sees, following the rule in
// internal/semantic (semantic.go: org names, dates, locations and every contact
// field never reach an Embedder; profile.go reads only role titles, stack terms
// and bullet text): contact details and links, names, addresses and places,
// organisations, dates, and identity or demographic facts. It is a denylist
// over the words of a key or label, so it can miss a wording; the structural
// guard is that no saved value is ever embedded.
var embedBarred = regexp.MustCompile(`(?i)\b(?:e-?mails?|phone|mobile|cell|tel|telephone|fax|contact|address|street|city|town|state|province|county|country|region|location|zip|postal|postcode|linkedin|github|gitlab|twitter|website|portfolio|url|link|links|name|names|surname|username|ssn|social|passport|licen[cs]e|birth|birthday|dob|age|gender|pronouns?|sex|ethnic\w*|race|veteran|disabilit\w*|marital|company|employer|organi[sz]ation|school|university|college|institution|date|salary|compensation)\b`)

// embeddable reports whether an answer's wordings may be embedded: a text-like
// answer whose key and every label (not only the ones embedded) name none of
// embedBarred.
func embeddable(a autofill.Answer) bool {
	switch a.Kind {
	case "email", "tel", "url", "date", "datetime", "file", "password", "hidden":
		return false
	}
	if barredWording(a.Key) {
		return false
	}
	for _, l := range a.Labels {
		if barredWording(l) {
			return false
		}
	}
	return true
}

// barredWording reports whether s names any of embedBarred, read as written
// and with its separators as spaces: the pattern anchors on words, and an
// underscore is a word character, so "email_address" names email only once its
// underscore is a space.
func barredWording(s string) bool {
	return embedBarred.MatchString(s) || embedBarred.MatchString(keyWords.Replace(s))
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
