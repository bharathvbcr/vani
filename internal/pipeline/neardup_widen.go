package pipeline

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// The job-board widenings (stage 7). A job board's copy of an employer's
// posting reaches the ledger under the board's spelling of the company
// ("Cerebras Systems" for "Cerebras", "Snapchat" for "Snap"), its own place
// format, a wrapper around the employer's text (or without the employer's
// prefix), and on Himalayas a title cut short. For that pair only (a
// job-board subject, an employer survivor), the stage widens four gates, and
// a fold that needed any of them names them in AnnDupWidened:
//
//   - company: the names are related (relatedCompany), not equal;
//   - place: the places fit by a state or by an area written into the other
//     side's text (boardPlaceFit's placeState and placeArea);
//   - text: the first textsim.DefaultMaxBytes of the two texts overlap by less
//     than NearDupDuplicate, but one side's window is contained in the
//     other's whole text by NearDupDuplicate or more (AnnDupContainment), for
//     guarded per direction (NearDupContainMinWords, NearDupContainMinRatio);
//   - title: a title cut where its source cuts titles (titleCutRunes) is the
//     employer's title cut there and trimmed, and no employer posting of the
//     company has the cut title's own role title (markCutTitles).
//
// A fold that needed company, text or title is DupMethodBoardFit; one that
// needed only place (or nothing) stays DupMethodShingleBoard. Related names
// are guarded against generic words (NearDupRelatedMaxNames).
//
// Every other gate is unchanged, and a related-company pair only ever
// produces a Duplicate: candidates and siblings stay same-company notions.

// Gates a fold widened, in AnnDupWidened's fixed order.
const (
	widenCompany uint8 = 1 << iota
	widenPlace
	widenText
	widenTitle
	widenAgency
)

var widenNames = []struct {
	bit  uint8
	name string
}{{widenCompany, "company"}, {widenPlace, "place"}, {widenText, "text"}, {widenTitle, "title"}, {widenAgency, "agency"}}

// widenString is the AnnDupWidened value for the gates in w: their names in the
// fixed order, comma-separated; "" for none.
func widenString(w uint8) string {
	var out []string
	for _, g := range widenNames {
		if w&g.bit != 0 {
			out = append(out, g.name)
		}
	}
	return strings.Join(out, ",")
}

// relatedCompany reports whether two looseCompany names, not equal, name the
// same employer as a job board and the employer spell it: one's words are
// all among the other's ("cerebras systems" and "cerebras"), the names are
// equal without spaces ("paloalto networks" and "palo alto networks"), one
// without spaces is a prefix of the other of at least relatedPrefixRunes
// ("snapchat" and "snap"), or the first words are equal. Empty and equal
// names are not related (equal is the same company).
func relatedCompany(a, b string) bool {
	if a == "" || b == "" || a == b {
		return false
	}
	ta, tb := strings.Fields(a), strings.Fields(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	if wordsWithin(ta, tb) || wordsWithin(tb, ta) {
		return true
	}
	qa, qb := squash(a), squash(b)
	if qa == qb {
		return true
	}
	short, long := qa, qb
	if len(short) > len(long) {
		short, long = long, short
	}
	if utf8.RuneCountInString(short) >= relatedPrefixRunes && strings.HasPrefix(long, short) {
		return true
	}
	return ta[0] == tb[0]
}

// relatedPrefixRunes is the shortest name without spaces that relates to a
// longer one by being its prefix, and the length of the prefix index key.
const relatedPrefixRunes = 4

func wordsWithin(x, y []string) bool {
	for _, w := range x {
		if !slices.Contains(y, w) {
			return false
		}
	}
	return true
}

func squash(s string) string { return strings.ReplaceAll(s, " ", "") }

// squashPrefix is the first relatedPrefixRunes runes of the name without
// spaces (all of it when shorter): equal for two related names that are
// equal or prefixes once squashed.
func squashPrefix(s string) string {
	q := squash(s)
	n := 0
	for i := range q {
		if n == relatedPrefixRunes {
			return q[:i]
		}
		n++
	}
	return q
}

// relKey is a related-company index key: a role title (or, when cut is true,
// a folded cut-title head) and either one word of the company ("w" kind) or
// its squashPrefix ("p" kind).
type relKey struct {
	role, part string
	prefix     bool
	cut        bool
}

// relKeys are a company's index keys under role (exact role when cut is false,
// folded cut-title head when cut is true).
func relKeys(role, company string, cut bool) []relKey {
	ws := strings.Fields(company)
	ks := make([]relKey, 0, len(ws)+1)
	for _, w := range ws {
		ks = append(ks, relKey{role: role, part: w, cut: cut})
	}
	return append(ks, relKey{role: role, part: squashPrefix(company), prefix: true, cut: cut})
}

// NearDupRelatedMaxNames is the most distinct employer names a related-company
// lookup may reach. A word or prefix that more names than this share under one
// role ("the", "general", "systems", "group"; "intel" starting "Intelerad"
// too) is a generic word, not one employer's name spelled two ways, so its
// index key is not searched; and a job-board name related to more employer
// names than this is generic itself, so it takes no related match at all. Both
// are counted (RelatedSkipped): a skipped lookup is not "no match". On the
// copy of the live ledger of 2026-12-05 every company-widened fold reached one
// related name under its role; the bound is the smallest that loses none of
// them (docs/RUNTIME.md "Near-duplicates").
const NearDupRelatedMaxNames = 2

// relGroup is the employer postings of one company name under one relKey, in
// rank order.
type relGroup struct {
	name string
	idx  []int
}

// relIndex indexes employer postings by relKey for relatedMatches. A key that
// more than NearDupRelatedMaxNames distinct names share is wide: it keeps no
// postings and is skipped.
type relIndex struct {
	groups map[relKey][]relGroup
	wide   map[relKey]bool
}

// buildRelIndex indexes the employer postings of recs (in rank order) by role
// and company part, for relatedMatches. When any record has cutOK, employer
// titles longer than a needed titleCutRunes length are also indexed by their
// folded cut-title head with cut: true. Every related pair shares a key: two
// names with a word in common share that word, and two equal or
// prefix-related once squashed share the squashPrefix. Each key holds at most
// NearDupRelatedMaxNames groups; its group lookup is bounded by that.
func buildRelIndex(recs []*dupRec) relIndex {
	ix := relIndex{groups: map[relKey][]relGroup{}, wide: map[relKey]bool{}}
	var cutLens []int
	minCutLen := 0
	for _, r := range recs {
		if r.cutOK {
			if n, ok := titleCutRunes[r.rec.Key.ATS()]; ok && !slices.Contains(cutLens, n) {
				cutLens = append(cutLens, n)
				if minCutLen == 0 || n < minCutLen {
					minCutLen = n
				}
			}
		}
	}
	add := func(k relKey, i int, company string) {
		if ix.wide[k] {
			return
		}
		gs := ix.groups[k]
		switch n := slices.IndexFunc(gs, func(g relGroup) bool { return g.name == company }); {
		case n >= 0:
			if l := gs[n].idx; l[len(l)-1] != i {
				gs[n].idx = append(l, i)
			}
		case len(gs) >= NearDupRelatedMaxNames:
			ix.wide[k] = true
			delete(ix.groups, k)
		default:
			ix.groups[k] = append(gs, relGroup{name: company, idx: []int{i}})
		}
	}
	for i, r := range recs {
		if r.tier != tierEmployer || r.company == "" || r.role == "" {
			continue
		}
		for _, k := range relKeys(r.role, r.company, false) {
			add(k, i, r.company)
		}
		if len(cutLens) > 0 && len(r.rec.Posting.Title) > minCutLen {
			for _, n := range cutLens {
				if head, longer := cutTitleHead(r.rec.Posting.Title, n); longer && head != "" {
					for _, k := range relKeys(head, r.company, true) {
						add(k, i, r.company)
					}
				}
			}
		}
	}
	return ix
}

// relatedMatches are the location-compatible employer postings ranked before
// job-board posting a with a's role (or, when a.cutOK is true, whose title is
// longer than a's cut and starts with it) under a related company name
// (relatedCompany), exact looseLocation matches ahead of boardPlaceFit matches
// and then in rank order, at most NearDupMaxCandidates of them; capped says
// some compatible postings were left out. Conflicting places are skipped here
// because decide never folds or annotates related-company pairs whose places
// conflict. Any other posting has none. skipped says the guard left some of
// the lookup out: a wide index key, or a name related to more than
// NearDupRelatedMaxNames employer names across both lookups, which then
// returns no match at all. Every loop over keys and names is bounded before
// its per-entry work: a's keys, at most NearDupRelatedMaxNames names a key,
// one relatedCompany per name.
func relatedMatches(a *dupRec, i int, recs []*dupRec, ix relIndex) (out []dupMatch, capped, skipped bool) {
	out, capped, skipped, _ = relatedMatchesBounded(a, i, recs, ix, nil)
	return out, capped, skipped
}

// relatedMatchesBounded is relatedMatches bounded by stop(): when stop returns
// true, scanning aborts immediately and ok is false so callers do not decide
// from a partial candidate scan.
func relatedMatchesBounded(a *dupRec, i int, recs []*dupRec, ix relIndex, stop func() bool) (out []dupMatch, capped, skipped, ok bool) {
	if a.tier != tierJobBoard || a.company == "" || a.role == "" {
		return nil, false, false, true
	}
	col := newCandidateCollector(a, recs, NearDupMaxCandidates, stop, true, false)
	var relNames, nonRelNames []string
	// scan returns (tooManyNames, stopped).
	scan := func(keys []relKey) (bool, bool) {
		var passNames []string
		for _, k := range keys {
			if stop != nil && stop() {
				return false, true
			}
			if ix.wide[k] {
				skipped = true
				continue
			}
			for _, g := range ix.groups[k] {
				if stop != nil && stop() {
					return false, true
				}
				if slices.Contains(passNames, g.name) {
					continue
				}
				passNames = append(passNames, g.name)
				if slices.Contains(nonRelNames, g.name) {
					continue
				}
				if !slices.Contains(relNames, g.name) {
					if !relatedCompany(a.company, g.name) {
						nonRelNames = append(nonRelNames, g.name)
						continue
					}
					if len(relNames) >= NearDupRelatedMaxNames {
						return true, false
					}
					relNames = append(relNames, g.name)
				}
				for _, j := range g.idx {
					if j >= i {
						break
					}
					if recs[j].rec.Key == a.rec.Key {
						continue // never its own survivor (a key listed twice)
					}
					if !col.add(dupMatch{j: j}) {
						return false, true
					}
				}
			}
		}
		return false, false
	}
	tooMany, stopped := scan(relKeys(a.role, a.company, false))
	if stopped {
		return nil, false, false, false
	}
	if tooMany {
		return nil, false, true, true
	}
	if a.cutOK {
		if key := foldTitleText(a.rec.Posting.Title); key != "" {
			tooMany, stopped = scan(relKeys(key, a.company, true))
			if stopped {
				return nil, false, false, false
			}
			if tooMany {
				return nil, false, true, true
			}
		}
	}
	out, capped, ok = col.finish()
	if !ok {
		return nil, false, false, false
	}
	return out, capped, skipped, true
}

// titleCutRunes is where a job board cuts the titles it serves, in runes,
// for the cut-title rule. Himalayas serves titles cut at 80 characters (a
// trailing space trimmed leaves 79); Vani's own adapter cuts only at
// srcutil.MaxTitle (300), so the cut is the source's.
var titleCutRunes = map[posting.ATS]int{posting.Himalayas: 80}

// cutTitleHead is the folded first n runes of title (with whitespace collapsed
// inside maxLooseTitleBytes) and whether title has more runes after them.
func cutTitleHead(title string, n int) (string, bool) {
	head, longer := firstRunes(strings.Join(strings.Fields(truncateBytes(title, maxLooseTitleBytes)), " "), n)
	if !longer {
		return "", false
	}
	return foldTitleText(head), true
}

// cutTitleOf reports whether a's title is b's title as a's source cuts it: a
// has a cut title the rule may read as one (a.cutOK, set by markCutTitles), b's
// title is longer than the cut, and a's title is b's first titleCutRunes
// runes, trimmed (spaces collapsed on both sides first, compared without
// case). A title
// that is merely a prefix ("... Engineer I" of "... Engineer II") is not a cut.
func cutTitleOf(a, b *dupRec) bool {
	n, ok := titleCutRunes[a.rec.Key.ATS()]
	if !ok || !a.cutOK {
		return false
	}
	head, longer := cutTitleHead(b.rec.Posting.Title, n)
	return longer && head == foldTitleText(a.rec.Posting.Title)
}

// firstRunes is s's first n runes, and whether s has more.
func firstRunes(s string, n int) (string, bool) {
	c := 0
	for i := range s {
		if c == n {
			return s[:i], true
		}
		c++
	}
	return s, false
}

func foldTitleText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// isCutTitle reports whether title, from a posting under key k, has the
// length its source cuts titles at (titleCutRunes).
func isCutTitle(k posting.Key, title string) bool {
	n, ok := titleCutRunes[k.ATS()]
	if !ok {
		return false
	}
	rc := utf8.RuneCountInString(strings.TrimSpace(truncateBytes(title, maxLooseTitleBytes)))
	return rc == n || rc == n-1
}

// markCutTitles sets cutOK on the job-board postings of recs whose title has
// the length their source cuts at (isCutTitle) and whose company has no
// employer posting or non-cutting job-board posting, open (recs) or closed
// (closedRecs), with that title's role title. Such a posting is a real full
// title, or the twin it would fold onto by its own title was closed: either
// way the cut-title rule does not read it as a cut. Its cost is one pass over
// recs, and, only when some posting has a cut title, one looseCompany for each
// closed employer or non-cutting job-board posting and a roleTitle for those
// of a company with a cut title.
func markCutTitles(recs []*dupRec, closedRecs []ledger.Record) {
	need := map[string]map[string]bool{} // company: role titles of its cut titles, true once taken
	for _, r := range recs {
		if r.tier == tierJobBoard && r.company != "" && isCutTitle(r.rec.Key, r.rec.Posting.Title) {
			if need[r.company] == nil {
				need[r.company] = map[string]bool{}
			}
			need[r.company][r.role] = false
		}
	}
	if len(need) == 0 {
		return
	}
	take := func(company, role string) {
		if roles, ok := need[company]; ok {
			if _, ok := roles[role]; ok {
				roles[role] = true
			}
		}
	}
	for _, r := range recs {
		if r.tier == tierEmployer || titleCutRunes[r.rec.Key.ATS()] == 0 {
			take(r.company, r.role)
		}
	}
	for _, r := range closedRecs {
		if tierOfPosting(r.Key, r.Posting.SourceHost) != tierEmployer && titleCutRunes[r.Key.ATS()] != 0 {
			continue
		}
		if co := looseCompany(r.Posting.Company); need[co] != nil {
			take(co, roleTitle(r.Posting.Title))
		}
	}
	for _, r := range recs {
		if r.tier == tierJobBoard && r.company != "" && isCutTitle(r.rec.Key, r.rec.Posting.Title) {
			r.cutOK = !need[r.company][r.role]
		}
	}
}

// cutTitleLookup is the title the stage finds employer postings by. A title its
// source cut inside a bracket ("... Layout (Senior / Princi") loses the open
// bracket, which looseTitleWords would otherwise keep as words the full
// title drops with its closed bracket; any other title is unchanged.
func cutTitleLookup(k posting.Key, title string) string {
	if !isCutTitle(k, title) {
		return title
	}
	if i := strings.LastIndexAny(title, "([{"); i >= 0 && !strings.ContainsAny(title[i:], ")]}") {
		return title[:i]
	}
	return title
}

// NearDupFullTextMaxBytes bounds the whole text the containment reads. The
// adapters bound a description at 64 KiB; the margin covers a record written
// before that bound, and it stays under textsim.HardMaxBytes.
const NearDupFullTextMaxBytes = 256 << 10

// NearDupContainMinWords is the fewest words a window needs to be looked up
// in the other side's whole text, in either direction: a short excerpt or a
// block of boilerplate sits whole inside many different jobs' texts, so its
// containment says nothing about the job.
const NearDupContainMinWords = 100

// NearDupContainMinShingles is the fewest distinct shingles a window needs to
// be looked up in the other side's whole text, in either direction: textsim.Shingles
// deduplicates 5-word runs into a set, so low-entropy text (such as a repeated
// single word or short phrase) can reach NearDupContainMinWords with only a
// handful of shingles and match unrelated postings at 1.00. A floor of 50
// accepts normal 100-word prose with modest repetition while rejecting
// repeated words and short loops.
const NearDupContainMinShingles = 50

// NearDupContainMinRatio is the least share of the employer's whole text, in
// words, the job board's whole text must have for the board's window to be
// looked up in the employer's text. That direction (an excerpt, or an employer
// prefix the board leaves out) is where a different job can pass: a short
// excerpt is usually a posting's opening, the part employers reuse across
// postings. The other direction, the employer's window inside the board's
// text, has no ratio: the board copy holds the employer's posting plus a
// wrapper however long, and a different job passes only if its own first
// textsim.DefaultMaxBytes are 90 percent this posting's, the bar the window
// rule already sets.
const NearDupContainMinRatio = 0.4

// fullText is the record's whole text shingled (sorted hashes), computed
// once; nil under NearDupMinWords or when the text has fewer distinct shingles
// than a non-repetitive NearDupMinWords text. fullWords is its length in words.
// It reads desc, so text() runs first. It is only called from the decide phase,
// on one goroutine.
func (d *dupRec) fullText() []uint64 {
	if !d.fullDone {
		d.fullDone = true
		ws := textsim.Words(d.desc, NearDupFullTextMaxBytes)
		d.fullWords = len(ws)
		if len(ws) >= NearDupMinWords {
			set := textsim.Shingles(ws, NearDupShingleWords)
			if len(set) >= NearDupMinWords-NearDupShingleWords+1 {
				d.full = make([]uint64, 0, len(set))
				for h := range set {
					d.full = append(d.full, h)
				}
				slices.Sort(d.full)
			}
		}
	}
	return d.full
}

// openingCutoffWords is the number of opening words of an employer description
// treated as potentially reusable company intro for excerpt containment.
func openingCutoffWords(totalWords int) int {
	return min(200, max(NearDupContainMinWords, totalWords/4))
}

// bodyShingles is the sorted distinct 5-word shingles from the non-opening body
// of the record's whole text (past openingCutoffWords), computed lazily once.
func (d *dupRec) bodyShingles() []uint64 {
	if !d.bodyDone {
		d.bodyDone = true
		ws := textsim.Words(d.desc, NearDupFullTextMaxBytes)
		cut := openingCutoffWords(len(ws))
		if len(ws) >= cut+NearDupShingleWords {
			set := textsim.Shingles(ws[cut:], NearDupShingleWords)
			d.body = make([]uint64, 0, len(set))
			for h := range set {
				d.body = append(d.body, h)
			}
			slices.Sort(d.body)
		}
	}
	return d.body
}

// NearDupExcerptBodyShare is the minimum fraction of a below-ratio board
// excerpt's distinct window shingles that must match non-opening body text of
// the employer posting.
const NearDupExcerptBodyShare = 0.50

// NearDupAgencyBodyShare is the minimum fraction of an employer's non-opening
// body shingles that must appear in an unrelated-company board posting's full
// text for an agency containment fold to pass.
const NearDupAgencyBodyShare = 0.70

// agencyContainment is containment for unrelated-company agency matches: in
// addition to containment >= NearDupDuplicate, the employer must have a
// non-opening body and at least NearDupAgencyBodyShare of its body shingles
// must appear in the board posting's full text so short opening templates
// cannot hide distinct openings.
func agencyContainment(board, emp *dupRec) float64 {
	c := containment(board, emp)
	if c < NearDupDuplicate {
		return 0
	}
	empBody := emp.bodyShingles()
	if len(empBody) == 0 {
		return 0
	}
	if sortedShareIn(empBody, board.fullText()) < NearDupAgencyBodyShare {
		return 0
	}
	return c
}

// sortedShareIn returns the fraction of sorted unique needles found in sorted
// unique haystack in linear time.
func sortedShareIn(needles, haystack []uint64) float64 {
	if len(needles) == 0 || len(haystack) == 0 {
		return 0
	}
	hits := 0
	i, j := 0, 0
	for i < len(needles) && j < len(haystack) {
		switch {
		case needles[i] == haystack[j]:
			hits++
			i++
			j++
		case needles[i] < haystack[j]:
			i++
		default:
			j++
		}
	}
	return float64(hits) / float64(len(needles))
}

// containment is the larger share of one side's window shingles found in the
// other side's whole text, for a job board's copy (board) of an employer's
// posting (emp): 1 when the employer's text sits whole inside a board's
// wrapper, or the board's inside the employer's after a prefix. Each direction
// has its own guard: the employer's window counts with NearDupContainMinWords
// words and NearDupContainMinShingles distinct shingles or more; the board's
// window counts with NearDupContainMinWords words, NearDupContainMinShingles
// distinct shingles or more, and a board text of at least
// NearDupContainMinRatio of the employer's, in words. A direction that fails
// its guard reads 0. Both windows must be shingled (text()).
func containment(board, emp *dupRec) float64 {
	c := 0.0
	if emp.words >= NearDupContainMinWords && len(emp.shingle) >= NearDupContainMinShingles {
		c = shareIn(emp.shingle, board.fullText())
	}
	if board.words >= NearDupContainMinWords && len(board.shingle) >= NearDupContainMinShingles {
		fe := emp.fullText()
		board.fullText() // sets board.fullWords
		if emp.fullWords > 0 && float64(board.fullWords) >= NearDupContainMinRatio*float64(emp.fullWords) {
			c = max(c, shareIn(board.shingle, fe))
		}
	}
	return c
}

// crossBoardContainment is containment for two job-board postings: both
// directions require NearDupContainMinWords words and NearDupContainMinShingles
// distinct shingles on the window and at least
// NearDupContainMinRatio of the other side's full word count, since neither
// board is the canonical employer posting. Both windows must be shingled
// (text()).
func crossBoardContainment(a, b *dupRec) float64 {
	c := 0.0
	if a.words >= NearDupContainMinWords && len(a.shingle) >= NearDupContainMinShingles {
		fb := b.fullText()
		a.fullText() // sets a.fullWords
		if b.fullWords > 0 && float64(a.fullWords) >= NearDupContainMinRatio*float64(b.fullWords) {
			c = shareIn(a.shingle, fb)
		}
	}
	if b.words >= NearDupContainMinWords && len(b.shingle) >= NearDupContainMinShingles {
		fa := a.fullText()
		b.fullText() // sets b.fullWords
		if a.fullWords > 0 && float64(b.fullWords) >= NearDupContainMinRatio*float64(a.fullWords) {
			c = max(c, shareIn(b.shingle, fa))
		}
	}
	return c
}

// excerptContainment checks whether a short board excerpt below
// NearDupContainMinRatio is contained in the employer's full text AND covers
// non-opening body text. It requires at least NearDupContainMinWords (100)
// distinct 5-word shingles in the board's window, at least NearDupDuplicate
// containment in the employer's full text, and at least
// NearDupExcerptBodyShare of those shingles in the employer's non-opening body.
// Callers must additionally enforce exact company, exact role, and exact place.
func excerptContainment(board, emp *dupRec) float64 {
	if len(board.shingle) < NearDupContainMinWords {
		return 0
	}
	fe := emp.fullText()
	if len(fe) == 0 {
		return 0
	}
	fullShare := shareIn(board.shingle, fe)
	if fullShare < NearDupDuplicate {
		return 0
	}
	body := emp.bodyShingles()
	if len(body) == 0 || shareIn(board.shingle, body) < NearDupExcerptBodyShare {
		return 0
	}
	return fullShare
}

func shareIn(win textsim.Set, full []uint64) float64 {
	if len(win) < NearDupContainMinShingles || len(full) == 0 {
		return 0
	}
	n := 0
	for h := range win {
		if _, ok := slices.BinarySearch(full, h); ok {
			n++
		}
	}
	return float64(n) / float64(len(win))
}

var (
	// Benign leading tags and marketing prefixes that job boards prepend to an
	// employer's title. Seniority, season, track, and clearance terms are never
	// stripped.
	normLeadBracket     = regexp.MustCompile(`^\s*[(\[{]\s*(?:remote|hybrid|on-?site|onsite|urgent|hiring|now hiring|immediate|immediate hire|immediate need|hot job|featured|w2|full[- ]time)\s*[)\]}]\s*[-–—:|/]?\s*`)
	normLeadSep         = regexp.MustCompile(`^\s*(?:urgent|hiring|now hiring|immediate|immediate hire|immediate need|hot job|featured|new|remote|hybrid|on-?site|onsite|wfh|work from home)\s*[-–—:|/]\s*`)
	normLeadBare        = regexp.MustCompile(`^\s*(?:urgent|now hiring|immediate hire|immediate need|hot job)\s+`)
	normLeadBracketMode = regexp.MustCompile(`^\s*[(\[{]\s*(remote|hybrid|on-?site|onsite)\s*[)\]}]\s*[-–—:|/]?\s*`)
	normLeadSepMode     = regexp.MustCompile(`^\s*(remote|hybrid|on-?site|onsite|wfh|work from home)\s*[-–—:|/]\s*`)
)

const (
	workModeRemote uint8 = 1 << iota
	workModeHybrid
	workModeOnsite
)

func workModeBit(tok string) uint8 {
	switch tok {
	case "remote", "wfh", "work from home":
		return workModeRemote
	case "hybrid":
		return workModeHybrid
	case "onsite", "on-site":
		return workModeOnsite
	default:
		return 0
	}
}

// titleWorkModes extracts the explicit work-mode qualifier bits (remote,
// hybrid, onsite) that normRoleTitle strips from s.
func titleWorkModes(s string) uint8 {
	s = strings.ToLower(strings.TrimSpace(truncateBytes(s, maxLooseTitleBytes)))
	if s == "" {
		return 0
	}
	var modes uint8
	for {
		next := s
		if next[0] == '(' || next[0] == '[' || next[0] == '{' {
			if m := normLeadBracketMode.FindStringSubmatch(next); m != nil {
				modes |= workModeBit(m[1])
			}
			next = normLeadBracket.ReplaceAllString(next, "")
		}
		if strings.ContainsAny(next, "-–—:|/") {
			if m := normLeadSepMode.FindStringSubmatch(next); m != nil {
				modes |= workModeBit(m[1])
			}
			next = normLeadSep.ReplaceAllString(next, "")
		}
		if next != "" && (next[0] == 'u' || next[0] == 'n' || next[0] == 'i' || next[0] == 'h') {
			next = normLeadBare.ReplaceAllString(next, "")
		}
		next = strings.TrimSpace(next)
		if next == s || next == "" {
			break
		}
		s = next
	}
	if strings.ContainsAny(s, "([{") {
		for _, m := range modeBracket.FindAllStringSubmatch(s, -1) {
			modes |= workModeBit(m[1])
		}
		// As in normRoleTitle: the brackets go before the tail is read, so
		// "Engineer - Remote [Hybrid]" also reads the Remote tail.
		s = strings.TrimSpace(modeBracket.ReplaceAllString(s, " "))
	}
	if strings.ContainsAny(s, "-–—|") {
		if m := modeTail.FindStringSubmatch(s + " "); m != nil {
			modes |= workModeBit(m[1])
		}
	}
	return modes
}

// conflictingWorkMode reports whether two titles carry explicit, mutually
// exclusive work-mode qualifiers (e.g. "Onsite: ..." vs "Remote: ..."). If
// either title states no explicit work mode, or they share a mode, it returns
// false so benign normalization is preserved.
func conflictingWorkMode(a, b string) bool {
	return workModesConflict(titleWorkModes(a), titleWorkModes(b))
}

// workModesConflict reports whether two sets of work-mode bits are both
// explicit and share no mode.
func workModesConflict(ma, mb uint8) bool {
	return ma != 0 && mb != 0 && (ma&mb) == 0
}

// normRoleTitle deterministically normalizes a title for job-board-to-employer
// widening: it strips benign board prefixes, work-mode tags, requisition IDs,
// punctuation and conjunctions ("and"), joins common hyphenated tech compounds
// ("full stack" -> "fullstack"), and expands exact-synonym abbreviations
// ("sr" -> "senior", "jr" -> "junior", "mgr" -> "manager", "eng" -> "engineer").
// Seniority levels, seasons, years, tracks, and clearance qualifiers stay strict.
func normRoleTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(truncateBytes(s, maxLooseTitleBytes)))
	if s == "" {
		return ""
	}
	for {
		next := s
		if next[0] == '(' || next[0] == '[' || next[0] == '{' {
			next = normLeadBracket.ReplaceAllString(next, "")
		}
		if strings.ContainsAny(next, "-–—:|/") {
			next = normLeadSep.ReplaceAllString(next, "")
		}
		if next != "" && (next[0] == 'u' || next[0] == 'n' || next[0] == 'i' || next[0] == 'h') {
			next = normLeadBare.ReplaceAllString(next, "")
		}
		next = strings.TrimSpace(next)
		if next == s || next == "" {
			break
		}
		s = next
	}
	if strings.ContainsAny(s, "([{") {
		s = modeBracket.ReplaceAllString(s, " ")
	}
	if strings.ContainsAny(s, "-–—|") {
		s = modeTail.ReplaceAllString(s+" ", " ")
	}
	s = reqID.ReplaceAllString(s, " ")
	ws := textsim.Words(s, maxLooseTitleBytes)
	if len(ws) == 0 {
		return ""
	}
	out := make([]string, 0, len(ws))
	for i := 0; i < len(ws); i++ {
		w := ws[i]
		if w == "and" {
			continue
		}
		if i+1 < len(ws) {
			switch w + " " + ws[i+1] {
			case "full stack":
				out = append(out, "fullstack")
				i++
				continue
			case "back end":
				out = append(out, "backend")
				i++
				continue
			case "front end":
				out = append(out, "frontend")
				i++
				continue
			case "dev ops":
				out = append(out, "devops")
				i++
				continue
			case "e commerce":
				out = append(out, "ecommerce")
				i++
				continue
			case "pre sales":
				out = append(out, "presales")
				i++
				continue
			}
		}
		switch w {
		case "sr":
			out = append(out, "senior")
		case "jr":
			out = append(out, "junior")
		case "mgr":
			out = append(out, "manager")
		case "eng", "engr":
			out = append(out, "engineer")
		case "dev":
			out = append(out, "developer")
		case "sw":
			out = append(out, "software")
		case "swe":
			out = append(out, "software", "engineer")
		case "sre":
			out = append(out, "site", "reliability", "engineer")
		default:
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

const (
	// nearDupAgencyFingerprints is the number of deterministic smallest 5-word
	// shingle hashes indexed per employer posting in the text-first staffing
	// index.
	nearDupAgencyFingerprints = 8
	// nearDupAgencyQueryFingerprints is the number of deterministic smallest
	// 5-word shingle hashes probed per job-board posting in agencyMatches.
	nearDupAgencyQueryFingerprints = 16
	// nearDupAgencyMaxBucket bounds fan-out per shingle bucket in a
	// (role, country) partition: a shingle shared by more employer postings
	// than this is boilerplate and dropped from the index.
	nearDupAgencyMaxBucket = 16
	// nearDupAgencyMaxCandidates bounds the employer candidates returned per
	// job-board posting from the text-first staffing index.
	nearDupAgencyMaxCandidates = 16
)

const (
	agencyFNVOffset = 14695981039346656037
	agencyFNVPrime  = 1099511628211
)

// streamBottomKShingles extracts up to k deterministic smallest distinct
// 5-word FNV-1a shingle hashes from desc (up to maxBytes after SourceText)
// without allocating a word slice or shingle map. It returns nil if the text
// has fewer than NearDupMinWords words or fewer than k distinct shingles
// (blocking repetitive single-token stubs).
// agencyQueryFingerprints returns the agency query's fingerprints over the
// first maxBytes of desc: the bottom nearDupAgencyQueryFingerprints shingles
// of the first textsim.DefaultMaxBytes window, and, when maxBytes reaches past
// it, the bottom-K of each further window too (at most
// maxBytes/textsim.DefaultMaxBytes+1 windows, so at most that many times K
// fingerprints). A global bottom-K over a long text would let a large varied
// wrapper supply every fingerprint and hide a short embedded posting.
func agencyQueryFingerprints(desc string, maxBytes int) []uint64 {
	if maxBytes <= textsim.DefaultMaxBytes {
		var fpBuf [nearDupAgencyQueryFingerprints]uint64
		return slices.Clone(streamBottomKShingles(desc, maxBytes, nearDupAgencyQueryFingerprints, fpBuf[:0]))
	}
	if maxBytes > textsim.HardMaxBytes {
		maxBytes = textsim.HardMaxBytes
	}
	s := srcutil.SourceText(desc)
	if len(s) > maxBytes {
		for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
			maxBytes--
		}
		s = s[:maxBytes]
	}
	var out []uint64
	seen := map[uint64]bool{}
	var fpBuf [nearDupAgencyQueryFingerprints]uint64
	for start := 0; start < len(s); {
		end := min(start+textsim.DefaultMaxBytes, len(s))
		// Cut at a space so a window boundary does not split a word.
		if end < len(s) {
			if sp := strings.LastIndexByte(s[start:end], ' '); sp > 0 {
				end = start + sp
			}
		}
		for _, h := range bottomKShingles(s[start:end], nearDupAgencyQueryFingerprints, fpBuf[:0]) {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
		start = end
	}
	return out
}

func streamBottomKShingles(desc string, maxBytes, k int, buf []uint64) []uint64 {
	s := srcutil.SourceText(desc)
	if maxBytes <= 0 || s == "" || k <= 0 {
		return nil
	}
	if maxBytes > textsim.HardMaxBytes {
		maxBytes = textsim.HardMaxBytes
	}
	if len(s) > maxBytes {
		for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
			maxBytes--
		}
		s = s[:maxBytes]
	}
	return bottomKShingles(s, k, buf)
}

// bottomKShingles returns the k smallest distinct 5-word shingle hashes of s,
// which is source text already (no SourceText, no byte cap).
func bottomKShingles(s string, k int, buf []uint64) []uint64 {
	if s == "" || k <= 0 {
		return nil
	}
	out := buf[:0]
	var maxVal uint64
	maxIdx := -1

	// Ring buffer of the last NearDupShingleWords (5) lowercased word hashes.
	var ring [NearDupShingleWords]uint64
	words := 0
	var utfBuf [utf8.UTFMax]byte

	addHash := func(h uint64) {
		for _, prev := range out {
			if prev == h {
				return
			}
		}
		if len(out) < k {
			out = append(out, h)
			if maxIdx < 0 || h > maxVal {
				maxVal = h
				maxIdx = len(out) - 1
			}
			return
		}
		if h < maxVal {
			out[maxIdx] = h
			maxVal = out[0]
			maxIdx = 0
			for idx := 1; idx < len(out); idx++ {
				if out[idx] > maxVal {
					maxVal = out[idx]
					maxIdx = idx
				}
			}
		}
	}

	i := 0
	n := len(s)
	for i < n {
		// Skip non-word runes.
		for i < n {
			c := s[i]
			if c < utf8.RuneSelf {
				if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
					break
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				break
			}
			i += sz
		}
		if i >= n {
			break
		}
		wh := uint64(agencyFNVOffset)
		for i < n {
			c := s[i]
			if c < utf8.RuneSelf {
				if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
					wh = (wh ^ uint64(c)) * agencyFNVPrime
					i++
					continue
				}
				if c >= 'A' && c <= 'Z' {
					wh = (wh ^ uint64(c+'a'-'A')) * agencyFNVPrime
					i++
					continue
				}
				break
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				lr := unicode.ToLower(r)
				m := utf8.EncodeRune(utfBuf[:], lr)
				for j := range m {
					wh = (wh ^ uint64(utfBuf[j])) * agencyFNVPrime
				}
				i += sz
				continue
			}
			break
		}
		ring[words%NearDupShingleWords] = wh
		words++
		if words >= NearDupShingleWords {
			h := uint64(agencyFNVOffset)
			base := words - NearDupShingleWords
			for w := range NearDupShingleWords {
				h = (h ^ ring[(base+w)%NearDupShingleWords]) * agencyFNVPrime
			}
			addHash(h)
		}
	}
	if words < NearDupMinWords || len(out) < min(k, NearDupMinWords-NearDupShingleWords+1) {
		return nil
	}
	return out
}

type agencyPartKey struct {
	role, country string
}

type agencyCompanyEntry struct {
	company   string
	words     []string
	anchorIdx int
}

type agencyPart struct {
	buckets map[uint64][]int
	wide    map[uint64]bool
	// Bounded employer-identity fallback maps for evidenced reposts whose
	// opening shingles were dropped as cross-employer template text.
	byATS           map[atsBoard][]int
	byCompany       map[string][]int
	byCompanyAnchor map[uint64][]agencyCompanyEntry
	byReq           map[string][]int
}

func appendAgencyBucket[K comparable](m map[K][]int, key K, j int) {
	if bs := m[key]; len(bs) < nearDupAgencyMaxBucket {
		m[key] = append(bs, j)
	}
}

// agencyIndex is a bounded, lazy text-first inverted index of rare 5-word
// shingles over employer postings, partitioned by (roleTitle, country).
// Partitions are built on demand per role using zero-allocation streaming
// bottom-K fingerprinting so non-matching postings are never full-shingled.
type agencyIndex struct {
	empByRole map[string][]int
	built     map[string]bool
	parts     map[agencyPartKey]*agencyPart
}

func newAgencyIndex(recs []*dupRec) *agencyIndex {
	boardRoles := map[string]bool{}
	for _, r := range recs {
		if r.tier == tierJobBoard && r.subj != notSubject && r.role != "" {
			boardRoles[r.role] = true
		}
	}
	empByRole := map[string][]int{}
	if len(boardRoles) > 0 {
		for i, r := range recs {
			if r.tier == tierEmployer && r.role != "" && boardRoles[r.role] {
				empByRole[r.role] = append(empByRole[r.role], i)
			}
		}
	}
	return &agencyIndex{
		empByRole: empByRole,
		built:     map[string]bool{},
		parts:     map[agencyPartKey]*agencyPart{},
	}
}

// ensureRole builds all (role, country) partitions for role if not already
// built. stop is checked between employer postings so building respects the
// stage deadline; if stop returns true, nothing is cached for role and false is
// returned.
func (ix *agencyIndex) ensureRole(role string, recs []*dupRec, stop func() bool) bool {
	if ix.built[role] {
		return true
	}
	emps := ix.empByRole[role]
	if len(emps) == 0 {
		ix.built[role] = true
		return true
	}
	localParts := map[agencyPartKey]*agencyPart{}
	var fpBuf [nearDupAgencyFingerprints]uint64
	for _, j := range emps {
		if stop != nil && stop() {
			return false
		}
		b := recs[j]
		pl := b.place()
		if pl.side.unknownCountry {
			continue
		}
		fps := streamBottomKShingles(b.rec.Posting.Description, textsim.DefaultMaxBytes, nearDupAgencyFingerprints, fpBuf[:0])
		if len(fps) == 0 {
			continue
		}
		atsBoards := employerATSBoards(b)
		coWords, coAnchorIdx, distinctiveCo := distinctiveEmployerAnchor(b.company)
		if stop != nil && stop() {
			return false
		}
		reqs := agencyRequisitionIDs(b)
		cs := pl.side.countries
		if pl.side.nothing() {
			cs = []string{""}
		}
		for _, c := range cs {
			pk := agencyPartKey{role: role, country: c}
			part := localParts[pk]
			if part == nil {
				part = &agencyPart{buckets: map[uint64][]int{}, wide: map[uint64]bool{}}
				localParts[pk] = part
			}
			for _, h := range fps {
				if part.wide[h] {
					continue
				}
				bs := part.buckets[h]
				// A shingle shared by more than one distinct employer company in
				// a (role, country) partition is cross-employer template text and
				// cannot trigger terminal agency folding, even below the bucket cap.
				if len(bs) > 0 && (b.company == "" || recs[bs[0]].company != b.company) {
					part.wide[h] = true
					delete(part.buckets, h)
					continue
				}
				if len(bs) >= nearDupAgencyMaxBucket {
					part.wide[h] = true
					delete(part.buckets, h)
					continue
				}
				part.buckets[h] = append(bs, j)
			}
			if len(atsBoards) > 0 {
				if part.byATS == nil {
					part.byATS = map[atsBoard][]int{}
				}
				for _, ab := range atsBoards {
					appendAgencyBucket(part.byATS, ab, j)
				}
			}
			if distinctiveCo {
				if part.byCompany == nil {
					part.byCompany = map[string][]int{}
					part.byCompanyAnchor = map[uint64][]agencyCompanyEntry{}
				}
				if _, exists := part.byCompany[b.company]; !exists {
					anchorHash := agencyWordHash(coWords[coAnchorIdx])
					part.byCompanyAnchor[anchorHash] = append(part.byCompanyAnchor[anchorHash], agencyCompanyEntry{
						company:   b.company,
						words:     coWords,
						anchorIdx: coAnchorIdx,
					})
				}
				appendAgencyBucket(part.byCompany, b.company, j)
			}
			if len(reqs) > 0 {
				if part.byReq == nil {
					part.byReq = map[string][]int{}
				}
				for _, req := range reqs {
					appendAgencyBucket(part.byReq, req, j)
				}
			}
		}
	}
	for pk, part := range localParts {
		ix.parts[pk] = part
	}
	ix.built[role] = true
	return true
}

func (ix *agencyIndex) matchingParts(role string, pl *placeParse) []*agencyPart {
	var countries []string
	if pl.side.nothing() {
		countries = []string{""}
	} else {
		countries = append(countries, pl.side.countries...)
		countries = append(countries, "")
	}
	var parts []*agencyPart
	for _, c := range countries {
		if part := ix.parts[agencyPartKey{role: role, country: c}]; part != nil {
			parts = append(parts, part)
		}
	}
	return parts
}

// agencyMatches finds bounded employer candidates ranked before job-board
// posting a with identical roleTitle, compatible country partition, and
// unrelated company name via shared rare 5-word shingles extracted from the
// first maxBytes of a's description. Past the first textsim.DefaultMaxBytes
// window, fingerprints are sampled from every window (agencyQueryFingerprints),
// so a long varied wrapper cannot supply all of them. Candidates in skip (ones
// a caller already scored), same- or related-company postings, and
// conflicting-location postings are left out before the
// nearDupAgencyMaxCandidates cap. When more candidates remain than the cap
// and prefer is set, the ones prefer accepts (positive repost evidence) take
// the slots first, so candidates that only share a's preamble cannot crowd
// out an evidenced employer; the rest of the cap still goes to evidence-less
// candidates, in hit order, for candidate annotations. The evidence pass can
// read up to NearDupFullTextMaxBytes of a candidate's text per prefer call, so
// it asks stop (nil: never) before each call; ok is false when stop ended it,
// and the caller cuts the comparison as at its own deadline.
func agencyMatches(a *dupRec, i int, recs []*dupRec, ix *agencyIndex, maxBytes int, skip map[int]bool, prefer func(*dupRec) bool, stop func() bool) (out []dupMatch, ok bool) {
	if a.tier != tierJobBoard || a.role == "" {
		return nil, true
	}
	pl := a.place()
	if pl.side.unknownCountry {
		return nil, true
	}
	parts := ix.matchingParts(a.role, pl)
	if len(parts) == 0 {
		return nil, true
	}
	fps := agencyQueryFingerprints(a.rec.Posting.Description, maxBytes)
	if len(fps) == 0 {
		return nil, true
	}
	var hits map[int]int
	for _, h := range fps {
		for _, part := range parts {
			for _, j := range part.buckets[h] {
				if j >= i || recs[j].rec.Key == a.rec.Key || skip[j] {
					continue
				}
				if hits == nil {
					hits = map[int]int{}
				}
				hits[j]++
			}
		}
	}
	if len(hits) == 0 {
		return nil, true
	}
	type candHit struct {
		j, n int
	}
	list := make([]candHit, 0, len(hits))
	for j, n := range hits {
		// Once per candidate, not per shared shingle.
		b := recs[j]
		if a.company != "" && (b.company == a.company || relatedCompany(a.company, b.company)) {
			continue
		}
		if placeFitOf(pl, b.place()) == placeConflict {
			continue
		}
		list = append(list, candHit{j: j, n: n})
	}
	if len(list) == 0 {
		return nil, true
	}
	slices.SortFunc(list, func(x, y candHit) int {
		return cmp.Or(cmp.Compare(y.n, x.n), cmp.Compare(x.j, y.j))
	})
	if len(list) > nearDupAgencyMaxCandidates && prefer != nil {
		// Stable partition: evidenced candidates first, each group in hit
		// order. list is bounded by the query fingerprints times
		// nearDupAgencyMaxBucket, so prefer runs a bounded number of times,
		// and stop is asked before each.
		evidenced := make([]candHit, 0, len(list))
		var rest []candHit
		for _, ch := range list {
			if stop != nil && stop() {
				return nil, false
			}
			if prefer(recs[ch.j]) {
				evidenced = append(evidenced, ch)
			} else {
				rest = append(rest, ch)
			}
		}
		list = append(evidenced, rest...)
	}
	if len(list) > nearDupAgencyMaxCandidates {
		list = list[:nearDupAgencyMaxCandidates]
	}
	out = make([]dupMatch, len(list))
	for k, ch := range list {
		out[k] = dupMatch{j: ch.j}
	}
	return out, true
}

// agencyIdentityMatches is the bounded employer-identity fallback lookup used
// when the single-employer shingle passes find no duplicate. It retrieves
// employer candidates strictly via explicit employer-identifying signals:
// ATS board tokens (byATS), non-generic requisition IDs (byReq), and
// non-generic employer name mentions (byCompany). Staffing brand names alone
// never produce candidates here. Same-company, related-company, skip, and
// placeConflict candidates are filtered out before capping at
// nearDupAgencyMaxCandidates. stop is checked before full-text extraction and
// before every mentionsEmployerWords check; ok is false when stop ended it.
func agencyIdentityMatches(a *dupRec, i int, recs []*dupRec, ix *agencyIndex, skip map[int]bool, ev *agencyEvidenceCheck, stop func() bool) (out []dupMatch, ok bool) {
	if a.tier != tierJobBoard || a.role == "" {
		return nil, true
	}
	pl := a.place()
	if pl.side.unknownCountry {
		return nil, true
	}
	parts := ix.matchingParts(a.role, pl)
	if len(parts) == 0 {
		return nil, true
	}
	if stop != nil && stop() {
		return nil, false
	}
	if ev == nil {
		ev = newAgencyEvidenceCheck(a)
	}
	var hits map[int]int
	addBucket := func(bs []int) {
		for _, j := range bs {
			if j >= i || recs[j].rec.Key == a.rec.Key || skip[j] {
				continue
			}
			if hits == nil {
				hits = map[int]int{}
			}
			hits[j]++
		}
	}

	hasATS, hasReq, hasCompany := false, false, false
	for _, part := range parts {
		if len(part.byATS) > 0 {
			hasATS = true
		}
		if len(part.byReq) > 0 {
			hasReq = true
		}
		if len(part.byCompany) > 0 {
			hasCompany = true
		}
	}

	if hasATS {
		for _, ab := range ev.atsBoards() {
			for _, part := range parts {
				addBucket(part.byATS[ab])
			}
		}
	}

	if hasReq {
		if stop != nil && stop() {
			return nil, false
		}
		for _, req := range ev.reqIDs() {
			for _, part := range parts {
				addBucket(part.byReq[req])
			}
		}
	}

	if hasCompany {
		if stop != nil && stop() {
			return nil, false
		}
		var matched map[string]bool
		scanText := func(s string, maxBytes int, isTitle bool) bool {
			var hay []string
			return scanAgencyWords(s, maxBytes, stop, func(pos int, wh uint64, runes int) bool {
				if runes < relatedPrefixRunes {
					return true
				}
				for _, part := range parts {
					entries := part.byCompanyAnchor[wh]
					if len(entries) == 0 {
						continue
					}
					for _, e := range entries {
						if matched[e.company] {
							continue
						}
						if a.company != "" && (e.company == a.company || relatedCompany(a.company, e.company)) {
							continue
						}
						if stop != nil && stop() {
							return false
						}
						if hay == nil {
							titleWords, descWords := ev.words()
							if isTitle {
								hay = titleWords
							} else {
								hay = descWords
							}
						}
						start := pos - e.anchorIdx
						if start < 0 || start+len(e.words) > len(hay) {
							continue
						}
						if slices.Equal(hay[start:start+len(e.words)], e.words) {
							if matched == nil {
								matched = map[string]bool{}
							}
							matched[e.company] = true
							for _, p := range parts {
								addBucket(p.byCompany[e.company])
							}
						}
					}
				}
				return true
			})
		}
		if !scanText(a.rec.Posting.Title, maxLooseTitleBytes, true) || !scanText(a.sourceDesc(), NearDupFullTextMaxBytes, false) {
			return nil, false
		}
	}

	if len(hits) == 0 {
		return nil, true
	}
	type candHit struct {
		j, n int
	}
	list := make([]candHit, 0, len(hits))
	for j, n := range hits {
		b := recs[j]
		if a.company != "" && (b.company == a.company || relatedCompany(a.company, b.company)) {
			continue
		}
		if placeFitOf(pl, b.place()) == placeConflict {
			continue
		}
		list = append(list, candHit{j: j, n: n})
	}
	if len(list) == 0 {
		return nil, true
	}
	slices.SortFunc(list, func(x, y candHit) int {
		return cmp.Or(cmp.Compare(y.n, x.n), cmp.Compare(x.j, y.j))
	})
	if len(list) > nearDupAgencyMaxCandidates {
		list = list[:nearDupAgencyMaxCandidates]
	}
	out = make([]dupMatch, len(list))
	for k, ch := range list {
		out[k] = dupMatch{j: ch.j}
	}
	return out, true
}

// staffingBrands are well-known staffing/recruiting agency names (in
// looseCompany form) that do not always include "staffing" or "recruiting".
var staffingBrands = map[string]bool{
	"actalent": true, "adecco": true, "aerotek": true, "akkodis": true,
	"allegis": true, "apex systems": true, "aquent": true, "aston carter": true,
	"beacon hill": true, "brooksource": true, "collabera": true, "cybercoders": true,
	"dexian": true, "disys": true, "eliassen": true, "experis": true,
	"harvey nash": true, "hays": true, "heidrick": true, "insight global": true,
	"jefferson frank": true, "jobot": true, "judge group": true, "kelly": true,
	"kforce": true, "korn ferry": true, "lhh": true, "manpower": true,
	"manpowergroup": true, "mason frank": true, "mastech": true, "michael page": true,
	"modis": true, "mondo": true, "nigel frank": true, "randstad": true,
	"robert half": true, "russell reynolds": true, "signature consultants": true,
	"spencer stuart": true, "spherion": true, "teksystems": true, "vaco": true,
	"yoh": true,
}

// staffingTokens are single words in a looseCompany name that strongly
// indicate a staffing or recruiting agency.
var staffingTokens = map[string]bool{
	"workforce": true, "manpower": true, "personnel": true,
}

// staffingPhrases are two-word phrases in a looseCompany name that indicate a
// staffing, recruiting, or executive search firm.
var staffingPhrases = map[string]bool{
	"employment agency": true, "employment group": true, "employment services": true, "employment solutions": true,
	"executive search": true, "human capital": true,
	"placement agency": true, "placement group": true, "placement partners": true, "placement services": true,
	"search group": true, "search partners": true,
	"talent acquisition": true, "talent advisors": true, "talent agency": true, "talent consulting": true,
	"talent group": true, "talent network": true, "talent partners": true, "talent search": true,
	"talent services": true, "talent solutions": true,
	"technical search": true,
}

// isStaffingCompany reports whether a looseCompany name carries a recognized
// staffing or recruiting agency indicator.
func isStaffingCompany(company string) bool {
	if company == "" {
		return false
	}
	if staffingBrands[company] {
		return true
	}
	ws := strings.Fields(company)
	for _, w := range ws {
		if staffingTokens[w] || strings.Contains(w, "staffing") || strings.Contains(w, "recruit") || strings.Contains(w, "headhunt") {
			return true
		}
	}
	for i := 0; i+1 < len(ws); i++ {
		if staffingPhrases[ws[i]+" "+ws[i+1]] {
			return true
		}
	}
	for brand := range staffingBrands {
		if strings.Contains(brand, " ") && strings.Contains(" "+company+" ", " "+brand+" ") {
			return true
		}
	}
	return false
}

// genericEmployerNames are common English or job-description words (>= 4
// runes) that must not by themselves count as positive employer-mention
// evidence in an unrelated job-board posting.
var genericEmployerNames = map[string]bool{
	"agency": true, "american": true, "analytics": true, "base": true, "bench": true,
	"block": true, "build": true, "capital": true, "career": true, "careers": true,
	"check": true, "clear": true, "cloud": true, "code": true, "company": true,
	"core": true, "craft": true, "data": true, "design": true, "digital": true,
	"direct": true, "drive": true, "energy": true, "enterprise": true, "fast": true,
	"finance": true, "first": true, "flow": true, "focus": true, "force": true,
	"front": true, "future": true, "general": true, "global": true, "great": true,
	"grid": true, "group": true, "growth": true, "guide": true, "health": true,
	"human": true, "ideas": true, "impact": true, "index": true, "inner": true,
	"input": true, "layer": true, "learning": true, "level": true, "light": true,
	"linear": true, "link": true, "local": true, "logic": true, "market": true,
	"match": true, "media": true, "meta": true, "mobile": true, "model": true,
	"modern": true, "money": true, "national": true, "network": true, "networks": true,
	"next": true, "north": true, "notion": true, "online": true, "open": true,
	"order": true, "other": true, "owner": true, "paper": true, "partners": true,
	"parts": true, "path": true, "peace": true, "peak": true, "people": true,
	"place": true, "plain": true, "plant": true, "platform": true, "plus": true,
	"point": true, "power": true, "press": true, "price": true, "prime": true,
	"print": true, "private": true, "proof": true, "public": true, "pulse": true,
	"quest": true, "quick": true, "range": true, "rapid": true, "ratio": true,
	"reach": true, "ready": true, "real": true, "research": true, "right": true,
	"round": true, "route": true, "safe": true, "scale": true, "security": true,
	"sense": true, "serve": true, "services": true, "shape": true, "share": true,
	"shift": true, "short": true, "sight": true, "simple": true, "skill": true,
	"smart": true, "social": true, "software": true, "solid": true, "solutions": true,
	"source": true, "south": true, "space": true, "spark": true, "speed": true,
	"spring": true, "square": true, "stack": true, "stage": true, "stand": true,
	"standard": true, "star": true, "start": true, "state": true, "store": true,
	"story": true, "studio": true, "studios": true, "style": true, "super": true,
	"swift": true, "systems": true, "table": true, "talent": true, "target": true,
	"team": true, "tech": true, "terms": true, "think": true, "title": true,
	"today": true, "tools": true, "total": true, "touch": true, "track": true,
	"trade": true, "train": true, "trend": true, "true": true, "trust": true,
	"union": true, "united": true, "unity": true, "upper": true, "urban": true,
	"value": true, "vault": true, "ventures": true, "video": true, "views": true,
	"vision": true, "vital": true, "voice": true, "watch": true, "water": true,
	"wave": true, "whole": true, "wise": true, "work": true, "world": true,
	"worth": true, "write": true, "yield": true, "young": true, "zoom": true,
}

// agencyWordHash computes the 64-bit FNV-1a hash of an already-lowercased word
// matching the per-word hashing in bottomKShingles and scanAgencyWords.
func agencyWordHash(w string) uint64 {
	h := uint64(agencyFNVOffset)
	for i := 0; i < len(w); i++ {
		h = (h ^ uint64(w[i])) * agencyFNVPrime
	}
	return h
}

// scanAgencyWords streams lowercased letter/digit words from s (up to maxBytes,
// matching textsim.Words) without allocating a word slice, calling fn with each
// word's 0-based index, 64-bit FNV-1a hash, and rune count. Returns false if
// stop fires or fn returns false.
func scanAgencyWords(s string, maxBytes int, stop func() bool, fn func(pos int, wh uint64, runes int) bool) bool {
	if maxBytes <= 0 || s == "" {
		return true
	}
	maxBytes = min(maxBytes, textsim.HardMaxBytes)
	if len(s) > maxBytes {
		for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
			maxBytes--
		}
		s = s[:maxBytes]
	}
	var utfBuf [utf8.UTFMax]byte
	i, n, pos := 0, len(s), 0
	for i < n {
		if pos&31 == 0 && stop != nil && stop() {
			return false
		}
		for i < n {
			c := s[i]
			if c < utf8.RuneSelf {
				if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
					break
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				break
			}
			i += sz
		}
		if i >= n {
			break
		}
		wh := uint64(agencyFNVOffset)
		runes := 0
		for i < n {
			c := s[i]
			if c < utf8.RuneSelf {
				if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
					wh = (wh ^ uint64(c)) * agencyFNVPrime
					runes++
					i++
					continue
				}
				if c >= 'A' && c <= 'Z' {
					wh = (wh ^ uint64(c+'a'-'A')) * agencyFNVPrime
					runes++
					i++
					continue
				}
				break
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				lr := unicode.ToLower(r)
				m := utf8.EncodeRune(utfBuf[:], lr)
				for j := range m {
					wh = (wh ^ uint64(utfBuf[j])) * agencyFNVPrime
				}
				runes++
				i += sz
				continue
			}
			break
		}
		if !fn(pos, wh, runes) {
			return false
		}
		pos++
	}
	return true
}

// distinctiveEmployerAnchor splits empCompany (in looseCompany form) into
// words and picks its longest distinctive word (length >= relatedPrefixRunes
// and not in genericEmployerNames, breaking ties by earliest position) as an
// anchor for O(words) mention lookup. It returns ok=false for empty, short,
// or all-generic employer names.
func distinctiveEmployerAnchor(empCompany string) (words []string, anchorIdx int, ok bool) {
	if empCompany == "" {
		return nil, 0, false
	}
	needle := strings.Fields(empCompany)
	bestIdx, bestLen := -1, 0
	for idx, w := range needle {
		n := utf8.RuneCountInString(w)
		if n >= relatedPrefixRunes && !genericEmployerNames[w] && n > bestLen {
			bestIdx = idx
			bestLen = n
		}
	}
	if bestIdx < 0 {
		return nil, 0, false
	}
	return needle, bestIdx, true
}

// isDistinctiveEmployerName reports whether empCompany (in looseCompany form)
// is specific enough to serve as employer-mention evidence or a byCompany
// fallback key, excluding empty, short, and all-generic employer names.
func isDistinctiveEmployerName(empCompany string) bool {
	_, _, ok := distinctiveEmployerAnchor(empCompany)
	return ok
}

// mentionsEmployerWords reports whether empCompany (in looseCompany form)
// appears as a contiguous word sequence in hay, guarded against short or
// generic employer names so common words do not create false agency evidence.
func mentionsEmployerWords(hay []string, empCompany string) bool {
	if !isDistinctiveEmployerName(empCompany) || len(hay) == 0 {
		return false
	}
	needle := strings.Fields(empCompany)
	if len(needle) > len(hay) {
		return false
	}
	first := needle[0]
	limit := len(hay) - len(needle)
	for i := 0; i <= limit; i++ {
		if hay[i] == first && slices.Equal(hay[i:i+len(needle)], needle) {
			return true
		}
	}
	return false
}

type atsBoard struct {
	ats   posting.ATS
	token string
}

// agencyEvidenceCheck lazily evaluates deterministic repost evidence for a
// job-board posting a against candidate employer postings that already passed
// the text, role, and place gates. Terminal agency folding is allowed only
// when at least one positive signal holds:
//
//  1. a's company name matches a curated staffing/recruiting agency indicator
//     (and agencyPart already ensured every matched shingle belongs to a
//     single employer company in the (role, country) partition);
//  2. a's ApplyURL or URL targets the matched employer's ATS host and board
//     token;
//  3. a's title or description explicitly cites the matched employer company
//     name, or a and b share a non-generic requisition identifier.
type agencyEvidenceCheck struct {
	a          *dupRec
	staffing   bool
	staffReady bool
	boards     []atsBoard
	boardReady bool
	titleWords []string
	descWords  []string
	wordsReady bool
	reqs       []string
	reqsReady  bool
}

func newAgencyEvidenceCheck(a *dupRec) *agencyEvidenceCheck {
	return &agencyEvidenceCheck{a: a}
}

func (e *agencyEvidenceCheck) atsBoards() []atsBoard {
	if !e.boardReady {
		for _, raw := range []string{e.a.rec.Posting.ApplyURL, e.a.rec.Posting.URL} {
			if ab, ok := atsBoardFromURL(raw); ok && !slices.Contains(e.boards, ab) {
				e.boards = append(e.boards, ab)
			}
		}
		e.boardReady = true
	}
	return e.boards
}

func (e *agencyEvidenceCheck) words() ([]string, []string) {
	if !e.wordsReady {
		e.titleWords = textsim.Words(e.a.rec.Posting.Title, maxLooseTitleBytes)
		e.descWords = textsim.Words(e.a.sourceDesc(), NearDupFullTextMaxBytes)
		e.wordsReady = true
	}
	return e.titleWords, e.descWords
}

func (e *agencyEvidenceCheck) reqIDs() []string {
	if !e.reqsReady {
		e.reqs = agencyRequisitionIDs(e.a)
		e.reqsReady = true
	}
	return e.reqs
}

func (e *agencyEvidenceCheck) matches(b *dupRec) bool {
	if !e.staffReady {
		e.staffing = isStaffingCompany(e.a.company)
		e.staffReady = true
	}
	if e.staffing {
		return true
	}
	if e.matchesEmployerATS(b) {
		return true
	}
	titleWords, descWords := e.words()
	if mentionsEmployerWords(titleWords, b.company) || mentionsEmployerWords(descWords, b.company) {
		return true
	}
	reqs := e.reqIDs()
	if len(reqs) > 0 && sharesRequisition(reqs, agencyRequisitionIDs(b)) {
		return true
	}
	return false
}

func (e *agencyEvidenceCheck) matchesEmployerATS(b *dupRec) bool {
	boards := e.atsBoards()
	if len(boards) == 0 {
		return false
	}
	if ab, ok := atsBoardFromKey(b.rec.Key); ok && slices.Contains(boards, ab) {
		return true
	}
	for _, raw := range []string{b.rec.Posting.ApplyURL, b.rec.Posting.URL} {
		if ab, ok := atsBoardFromURL(raw); ok && slices.Contains(boards, ab) {
			return true
		}
	}
	return false
}

func employerATSBoards(b *dupRec) []atsBoard {
	var out []atsBoard
	if ab, ok := atsBoardFromKey(b.rec.Key); ok {
		out = append(out, ab)
	}
	for _, raw := range []string{b.rec.Posting.ApplyURL, b.rec.Posting.URL} {
		if ab, ok := atsBoardFromURL(raw); ok && !slices.Contains(out, ab) {
			out = append(out, ab)
		}
	}
	return out
}

func atsBoardFromKey(k posting.Key) (atsBoard, bool) {
	ats := k.ATS()
	if ats == "" || ats == posting.Page || ats == posting.Other || ats == posting.Feed {
		return atsBoard{}, false
	}
	parts := strings.Split(string(k), ":")
	if len(parts) < 3 || parts[1] == "" {
		return atsBoard{}, false
	}
	if ats == posting.Workday {
		// wd:{tenant}:{site}:{id}: a Workday board is the tenant and site.
		if len(parts) < 4 || parts[2] == "" {
			return atsBoard{}, false
		}
		return atsBoard{ats: ats, token: strings.ToLower(parts[1] + "/" + parts[2])}, true
	}
	return atsBoard{ats: ats, token: strings.ToLower(parts[1])}, true
}

// atsBoardFromURL extracts the ATS system and board token targeted by raw, if
// raw is a recognized employer ATS URL.
func atsBoardFromURL(raw string) (atsBoard, bool) {
	if raw == "" {
		return atsBoard{}, false
	}
	norm, err := joburl.Normalize(raw)
	if err != nil {
		return atsBoard{}, false
	}
	rest, _, _ := strings.Cut(norm, "?")
	_, afterScheme, ok := strings.Cut(rest, "://")
	if !ok {
		return atsBoard{}, false
	}
	hostPort, p, _ := strings.Cut(afterScheme, "/")
	host, _, _ := strings.Cut(hostPort, ":")
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			segs = append(segs, strings.ToLower(s))
		}
	}
	firstSeg := ""
	if len(segs) > 0 {
		firstSeg = segs[0]
	}
	switch host {
	case "boards.greenhouse.io", "boards.eu.greenhouse.io":
		if firstSeg != "" && firstSeg != "embed" {
			return atsBoard{ats: posting.Greenhouse, token: firstSeg}, true
		}
	case "jobs.lever.co", "jobs.eu.lever.co":
		if firstSeg != "" {
			return atsBoard{ats: posting.Lever, token: firstSeg}, true
		}
	case "jobs.ashbyhq.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.Ashby, token: firstSeg}, true
		}
	case "jobs.smartrecruiters.com", "careers.smartrecruiters.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.SmartRecruiters, token: firstSeg}, true
		}
	case "apply.workable.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.Workable, token: firstSeg}, true
		}
	case "jobs.gem.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.Gem, token: firstSeg}, true
		}
	case "ats.rippling.com":
		if firstSeg != "" {
			if len(segs) > 1 && len(firstSeg) == 5 && firstSeg[2] == '-' {
				return atsBoard{ats: posting.Rippling, token: segs[1]}, true
			}
			return atsBoard{ats: posting.Rippling, token: firstSeg}, true
		}
	case "jobs.jobvite.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.Jobvite, token: firstSeg}, true
		}
	case "www.careers-page.com", "careers-page.com":
		if firstSeg != "" {
			return atsBoard{ats: posting.Manatal, token: firstSeg}, true
		}
	}
	// A Workday board is tenant/site (the config token), so both routes name
	// the site too: {tenant}.wdN.myworkdayjobs.com/[xx-xx/]{site}/... and
	// wdN.myworkdaysite.com/[xx-xx/]recruiting/{tenant}/{site}/... A route
	// that names no site is no board evidence.
	if shared := sources.WorkdaySiteHost(host); shared || strings.HasSuffix(host, ".myworkdayjobs.com") {
		wd := segs
		if len(wd) > 0 && workdayLocaleSeg.MatchString(wd[0]) {
			wd = wd[1:]
		}
		tenant, site := "", ""
		if shared {
			if len(wd) >= 3 && wd[0] == "recruiting" {
				tenant, site = wd[1], wd[2]
			}
		} else if len(wd) >= 1 {
			tenant, _, _ = strings.Cut(host, ".")
			site = wd[0]
		}
		if tenant == "" || site == "" {
			return atsBoard{}, false
		}
		return atsBoard{ats: posting.Workday, token: tenant + "/" + site}, true
	}
	for _, sd := range []struct {
		suffix string
		ats    posting.ATS
	}{
		{".recruitee.com", posting.Recruitee},
		{".pinpointhq.com", posting.Pinpoint},
		{".bamboohr.com", posting.BambooHR},
		{".jobs.personio.de", posting.Personio},
		{".jobs.personio.com", posting.Personio},
		{".breezy.hr", posting.Breezy},
		{".teamtailor.com", posting.Teamtailor},
		{".hirehive.com", posting.HireHive},
		{".careers.hibob.com", posting.HiBob},
	} {
		if strings.HasSuffix(host, sd.suffix) {
			sub := strings.TrimSuffix(host, sd.suffix)
			if sub != "" && !strings.Contains(sub, ".") {
				return atsBoard{ats: sd.ats, token: sub}, true
			}
		}
	}
	return atsBoard{}, false
}

var (
	// agencyLabeledReqRe reads the identifier after a requisition label. The
	// label is consumed whole ("Requisition ID:", "Job Requisition Number"),
	// and "req" must end at a word boundary, so the rest of the word
	// "requisition" is never read as the identifier.
	agencyLabeledReqRe  = regexp.MustCompile(`(?i)\b(?:(?:job\s*)?(?:requisition|req\b\.?)(?:\s*(?:id|#|no\.?|number))?|job\s*(?:id|#|code|number))\s*[:#-]?\s*([a-z0-9][a-z0-9_-]{2,24})\b`)
	agencyPrefixedReqRe = regexp.MustCompile(`(?i)\b([a-z]{1,4})[-_]?(\d{4,10})\b`)
	// workdayLocaleSeg is a lowercased Workday locale path segment ("en-us").
	workdayLocaleSeg = regexp.MustCompile(`^[a-z]{2}-[a-z]{2}$`)
)

// agencyTightReqPrefixes are the short prefixes that denote a requisition id
// in unlabeled text, with or without a separator ("R20431", "JR-12345",
// "REQ_12345"). Any other prefix ("TCP-8080", "ISO-27001", "USD-5000") is
// template or technical text, not repost evidence; an explicitly labeled id
// ("Job Code: ABC-1234") is read by agencyLabeledReqRe instead.
var agencyTightReqPrefixes = map[string]bool{
	"r": true, "jr": true, "req": true, "job": true, "id": true, "ref": true,
	"pos": true, "br": true, "ir": true, "tr": true, "cr": true,
}

func isGenericReqID(id string) bool {
	if len(id) == 4 && id[0] >= '1' && id[0] <= '2' && isAllDigits(id) {
		// Reject 4-digit years like 2025, 2026.
		if (id[0] == '1' && id[1] == '9') || (id[0] == '2' && id[1] == '0') {
			return true
		}
	}
	if isAllDigits(id) {
		if len(id) < 4 {
			return true
		}
		same := true
		for i := 1; i < len(id); i++ {
			if id[i] != id[0] {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// agencyRequisitionIDs extracts sorted, folded non-generic requisition
// identifiers from r's key, URLs, title, and bounded description.
func agencyRequisitionIDs(r *dupRec) []string {
	var out []string
	add := func(raw string) {
		id := foldReq(raw)
		if id == "" || isGenericReqID(id) || slices.Contains(out, id) {
			return
		}
		out = append(out, id)
	}
	for _, id := range requisitionIDs(r.rec.Key, r.rec.Posting) {
		if !isGenericReqID(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	scan := func(text string) {
		if text == "" {
			return
		}
		for _, m := range agencyLabeledReqRe.FindAllStringSubmatch(text, -1) {
			add(m[1])
		}
		for _, m := range agencyPrefixedReqRe.FindAllStringSubmatch(text, -1) {
			prefix := strings.ToLower(m[1])
			if !agencyTightReqPrefixes[prefix] {
				continue
			}
			add(prefix + m[2])
		}
	}
	scan(truncateBytes(r.rec.Posting.Title, maxLooseTitleBytes))
	scan(truncateBytes(r.sourceDesc(), NearDupFullTextMaxBytes))
	slices.Sort(out)
	return out
}
