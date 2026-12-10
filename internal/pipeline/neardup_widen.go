package pipeline

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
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
	widenSemantic
)

var widenNames = []struct {
	bit  uint8
	name string
}{{widenCompany, "company"}, {widenPlace, "place"}, {widenText, "text"}, {widenTitle, "title"}, {widenSemantic, "semantic"}}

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

// relKey is a related-company index key: a role title and either one word of
// the company ("w" kind) or its squashPrefix ("p" kind).
type relKey struct {
	role, part string
	prefix     bool
}

// relKeys are a company's index keys under role.
func relKeys(role, company string) []relKey {
	ws := strings.Fields(company)
	ks := make([]relKey, 0, len(ws)+1)
	for _, w := range ws {
		ks = append(ks, relKey{role: role, part: w})
	}
	return append(ks, relKey{role: role, part: squashPrefix(company), prefix: true})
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
// and company part, for relatedMatches. Every related pair shares a key: two
// names with a word in common share that word, and two equal or
// prefix-related once squashed share the squashPrefix. Each key holds at most
// NearDupRelatedMaxNames groups; its group lookup is bounded by that.
func buildRelIndex(recs []*dupRec) relIndex {
	ix := relIndex{groups: map[relKey][]relGroup{}, wide: map[relKey]bool{}}
	for i, r := range recs {
		if r.tier != tierEmployer || r.company == "" || r.role == "" {
			continue
		}
		for _, k := range relKeys(r.role, r.company) {
			if ix.wide[k] {
				continue
			}
			gs := ix.groups[k]
			switch n := slices.IndexFunc(gs, func(g relGroup) bool { return g.name == r.company }); {
			case n >= 0:
				if l := gs[n].idx; l[len(l)-1] != i {
					gs[n].idx = append(l, i)
				}
			case len(gs) >= NearDupRelatedMaxNames:
				ix.wide[k] = true
				delete(ix.groups, k)
			default:
				ix.groups[k] = append(gs, relGroup{name: r.company, idx: []int{i}})
			}
		}
	}
	return ix
}

// relatedMatches are the employer postings ranked before job-board posting a
// with a's role under a related company name (relatedCompany), in rank order,
// at most NearDupMaxCandidates of them; capped says some were left out. Any
// other posting has none. skipped says the guard left some of the lookup out:
// a wide index key, or a name related to more than NearDupRelatedMaxNames
// employer names, which then returns no match at all. Every loop is bounded
// before its per-entry work: a's keys, at most NearDupRelatedMaxNames names a
// key, one relatedCompany per name, and at most NearDupMaxCandidates+1
// postings a name. The cap keeps the highest ranked rather than the closest:
// with at most NearDupRelatedMaxNames names of one role, a capped list is one
// employer posting the role more than NearDupMaxCandidates times.
func relatedMatches(a *dupRec, i int, recs []*dupRec, ix relIndex) (out []dupMatch, capped, skipped bool) {
	if a.tier != tierJobBoard || a.company == "" || a.role == "" {
		return nil, false, false
	}
	var names []string
	related := 0
	for _, k := range relKeys(a.role, a.company) {
		if ix.wide[k] {
			skipped = true
			continue
		}
		for _, g := range ix.groups[k] {
			if slices.Contains(names, g.name) {
				continue
			}
			names = append(names, g.name)
			if !relatedCompany(a.company, g.name) {
				continue
			}
			if related++; related > NearDupRelatedMaxNames {
				return nil, false, true
			}
			for n, j := range g.idx {
				if j >= i || n > NearDupMaxCandidates {
					break
				}
				if recs[j].rec.Key == a.rec.Key {
					continue // never its own survivor (a key listed twice)
				}
				out = append(out, dupMatch{j: j})
			}
		}
	}
	slices.SortFunc(out, func(x, y dupMatch) int { return cmp.Compare(x.j, y.j) })
	if len(out) > NearDupMaxCandidates {
		return out[:NearDupMaxCandidates], true, skipped
	}
	return out, false, skipped
}

// titleCutRunes is where a job board cuts the titles it serves, in runes,
// for the cut-title rule. Himalayas serves titles cut at 80 characters (a
// trailing space trimmed leaves 79); Vani's own adapter cuts only at
// srcutil.MaxTitle (300), so the cut is the source's.
var titleCutRunes = map[posting.ATS]int{posting.Himalayas: 80}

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
	head, longer := firstRunes(strings.Join(strings.Fields(truncateBytes(b.rec.Posting.Title, maxLooseTitleBytes)), " "), n)
	return longer && foldTitleText(head) == foldTitleText(a.rec.Posting.Title)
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
// employer posting, open (recs) or closed (closedRecs), with that title's
// role title. Such a posting is a real full title, or the twin it would fold
// onto by its own title was closed: either way the cut-title rule does not
// read it as a cut. Its cost is one pass over recs, and, only when some
// posting has a cut title, one looseCompany for each closed employer posting
// and a roleTitle for those of a company with a cut title.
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
		if r.tier == tierEmployer {
			take(r.company, r.role)
		}
	}
	for _, r := range closedRecs {
		if tierOf(r.Key) != tierEmployer {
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

// NearDupExcerptOpeningWords is the length in words of the employer's opening
// prefix treated as potentially reused boilerplate for short board excerpts.
const NearDupExcerptOpeningWords = NearDupContainMinWords

// NearDupExcerptMaxOpeningShare is the maximum share of a short board
// excerpt's window shingles (under NearDupContainMinRatio of the employer's
// words) that may fall inside the employer's opening prefix.
const NearDupExcerptMaxOpeningShare = 0.25

// fullText is the record's whole text shingled (sorted hashes), computed
// once; nil under NearDupMinWords. fullWords is its length in words, and
// opening holds the sorted shingles of its first NearDupExcerptOpeningWords
// words. It reads desc, so text() runs first. It is only called from the
// decide phase, on one goroutine.
func (d *dupRec) fullText() []uint64 {
	if !d.fullDone {
		d.fullDone = true
		ws := textsim.Words(d.desc, NearDupFullTextMaxBytes)
		d.fullWords = len(ws)
		if len(ws) >= NearDupMinWords {
			set := textsim.Shingles(ws, NearDupShingleWords)
			d.full = make([]uint64, 0, len(set))
			for h := range set {
				d.full = append(d.full, h)
			}
			slices.Sort(d.full)

			opWords := ws[:min(len(ws), NearDupExcerptOpeningWords)]
			opSet := textsim.Shingles(opWords, NearDupShingleWords)
			d.opening = make([]uint64, 0, len(opSet))
			for h := range opSet {
				d.opening = append(d.opening, h)
			}
			slices.Sort(d.opening)
		}
	}
	return d.full
}

// containment is the larger share of one side's window shingles found in the
// other side's whole text, for a job board's copy (board) of an employer's
// posting (emp): 1 when the employer's text sits whole inside a board's
// wrapper, or the board's inside the employer's after a prefix. Each direction
// has its own guard: the employer's window counts with NearDupContainMinWords
// words or more; the board's window counts with NearDupContainMinWords words
// or more when either the board text is at least NearDupContainMinRatio of the
// employer's in words, or it is a non-opening excerpt (at most
// NearDupExcerptMaxOpeningShare of its shingles in the employer's opening
// prefix). A direction that fails its guard reads 0. Both windows must be
// shingled (text()).
func containment(board, emp *dupRec) float64 {
	c := 0.0
	if emp.words >= NearDupContainMinWords {
		c = shareIn(emp.shingle, board.fullText())
	}
	if board.words >= NearDupContainMinWords {
		fe := emp.fullText()
		board.fullText() // sets board.fullWords
		if emp.fullWords > 0 {
			if float64(board.fullWords) >= NearDupContainMinRatio*float64(emp.fullWords) {
				c = max(c, shareIn(board.shingle, fe))
			} else if s := shareIn(board.shingle, fe); s >= NearDupDuplicate && shareIn(board.shingle, emp.opening) <= NearDupExcerptMaxOpeningShare {
				c = max(c, s)
			}
		}
	}
	return c
}

func shareIn(win textsim.Set, full []uint64) float64 {
	if len(win) == 0 || len(full) == 0 {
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

// Bounded text-first staffing lookup.
//
// Staffing agencies often re-post an employer's exact role and description
// under an unrelated agency name. To recover verified agency copies without
// opening the door to coincidental matches between unrelated companies or
// quadratic scans, staffingIndex indexes employer postings lazily per exact
// role by their text shingles, skipping any shingle shared by more than
// NearDupStaffingMaxBucket distinct employer names (boilerplate guard).
// A job-board posting qualifies only when its company name carries a staffing
// agency indicator or its description explicitly names the employer.

const (
	// NearDupStaffingMaxBucket skips shingles shared by more than this many
	// distinct employer companies under one role (boilerplate guard).
	NearDupStaffingMaxBucket = 2
	// NearDupStaffingMaxRoleEmployers bounds the employer postings indexed per
	// role for text-first staffing lookup.
	NearDupStaffingMaxRoleEmployers = 128
	// NearDupStaffingStride samples shingles when indexing an employer posting
	// so memory and setup time stay tiny while 90%+ overlap still hits many keys.
	NearDupStaffingStride = 4
)

var staffingTokens = map[string]bool{
	"staffing": true, "recruiting": true, "recruitment": true, "recruiters": true,
	"talent": true, "agency": true, "personnel": true, "workforce": true,
	"placement": true, "placements": true, "contracting": true, "headhunters": true,
	"teksystems": true, "randstad": true, "kforce": true, "actalent": true,
	"aerotek": true, "adecco": true, "manpower": true, "experis": true,
	"cybercoders": true, "collabera": true, "diversant": true, "dexian": true,
	"vaco": true, "eliassen": true, "disys": true, "modis": true,
}

var staffingPhrases = []string{
	"robert half", "insight global", "apex systems", "beacon hill",
	"judge group", "motion recruitment", "kelly services", "michael page",
	"korn ferry", "russell reynolds", "spencer stuart",
}

// isStaffingCompany reports whether a looseCompany name identifies a staffing
// or recruiting agency.
func isStaffingCompany(company string) bool {
	if company == "" {
		return false
	}
	for _, w := range strings.Fields(company) {
		if staffingTokens[w] {
			return true
		}
	}
	padded := " " + company + " "
	for _, ph := range staffingPhrases {
		if strings.Contains(padded, " "+ph+" ") {
			return true
		}
	}
	return false
}

// mentionsEmployerCompany reports whether desc explicitly names employerCompany
// (at least 3 runes) as whole words.
func mentionsEmployerCompany(desc, employerCompany string) bool {
	if utf8.RuneCountInString(employerCompany) < 3 || desc == "" {
		return false
	}
	hay := " " + strings.Join(textsim.Words(desc, textsim.DefaultMaxBytes), " ") + " "
	return strings.Contains(hay, " "+employerCompany+" ")
}

type staffingRoleBucket struct {
	shingles map[uint64][]int
	wide     map[uint64]bool
}

type staffingIndex struct {
	byRole map[string][]int // role -> employer indices in rank order
	built  map[string]*staffingRoleBucket
}

func buildStaffingIndex(recs []*dupRec) *staffingIndex {
	byRole := map[string][]int{}
	for i, r := range recs {
		if r.tier != tierEmployer || r.company == "" || r.role == "" {
			continue
		}
		byRole[r.role] = append(byRole[r.role], i)
	}
	return &staffingIndex{byRole: byRole, built: map[string]*staffingRoleBucket{}}
}

func (ix *staffingIndex) bucket(role string, recs []*dupRec) *staffingRoleBucket {
	if b, ok := ix.built[role]; ok {
		return b
	}
	emps := ix.byRole[role]
	if len(emps) == 0 {
		ix.built[role] = nil
		return nil
	}
	limit := min(len(emps), NearDupStaffingMaxRoleEmployers)
	b := &staffingRoleBucket{shingles: map[uint64][]int{}, wide: map[uint64]bool{}}
	cos := map[uint64][]string{}
	for _, j := range emps[:limit] {
		r := recs[j]
		r.text()
		if len(r.shingle) == 0 {
			continue
		}
		// Sample shingles deterministically by hash value modulo stride so both
		// sides select the same subset of shingles regardless of map iteration order.
		for h := range r.shingle {
			if h%NearDupStaffingStride != 0 || b.wide[h] {
				continue
			}
			cs := cos[h]
			if !slices.Contains(cs, r.company) {
				if len(cs) >= NearDupStaffingMaxBucket {
					b.wide[h] = true
					delete(b.shingles, h)
					delete(cos, h)
					continue
				}
				cos[h] = append(cs, r.company)
			}
			b.shingles[h] = append(b.shingles[h], j)
		}
	}
	ix.built[role] = b
	return b
}

// staffingMatches finds employer postings ranked before job-board posting a
// with a's role under an unrelated company name via text-first shingle lookup,
// bounded to NearDupMaxCandidates. Only verified agency copies qualify: either
// a.company is a staffing agency or a's description explicitly mentions the
// employer's company name.
func staffingMatches(a *dupRec, i int, recs []*dupRec, ix *staffingIndex) []dupMatch {
	if ix == nil || a.tier != tierJobBoard || a.company == "" || a.role == "" {
		return nil
	}
	emps := ix.byRole[a.role]
	if len(emps) == 0 {
		return nil
	}
	agency := isStaffingCompany(a.company)
	if !agency {
		// Only scan for an explicit employer mention in a's description when
		// the role is specific (few employers) or a's description signals a
		// third-party listing ("client", "on behalf"), avoiding shingling
		// thousands of unrelated job-board postings.
		if len(emps) > 16 {
			low := strings.ToLower(truncateBytes(a.rec.Posting.Description, textsim.DefaultMaxBytes))
			if !strings.Contains(low, "client") && !strings.Contains(low, "on behalf") {
				return nil
			}
		}
		limit := min(len(emps), NearDupStaffingMaxRoleEmployers)
		mentioned := false
		seenCo := map[string]bool{}
		a.text()
		if a.shingle == nil {
			return nil
		}
		for _, j := range emps[:limit] {
			co := recs[j].company
			if j >= i || co == a.company || relatedCompany(a.company, co) || seenCo[co] {
				continue
			}
			seenCo[co] = true
			if mentionsEmployerCompany(a.desc, co) {
				mentioned = true
				break
			}
		}
		if !mentioned {
			return nil
		}
	} else {
		a.text()
		if a.shingle == nil {
			return nil
		}
	}
	b := ix.bucket(a.role, recs)
	if b == nil {
		return nil
	}
	hits := map[int]int{}
	for h := range a.shingle {
		if h%NearDupStaffingStride != 0 {
			continue
		}
		for _, j := range b.shingles[h] {
			if j >= i || recs[j].rec.Key == a.rec.Key || recs[j].company == a.company || relatedCompany(a.company, recs[j].company) {
				continue
			}
			hits[j]++
		}
	}
	if len(hits) == 0 {
		return nil
	}
	var out []dupMatch
	for j, n := range hits {
		if !agency && !mentionsEmployerCompany(a.desc, recs[j].company) {
			continue
		}
		out = append(out, dupMatch{j: j, score: float64(n)})
	}
	slices.SortFunc(out, func(x, y dupMatch) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(x.j, y.j))
	})
	if len(out) > NearDupMaxCandidates {
		out = out[:NearDupMaxCandidates]
	}
	return out
}
