package pipeline

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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

func hasDistinctiveWord(ws []string) bool {
	for _, w := range ws {
		if !genericEmployerNames[w] {
			return true
		}
	}
	return false
}

// relatedCompanyNotGeneric reports whether relatedCompany(a, b) is true and the
// relation does not rely solely on words in genericEmployerNames.
func relatedCompanyNotGeneric(a, b string) bool {
	if !relatedCompany(a, b) {
		return false
	}
	ta, tb := strings.Fields(a), strings.Fields(b)
	for _, w := range ta {
		if !genericEmployerNames[w] && slices.Contains(tb, w) {
			return true
		}
	}
	// If the match was via wordsWithin, every shared word was generic; do not
	// let the squashed prefix of those same generic words bypass the filter.
	if wordsWithin(ta, tb) || wordsWithin(tb, ta) {
		return false
	}
	qa, qb := squash(a), squash(b)
	if qa == qb {
		return !genericEmployerNames[qa] && (hasDistinctiveWord(ta) || hasDistinctiveWord(tb))
	}
	short, long, shortWords := qa, qb, ta
	if len(short) > len(long) {
		short, long, shortWords = qb, qa, tb
	}
	if utf8.RuneCountInString(short) >= relatedPrefixRunes && strings.HasPrefix(long, short) {
		return !genericEmployerNames[short] && hasDistinctiveWord(shortWords)
	}
	return false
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

type relKeyKind uint8

const (
	relKeyWord relKeyKind = iota
	relKeyPrefix
	relKeySquashed
)

// relKey is a related-company index key: a role title (or, when cut is true,
// a folded cut-title head) and one word of the company (relKeyWord), its
// squashPrefix (relKeyPrefix), or its full squashed name (relKeySquashed).
type relKey struct {
	role, part string
	kind       relKeyKind
	cut        bool
}

// relKeys are a company's index keys under role (exact role when cut is false,
// folded cut-title head when cut is true).
func relKeys(role, company string, cut bool) []relKey {
	ws := strings.Fields(company)
	ks := make([]relKey, 0, len(ws)+2)
	for _, w := range ws {
		ks = append(ks, relKey{role: role, part: w, kind: relKeyWord, cut: cut})
	}
	ks = append(ks, relKey{role: role, part: squashPrefix(company), kind: relKeyPrefix, cut: cut})
	if q := squash(company); q != "" {
		ks = append(ks, relKey{role: role, part: q, kind: relKeySquashed, cut: cut})
	}
	return ks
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
	out, capped, skipped, _, ok = relatedScan(a, i, recs, ix, stop)
	return out, capped, skipped, ok
}

// relatedScan is relatedMatchesBounded plus squashWide: after a squash-key
// hit, a crowded (wide) index key was passed over. That is not skipped (a
// squash hit that folds needs nothing more, and skipped would block cut-title
// folds), but when the squash candidate then fails, the names the key held
// were never looked at, so related recovery runs as it does for skipped.
func relatedScan(a *dupRec, i int, recs []*dupRec, ix relIndex, stop func() bool) (out []dupMatch, capped, skipped, squashWide, ok bool) {
	if a.tier != tierJobBoard || a.company == "" || a.role == "" {
		return nil, false, false, false, true
	}
	col := newCandidateCollector(a, recs, NearDupMaxCandidates, stop, true, false)
	var relNames, nonRelNames []string
	// scan returns (tooManyNames, stopped).
	scan := func(role string, cut bool) (bool, bool) {
		var passNames []string
		scanKey := func(k relKey, strictGuard bool) (added, tooMany, stopped bool) {
			if stop != nil && stop() {
				return false, false, true
			}
			if ix.wide[k] {
				if strictGuard {
					skipped = true
				} else {
					// After a squash hit a crowded key is no skip (#623: it
					// must not block cut-title folds), but the squash
					// candidate has not passed the description check yet:
					// if it fails, related recovery must still look for the
					// employer this key would have named.
					squashWide = true
				}
				return false, false, false
			}
			before := len(col.items)
			for _, g := range ix.groups[k] {
				if stop != nil && stop() {
					return false, false, true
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
						if strictGuard {
							return false, true, false
						}
						// After a squash hit, keep its candidates and go on,
						// but say a name was left out, so related recovery
						// still runs (relSkipped).
						skipped = true
						continue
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
						return false, false, true
					}
				}
			}
			return len(col.items) > before, false, false
		}
		sqMatched := false
		if q := squash(a.company); q != "" {
			added, tooMany, stopped := scanKey(relKey{role: role, part: q, kind: relKeySquashed, cut: cut}, true)
			if stopped || tooMany {
				return tooMany, stopped
			}
			sqMatched = added
		}
		for _, k := range relKeys(role, a.company, cut) {
			if k.kind == relKeySquashed {
				continue
			}
			_, tooMany, stopped := scanKey(k, !sqMatched)
			if stopped || tooMany {
				return tooMany, stopped
			}
		}
		return false, false
	}
	tooMany, stopped := scan(a.role, false)
	if stopped {
		return nil, false, false, false, false
	}
	if tooMany {
		return nil, false, true, false, true
	}
	if a.cutOK {
		if key := foldTitleText(a.rec.Posting.Title); key != "" {
			tooMany, stopped = scan(key, true)
			if stopped {
				return nil, false, false, false, false
			}
			if tooMany {
				return nil, false, true, false, true
			}
		}
	}
	out, capped, ok = col.finish()
	if !ok {
		return nil, false, false, false, false
	}
	return out, capped, skipped, squashWide && !skipped, true
}

// titleCutRunes is where a job board cuts the titles it serves, in runes,
// for the cut-title rule. Himalayas serves titles cut at 80 characters (a
// trailing space trimmed leaves 79); Vani's own adapter cuts only at
// srcutil.MaxTitle (300), so the cut is the source's.
var titleCutRunes = map[posting.ATS]int{posting.Himalayas: 80}

// snippetBoards names job boards whose APIs truncate descriptions to a short
// opening snippet (Adzuna caps descriptions at 500 characters, ~65–85 words),
// so they cannot reach NearDupContainMinWords or NearDupContainMinRatio.
var snippetBoards = map[posting.ATS]bool{posting.Adzuna: true}

// descriptionlessBoards names job boards whose APIs emit no source description
// text at all (ZipRecruiter's search_jobs MCP tool returns only structured
// metadata and synthesized lead lines, so srcutil.SourceText is empty).
var descriptionlessBoards = map[posting.ATS]bool{posting.ZipRecruiter: true}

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

// NearDupRelatedReqMinOverlap is the minimum description overlap (shingle
// Jaccard or guarded full-text containment) required to corroborate a
// shared-requisition match between two unequal, related company names. It is
// lower than NearDupDuplicate because the pair already shares a requisition ID,
// agreeing titles, compatible locations, and a non-generic related company
// name, while still rejecting unrelated descriptions and boilerplate stubs.
const NearDupRelatedReqMinOverlap = NearDupCandidate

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

// NearDupTwoSidedMinFullShare is the minimum fraction of each side's
// full-text distinct 5-word shingles that must appear in the other side's
// full text for twoSidedExactBodyContainment to pass.
const NearDupTwoSidedMinFullShare = 0.75

// NearDupAgencyBodyShare is the minimum fraction of an employer's non-opening
// body shingles that must appear in an unrelated-company board posting's full
// text for an agency match to pass.
const NearDupAgencyBodyShare = 0.70

// agencyBodyShareOK reports whether emp has a non-opening body and at least
// NearDupAgencyBodyShare of its body shingles appear in board's full text so
// short opening templates cannot hide distinct openings.
func agencyBodyShareOK(board, emp *dupRec) bool {
	empBody := emp.bodyShingles()
	if len(empBody) == 0 {
		return false
	}
	return sortedShareIn(empBody, board.fullText()) >= NearDupAgencyBodyShare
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

// sortedJaccard returns |a ∩ b| / |a ∪ b| for two sorted unique hash slices in
// linear time. If either slice is empty it returns 0 (fail closed).
func sortedJaccard(a, b []uint64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			inter++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// confirmFullText re-scores a high-overlap pair against bounded full-text
// shingles (NearDupFullTextMaxBytes) when at least one description exceeds
// textsim.DefaultMaxBytes. Pairs below threshold or with both descriptions at
// or below DefaultMaxBytes return winScore without calling fullText. It fails
// closed when stop expires (ok=false) or either full-text shingle set is empty
// (score=0, ok=true).
func confirmFullText(a, b *dupRec, winScore, threshold float64, stop func() bool) (float64, bool) {
	if winScore < threshold || (len(a.desc) <= textsim.DefaultMaxBytes && len(b.desc) <= textsim.DefaultMaxBytes) {
		return winScore, true
	}
	if stop != nil && stop() {
		return 0, false
	}
	fa := a.fullText()
	if stop != nil && stop() {
		return 0, false
	}
	fb := b.fullText()
	if stop != nil && stop() {
		return 0, false
	}
	return sortedJaccard(fa, fb), true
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

// twoSidedExactBodyContainment checks whether an employer posting and a
// job-board copy that each wrap the shared role body (for example, an employer
// company intro plus an upstream board HTML footer) share the employer's
// non-opening body. It requires at least NearDupContainMinShingles distinct
// shingles in the employer's non-opening body, at least NearDupDuplicate of
// those body shingles in the board's full text, both full texts within
// NearDupContainMinRatio of each other in words, and both sides sharing at
// least NearDupTwoSidedMinFullShare of their full-text shingles. Callers must
// additionally enforce exact company, exact role, and exact place on onto pairs
// only.
func twoSidedExactBodyContainment(board, emp *dupRec) float64 {
	empBody := emp.bodyShingles()
	if len(empBody) < NearDupContainMinShingles {
		return 0
	}
	boardFull := board.fullText()
	empFull := emp.fullText()
	if len(boardFull) < NearDupContainMinShingles || len(empFull) == 0 || board.fullWords == 0 || emp.fullWords == 0 {
		return 0
	}
	if float64(board.fullWords) < NearDupContainMinRatio*float64(emp.fullWords) ||
		float64(emp.fullWords) < NearDupContainMinRatio*float64(board.fullWords) {
		return 0
	}
	bodyShare := sortedShareIn(empBody, boardFull)
	if bodyShare < NearDupDuplicate {
		return 0
	}
	if sortedShareIn(empFull, boardFull) < NearDupTwoSidedMinFullShare ||
		sortedShareIn(boardFull, empFull) < NearDupTwoSidedMinFullShare {
		return 0
	}
	return bodyShare
}

// NearDupSnippetMinShingles is the fewest distinct 5-word shingles a
// registered snippet-truncated board's opening snippet needs for
// snippetContainment (matching the NearDupMinWords floor).
const NearDupSnippetMinShingles = NearDupMinWords - NearDupShingleWords + 1

// NearDupMetaMaxPostedGap is the maximum PostedAt separation allowed for
// guarded snippet-containment or descriptionless metadata folds when both
// postings carry a PostedAt timestamp. Larger gaps indicate a fresh
// requisition or seasonal re-opening rather than a cross-board copy.
const NearDupMetaMaxPostedGap = 45 * 24 * time.Hour

// snippetContainment returns the fraction of a registered snippet-truncated
// board's window shingles found in surv's full text, when board has at least
// NearDupMinWords words and NearDupSnippetMinShingles distinct shingles.
// Unregistered boards return 0 so full-text boards keep NearDupContainMinWords
// and NearDupContainMinRatio.
func snippetContainment(board, surv *dupRec) float64 {
	if !snippetBoards[board.rec.Key.ATS()] {
		return 0
	}
	if board.words < NearDupMinWords || len(board.shingle) < NearDupSnippetMinShingles {
		return 0
	}
	return shareInMin(board.shingle, surv.fullText(), NearDupSnippetMinShingles)
}

func shareIn(win textsim.Set, full []uint64) float64 {
	return shareInMin(win, full, NearDupContainMinShingles)
}

func shareInMin(win textsim.Set, full []uint64, minShingles int) float64 {
	if len(win) < minShingles || len(full) == 0 {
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

// conflictingPostedAt reports whether both postings carry non-zero PostedAt
// timestamps separated by more than NearDupMetaMaxPostedGap.
func conflictingPostedAt(a, b posting.Posting) bool {
	if a.PostedAt.IsZero() || b.PostedAt.IsZero() {
		return false
	}
	d := a.PostedAt.Sub(b.PostedAt)
	if d < 0 {
		d = -d
	}
	return d > NearDupMetaMaxPostedGap
}

type structuredPay struct {
	currency string
	lo, hi   float64
	period   string
}

// structuredPayRanges parses structured srcutil.PayLinePrefix lines from the
// leading metadata block of desc (the same prefix srcutil.SourceText strips).
func structuredPayRanges(desc string) []structuredPay {
	var out []structuredPay
	rest := desc
	for lines := 0; rest != "" && lines < 16; lines++ {
		line, after, _ := strings.Cut(rest, "\n")
		rest = after
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, srcutil.PayLinePrefix) {
			if p, ok := parseStructuredPayLine(strings.TrimSpace(strings.TrimPrefix(l, srcutil.PayLinePrefix))); ok {
				out = append(out, p)
			}
			continue
		}
		if !strings.HasPrefix(l, srcutil.CompensationPrefix) && !strings.HasPrefix(l, srcutil.RolePrefix) {
			break
		}
	}
	return out
}

func parseStructuredPayLine(s string) (structuredPay, bool) {
	fields := strings.Fields(s)
	if len(fields) < 2 {
		return structuredPay{}, false
	}
	cur := strings.ToUpper(fields[0])
	if len(cur) != 3 || strings.IndexFunc(cur, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return structuredPay{}, false
	}
	lo, err := strconv.ParseFloat(strings.ReplaceAll(fields[1], ",", ""), 64)
	if err != nil || lo <= 0 || math.IsNaN(lo) || math.IsInf(lo, 0) {
		return structuredPay{}, false
	}
	hi := lo
	idx := 2
	if idx+1 < len(fields) && (fields[idx] == "–" || fields[idx] == "-" || fields[idx] == "—") {
		v, err := strconv.ParseFloat(strings.ReplaceAll(fields[idx+1], ",", ""), 64)
		if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) || v < lo {
			return structuredPay{}, false
		}
		hi = v
		idx += 2
	}
	period := ""
	if idx+1 < len(fields) && strings.EqualFold(fields[idx], "per") {
		switch strings.ToLower(fields[idx+1]) {
		case "year", "yr", "annum":
			period = "year"
		case "month", "mo":
			period = "month"
		case "week", "wk":
			period = "week"
		case "day":
			period = "day"
		case "hour", "hr":
			period = "hour"
		}
	} else if lo >= 10000 {
		period = "year"
	}
	return structuredPay{currency: cur, lo: lo, hi: hi, period: period}, true
}

// conflictingStructuredPay reports whether both descriptions carry structured
// srcutil.PayLinePrefix ranges with at least one comparable (same currency and
// period) pair and no overlapping comparable pair.
func conflictingStructuredPay(descA, descB string) bool {
	pa := structuredPayRanges(descA)
	if len(pa) == 0 {
		return false
	}
	pb := structuredPayRanges(descB)
	if len(pb) == 0 {
		return false
	}
	comparable := false
	for _, x := range pa {
		for _, y := range pb {
			if x.currency != y.currency || x.period == "" || x.period != y.period {
				continue
			}
			comparable = true
			if x.lo <= y.hi && y.lo <= x.hi {
				return false
			}
		}
	}
	return comparable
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
	s = stripTrailingReqID(s)
	if strings.ContainsAny(s, "-–—|") {
		if m := modeTail.FindStringSubmatch(s + " "); m != nil {
			modes |= workModeBit(m[1])
		}
	}
	if strings.IndexByte(s, ',') >= 0 {
		if m := modeCommaTail.FindStringSubmatch(s); m != nil {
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
	s = stripTrailingReqID(s)
	if strings.ContainsAny(s, "-–—|") {
		s = modeTail.ReplaceAllString(s+" ", " ")
	}
	s = reqID.ReplaceAllString(s, " ")
	ws := strings.Fields(posting.NormTitle(s))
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
func agencyQueryFingerprints(ats posting.ATS, desc string, maxBytes int) []uint64 {
	if maxBytes <= textsim.DefaultMaxBytes {
		var fpBuf [nearDupAgencyQueryFingerprints]uint64
		return slices.Clone(streamBottomKShingles(ats, desc, maxBytes, nearDupAgencyQueryFingerprints, fpBuf[:0]))
	}
	if maxBytes > textsim.HardMaxBytes {
		maxBytes = textsim.HardMaxBytes
	}
	s := srcutil.SourceTextFor(ats, desc)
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

func streamBottomKShingles(ats posting.ATS, desc string, maxBytes, k int, buf []uint64) []uint64 {
	s := srcutil.SourceTextFor(ats, desc)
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

type agencyPart struct {
	buckets   map[uint64][]int
	ambiguous map[uint64][]int
	wide      map[uint64]bool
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
		fps := streamBottomKShingles(recordATS(b.rec), b.rec.Posting.Description, textsim.DefaultMaxBytes, nearDupAgencyFingerprints, fpBuf[:0])
		if len(fps) == 0 {
			continue
		}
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
				if abs, ok := part.ambiguous[h]; ok {
					if len(abs) >= nearDupAgencyMaxBucket {
						part.wide[h] = true
						delete(part.ambiguous, h)
						continue
					}
					part.ambiguous[h] = append(abs, j)
					continue
				}
				bs := part.buckets[h]
				// A shingle shared by more than one distinct employer company in
				// a (role, country) partition moves to the bounded ambiguous
				// bucket so employer-identifying evidence can still match it
				// without allowing staffing-name-only folds.
				if len(bs) > 0 && (b.company == "" || recs[bs[0]].company != b.company) {
					delete(part.buckets, h)
					if len(bs) >= nearDupAgencyMaxBucket {
						part.wide[h] = true
						continue
					}
					if part.ambiguous == nil {
						part.ambiguous = map[uint64][]int{}
					}
					part.ambiguous[h] = append(bs, j)
					continue
				}
				if len(bs) >= nearDupAgencyMaxBucket {
					part.wide[h] = true
					delete(part.buckets, h)
					continue
				}
				part.buckets[h] = append(bs, j)
			}
		}
	}
	for pk, part := range localParts {
		ix.parts[pk] = part
	}
	ix.built[role] = true
	return true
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
func agencyMatches(a *dupRec, i int, recs []*dupRec, ix *agencyIndex, maxBytes int, skip map[int]bool, prefer func(*dupRec, bool) bool, stop func() bool) (out []dupMatch, ok bool) {
	return agencyIndexMatches(a, i, recs, ix, maxBytes, skip, prefer, stop, false)
}

// relatedAgencyMatches recovers bounded related-company employer candidates
// from agencyIndex when a job-board posting's related-company lookup was cut
// by NearDupRelatedMaxNames. It keeps only employer postings ranked before a
// where relatedCompany(a.company, b.company) is true, excluding candidates in
// skip, conflicting work modes and placeConflict pairs before applying
// nearDupAgencyMaxCandidates.
func relatedAgencyMatches(a *dupRec, i int, recs []*dupRec, ix *agencyIndex, maxBytes int, skip map[int]bool, stop func() bool) (out []dupMatch, ok bool) {
	if a.company == "" {
		return nil, true
	}
	return agencyIndexMatches(a, i, recs, ix, maxBytes, skip, nil, stop, true)
}

func agencyIndexMatches(a *dupRec, i int, recs []*dupRec, ix *agencyIndex, maxBytes int, skip map[int]bool, prefer func(*dupRec, bool) bool, stop func() bool, relatedOnly bool) (out []dupMatch, ok bool) {
	if a.tier != tierJobBoard || a.role == "" {
		return nil, true
	}
	if relatedOnly && stop != nil && stop() {
		return nil, false
	}
	pl := a.place()
	if pl.side.unknownCountry {
		return nil, true
	}
	var countries []string
	if pl.side.nothing() {
		countries = []string{""}
	} else {
		countries = append(countries, pl.side.countries...)
		countries = append(countries, "")
	}
	var parts []*agencyPart
	for _, c := range countries {
		if part := ix.parts[agencyPartKey{role: a.role, country: c}]; part != nil {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return nil, true
	}
	fps := agencyQueryFingerprints(recordATS(a.rec), a.rec.Posting.Description, maxBytes)
	if len(fps) == 0 {
		return nil, true
	}
	type hitInfo struct {
		n      int
		single bool
	}
	var hits map[int]hitInfo
	for _, h := range fps {
		if relatedOnly && stop != nil && stop() {
			return nil, false
		}
		for _, part := range parts {
			for _, j := range part.buckets[h] {
				if j >= i || recs[j].rec.Key == a.rec.Key || skip[j] {
					continue
				}
				if hits == nil {
					hits = map[int]hitInfo{}
				}
				hi := hits[j]
				hi.n++
				hi.single = true
				hits[j] = hi
			}
			for _, j := range part.ambiguous[h] {
				if j >= i || recs[j].rec.Key == a.rec.Key || skip[j] {
					continue
				}
				if hits == nil {
					hits = map[int]hitInfo{}
				}
				hi := hits[j]
				hi.n++
				hits[j] = hi
			}
		}
	}
	if len(hits) == 0 {
		return nil, true
	}
	type candHit struct {
		j, n   int
		single bool
	}
	list := make([]candHit, 0, len(hits))
	for j, hi := range hits {
		if relatedOnly && stop != nil && stop() {
			return nil, false
		}
		// Once per candidate, not per shared shingle.
		b := recs[j]
		if relatedOnly {
			// Related recovery scores only pairs whose stated work modes agree:
			// one that conflicts can never fold, so it must not take one of
			// the nearDupAgencyMaxCandidates slots below.
			if !relatedCompany(a.company, b.company) || conflictingModes(a, b) {
				continue
			}
		} else {
			if a.company != "" && (b.company == a.company || relatedCompany(a.company, b.company)) {
				continue
			}
		}
		if placeFitOf(pl, b.place()) == placeConflict {
			continue
		}
		list = append(list, candHit{j: j, n: hi.n, single: hi.single})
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
			if prefer(recs[ch.j], !ch.single) {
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
		out[k] = dupMatch{j: ch.j, ambiguous: !ch.single}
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

// ambiguousStaffingBrands are short or common single-word entries in
// staffingBrands that only match as a leading token when paired with a
// recognized division or region qualifier in staffingBrandQualifiers.
var ambiguousStaffingBrands = map[string]bool{
	"kelly": true, "hays": true, "lhh": true, "mondo": true, "vaco": true, "yoh": true,
}

// staffingBrandQualifiers are division and region tokens that confirm an
// ambiguous leading staffingBrands token names a staffing agency rather than
// an unrelated company.
var staffingBrandQualifiers = map[string]bool{
	"services": true, "solutions": true, "technology": true, "technologies": true,
	"engineering": true, "science": true, "scientific": true, "it": true,
	"digital": true, "consulting": true, "group": true, "global": true,
	"usa": true, "us": true, "partners": true, "professionals": true,
	"clinical": true, "government": true, "federal": true,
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
	if len(ws) > 1 && staffingBrands[ws[0]] {
		if !ambiguousStaffingBrands[ws[0]] {
			return true
		}
		for _, w := range ws[1:] {
			if staffingBrandQualifiers[w] {
				return true
			}
		}
	}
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

// mentionsEmployerWords reports whether empCompany (in looseCompany form)
// appears as a contiguous word sequence in hay, guarded against short or
// generic employer names so common words do not create false agency evidence.
func mentionsEmployerWords(hay []string, empCompany string) bool {
	if empCompany == "" || len(hay) == 0 {
		return false
	}
	needle := strings.Fields(empCompany)
	if len(needle) == 0 || len(needle) > len(hay) {
		return false
	}
	if len(needle) == 1 {
		if utf8.RuneCountInString(needle[0]) < relatedPrefixRunes || genericEmployerNames[needle[0]] {
			return false
		}
	} else {
		distinctive := false
		for _, w := range needle {
			if utf8.RuneCountInString(w) >= relatedPrefixRunes && !genericEmployerNames[w] {
				distinctive = true
				break
			}
		}
		if !distinctive {
			return false
		}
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
// the text, role, body-share, and place gates. Terminal agency folding is
// allowed only when positive evidence holds:
//
//  1. Employer-identifying evidence (allowed for both single-employer and
//     ambiguous-only shingle hits): a's ApplyURL or URL targets the matched
//     employer's ATS host and board token, or a's title or description
//     explicitly cites the matched employer company name.
//  2. Staffing-name evidence (allowed only when at least one single-employer
//     shingle matched): a's company name matches a curated staffing/recruiting
//     agency indicator.
//
// Shared requisition identifiers alone are not terminal fold evidence; without
// corroborating employer-identifying or single-employer staffing evidence,
// matching postings are recorded only as candidate annotations.
type agencyEvidenceCheck struct {
	a          *dupRec
	staffing   bool
	staffReady bool
	boards     []atsBoard
	boardReady bool
	titleWords []string
	descWords  []string
	wordsReady bool
}

func newAgencyEvidenceCheck(a *dupRec) *agencyEvidenceCheck {
	return &agencyEvidenceCheck{a: a}
}

func (e *agencyEvidenceCheck) isStaffing() bool {
	if !e.staffReady {
		e.staffing = isStaffingCompany(e.a.company)
		e.staffReady = true
	}
	return e.staffing
}

// matchesEmployer reports whether e.a carries employer-identifying evidence for
// b (matching ATS board token or explicit employer-name mention).
func (e *agencyEvidenceCheck) matchesEmployer(b *dupRec) bool {
	if e.matchesEmployerATS(b) {
		return true
	}
	if !e.wordsReady {
		e.titleWords = textsim.Words(e.a.rec.Posting.Title, maxLooseTitleBytes)
		e.descWords = textsim.Words(e.a.sourceDesc(), NearDupFullTextMaxBytes)
		e.wordsReady = true
	}
	return mentionsEmployerWords(e.titleWords, b.company) || mentionsEmployerWords(e.descWords, b.company)
}

func (e *agencyEvidenceCheck) matches(b *dupRec, ambiguousOnly bool) bool {
	if !ambiguousOnly && e.isStaffing() {
		return true
	}
	return e.matchesEmployer(b)
}

func (e *agencyEvidenceCheck) matchesEmployerATS(b *dupRec) bool {
	if !e.boardReady {
		for _, raw := range []string{e.a.rec.Posting.ApplyURL, e.a.rec.Posting.URL} {
			if ab, ok := atsBoardFromURL(raw); ok && !slices.Contains(e.boards, ab) {
				e.boards = append(e.boards, ab)
			}
		}
		e.boardReady = true
	}
	if len(e.boards) == 0 {
		return false
	}
	if ab, ok := atsBoardFromKey(b.rec.Key); ok && slices.Contains(e.boards, ab) {
		return true
	}
	for _, raw := range []string{b.rec.Posting.ApplyURL, b.rec.Posting.URL} {
		if ab, ok := atsBoardFromURL(raw); ok && slices.Contains(e.boards, ab) {
			return true
		}
	}
	return false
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
