package pipeline

import (
	"context"
	"math"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// Near-duplicate detection. The same role reaches the ledger more than once
// under keys no exact rule joins: a re-post with a new id, an agency and the
// employer, a job board's copy of an employer's posting, a title with and
// without "(Remote)". AnnotateNearDuplicates finds them by what the posting
// says (company, title, location, description) and either marks the
// lower-ranked one a duplicate or leaves an annotation that says how close two
// postings are. The rank puts an employer's own posting before any job board's
// copy, and then the earlier first seen first (see nearDupRank).
//
// It is an engine rule keyed on measured text overlap, not a model answer
// (CLAUDE.md Rule 7): only a near-total overlap at the same place demotes a
// posting; everything less is an annotation, and an uncertain pair keeps both.

const (
	// Annotation keys. Only the lower-ranked of two postings carries them.
	AnnDupCandidateOf = "dup.candidate_of" // key of a posting this one may repeat
	AnnDupSiblingOf   = "dup.sibling_of"   // key of the same role listed for another place
	AnnDupScore       = "dup.score"        // shingle overlap with that posting, two decimals
	AnnDupMethod      = "dup.method"       // on a Duplicate: how it was found
	AnnDupCosine      = "dup.cosine"       // the optional similarity's reading of a candidate pair
	// AnnDupVeto flags a lexical contrast mismatch ("seniority", "season",
	// "track", comma-separated) on a high-cosine candidate annotation. It only
	// annotates (Rule 7) for human and audit review.
	AnnDupVeto = "dup.veto"
	// AnnDupWidened, on a job board's copy folded onto an employer's posting,
	// names the gates the fold widened (see neardup_widen.go): some of
	// "company", "place", "text", "title", comma-separated in that order. A
	// fold under the strict gates carries none.
	AnnDupWidened = "dup.widened"
	// AnnDupContainment, on a fold with the "text" gate widened, is the
	// full-text containment (two decimals) that passed the bar; dup.score
	// stays the window overlap, which was under it.
	AnnDupContainment = "dup.containment"

	// DupMethodShingle is AnnDupMethod's value for a duplicate at the same
	// place (looseLocation equal).
	DupMethodShingle = "shingle"
	// DupMethodShingleBoard is AnnDupMethod's value for a job board's copy of
	// an employer's posting folded by the job-board place rule rather than the
	// strict one: places that do not conflict but are not equal
	// (boardPlaceFit, the "place" gate of AnnDupWidened included), and no other
	// gate widened.
	DupMethodShingleBoard = "shingle-board"
	// DupMethodBoardFit is AnnDupMethod's value for a job board's copy folded
	// with a company, text or title gate widened (AnnDupWidened names which),
	// so the audit draws those riskier folds as their own stratum.
	DupMethodBoardFit = "board-fit"
	// DupMethodBoardTextFit is AnnDupMethod's value for a job board's copy
	// posted under an unrelated or staffing-agency company name, matched via
	// the text-first rare-shingle index (AnnDupWidened includes "agency"), so
	// the audit draws agency folds as their own stratum.
	DupMethodBoardTextFit = "board-text-fit"
	// DupMethodExactIdentity is AnnDupMethod's value for a job board's copy
	// folded onto an employer's posting by shared normalized identity URL or
	// cross-ATS requisition ID rather than lexical shingle overlap.
	DupMethodExactIdentity = "exact-identity"

	// NearDupTitleMin is the token overlap two loose titles need to be compared.
	NearDupTitleMin = 0.8
	// NearDupDuplicate is the description overlap, at the same place, that
	// makes the lower-ranked posting a Duplicate (or, at another place, a
	// sibling).
	NearDupDuplicate = 0.90
	// NearDupCandidate is the least description overlap worth an annotation.
	NearDupCandidate = 0.60
	// NearDupShingleWords is the shingle length.
	NearDupShingleWords = 5
	// NearDupMinWords is how many words a description needs to be compared at
	// all: two empty or boilerplate stubs are not "the same text".
	NearDupMinWords = 30
	// NearDupMaxCandidates bounds the postings one posting is scored against.
	NearDupMaxCandidates = 50
	// NearDupDeadline bounds the stage's comparing: the pre-warm and the
	// decisions, not the ledger read before them or the writes after.
	NearDupDeadline = 2 * time.Second
	// NearDupSimilarityShare is the share of the stage's deadline the optional
	// similarity may spend, all its readings together: the shingle pass always
	// keeps the rest.
	NearDupSimilarityShare = 0.5
	// NearDupSimilarityBreaker is how many similarity errors in a row stop the
	// readings for the rest of the stage.
	NearDupSimilarityBreaker = 3
	// NearDupSemanticCandidateCos is the minimum cosine for annotating a
	// digested job-board posting against a same-country employer posting via
	// cached vectors when no lexical candidate matched.
	NearDupSemanticCandidateCos = 0.88
	// NearDupVetoMinCos is the minimum cosine at which JobLexicalVeto is
	// recorded as AnnDupVeto on a candidate annotation.
	NearDupVetoMinCos = 0.88

	maxLooseTitleBytes   = 512
	maxLooseCompanyBytes = 256
)

// NearDupOptions configures AnnotateNearDuplicates; the zero value is valid.
type NearDupOptions struct {
	// Protected names postings that must never be demoted (the user's marks).
	// A protected posting that would be a duplicate is annotated as a candidate.
	Protected func(posting.Key) bool
	// WorkedOn says whether a digested posting (copy) the owner has done
	// something with beyond a mark (a resume or letter built for it, a
	// would_apply label, a re-triage reading, ...) must stay rather than fold
	// onto survivor, the posting it would be a Duplicate of: the owner's work
	// on the copy may or may not already live on the survivor, and the caller
	// decides. It is asked only about a would-be duplicate, and protects
	// browsable postings only (posting.Status.Browsable, job-board and
	// employer): one the Jobs views already list may have been worked on, and
	// is never demoted then. A posting not yet triaged is protected by
	// Protected alone. Nil protects nothing more; a caller that
	// could not read what the owner worked on passes one that protects every
	// posting.
	WorkedOn func(copy, survivor posting.Key) bool
	// CanCarryOver, when set, is a read-only check reporting whether a
	// WorkedOn Digested job-board copy holds only carryover-eligible work so
	// wrong-way fold repair can reopen an employer posting folded under it.
	// Unlike CarryOver, it never writes to disk; AnnotateNearDuplicates still
	// calls WorkedOn and CarryOver fail-closed before demoting the copy.
	CanCarryOver func(copy, survivor posting.Key) bool
	// CarryOver, when set, is called for a digested job-board duplicate that
	// WorkedOn protected (and Protected did not) to try carrying its work (such
	// as a current re-triage reading) over to survivor so the copy can fold.
	// Returning true folds the copy and counts it under
	// DigestedBoardCarriedOver; returning false fails closed and keeps the copy
	// under DigestedBoardKept.
	CarryOver func(copy, survivor posting.Key) bool
	// Similarity is an optional second opinion on a candidate pair (an embedding
	// cosine over the two postings' titles and normalized descriptions). It only
	// annotates (AnnDupCosine): no status depends on it. Nil means not
	// configured, and the report says so. An error or ok=false leaves the pair
	// without a reading and is counted.
	//
	// Its readings have their own budget, NearDupSimilarityShare of the
	// deadline, which each call's ctx carries. Once the budget is spent, or
	// NearDupSimilarityBreaker errors come in a row, the remaining pairs are not
	// read (SimilaritySkipped) and the shingle pass goes on. A Similarity that
	// ignores ctx can still outrun the stage's deadline.
	Similarity func(ctx context.Context, titleA, descA, titleB, descB string) (cos float64, ok bool, err error)
	// CachedVector returns the cached unit embedding vector for a posting's
	// title and description without calling the embedder, or nil, false on a
	// cache miss. When set, digested job-board postings that matched no lexical
	// candidate are searched against cached same-country employer vectors inside
	// the digested similarity budget. Only annotates (Rule 7). The stage only
	// reads the slice it returns, so it may be the cache's own (shared, never
	// copied: semantic.NewCachedDupVectorLookup).
	CachedVector func(title, desc string) ([]float32, bool)
	// DigestedSimilarityBudget is an optional dedicated similarity budget for
	// digested job-board postings (bounded by Deadline). When zero, digested
	// job-board postings consume whatever remains of the primary similarity
	// budget after all untriaged open postings finish.
	DigestedSimilarityBudget time.Duration
	// Deadline bounds the stage; zero is NearDupDeadline, and a negative value
	// is an already-expired deadline (for tests).
	Deadline time.Duration
	// clock is the stage's reading of the time for its deadline and its
	// similarity budgets (time.Now when nil). Tests set it to move time from
	// inside the work they cut short.
	clock func() time.Time
	// noted, when set, is told each posting the stage notes instead of
	// demoting it: waiting for its survivor, or kept for the owner's marks or
	// work. Some of these write no annotation (a digested employer posting is
	// fold-only), so tests read the per-posting decision here. Unset in
	// production.
	noted func(copy posting.Key, waiting bool)
	// SkipRepair skips the wrong-way fold repair pass at the start of
	// AnnotateNearDuplicates. Set this when the caller already ran
	// RepairWrongWayFolds before reading owner-work state.
	SkipRepair bool
}

// NearDupReport says what one stage did, and how much of the ledger it read.
type NearDupReport struct {
	// Records are the open postings (not dead, duplicate or dropped) with a
	// company and a title that the stage indexed: every one can be a survivor.
	Records int
	// Subjects are the Records the stage may demote or annotate: every
	// posting not yet digested, every digested job-board posting
	// (DigestedBoardSubjects of them), and every digested employer posting
	// (DigestedEmployerSubjects of them, fold-only under strict rules).
	Subjects, DigestedBoardSubjects, DigestedEmployerSubjects int
	// Examined is how many Subjects were decided before the stage stopped.
	Examined int
	Compared int // pairs scored
	Skipped  int // pairs with a description under NearDupMinWords: not scored
	// Duplicates were marked Duplicate; Siblings and Candidates carry the
	// annotation after the run (new or not).
	Duplicates, Siblings, Candidates int
	// DigestedBoardDuplicates is the part of Duplicates that were digested
	// job-board postings; DigestedBoardCarriedOver is the part of those whose
	// work (such as a current re-triage reading) was carried over to the
	// survivor before folding; DigestedBoardKept counts the digested job-board
	// postings that would have been Duplicates but were kept because the owner
	// had worked on them (Protected or WorkedOn); a same-company match is
	// annotated as a candidate, a related-company one with nothing.
	DigestedBoardDuplicates, DigestedBoardCarriedOver, DigestedBoardKept int
	// DigestedBoardWaiting counts the digested job-board postings that match
	// a posting not yet digested (a Duplicate's text, role and place) and no
	// digested one: they are not demoted this run, because a survivor not yet
	// shown could still be dropped by triage or an exclusion, which would hide
	// the copy the owner has seen. A same-company match carries the candidate
	// annotation (a related-company one nothing), and they fold on a later
	// run, once the survivor is digested. A copy whose strict survivor is not
	// yet digested waits for it even when a widened survivor is digested.
	DigestedBoardWaiting int
	// DigestedEmployerDuplicates is the part of Duplicates that were digested
	// employer postings (folded under strict rules only); DigestedEmployerKept
	// counts digested employer postings kept because of Protected or WorkedOn;
	// DigestedEmployerWaiting counts digested employer postings whose only
	// strict match is not yet digested. Digested employer postings are
	// fold-only and carry no candidate or sibling annotations.
	DigestedEmployerDuplicates, DigestedEmployerKept, DigestedEmployerWaiting int
	// PlaceWidened is the part of Duplicates that a job board's copy of an
	// employer's posting became under boardPlaceFit rather than equal places
	// (dup.method DupMethodShingleBoard, or DupMethodBoardFit when it needed a
	// company, text or title widening too); PlaceFitWidened the part of those
	// that needed a state or area-text fit ("place" in AnnDupWidened).
	PlaceWidened, PlaceFitWidened int
	// CompanyWidened, TextWidened and TitleWidened are the Duplicates whose
	// fold needed a related company name, the full-text containment, or a cut
	// or normalized title ("company", "text", "title" in AnnDupWidened). A fold
	// can need several; every fold that needs one of these is dup.method
	// DupMethodBoardFit (unless it also needed the staffing-agency index, which
	// is DupMethodBoardTextFit).
	CompanyWidened, TextWidened, TitleWidened int
	// WrongWayRepaired counts closed Duplicate employer postings whose
	// duplicate_of pointed to an open job-board survivor that the pre-index
	// repair pass reopened before indexing.
	WrongWayRepaired int
	// AgencyFolds is the part of Duplicates folded via the text-first staffing
	// index under an unrelated company name (dup.method DupMethodBoardTextFit,
	// "agency" in AnnDupWidened).
	AgencyFolds int
	// ExcerptFolds is the part of Duplicates folded via the below-ratio
	// non-opening board-excerpt containment rule.
	ExcerptFolds int
	// TwoSidedBodyFolds is the part of Duplicates folded via the exact-match
	// two-sided non-opening body containment fallback.
	TwoSidedBodyFolds int
	// ExactRoleRescued is the part of Duplicates whose survivor was rescued by
	// exact roleTitle lookup (below NearDupTitleMin) or exact-role / place
	// prioritization ahead of the NearDupMaxCandidates cap.
	ExactRoleRescued int
	Written          int // ledger events appended; 0 when nothing changed
	// RelatedSkipped counts job-board postings whose related-company lookup
	// the guard cut (NearDupRelatedMaxNames): a key too many names share was
	// not searched, or the name was related to too many employer names and
	// took no related match. Such a posting may still be a related copy.
	RelatedSkipped int
	// CandidatesCapped counts postings with more title matches than
	// NearDupMaxCandidates: only the closest were scored. RelatedCapped
	// counts job-board postings with more employer postings of their role
	// under a related company name than that: only the highest ranked were
	// scored.
	CandidatesCapped, RelatedCapped int
	// Partial means the deadline cut the stage short: the postings after
	// Examined were not looked at and keep whatever annotations they had.
	Partial bool
	// PartialInSimilarity means the deadline that cut the stage ran out during
	// a similarity reading; otherwise a Partial cut came in the shingle pass.
	PartialInSimilarity bool
	// SimilarityConfigured is false when no Similarity was supplied.
	SimilarityConfigured bool
	// SimilarityErrors counts readings that failed: the similarity returned
	// an error. SimilarityFirstError is the first of them, one line of at most
	// maxSimilarityErrorRunes, so a run report can say what failed.
	SimilarityErrors     int
	SimilarityFirstError string
	// SimilarityNoData counts pairs the similarity answered with no reading
	// and no error: a blank description, or two that reduce to the same
	// embedded text. Nothing could be compared, which says nothing about the
	// similarity's health; before 2026-12-04 these were counted as errors and
	// put an "N similarity error(s)" attention line on runs where nothing
	// had failed.
	SimilarityNoData int
	// SimilaritySkipped counts open candidate pairs left without a reading
	// because the similarity's budget ran out (SimilarityBudgetSpent) or its
	// breaker opened (SimilarityBreakerOpen); a reading the budget cut off
	// mid-way is one of them. Their statuses and shingle annotations are decided
	// as usual.
	SimilaritySkipped int
	// DigestedSimilarityRead counts digested job-board postings that received a
	// cosine reading (lexical candidate or cached semantic candidate);
	// DigestedSimilaritySkipped counts those skipped because the digested
	// similarity budget ran out or the breaker opened; DigestedSemanticCandidates
	// counts those matched via cached same-country semantic lookup; DigestedVetoed
	// counts digested board candidates flagged with AnnDupVeto.
	DigestedSimilarityRead     int
	DigestedSimilaritySkipped  int
	DigestedSemanticCandidates int
	DigestedVetoed             int
	// Shingled counts the descriptions read and shingled, the work the
	// deadline is spent on. A posting whose title matches none ranked before it
	// at its company is never read, so this stays far under Records on a ledger of
	// unrelated postings.
	Shingled              int
	SimilarityBudgetSpent bool
	SimilarityBreakerOpen bool
	// SetupTook is the ledger read and the per-posting preparation, which the
	// deadline does not bound; CompareTook is the comparing it does bound (the
	// pre-warm and the decisions), and SimilarityTook the part of that spent in
	// readings. A Partial report says by these where its time went.
	SetupTook, CompareTook, SimilarityTook time.Duration
	// DigestedSimilarityTook is the part of SimilarityTook spent on digested
	// job-board postings (readings and semantic searches), the time the
	// digested similarity budget is charged.
	DigestedSimilarityTook time.Duration
}

// legalSuffixes are dropped from the end of a company name.
var legalSuffixes = map[string]bool{
	"inc": true, "llc": true, "ltd": true, "corp": true, "co": true, "gmbh": true, "plc": true,
	"corporation": true, "incorporated": true,
}

const reqIDToken = `(?:[a-z]{1,3}-?\d{4,}|\d{5,})`

var (
	bracketed   = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]|\{[^}]*\}`)
	modeTail    = regexp.MustCompile(`\s[-–—|]\s*(remote|hybrid|on-?site)\s*$`)
	modeBracket = regexp.MustCompile(`[(\[{]\s*(remote|hybrid|on-?site)\s*[)\]}]`)
	// modeCommaTail is a work mode written after a comma at the title's end
	// ("Platform Engineer, Onsite"): read by titleWorkModes only, so it can
	// keep two jobs apart but never makes two titles match.
	modeCommaTail = regexp.MustCompile(`,\s*(remote|hybrid|on-?site)\s*$`)
	// A requisition id has a letter prefix ("R-20431") or five or more digits; a
	// bare four-digit number is usually a year ("Intern (Summer 2027)") and stays.
	reqID    = regexp.MustCompile(`\b` + reqIDToken + `\b`)
	reqWhole = regexp.MustCompile(`^` + reqIDToken + `$`)
	reqTail  = regexp.MustCompile(`(?:(?:\s*[-–—|,]\s*|\s+)` + reqIDToken + `\b|\s*(?:[-–—|,]\s*)?(?:\(\s*` + reqIDToken + `\s*\)|\[\s*` + reqIDToken + `\s*\]|\{\s*` + reqIDToken + `\s*\}))\s*$`)
)

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

// stripTrailingReqID removes trailing requisition ids along with their leading
// separator or enclosing brackets so end-anchored work-mode regexes still match.
//
// The separator form can take an id's own hyphen for a separator ("r-20431"
// read as "r" + "-20431"), leaving the id's letter prefix behind as a title
// word, so two titles that are only different ids would share the role title
// "r". When the letters glued to the match's start complete a whole id (and
// are not the end of a longer word), the cut widens to the whole id.
func stripTrailingReqID(s string) string {
	for hasDigit(s) {
		loc := reqTail.FindStringIndex(s)
		if loc == nil {
			return s
		}
		start := loc[0]
		j := start
		for j > 0 && start-j < 3 && isASCIILetter(s[j-1]) {
			j--
		}
		if j < start && (j == 0 || !isASCIIAlnum(s[j-1])) && reqWhole.MatchString(strings.TrimSpace(s[j:loc[1]])) {
			start = j
		}
		s = s[:start] + s[loc[1]:]
	}
	return s
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isASCIIAlnum(c byte) bool { return isASCIILetter(c) || c >= '0' && c <= '9' }

// looseCompany is a company name without punctuation and legal suffixes.
func looseCompany(s string) string {
	ws := textsim.Words(truncateBytes(s, maxLooseCompanyBytes), maxLooseCompanyBytes)
	for len(ws) > 1 && legalSuffixes[ws[len(ws)-1]] {
		ws = ws[:len(ws)-1]
	}
	return strings.Join(ws, " ")
}

// looseTitleWords are the words of a title that name the role: without
// bracketed segments, a trailing work-mode tag and requisition numbers.
func looseTitleWords(s string) []string {
	s = strings.ToLower(truncateBytes(s, maxLooseTitleBytes))
	s = bracketed.ReplaceAllString(s, " ")
	s = stripTrailingReqID(s)
	s = modeTail.ReplaceAllString(s+" ", " ")
	s = reqID.ReplaceAllString(s, " ")
	return strings.Fields(posting.NormTitle(s))
}

// roleTitle is a title reduced only by what never changes the job: case,
// punctuation (except language punctuation preserved by posting.NormTitle:
// "c++", "c#", ".net"), a work-mode tag ("(Remote)", " - Hybrid"), requisition
// numbers, and exact-synonym abbreviations ("sr" -> "senior", "jr" -> "junior",
// "mgr" -> "manager", "eng" -> "engineer", "swe" -> "software engineer").
// Seniority words and other bracketed qualifiers stay, so two titles are equal
// here only when they name the same role.
func roleTitle(s string) string {
	s = strings.ToLower(truncateBytes(s, maxLooseTitleBytes))
	s = modeBracket.ReplaceAllString(s, " ")
	s = stripTrailingReqID(s)
	s = modeTail.ReplaceAllString(s+" ", " ")
	s = reqID.ReplaceAllString(s, " ")
	ws := strings.Fields(posting.NormTitle(s))
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		switch w {
		case "sr":
			out = append(out, "senior")
		case "jr":
			out = append(out, "junior")
		case "mgr":
			out = append(out, "manager")
		case "eng":
			out = append(out, "engineer")
		case "swe":
			out = append(out, "software", "engineer")
		default:
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// remoteScopeTokens normalizes a Location.RemoteScope string into sorted,
// distinct canonical tokens.
func remoteScopeTokens(scope string) []string {
	if scope == "" {
		return nil
	}
	var parts []string
	for _, s := range strings.Split(scope, ",") {
		if norm := location.NormArea(s); norm != "" {
			parts = append(parts, norm)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}

// remoteScopeKey normalizes a Location.RemoteScope string into a canonical
// comma-joined key so equivalent scopes in different orders compare equal.
func remoteScopeKey(scope string) string {
	return strings.Join(remoteScopeTokens(scope), ",")
}

// looseLocation is a posting's places folded the way internal/location
// compares them, marked "remote" (with its normalized remote scope, when
// stated) when the role is remote; text that names no place and no remote
// scope compares as written. A remote role keeps its places ("Remote - Texas"
// is not "Remote - Georgia"). Only equality is meaningful.
func looseLocation(p posting.Posting) string {
	loc := location.Parse(p.Location, p.Remote)
	return looseLocationOf(loc, placeKeys(loc), p.Location)
}

// looseLocationOf is looseLocation for a location already parsed (loc, with
// its placeKeys parts) from text, so parsePlace does not parse it twice.
func looseLocationOf(loc location.Location, parts []string, text string) string {
	scope := remoteScopeKey(loc.RemoteScope)
	var out string
	if len(parts) == 0 {
		if !loc.Remote || scope == "" {
			out = "text:" + location.NormArea(text)
		}
	} else {
		out = strings.Join(parts, ";")
	}
	if loc.Remote {
		if scope != "" {
			out = "remote(" + scope + "):" + out
		} else {
			out = "remote:" + out
		}
	}
	return out
}

func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

type dupRec struct {
	rec         ledger.Record
	company     string
	title       textsim.Set
	cutTitle    textsim.Set // a cut title's words without its open bracket (cutTitleLookup), for employer postings only; nil when the same as title
	role        string      // roleTitle: equal only for the same role, seniority and bracketed qualifier
	normRole    string      // normRoleTitle: deterministically normalized role for job-board-to-employer title widening
	loc         string
	desc        string // the board's text (srcutil.SourceText), for the optional similarity
	read        bool   // text() ran: the description was read (and shingled, if long enough)
	shingle     textsim.Set
	words       int
	once        sync.Once
	cands       []dupMatch
	capped      bool
	rels        []dupMatch // relatedMatches, with cands
	relCapped   bool
	candsReady  bool
	full        []uint64 // fullText: the whole text's shingles, sorted
	fullWords   int      // fullText: the whole text's length in words
	fullDone    bool
	body        []uint64 // bodyShingles: non-opening body shingles, sorted
	bodyDone    bool
	relSkipped  bool // relatedMatches: the guard left some of the lookup out
	relSqWide   bool // relatedScan: a crowded key passed over after a squash hit
	cutOK       bool // markCutTitles: a cut title the cut-title rule may read as one
	plOnce      sync.Once
	pl          *placeParse // place: the location parsed once, for boardPlaceFit
	tier        int8        // tierEmployer or tierJobBoard (boardOfPosting)
	board       string      // canonical job-board name (boardOfPosting); "" for tierEmployer
	subj        subjKind    // what the stage may do to it (subjectOf)
	urls        []string    // urlKeys: normalized identity links
	reqs        []string    // requisitionIDs: folded, sorted union of requisition IDs
	reqsAuth    []string    // classifyRequisitions.auth: authoritative employer requisition IDs
	reqsStrong  []string    // classifyRequisitions.strong: key and req_id requisition IDs
	reqsLink    []string    // classifyRequisitions.link: job numbers on non-aggregator links
	reqsBoard   []string    // classifyRequisitions.boardLocal: board-local query-parameter listing IDs
	fallback    posting.Key // FallbackKey(company, title, location); "" on error
	srcDesc     string      // sourceDesc: SourceText cached without shingling
	srcDescDone bool
	modes       uint8 // workModes: the title's explicit work-mode bits
	modesDone   bool
	fpOnce      sync.Once
	fp          []uint64 // bottomKFP: sorted bottom-K 5-word shingle hashes, lazily cached
}

// boardName returns the canonical job-board name for d, using the cached field
// populated by buildRec and falling back to posting.SourceOfPosting if a
// tierJobBoard struct literal (such as in unit tests) left board empty.
func (d *dupRec) boardName() string {
	if d.board != "" {
		return d.board
	}
	if d.tier != tierJobBoard {
		return ""
	}
	return posting.SourceOfPosting(d.rec.Key, d.rec.Posting.SourceHost).Name
}

// workModes returns titleWorkModes of the posting's title, read once. Only
// called from the decide phase, like sourceDesc.
func (d *dupRec) workModes() uint8 {
	if !d.modesDone {
		d.modes = titleWorkModes(d.rec.Posting.Title)
		d.modesDone = true
	}
	return d.modes
}

// conflictingModes reports whether a and b state explicit, mutually exclusive
// work modes (conflictingWorkMode over the cached bits).
func conflictingModes(a, b *dupRec) bool {
	return workModesConflict(a.workModes(), b.workModes())
}

// conflictingLexicalRequisitions reports whether postings a and b carry
// disjoint comparable requisition IDs that block a lexical Duplicate fold:
//
//   - Disjoint strong requisition IDs (reqsStrong: a key's requisition or a
//     req_id parameter) always conflict across every tier.
//   - Shared authoritative requisition IDs (reqsAuth) prove the same employer
//     requisition and never conflict, even when board-local listing IDs differ.
//   - Disjoint careers-site job numbers (reqsLink) conflict with each other,
//     never with a strong ID: a careers site's ?job_id= is its own number, not
//     the requisition a key carries.
//   - For same-source job-board pairs (both tierJobBoard on the same canonical
//     job board), disjoint board-local query-parameter IDs (reqsBoard) also
//     conflict.
//   - For cross-tier (job board onto employer) and cross-board pairs,
//     board-local query-parameter IDs are ignored so board-internal job numbers
//     do not block valid deduplication.
//
// This intentionally differs from exact-URL conflict checks in
// reconcile_identity.go (urlClaim, markURLTwins) and exactIdentityCandidates,
// which continue to run conflictingRequisitions over the full requisitionIDs
// union (a.reqs, b.reqs) because two records sharing an exact normalized URL
// with disjoint job-naming parameters are distinct listings.
func conflictingLexicalRequisitions(a, b *dupRec) bool {
	if conflictingRequisitions(a.reqsStrong, b.reqsStrong) {
		return true
	}
	if sharesRequisition(a.reqsAuth, b.reqsAuth) {
		return false
	}
	// A careers site's job number is weighed only against another link's
	// job number, never against a key's or req_id requisition.
	if conflictingRequisitions(a.reqsLink, b.reqsLink) {
		return true
	}
	if a.tier == tierJobBoard && b.tier == tierJobBoard {
		ba, bb := a.boardName(), b.boardName()
		if ba != "" && ba == bb && conflictingRequisitions(a.reqsBoard, b.reqsBoard) {
			return true
		}
	}
	return false
}

// NearDupDescription returns the canonical description text used for
// near-duplicate matching, vector warming, and similarity scoring:
// srcutil.SourceTextFor(recordATS(r), r.Posting.Description), which strips
// adapter-synthesized boilerplate such as Dice's trailing Skills line without
// mutating the stored posting description.
func NearDupDescription(r ledger.Record) string {
	return srcutil.SourceTextFor(recordATS(r), r.Posting.Description)
}

// sourceDesc returns NearDupDescription(d.rec) without shingling or marking
// d.read. Only called from the decide phase.
func (d *dupRec) sourceDesc() string {
	if d.read {
		return d.desc
	}
	if !d.srcDescDone {
		d.srcDesc = NearDupDescription(d.rec)
		d.srcDescDone = true
	}
	return d.srcDesc
}

// place is the record's location parsed for boardPlaceFit, once. It is safe
// for concurrent calls from the pre-warm workers and the decide phase.
func (d *dupRec) place() *placeParse {
	d.plOnce.Do(func() {
		d.pl = parsePlace(d.rec.Posting)
	})
	return d.pl
}

// bottomKShinglesStream is streamBottomKShingles; tests may swap it to verify
// zero fingerprinting on uncapped lookups.
var bottomKShinglesStream = streamBottomKShingles

// bottomKFP returns the record's sorted bottom-K 5-word description shingle
// hashes, computed once via streamBottomKShingles. Safe for concurrent calls
// from pre-warm workers and the decide phase.
func (d *dupRec) bottomKFP() []uint64 {
	d.fpOnce.Do(func() {
		var buf [nearDupAgencyFingerprints]uint64
		got := bottomKShinglesStream(recordATS(d.rec), d.rec.Posting.Description, textsim.DefaultMaxBytes, nearDupAgencyFingerprints, buf[:0])
		if len(got) > 0 {
			d.fp = slices.Clone(got)
			slices.Sort(d.fp)
		}
	})
	return d.fp
}

// text computes the description side of a record once.
func (d *dupRec) text() {
	d.once.Do(func() {
		d.read = true
		d.desc = NearDupDescription(d.rec)
		ws := textsim.Words(d.desc, textsim.DefaultMaxBytes)
		d.words = len(ws)
		if d.words >= NearDupMinWords {
			if s := textsim.Shingles(ws, NearDupShingleWords); len(s) >= NearDupMinWords-NearDupShingleWords+1 {
				d.shingle = s
			}
		}
	})
}

type titleToken struct {
	company string
	hash    uint64
}

type roleKey struct {
	company string
	role    string
}

type dupMatch struct {
	j           int
	score       float64 // the window overlap (Jaccard)
	exact       bool    // matched by exact identity (normalized URL or shared requisition ID)
	widened     bool    // a duplicate by boardPlaceFit, not equal places
	widen       uint8   // the gates a job-board fold widened (widenCompany, ...)
	contain     float64 // the containment, when widen has widenText
	excerpt     bool    // matched via below-ratio non-opening excerpt containment
	twoSided    bool    // matched via exact-match two-sided non-opening body containment
	exactRescue bool    // candidate rescued by exact roleTitle lookup or exact-role/place cap priority
	ambiguous   bool    // agency candidate matched only cross-employer (ambiguous) shingles
}

func better(a dupMatch, have dupMatch, haveOK bool) bool {
	return !haveOK || a.score > have.score || a.score == have.score && a.j < have.j
}

// AnnotateNearDuplicates compares the open postings (not dead, duplicate or
// dropped, digested ones included) and records what it finds. Postings are
// ranked by nearDupRank (an employer's own posting before a job board's copy,
// then the earlier first seen), and a subject (subjectOf: a posting not yet
// digested, or a digested job-board posting) is compared with the postings
// ranked before it:
//
//   - a subject whose company (loosely) and title (loosely, token overlap of
//     at least NearDupTitleMin) match a posting ranked before it and whose
//     descriptions overlap by NearDupDuplicate or more, with the same role
//     (roleTitle) at the same place, becomes a Duplicate of it; for a job
//     board's copy of an employer's posting, places that do not conflict
//     (boardPlaceFit) will do, and the event says so (DupMethodShingleBoard);
//   - a job board's copy of an employer's posting may also fold under a
//     related company name, a place written another way, a text one side
//     wraps (full-text containment) or a cut title, each widening named in
//     AnnDupWidened (neardup_widen.go); a related company name only ever
//     makes a Duplicate, never an annotation;
//   - the same role at another place is that role's sibling (AnnDupSiblingOf),
//     never a duplicate: one requisition posted per city is several jobs;
//   - any other overlap of NearDupCandidate or more (a different seniority or
//     bracketed qualifier on one templated JD included) is a candidate
//     (AnnDupCandidateOf and AnnDupScore), kept as it is.
//
// Only subjects are demoted or annotated; an employer's digested posting is
// only ever a survivor. Descriptions under NearDupMinWords are not compared. A
// posting the user protected is never demoted, nor a digested job-board
// posting the owner worked on (WorkedOn). Annotations are recomputed each run and only the
// differences are written, so a rerun over an unchanged ledger writes nothing.
// The comparing is bounded by NearDupDeadline; the ledger read and preparation
// before it, linear in the ledger, and the writes of the events it decides
// after it are bounded by ctx alone (neither says anything about how much
// comparing is left). A deadline in the comparing is reported (Partial):
// the postings not yet digested are decided first, newest first, then the
// digested job-board ones, and those not reached keep what they had. A
// cancelled ctx is an error.
func AnnotateNearDuplicates(ctx context.Context, led ledger.Ledger, now time.Time, opt NearDupOptions) (NearDupReport, error) {
	rep := NearDupReport{SimilarityConfigured: opt.Similarity != nil || opt.CachedVector != nil}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	deadline := opt.Deadline
	if deadline == 0 {
		deadline = NearDupDeadline
	}
	// The ledger read and the preparation below are linear in the ledger and
	// not charged to the deadline, as the writes are not: on a loaded machine
	// copying a large ledger alone took a second of the two.
	setupStart := time.Now()

	policy := survivorPolicy{Protected: opt.Protected, WorkedOn: opt.WorkedOn, CanCarryOver: opt.CanCarryOver, CarryOver: opt.CarryOver}
	all := led.All()
	var repaired map[posting.Key]ledger.Record
	if !opt.SkipRepair {
		var repairedN int
		var err error
		repaired, repairedN, err = repairWrongWayFolds(ctx, led, all, now, policy)
		rep.WrongWayRepaired = repairedN
		rep.Written += repairedN
		if err != nil {
			return rep, err
		}
	}

	// Every open posting is indexed: it can be a survivor. Which of them the
	// stage may demote or annotate is its subject kind (subjectOf). Existing
	// Duplicates are indexed in dups and dupChildren so reparenting and legacy
	// chain compaction run in the write phase without re-reading the ledger.
	var raw, closedRecs []ledger.Record
	var seenRepaired map[posting.Key]bool
	if len(repaired) > 0 {
		seenRepaired = make(map[posting.Key]bool, len(repaired))
	}
	dups := map[posting.Key]ledger.Record{}
	var dupKeys []posting.Key
	dupChildren := map[posting.Key][]posting.Key{}
	for _, r := range all {
		if reopened, ok := repaired[r.Key]; ok {
			if seenRepaired[r.Key] {
				continue
			}
			seenRepaired[r.Key] = true
			r = reopened
		}
		if r.Status == posting.Duplicate {
			if _, seen := dups[r.Key]; !seen {
				dups[r.Key] = r
				dupKeys = append(dupKeys, r.Key)
				if of := posting.Key(r.Annotations[DuplicateOfKey]); of != "" {
					dupChildren[of] = append(dupChildren[of], r.Key)
				}
			}
		}
		if r.Posting.Company == "" || r.Posting.Title == "" {
			continue
		}
		if closed(r.Status) {
			closedRecs = append(closedRecs, r) // read by markCutTitles alone
			continue
		}
		raw = append(raw, r)
	}
	recs := make([]*dupRec, len(raw))
	buildRec := func(i int) {
		r := raw[i]
		tier, board := boardOfPosting(r.Key, r.Posting.SourceHost)
		pl := parsePlace(r.Posting)
		fk, _ := posting.FallbackKey(r.Posting.Company, r.Posting.Title, r.Posting.Location)
		cr := classifyRequisitions(r.Key, r.Posting)
		recs[i] = &dupRec{
			rec: r, company: looseCompany(r.Posting.Company),
			title: textsim.TokenSet(looseTitleWords(r.Posting.Title)),
			role:  roleTitle(r.Posting.Title), normRole: normRoleTitle(r.Posting.Title),
			loc: pl.loose, pl: pl,
			tier: tier, board: board, subj: subjectOf(r.Status, tier),
			urls: urlKeys(r.Posting), reqs: cr.all, reqsAuth: cr.auth, reqsStrong: cr.strong, reqsLink: cr.link, reqsBoard: cr.boardLocal, fallback: fk,
		}
		if lk := cutTitleLookup(r.Key, r.Posting.Title); lk != r.Posting.Title {
			recs[i].cutTitle = textsim.TokenSet(looseTitleWords(lk))
		}
	}
	if workers := min(runtime.GOMAXPROCS(0), 8, len(raw)); workers <= 1 || len(raw) < 32 {
		for i := range raw {
			buildRec(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(raw) {
						return
					}
					buildRec(i)
				}
			}()
		}
		wg.Wait()
	}
	markCutTitles(recs, closedRecs)
	closedRecs = nil
	slices.SortFunc(recs, nearDupRank)
	rep.Records = len(recs)
	order := decideOrder(recs)
	rep.Subjects = len(order)
	for _, i := range order {
		switch recs[i].subj {
		case subjDigestedBoard:
			rep.DigestedBoardSubjects++
		case subjDigestedEmployer:
			rep.DigestedEmployerSubjects++
		}
	}

	// The title index holds every posting; titleMatches keeps the ones ranked
	// before. roleIndex gives direct exact-role lookup per company so
	// NearDupTitleMin never excludes an identical roleTitle; normRoleIndex
	// maps employer postings by normalized role for job-board copies.
	index := map[titleToken][]int{}
	roleIndex := map[roleKey][]int{}
	normRoleIndex := map[roleKey][]int{}
	urlIndex := map[string][]int{}
	reqIndex := map[string][]int{}
	reqEmpNames := map[string][]string{}
	reqWide := map[string]bool{}
	for i, a := range recs {
		for _, u := range a.urls {
			urlIndex[u] = append(urlIndex[u], i)
		}
		for _, req := range a.reqs {
			reqIndex[req] = append(reqIndex[req], i)
			if a.tier == tierEmployer && a.company != "" && !reqWide[req] {
				names := reqEmpNames[req]
				if !slices.Contains(names, a.company) {
					if len(names) >= NearDupRelatedMaxNames {
						reqWide[req] = true
						delete(reqEmpNames, req)
					} else {
						reqEmpNames[req] = append(names, a.company)
					}
				}
			}
		}
		if a.company == "" {
			continue
		}
		for h := range a.title {
			index[titleToken{a.company, h}] = append(index[titleToken{a.company, h}], i)
		}
		if a.role != "" {
			roleIndex[roleKey{a.company, a.role}] = append(roleIndex[roleKey{a.company, a.role}], i)
		}
		if a.tier == tierEmployer && a.normRole != "" {
			normRoleIndex[roleKey{a.company, a.normRole}] = append(normRoleIndex[roleKey{a.company, a.normRole}], i)
		}
	}
	relIndex := buildRelIndex(recs)
	agIndex := newAgencyIndex(recs)
	rep.SetupTook = time.Since(setupStart)
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	compareStart := opt.now()
	deadlineAt := compareStart.Add(deadline)
	sctx, cancel := context.WithDeadline(ctx, deadlineAt)
	defer cancel()

	// Pre-compute titleMatches and pre-warm shingles across CPU cores for the
	// subjects in the order decide takes them (decideOrder), only for those that
	// actually have a title match ranked before them (overlap >=
	// NearDupTitleMin), bounded to at most half the stage deadline. That bounds
	// the pre-warm only; it does not reserve time for decide, which guarantees
	// the newest posting its own way (see decide).
	if sctx.Err() == nil && opt.now().Before(deadlineAt) && len(order) >= 32 && deadline > 0 {
		if workers := min(runtime.GOMAXPROCS(0), 8, len(order)); workers > 1 {
			wctx, wcancel := context.WithTimeout(sctx, min(deadline/2, 500*time.Millisecond))
			var next atomic.Int64
			var wg sync.WaitGroup
			wg.Add(workers)
			for range workers {
				go func() {
					defer wg.Done()
					var scratch titleMatchScratch
					for wctx.Err() == nil {
						step := int(next.Add(1) - 1)
						if step >= len(order) {
							return
						}
						i := order[step]
						a := recs[i]
						if a.company == "" || (len(a.title) == 0 && a.role == "") {
							a.candsReady = true
							continue
						}
						preStop := func() bool { return wctx.Err() != nil }
						cands, capped, ok := titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, normRoleIndex, preStop, &scratch)
						if !ok {
							return
						}
						rels, relCapped, relSkipped, relSqWide, ok := relatedScan(a, i, recs, relIndex, preStop)
						if !ok {
							return
						}
						a.cands, a.capped, a.rels, a.relCapped, a.relSkipped, a.relSqWide, a.candsReady = cands, capped, rels, relCapped, relSkipped, relSqWide, true
						if len(cands)+len(rels) == 0 || wctx.Err() != nil {
							continue
						}
						a.text()
						for _, tm := range slices.Concat(cands, rels) {
							if wctx.Err() != nil {
								break
							}
							recs[tm.j].text()
						}
					}
				}()
			}
			wg.Wait()
			wcancel()
		}
	}

	// Decide phase: pure computation, bounded by the deadline. A posting's
	// outcome depends only on the outcomes of those ranked before it (a demoted
	// posting is no survivor), so decide resolves those first and the subjects
	// can be taken in any order: the open ones newest first, then the digested
	// job-board ones (decideOrder). A deadline then costs the oldest postings,
	// whose pairs have had the most runs to be annotated. The outcomes are the
	// ones a pass in rank order would reach.
	d := &nearDup{recs: recs, index: index, roleIndex: roleIndex, normRoleIndex: normRoleIndex, urlIndex: urlIndex, reqIndex: reqIndex, reqWide: reqWide, relIndex: relIndex, agencyIndex: agIndex, opt: opt, policy: policy, now: now, sctx: sctx, pctx: ctx, deadlineAt: deadlineAt, rep: &rep,
		out:       make([]*nearDupOutcome, len(recs)),
		simBudget: time.Duration(float64(deadline) * NearDupSimilarityShare),
		openPhase: true,
		digested:  map[int]digestedCand{}}
	// Phase 1: decide all untriaged open postings first so they keep exclusive
	// priority over the primary similarity budget (simBudget).
	digestedStart := len(order)
	for n, i := range order {
		if recs[i].subj != subjOpen {
			digestedStart = n
			break
		}
		// Only the newest open posting has the deadline exemption.
		if !d.decide(i, n == 0) {
			break
		}
	}
	// Phase 2: decide digested job-board postings and run their two-tier
	// similarity pass using remaining primary budget (or dedicated budget).
	d.openPhase = false
	if opt.DigestedSimilarityBudget > 0 {
		d.digestedSimBudget = opt.DigestedSimilarityBudget
	} else {
		d.digestedSimBudget = max(d.simBudget-d.simSpent, 0)
	}
	if !d.cut {
		for _, i := range order[digestedStart:] {
			if !d.decide(i, false) {
				break
			}
			if !d.annotateDigestedSimilarity(i) {
				break
			}
		}
	}
	rep.CompareTook, rep.SimilarityTook = opt.now().Sub(compareStart), d.simSpent
	rep.DigestedSimilarityTook = d.digestedSimSpent
	if d.cut {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		rep.Partial = true
		rep.PartialInSimilarity = d.simOverran
	}
	for _, i := range order {
		if d.out[i] != nil {
			rep.Examined++
		}
	}
	// The pre-warm workers were joined above and decide ran on this goroutine,
	// so every read flag is settled.
	for _, r := range recs {
		if r.read {
			rep.Shingled++
		}
	}

	// Write phase: bounded by ctx alone. The ledger fsyncs every event, so
	// counting writes against the deadline would cut the stage short on a
	// ledger that is merely large. The events go in batches (one fsync each),
	// every key once; Written counts only batches that were acknowledged.
	// A key the listing repeats (a damaged ledger) is decided once per copy;
	// it is written once, as its highest-ranked copy decided.
	//
	// Whenever a posting becomes Duplicate of a survivor, every existing
	// Duplicate pointing to it (transitively via dupChildren) is reparented to
	// that survivor in the same write batch so no multi-hop chain is created.
	// Any legacy multi-hop chain already in the ledger is then compacted to its
	// non-Duplicate root (with a cycle guard), leaving zero Duplicate records
	// pointing to another Duplicate.
	var evs []ledger.Event
	written := map[posting.Key]bool{}
	demotedTo := map[posting.Key]posting.Key{}
	for _, o := range d.out {
		if o != nil && o.event != nil && !written[o.event.Key] {
			written[o.event.Key] = true
			evs = append(evs, *o.event)
			if o.demoted {
				root := posting.Key(o.event.Annotations[DuplicateOfKey])
				demotedTo[o.event.Key] = root
				if len(dupChildren[o.event.Key]) > 0 {
					queue := []posting.Key{o.event.Key}
					seen := map[posting.Key]bool{o.event.Key: true, root: true}
					for len(queue) > 0 {
						parent := queue[0]
						queue = queue[1:]
						for _, child := range dupChildren[parent] {
							if seen[child] || written[child] {
								continue
							}
							seen[child] = true
							written[child] = true
							evs = append(evs, reparentEvent(now, child, root, parent))
							queue = append(queue, child)
						}
					}
				}
			}
		}
	}
	for _, k := range dupKeys {
		if written[k] {
			continue
		}
		of := posting.Key(dups[k].Annotations[DuplicateOfKey])
		if of == "" {
			continue
		}
		_, inDups := dups[of]
		_, inDemoted := demotedTo[of]
		if !inDups && !inDemoted {
			continue
		}
		if root, ok := resolveDupRoot(k, of, dups, demotedTo); ok && root != of {
			written[k] = true
			evs = append(evs, reparentEvent(now, k, root, of))
		}
	}
	n, err := appendBatched(ctx, led, evs)
	rep.Written += n
	return rep, err
}

// resolveDupRoot follows duplicate_of hops starting from start through
// existing Duplicate records (dups) and postings newly demoted in this run
// (demotedTo), returning the non-Duplicate root key. ok is false if a cycle
// or a Duplicate with an empty duplicate_of is encountered.
func resolveDupRoot(child, start posting.Key, dups map[posting.Key]ledger.Record, demotedTo map[posting.Key]posting.Key) (posting.Key, bool) {
	visited := map[posting.Key]bool{child: true}
	cur := start
	for cur != "" {
		if visited[cur] {
			return "", false
		}
		visited[cur] = true
		if next, demoted := demotedTo[cur]; demoted {
			cur = next
			continue
		}
		if r, isDup := dups[cur]; isDup {
			cur = posting.Key(r.Annotations[DuplicateOfKey])
			continue
		}
		return cur, true
	}
	return "", false
}

// nearDupOutcome is what the decide phase concluded for one posting: the
// event to write, or nil when its annotations already say it.
type nearDupOutcome struct {
	demoted bool
	event   *ledger.Event
}

// nearDup is one run's decide phase.
type nearDup struct {
	recs          []*dupRec
	index         map[titleToken][]int
	roleIndex     map[roleKey][]int
	normRoleIndex map[roleKey][]int
	urlIndex      map[string][]int
	reqIndex      map[string][]int
	reqWide       map[string]bool
	relIndex      relIndex
	agencyIndex   *agencyIndex
	opt           NearDupOptions
	policy        survivorPolicy
	now           time.Time
	sctx          context.Context
	pctx          context.Context // the caller's: a cancelled run stops even the newest posting
	// deadlineAt is when the comparing must stop. expired reads it from the
	// clock, so a spent deadline is seen at once and does not wait for
	// sctx's timer to fire.
	deadlineAt time.Time
	rep        *NearDupReport
	out        []*nearDupOutcome // nil until decided
	cut        bool              // the deadline stopped the phase

	// The similarity's own budget: time spent in readings, all together.
	simBudget, simSpent                 time.Duration
	digestedSimBudget, digestedSimSpent time.Duration
	simFails                            int  // errors in a row
	simOpen                             bool // the breaker opened: no more readings
	simOverran                          bool // the stage's deadline ran out during a reading

	openPhase    bool
	digested     map[int]digestedCand
	empVecs      empVecIndex
	empVecsBuilt bool
	titleScratch titleMatchScratch
}

type digestedCand struct {
	haveCand bool
	candJ    int
	haveSib  bool
	// keptSemantic: want carries the earlier semantic reading
	// (keepSemanticReading), already counted in Candidates.
	keptSemantic bool
	want         map[string]string
}

type empVec struct {
	j     int
	vec   []float32
	place *placeParse
	tail1 float64 // L2 norm of vec[empVecCheck1:] when len(vec) >= empVecMinPruneDim
	tail2 float64 // L2 norm of vec[empVecCheck2:] when len(vec) >= empVecMinPruneDim
}

// countryEmpBucket holds the employers that name one country. An employer
// whose places name US states is filed under each of those states (byState)
// and under each of its place keys (byKey, placeParse.keys); every other one
// is countryWide.
type countryEmpBucket struct {
	all         []int
	countryWide []int
	byState     map[string][]int
	byKey       map[string][]int
}

type empVecIndex struct {
	all       []empVec
	unnamed   []int
	byCountry map[string]*countryEmpBucket
	other     []int
	byLoose   map[string][]int
	seen      []uint32
	gen       uint32
}

func (idx *empVecIndex) add(ev empVec, p *placeParse) {
	pos := len(idx.all)
	idx.all = append(idx.all, ev)
	if p.loose != "" {
		if idx.byLoose == nil {
			idx.byLoose = map[string][]int{}
		}
		idx.byLoose[p.loose] = append(idx.byLoose[p.loose], pos)
	}
	se := p.side
	if se.nothing() {
		idx.unnamed = append(idx.unnamed, pos)
		return
	}
	if len(se.countries) == 0 || se.unknownCountry {
		idx.other = append(idx.other, pos)
		return
	}
	states := distinctStates(p.states)
	if idx.byCountry == nil {
		idx.byCountry = map[string]*countryEmpBucket{}
	}
	for _, c := range se.countries {
		cb := idx.byCountry[c]
		if cb == nil {
			cb = &countryEmpBucket{}
			idx.byCountry[c] = cb
		}
		cb.all = append(cb.all, pos)
		if !se.specific || len(states) == 0 {
			cb.countryWide = append(cb.countryWide, pos)
		} else {
			if cb.byState == nil {
				cb.byState = map[string][]int{}
				cb.byKey = map[string][]int{}
			}
			for _, st := range states {
				cb.byState[st] = append(cb.byState[st], pos)
			}
			for _, k := range p.keys {
				cb.byKey[k] = append(cb.byKey[k], pos)
			}
		}
	}
}

// forEachCandidate visits every indexed employer vector that could possibly
// satisfy placeFitOf(p, e) != placeConflict, deduplicating employers that
// appear in multiple buckets via a generation stamp.
//
// It reads the fields placeFitOf reads, so for a board p that names a country
// and a state the buckets cover each way placeFitOf can answer other than
// placeConflict: placeEqual (byLoose), placeUnnamed (unnamed), placeCountry
// (countryWide, or every employer of the country when p names no finer
// place), placeRemoteFlag and placeSubset (every key of p is one of the
// employer's, so its first is: byKey), and writtenAnotherWay's placeState and
// placeArea (both sides naming states must share one: byState; an employer
// naming none is countryWide). Every fit also needs a shared country. The
// states are placeStateOf's, which can differ for the same place key (it
// infers a state from letter case in a hyphenated code), so the key matches
// are their own bucket rather than read through the states.
func (idx *empVecIndex) forEachCandidate(p *placeParse, fn func(ev *empVec) bool) {
	if len(idx.all) == 0 {
		return
	}
	sb := p.side
	if sb.nothing() {
		for k := range idx.all {
			if !fn(&idx.all[k]) {
				return
			}
		}
		return
	}
	if len(idx.seen) < len(idx.all) {
		idx.seen = make([]uint32, len(idx.all))
	}
	idx.gen++
	if idx.gen == 0 {
		clear(idx.seen)
		idx.gen = 1
	}
	gen := idx.gen
	visit := func(bucket []int) bool {
		for _, pos := range bucket {
			if idx.seen[pos] == gen {
				continue
			}
			idx.seen[pos] = gen
			if !fn(&idx.all[pos]) {
				return false
			}
		}
		return true
	}
	if !visit(idx.unnamed) {
		return
	}
	if p.loose != "" {
		if !visit(idx.byLoose[p.loose]) {
			return
		}
	}
	if sb.unknownCountry && len(sb.countries) > 0 {
		return
	}
	if len(sb.countries) == 0 {
		visit(idx.other)
		return
	}
	states := distinctStates(p.states)
	for _, c := range sb.countries {
		cb := idx.byCountry[c]
		if cb == nil {
			continue
		}
		if !sb.specific || len(states) == 0 {
			if !visit(cb.all) {
				return
			}
			continue
		}
		if !visit(cb.countryWide) {
			return
		}
		if !visit(cb.byKey[p.keys[0]]) {
			return
		}
		for _, st := range states {
			if !visit(cb.byState[st]) {
				return
			}
		}
	}
}

// decide settles posting i, and first every posting ranked before it that it
// is scored against. It reports false once the deadline has cut the phase; a posting cut
// mid-way is left undecided, because deciding on part of its pairs could clear
// an annotation a full run keeps.
//
// newest is the one exemption from the deadline: the newest posting not yet
// digested (decideOrder's first) is decided whenever the status of every candidate it has is known without further
// comparison work, however long a stall before the phase began. Each
// candidate is settled by the ordinary, deadline-bound decide; one the
// deadline cut is settled anyway only when it has no title candidates of its
// own (decideLeaf: it cannot be demoted, and there is nothing to compare). A
// cut candidate that does have candidates has an unknown status, so the newest
// posting is left undecided (the run is Partial and nothing is written for
// it), because a guess could write a terminal Duplicate that a full run would
// not. So a spent deadline may write less than a full run, never something
// different. The work is bounded: the newest posting's own capped candidates,
// one O(1) leaf decision each, and one reading of each candidate pair inside
// the similarity budget, which a spent deadline leaves at nothing and counts
// as skipped. A cancelled caller context still stops it: the exemption is
// from the deadline only.
func (d *nearDup) decide(i int, newest bool) bool {
	if d.out[i] != nil {
		return true
	}
	if d.recs[i].subj == notSubject {
		// Never demoted nor annotated here, so a survivor in every run: settled
		// without comparing, whatever the deadline.
		d.out[i] = &nearDupOutcome{}
		return true
	}
	if newest {
		if d.pctx.Err() != nil {
			d.cut = true
			return false
		}
	} else if d.cut || d.expired() {
		d.cut = true
		return false
	}
	a := d.recs[i]
	var dup, shown, sib, cand dupMatch
	var haveDup, haveShown, haveSib, haveCand bool
	var compared, skipped int
	capped, relCapped, relSkipped, relSqWide := false, false, false, false
	// A would-be survivor the strict rule passes (no widened gate) is
	// preferred to a widened one, a non-agency widened survivor to an agency
	// one, then the higher ranked. A fold already written is not revisited,
	// but on a ledger not yet judged a copy whose job-board survivor now folds
	// onto the employer's posting folds there too (11 such on the 2026-12-05 copy).
	prefer := func(m, have dupMatch, ok bool) bool {
		if !ok {
			return true
		}
		if m.exact != have.exact {
			return m.exact
		}
		if (m.widen == 0) != (have.widen == 0) {
			return m.widen == 0
		}
		if (m.widen&widenAgency == 0) != (have.widen&widenAgency == 0) {
			return m.widen&widenAgency == 0
		}
		return m.j < have.j
	}
	addDup := func(m dupMatch) {
		if prefer(m, dup, haveDup) {
			dup, haveDup = m, true
		}
		if d.recs[m.j].rec.Status == posting.Digested && prefer(m, shown, haveShown) {
			shown, haveShown = m, true
		}
	}
	stop := func() bool {
		if newest {
			return d.pctx.Err() != nil
		}
		return d.expired()
	}
	// Exact-identity pass for job-board subjects targeting higher-ranked open
	// employer survivors: runs before lexical shingling and NearDupMinWords so
	// short summaries or reworded titles still complete deferred handoffs.
	if a.tier == tierJobBoard {
		exactCands, ok := d.exactIdentityCandidates(i, stop)
		if !ok {
			d.cut = true
			return false
		}
		for _, m := range exactCands {
			if !d.decide(m.j, false) {
				if !newest || d.pctx.Err() != nil || !d.decideLeaf(m.j) {
					d.cut = true
					return false
				}
			}
			if d.out[m.j].demoted {
				continue
			}
			addDup(m)
		}
	}
	var cands []dupMatch   // same-company candidates scored in the main pass
	var rels []dupMatch    // related-company candidates scored in the main pass
	var cutPass []dupMatch // pairs that pass by the cut-title rule, judged together below
	rolePass := false      // a pair onto an employer posting passed with a's own role
	if (!haveDup || !dup.exact) && a.company != "" && (len(a.title) > 0 || a.role != "") {
		var c bool
		var ok bool
		cands, c, ok = d.candidates(i, stop)
		if !ok {
			d.cut = true
			return false
		}
		var rc, rs, rw bool
		rels, rc, rs, rw, ok = d.related(i, stop)
		if !ok {
			d.cut = true
			return false
		}
		capped, relCapped, relSkipped, relSqWide = c, rc, rs, rw
		for n := range len(cands) + len(rels) {
			tm, related := dupMatch{}, n >= len(cands)
			if related {
				tm = rels[n-len(cands)]
			} else {
				tm = cands[n]
			}
			if !d.decide(tm.j, false) {
				// The deadline cut candidate j. Only the newest posting goes on,
				// and only when j has nothing of its own to be demoted by: then j
				// is certainly a survivor, and deciding it is O(1) work. Any other
				// j has an unknown status, and the newest is not decided from a
				// guess (Duplicate is terminal).
				if !newest || d.pctx.Err() != nil || !d.decideLeaf(tm.j) {
					d.cut = true
					return false
				}
			}
			if d.out[tm.j].demoted {
				continue
			}
			b := d.recs[tm.j]
			a.text()
			b.text()
			if a.shingle == nil || b.shingle == nil {
				skipped++
				continue
			}
			compared++
			m := dupMatch{j: tm.j, score: textsim.Jaccard(a.shingle, b.shingle), exactRescue: tm.exactRescue}
			// A Duplicate is terminal and hidden, so it needs the same role as well as
			// the same text and place: the loose title (no brackets) only finds
			// candidates. "Staff" vs "Senior Staff", "(Federal)" vs "(SLED)" and
			// "(Summer 2027)" vs "(Winter 2027)" share a templated JD but are
			// different jobs, so they stay candidates.
			// roleTitle strips work-mode tags, so an explicit "Remote" against
			// an explicit "Onsite" is a different job on every path.
			modesConflict := conflictingModes(a, b)
			reqsConflict := conflictingLexicalRequisitions(a, b)
			sameRole := a.role == b.role && !modesConflict
			// The place test is equality, except for a job board's copy of an
			// employer's posting (onto) or a same-company pair across two
			// different job boards (crossBoard), where places that do not
			// conflict will do (placeFitOf, read once per pair and only when
			// needed). Same-board pairs stay strict.
			onto := a.tier == tierJobBoard && b.tier == tierEmployer
			crossBoard := isCrossBoard(a, b)
			widenPair := onto || crossBoard
			normRole := onto && !sameRole && a.normRole != "" && a.normRole == b.normRole && !modesConflict
			samePlace := a.loc == b.loc
			fit, fitRead := placeEqual, false
			placeFits := func() bool {
				if samePlace {
					return true
				}
				if !widenPair {
					return false
				}
				if !fitRead {
					fit = directionalPlaceFit(a.place(), b.place(), crossBoard)
					fitRead = true
				}
				return fit != placeConflict
			}
			markPlace := func(w *dupMatch) {
				if !samePlace {
					w.widened = true
					if placeFitWidens(fit) {
						w.widen |= widenPlace
					}
				}
			}
			if related {
				// A related company name only ever makes a Duplicate: the same
				// role (or a cut title of the employer's), a place that fits,
				// non-conflicting requisitions, and the text (window or containment).
				if reqsConflict || (!sameRole && !(onto && cutTitleOf(a, b))) || !placeFits() {
					continue
				}
				m.widen |= widenCompany
				markPlace(&m)
				if m.score >= NearDupDuplicate {
					score, ok := confirmFullText(a, b, m.score, NearDupDuplicate, stop)
					if !ok {
						d.cut = true
						return false
					}
					m.score = score
				}
				if m.score < NearDupDuplicate {
					if m.contain = containment(a, b); m.contain < NearDupDuplicate {
						continue
					}
					m.widen |= widenText
				}
				if sameRole {
					addDup(m)
					// A same-role pass under a related name counts for the one-role
					// check too: the copy's title is that posting's role, not a cut.
					rolePass = rolePass || onto
				} else {
					m.widen |= widenTitle
					cutPass = append(cutPass, m)
				}
				continue
			}
			if m.score >= NearDupDuplicate {
				score, ok := confirmFullText(a, b, m.score, NearDupDuplicate, stop)
				if !ok {
					d.cut = true
					return false
				}
				m.score = score
			}
			switch {
			case m.score >= NearDupDuplicate && sameRole && placeFits():
				if !reqsConflict {
					markPlace(&m)
					addDup(m)
					rolePass = rolePass || widenPair
				} else if m.score >= NearDupCandidate && better(m, cand, haveCand) {
					cand, haveCand = m, true
				}
			case m.score >= NearDupDuplicate && sameRole:
				if better(m, sib, haveSib) {
					sib, haveSib = m, true
				}
			default:
				// A job board's copy whose window overlap is under the bar (or
				// whose title was normalized or cut) may still match an employer's
				// posting (onto) or a same-company posting on another job board
				// (crossBoard): its window contained in the other's whole text, a
				// non-opening excerpt for exact company/role/place (onto only), a
				// normalized role title (onto only), or a cut title prefix of the
				// full title. Either way its annotation below is judged on the
				// window, as before.
				if !reqsConflict && (onto && (sameRole || normRole || cutTitleOf(a, b)) || crossBoard && (sameRole || cutTitleOf(a, b))) && placeFits() {
					w := m
					markPlace(&w)
					pass := w.score >= NearDupDuplicate
					if !pass {
						if onto {
							w.contain = containment(a, b)
						} else {
							w.contain = crossBoardContainment(a, b)
						}
						if pass = w.contain >= NearDupDuplicate; pass {
							w.widen |= widenText
						} else if onto && sameRole && samePlace {
							if w.contain = excerptContainment(a, b); w.contain >= NearDupDuplicate {
								pass = true
								w.widen |= widenText
								w.excerpt = true
							} else if w.contain = twoSidedExactBodyContainment(a, b); w.contain >= NearDupDuplicate {
								pass = true
								w.widen |= widenText
								w.twoSided = true
							}
						}
					}
					switch {
					case pass && sameRole:
						addDup(w)
						rolePass = true
					case pass && normRole:
						w.widen |= widenTitle
						addDup(w)
						rolePass = true
					case pass:
						w.widen |= widenTitle
						cutPass = append(cutPass, w)
					}
				}
				if m.score >= NearDupCandidate && better(m, cand, haveCand) {
					cand, haveCand = m, true
				}
			}
		}
	}
	// A cut title is the employer's role only when every posting it passes
	// against names one role (none passes with the cut title's own role), and
	// only when none was left out: not by the cap, and not by a related-company
	// lookup capped or skipped, which may have missed a same-role pass.
	if len(cutPass) > 0 && !capped && !relCapped && !relSkipped && !rolePass && !slices.ContainsFunc(cutPass, func(m dupMatch) bool { return d.recs[m.j].role != d.recs[cutPass[0].j].role }) {
		for _, m := range cutPass {
			addDup(m)
		}
	}
	// Text-first recovery and staffing-agency lookups: when a job-board subject
	// has no duplicate yet, build the bounded (role, country) rare-shingle index
	// once. If the same-company lookup was capped by NearDupMaxCandidates, first
	// recover same-company employer postings under standard same-company onto
	// rules; if still unmatched and the related-company lookup was cut by
	// NearDupRelatedMaxNames or capped by NearDupMaxCandidates, recover
	// related-company employer postings under standard widenCompany rules; if
	// still unmatched, search unrelated employer postings for staffing agency
	// reposts.
	if !haveDup && a.tier == tierJobBoard && a.role != "" && len(d.agencyIndex.empByRole[a.role]) > 0 {
		if !d.agencyIndex.ensureRole(a.role, d.recs, stop) {
			d.cut = true
			return false
		}
		canRetry := len(a.rec.Posting.Description) > textsim.DefaultMaxBytes
		if capped && a.company != "" {
			var sameSkip map[int]bool
			if len(cands) > 0 {
				sameSkip = make(map[int]bool, len(cands))
				for _, m := range cands {
					sameSkip[m.j] = true
				}
			}
			scoreSameCompanyRecovery := func(recCands []dupMatch, recordTried bool) bool {
				for _, tm := range recCands {
					if sameSkip[tm.j] {
						continue
					}
					if recordTried {
						if sameSkip == nil {
							sameSkip = map[int]bool{}
						}
						sameSkip[tm.j] = true
					}
					if !d.decide(tm.j, false) {
						if !newest || d.pctx.Err() != nil || !d.decideLeaf(tm.j) {
							d.cut = true
							return false
						}
					}
					if d.out[tm.j].demoted {
						continue
					}
					b := d.recs[tm.j]
					if a.role != b.role || conflictingModes(a, b) || conflictingLexicalRequisitions(a, b) {
						continue
					}
					samePlace := a.loc == b.loc
					fit := placeEqual
					if !samePlace {
						fit = directionalPlaceFit(a.place(), b.place(), false)
						if fit == placeConflict {
							continue
						}
					}
					a.text()
					b.text()
					if a.shingle == nil || b.shingle == nil {
						skipped++
						continue
					}
					compared++
					m := dupMatch{j: tm.j, score: textsim.Jaccard(a.shingle, b.shingle)}
					if !samePlace {
						m.widened = true
						if placeFitWidens(fit) {
							m.widen |= widenPlace
						}
					}
					if m.score >= NearDupDuplicate {
						score, ok := confirmFullText(a, b, m.score, NearDupDuplicate, stop)
						if !ok {
							d.cut = true
							return false
						}
						m.score = score
					}
					if m.score < NearDupDuplicate {
						if m.contain = containment(a, b); m.contain >= NearDupDuplicate {
							m.widen |= widenText
						} else if samePlace {
							if m.contain = excerptContainment(a, b); m.contain >= NearDupDuplicate {
								m.widen |= widenText
								m.excerpt = true
							} else if m.contain = twoSidedExactBodyContainment(a, b); m.contain >= NearDupDuplicate {
								m.widen |= widenText
								m.twoSided = true
							} else {
								continue
							}
						} else {
							continue
						}
					}
					addDup(m)
				}
				return true
			}
			recCands, ok := sameCompanyAgencyMatches(a, i, d.recs, d.agencyIndex, textsim.DefaultMaxBytes, sameSkip, stop)
			if !ok {
				d.cut = true
				return false
			}
			if !scoreSameCompanyRecovery(recCands, canRetry) {
				return false
			}
			if !haveDup && canRetry {
				recCands, ok := sameCompanyAgencyMatches(a, i, d.recs, d.agencyIndex, NearDupFullTextMaxBytes, sameSkip, stop)
				if !ok {
					d.cut = true
					return false
				}
				if !scoreSameCompanyRecovery(recCands, false) {
					return false
				}
			}
		}
		// A squash candidate that failed leaves a crowded key's names
		// unlooked-at (relatedScan's squashWide): recover them as a skip.
		if relSqWide {
			relSkipped = true
		}
		if !haveDup && (relSkipped || relCapped) && a.company != "" {
			var relSkip map[int]bool
			if len(rels) > 0 {
				relSkip = make(map[int]bool, len(rels))
				for _, m := range rels {
					relSkip[m.j] = true
				}
			}
			scoreRelatedRecovery := func(cands []dupMatch, recordTried bool) bool {
				for _, tm := range cands {
					if relSkip[tm.j] {
						continue
					}
					if recordTried {
						if relSkip == nil {
							relSkip = map[int]bool{}
						}
						relSkip[tm.j] = true
					}
					if !d.decide(tm.j, false) {
						if !newest || d.pctx.Err() != nil || !d.decideLeaf(tm.j) {
							d.cut = true
							return false
						}
					}
					if d.out[tm.j].demoted {
						continue
					}
					b := d.recs[tm.j]
					if a.role != b.role || conflictingModes(a, b) || conflictingLexicalRequisitions(a, b) {
						continue
					}
					samePlace := a.loc == b.loc
					fit := placeEqual
					if !samePlace {
						fit = directionalPlaceFit(a.place(), b.place(), false)
						if fit == placeConflict {
							continue
						}
					}
					a.text()
					b.text()
					if a.shingle == nil || b.shingle == nil {
						skipped++
						continue
					}
					compared++
					m := dupMatch{j: tm.j, score: textsim.Jaccard(a.shingle, b.shingle), widen: widenCompany}
					if !samePlace {
						m.widened = true
						if placeFitWidens(fit) {
							m.widen |= widenPlace
						}
					}
					if m.score >= NearDupDuplicate {
						score, ok := confirmFullText(a, b, m.score, NearDupDuplicate, stop)
						if !ok {
							d.cut = true
							return false
						}
						m.score = score
					}
					if m.score < NearDupDuplicate {
						if m.contain = containment(a, b); m.contain < NearDupDuplicate {
							continue
						}
						m.widen |= widenText
					}
					addDup(m)
				}
				return true
			}
			recCands, ok := relatedAgencyMatches(a, i, d.recs, d.agencyIndex, textsim.DefaultMaxBytes, relSkip, stop)
			if !ok {
				d.cut = true
				return false
			}
			if !scoreRelatedRecovery(recCands, canRetry) {
				return false
			}
			if !haveDup && canRetry {
				recCands, ok := relatedAgencyMatches(a, i, d.recs, d.agencyIndex, NearDupFullTextMaxBytes, relSkip, stop)
				if !ok {
					d.cut = true
					return false
				}
				if !scoreRelatedRecovery(recCands, false) {
					return false
				}
			}
		}
		if !haveDup {
			var tried map[int]bool
			ev := newAgencyEvidenceCheck(a)
			scoreAgency := func(cands []dupMatch, recordTried bool) bool {
				for _, tm := range cands {
					if tried[tm.j] {
						continue
					}
					if recordTried {
						if tried == nil {
							tried = map[int]bool{}
						}
						tried[tm.j] = true
					}
					if !d.decide(tm.j, false) {
						if !newest || d.pctx.Err() != nil || !d.decideLeaf(tm.j) {
							d.cut = true
							return false
						}
					}
					if d.out[tm.j].demoted {
						continue
					}
					b := d.recs[tm.j]
					if a.role != b.role || conflictingModes(a, b) || conflictingLexicalRequisitions(a, b) {
						continue
					}
					fit := placeFitOf(a.place(), b.place())
					if fit == placeConflict {
						continue
					}
					a.text()
					b.text()
					if a.shingle == nil || b.shingle == nil {
						skipped++
						continue
					}
					compared++
					m := dupMatch{j: tm.j, score: textsim.Jaccard(a.shingle, b.shingle), widen: widenAgency}
					if a.loc != b.loc {
						m.widened = true
						if placeFitWidens(fit) {
							m.widen |= widenPlace
						}
					}
					// An unrelated company's posting folds only where both sides name
					// a place: a place that cannot be checked is no evidence, at any
					// window score (#396).
					if fit == placeUnnamed || a.place().side.nothing() || b.place().side.nothing() {
						continue
					}
					if m.score < NearDupDuplicate {
						if m.contain = containment(a, b); m.contain < NearDupDuplicate {
							continue
						}
						m.widen |= widenText
					}
					if !agencyBodyShareOK(a, b) {
						continue
					}
					if ev.matches(b, tm.ambiguous) {
						addDup(m)
					} else if better(m, cand, haveCand) {
						cand, haveCand = m, true
					}
				}
				return true
			}
			// The evidence pass stops at the comparing deadline (or the caller's
			// context for the newest posting), as ensureRole does.
			cands, ok := agencyMatches(a, i, d.recs, d.agencyIndex, textsim.DefaultMaxBytes, nil, ev.matches, stop)
			if !ok {
				d.cut = true
				return false
			}
			if !scoreAgency(cands, canRetry) {
				return false
			}
			// If the board posting wraps an employer posting past the 4 KiB window
			// and the first-window pass yielded no duplicate, retry once over the
			// bounded full text. Candidates the first pass already scored are left
			// out before the candidate cap, so they cannot crowd out new ones.
			if !haveDup && canRetry {
				cands, ok := agencyMatches(a, i, d.recs, d.agencyIndex, NearDupFullTextMaxBytes, tried, ev.matches, stop)
				if !ok {
					d.cut = true
					return false
				}
				if !scoreAgency(cands, false) {
					return false
				}
			}
		}
	}
	if newest && d.pctx.Err() != nil || !newest && d.expired() {
		d.cut = true
		return false
	}

	o := &nearDupOutcome{}
	digestedBoard := a.subj == subjDigestedBoard
	digestedEmployer := a.subj == subjDigestedEmployer
	digested := digestedBoard || digestedEmployer
	// A digested posting, shown already, is demoted only onto a survivor that
	// is shown too (Digested): one not yet digested may still be dropped by
	// triage or an exclusion, and a Dropped survivor does not bring its
	// duplicate back. Matching only such survivors, it waits (a job-board
	// posting as a candidate; an employer posting fold-only, with no event).
	// A strict survivor not yet digested is waited for even when a widened one
	// is digested: the widened match is the weaker evidence.
	waiting := false
	if digested {
		if haveDup && (!haveShown || dup.exact && !shown.exact || dup.widen == 0 && shown.widen != 0) {
			waiting = true // dup is the survivor it waits for: its candidate
		} else {
			dup, haveDup = shown, haveShown
		}
	}
	// The owner's marks and work are read only for a would-be duplicate.
	protected := false
	carriedOver := false
	if haveDup && !waiting {
		var demote bool
		demote, carriedOver = d.policy.canDemote(a.rec, d.recs[dup.j].rec.Key)
		protected = !demote
	}
	want := map[string]string{}
	rep := d.rep
	// A would-be duplicate the owner marked or worked on, or one waiting for
	// its survivor, is noted, not demoted: as a candidate for open and digested
	// job-board postings (unless found under a related company name), and
	// counted only for fold-only digested employer postings.
	noted := haveDup && (protected || waiting)
	if noted {
		switch {
		case waiting && digestedEmployer:
			rep.DigestedEmployerWaiting++
		case waiting:
			rep.DigestedBoardWaiting++
		case digestedEmployer:
			rep.DigestedEmployerKept++
		case digestedBoard:
			rep.DigestedBoardKept++
		}
		if !digestedEmployer && dup.widen&(widenCompany|widenAgency) == 0 {
			cand, haveCand = dup, true
		}
		if d.opt.noted != nil {
			d.opt.noted(a.rec.Key, waiting)
		}
	}
	switch {
	case haveDup && !protected && !waiting:
		o.demoted = true
		o.event = duplicateEvent(d.now, a, d.recs[dup.j], dup)
		rep.Duplicates++
		if dup.widened {
			rep.PlaceWidened++
		}
		if dup.widen&widenPlace != 0 {
			rep.PlaceFitWidened++
		}
		if dup.widen&widenCompany != 0 {
			rep.CompanyWidened++
		}
		if dup.widen&widenText != 0 {
			rep.TextWidened++
		}
		if dup.widen&widenTitle != 0 {
			rep.TitleWidened++
		}
		if dup.widen&widenAgency != 0 {
			rep.AgencyFolds++
		}
		if dup.excerpt {
			rep.ExcerptFolds++
		}
		if dup.twoSided {
			rep.TwoSidedBodyFolds++
		}
		if dup.exactRescue {
			rep.ExactRoleRescued++
		}
		if digestedBoard {
			rep.DigestedBoardDuplicates++
			if carriedOver {
				rep.DigestedBoardCarriedOver++
			}
		} else if digestedEmployer {
			rep.DigestedEmployerDuplicates++
		}
	case !digestedEmployer && (noted && dup.widen&(widenCompany|widenAgency) == 0 || !haveSib && haveCand):
		want[AnnDupCandidateOf] = string(d.recs[cand.j].rec.Key)
		want[AnnDupScore] = scoreText(cand.score)
		if cand.widen&widenText != 0 {
			// A noted match that passed by containment: the window overlap
			// alone would understate it.
			want[AnnDupContainment] = scoreText(cand.contain)
		}
		switch {
		case digested:
			// Deferred to Phase 2 (annotateDigestedSimilarity) so open postings
			// keep exclusive priority over the primary similarity budget. Until
			// then, preserve an existing reading while it names the same candidate.
			if a.rec.Annotations[AnnDupCandidateOf] == want[AnnDupCandidateOf] {
				want[AnnDupCosine] = a.rec.Annotations[AnnDupCosine]
				want[AnnDupVeto] = a.rec.Annotations[AnnDupVeto]
			}
		case d.opt.Similarity != nil:
			cos, read, ok := d.cosine(a.rec.Posting.Title, a.sourceDesc(), d.recs[cand.j].rec.Posting.Title, d.recs[cand.j].sourceDesc(), newest)
			if !ok {
				return false
			}
			if read {
				want[AnnDupCosine] = strconv.FormatFloat(cos, 'f', 3, 64)
				if cos >= NearDupVetoMinCos {
					if v := semantic.JobLexicalVeto(a.rec.Posting.Title, d.recs[cand.j].rec.Posting.Title); v != "" {
						want[AnnDupVeto] = v
					}
				}
			}
			// No reading leaves no dup.cosine: a stale one is forgotten below.
		}
		rep.Candidates++
	case !digestedEmployer && haveSib:
		want[AnnDupSiblingOf] = string(d.recs[sib.j].rec.Key)
		want[AnnDupScore] = scoreText(sib.score)
		rep.Siblings++
	}
	if !o.demoted && !digestedEmployer {
		if digestedBoard {
			kept := false
			if !haveSib && !haveCand && d.opt.CachedVector != nil {
				// A kept reading is the posting's candidate annotation after
				// the run unless the semantic pass finishes and replaces or
				// clears it (annotateDigestedSimilarity settles the count).
				if kept = keepSemanticReading(want, a.rec.Annotations); kept {
					rep.Candidates++
				}
			}
			d.digested[i] = digestedCand{
				haveCand:     noted && dup.widen&(widenCompany|widenAgency) == 0 || (!haveSib && haveCand),
				candJ:        cand.j,
				haveSib:      haveSib,
				keptSemantic: kept,
				want:         want,
			}
		}
		o.event = annotationEvent(d.now, a, want)
	}
	rep.Compared += compared
	rep.Skipped += skipped
	if capped {
		rep.CandidatesCapped++
	}
	if relCapped {
		rep.RelatedCapped++
	}
	if relSkipped {
		rep.RelatedSkipped++
	}
	d.out[i] = o
	return true
}

// expired reports whether the comparing's deadline has passed: by the clock,
// so a deadline already spent when the phase began is seen at the first check
// whatever the scheduler did with sctx's timer, or by sctx (the caller's
// context ended, or its timer fired).
func (d *nearDup) expired() bool {
	return !d.opt.now().Before(d.deadlineAt) || d.sctx.Err() != nil
}

// now is the stage's clock (NearDupOptions.clock), time.Now by default.
func (o *NearDupOptions) now() time.Time {
	if o.clock != nil {
		return o.clock()
	}
	return time.Now()
}

// candidates is posting i's title matches ranked before it, from the pre-warm when it
// ran. ok is false when stop() aborted scanning.
func (d *nearDup) candidates(i int, stop func() bool) (cands []dupMatch, capped, ok bool) {
	a := d.recs[i]
	if a.company == "" || (len(a.title) == 0 && a.role == "") {
		return nil, false, true
	}
	if a.candsReady {
		return a.cands, a.capped, true
	}
	return titleMatchesBoundedWithScratch(a, i, d.recs, d.index, d.roleIndex, d.normRoleIndex, stop, &d.titleScratch)
}

// related is posting i's employer postings under a related company name
// (relatedMatchesBounded), from the pre-warm when it ran. ok is false when
// stop() aborted scanning.
func (d *nearDup) related(i int, stop func() bool) (rels []dupMatch, capped, skipped, squashWide, ok bool) {
	a := d.recs[i]
	if a.company == "" || (len(a.title) == 0 && a.role == "") {
		return nil, false, false, false, true
	}
	if a.candsReady {
		return a.rels, a.relCapped, a.relSkipped, a.relSqWide, true
	}
	return relatedScan(a, i, d.recs, d.relIndex, stop)
}

// decideLeaf decides posting j past the deadline when it has no title
// candidates: nothing to compare and nothing to recurse into, so it is a
// survivor in every run and its outcome is the one a full run gives (no
// annotation, or one cleared). It reports false, deciding nothing, when j has
// candidates or the caller's context is cancelled.
func (d *nearDup) decideLeaf(j int) bool {
	stop := func() bool { return d.pctx.Err() != nil }
	exactCands, ok := d.exactIdentityCandidates(j, stop)
	if !ok || len(exactCands) > 0 {
		return false
	}
	cands, _, ok := d.candidates(j, stop)
	if !ok {
		return false
	}
	rels, _, _, _, ok := d.related(j, stop)
	if !ok {
		return false
	}
	a := d.recs[j]
	hasAgency := a.tier == tierJobBoard && a.role != "" && len(d.agencyIndex.empByRole[a.role]) > 0
	if len(cands)+len(rels) > 0 || hasAgency || d.pctx.Err() != nil {
		return false
	}
	return d.decide(j, true)
}

// exactIdentityCandidates returns higher-ranked open employer survivors matching
// job-board posting i by normalized identity URL (urlKeys) or cross-ATS
// requisition ID (requisitionIDs). Exact-URL, exact-FallbackKey, and exact-
// company requisition matches return exact: true without reading descriptions.
// Shared-requisition matches across unequal, non-generic related company names
// require both descriptions to meet NearDupMinWords and achieve at least
// NearDupRelatedReqMinOverlap (shingle Jaccard or containment), returning
// exact: false with widenCompany set so they are audited under
// DupMethodBoardFit rather than DupMethodExactIdentity. ok is false when stop()
// aborted scanning or description reading.
func (d *nearDup) exactIdentityCandidates(i int, stop func() bool) ([]dupMatch, bool) {
	a := d.recs[i]
	if a.tier != tierJobBoard {
		return nil, true
	}
	var exactOut, relOut []dupMatch
	var seen map[int]bool
	addExact := func(j int) {
		if seen == nil {
			seen = map[int]bool{}
		}
		if !seen[j] {
			seen[j] = true
			exactOut = append(exactOut, dupMatch{j: j, score: 1, exact: true})
		}
	}
	addRel := func(m dupMatch) {
		if seen == nil {
			seen = map[int]bool{}
		}
		if !seen[m.j] {
			seen[m.j] = true
			relOut = append(relOut, m)
		}
	}
	// Exact-URL lookup: a link matches only when a single open employer-tier
	// record claims it; two of a's links naming different employers name none.
	urlMatch := -1
	urlAmbiguous := false
	for _, u := range a.urls {
		if stop != nil && stop() {
			return nil, false
		}
		claim := -1
		var claimKey posting.Key
		n := 0
		for _, j := range d.urlIndex[u] {
			b := d.recs[j]
			if b.tier != tierEmployer {
				break // recs and urlIndex are sorted by nearDupRank: tierEmployer first
			}
			if j >= i || b.rec.Key == a.rec.Key {
				continue
			}
			if n > 0 && b.rec.Key == claimKey {
				continue
			}
			claim, claimKey, n = j, b.rec.Key, n+1
			if n > 1 {
				break
			}
		}
		if n != 1 {
			continue
		}
		if urlMatch == -1 {
			urlMatch = claim
		} else if d.recs[urlMatch].rec.Key != claimKey {
			urlAmbiguous = true
			break
		}
	}
	if !urlAmbiguous && urlMatch >= 0 {
		b := d.recs[urlMatch]
		if !conflictingRequisitions(a.reqs, b.reqs) && !crossCountryConflict(a.place(), b.place()) {
			addExact(urlMatch)
		}
	}
	// Shared-requisition lookup: employer postings sharing at least
	// one requisition ID and matching by FallbackKey, or by the same company
	// with non-conflicting directionalPlaceFit (and, when the id is shared only
	// through links rather than the employer's key, agreeing titles:
	// sharesKeyRequisition, reqTitleAgrees). A requisition id is issued per
	// employer, so a company that is only related (a.company != b.company) is
	// never exact identity: it is rejected when more than NearDupRelatedMaxNames
	// distinct employer names share the requisition or match a, when the
	// relation relies only on genericEmployerNames, or when either description
	// is shorter than NearDupMinWords or fails NearDupRelatedReqMinOverlap
	// (shingle Jaccard or containment). a is a job board and b an employer
	// record, so the two are never one source; their Key.ATS() can still agree,
	// for a browser-scraped aggregator copy (pg:*-scrape:*) of an employer
	// careers page (pg:<site>:*), so it is not compared.
	relTooMany := false
	if len(a.reqs) > 0 {
		var relNames []string
		var relChecked map[int]bool
		checkReqList := func(req string, list []int) bool {
			wide := d.reqWide[req]
			for idx, j := range list {
				if idx&255 == 255 && stop != nil && stop() {
					return false
				}
				b := d.recs[j]
				if b.tier != tierEmployer {
					break
				}
				if j >= i || b.rec.Key == a.rec.Key || seen[j] {
					continue
				}
				// An explicit Onsite against an explicit Remote is a different
				// job on every path (conflictingModes), a shared requisition
				// id included: an employer can reuse one id across the modes.
				if !sharesRequisition(a.reqs, b.reqs) || conflictingModes(a, b) {
					continue
				}
				if a.fallback != "" && a.fallback == b.fallback {
					addExact(j)
					continue
				}
				if a.company == "" || b.company == "" {
					continue
				}
				fit := directionalPlaceFit(a.place(), b.place(), false)
				if fit == placeConflict {
					continue
				}
				// An id shared only through links can be each source's own
				// job number (?job_id=12345 on a board and on a careers
				// site), so the same company needs the titles to agree too;
				// the requisition the employer's key carries needs no more.
				if a.company == b.company {
					if sharesKeyRequisition(a.reqs, b) || reqTitleAgrees(a, b) {
						addExact(j)
					}
					continue
				}
				if wide || relTooMany || relChecked[j] {
					continue
				}
				if !relatedCompanyNotGeneric(a.company, b.company) || !reqTitleAgrees(a, b) {
					continue
				}
				if !slices.Contains(relNames, b.company) {
					if len(relNames) >= NearDupRelatedMaxNames {
						relTooMany = true
						continue
					}
					relNames = append(relNames, b.company)
				}
				if stop != nil && stop() {
					return false
				}
				if relChecked == nil {
					relChecked = map[int]bool{}
				}
				relChecked[j] = true
				a.text()
				if stop != nil && stop() {
					return false
				}
				b.text()
				if a.shingle == nil || b.shingle == nil {
					continue
				}
				score := textsim.Jaccard(a.shingle, b.shingle)
				if score >= NearDupRelatedReqMinOverlap {
					var ok bool
					score, ok = confirmFullText(a, b, score, NearDupRelatedReqMinOverlap, stop)
					if !ok {
						return false
					}
				}
				m := dupMatch{j: j, score: score, widen: widenCompany}
				if a.loc != b.loc {
					m.widened = true
					if placeFitWidens(fit) {
						m.widen |= widenPlace
					}
				}
				if score < NearDupRelatedReqMinOverlap {
					if stop != nil && stop() {
						return false
					}
					contain := containment(a, b)
					if contain < NearDupRelatedReqMinOverlap {
						continue
					}
					m.contain = contain
					m.widen |= widenText
				}
				addRel(m)
			}
			return true
		}
		for _, req := range a.reqs {
			if stop != nil && stop() {
				return nil, false
			}
			if !checkReqList(req, d.reqIndex[req]) {
				return nil, false
			}
		}
	}
	if !relTooMany && len(relOut) > 0 {
		exactOut = append(exactOut, relOut...)
	}
	return exactOut, true
}

// sharesKeyRequisition reports whether reqs holds the requisition id b's key
// carries (keyRequisition): the employer's own id, not a link's job number.
func sharesKeyRequisition(reqs []string, b *dupRec) bool {
	id := keyRequisition(b.rec.Key)
	if id == "" {
		return false
	}
	_, ok := slices.BinarySearch(reqs, id)
	return ok
}

// reqTitleAgrees is the corroboration a shared requisition id needs between
// related but unequal companies: the loose titles overlap by NearDupTitleMin
// (a's cut title counted, as in the lexical lookup), or the role titles are
// equal.
func reqTitleAgrees(a, b *dupRec) bool {
	if a.role != "" && a.role == b.role {
		return true
	}
	sim := textsim.Jaccard(a.title, b.title)
	if a.cutTitle != nil {
		sim = max(sim, textsim.Jaccard(a.cutTitle, b.title))
	}
	return sim >= NearDupTitleMin
}

// postingCountries returns the canonical countries named by p's location and
// remote flag, matching readPlaceSide.
func postingCountries(p posting.Posting) []string {
	return location.Countries(location.Parse(p.Location, p.Remote))
}

// conflictingCountries reports whether both country slices are non-empty and
// share no canonical country.
func conflictingCountries(a, b []string) bool {
	return len(a) > 0 && len(b) > 0 && !sharesCountry(a, b)
}

// crossCountryConflict reports whether both parsed locations specify canonical
// countries and share none.
func crossCountryConflict(a, b *placeParse) bool {
	return conflictingCountries(a.side.countries, b.side.countries)
}

// cosine takes the optional similarity's reading of one candidate pair inside
// the similarity's own budget. read says a reading was taken; ok is false only
// when the stage's deadline cut the reading off, which cuts the phase as a
// deadline in the shingle pass does. Any other pair without a reading is
// counted: an error in SimilarityErrors, no data in SimilarityNoData, a pair
// not read (budget spent, breaker open) or cut off by the budget in
// SimilaritySkipped.
func (d *nearDup) cosine(titleA, descA, titleB, descB string, newest bool) (cos float64, read, ok bool) {
	rep := d.rep
	if d.simOpen || d.simSpent >= d.simBudget {
		rep.SimilaritySkipped++
		rep.SimilarityBudgetSpent = rep.SimilarityBudgetSpent || !d.simOpen
		return 0, false, true
	}
	base := d.sctx
	if newest {
		base = d.pctx
	}
	cctx, cancel := context.WithTimeout(base, d.simBudget-d.simSpent)
	start := d.opt.now()
	cos, has, err := d.opt.Similarity(cctx, titleA, descA, titleB, descB)
	d.simSpent += d.opt.now().Sub(start)
	budgetCut := cctx.Err() != nil
	cancel()
	taken := err == nil && has
	if newest && d.pctx.Err() != nil || !newest && d.expired() {
		d.simOverran = true
		if !taken { // the stage's deadline cut the reading off: not refused
			d.cut = true
			return 0, false, false
		}
	}
	switch {
	case taken:
		d.simFails = 0
		return cos, true, true
	case err != nil && budgetCut: // the budget ran out mid-reading: not taken, not refused
		d.simSpent = max(d.simSpent, d.simBudget)
		rep.SimilaritySkipped++
		rep.SimilarityBudgetSpent = true
	case err != nil:
		rep.SimilarityErrors++
		if rep.SimilarityFirstError == "" {
			rep.SimilarityFirstError = similarityErrorLine(err)
		}
		if d.simFails++; d.simFails >= NearDupSimilarityBreaker {
			d.simOpen = true
			rep.SimilarityBreakerOpen = true
		}
	default: // no data (a blank description): says nothing about the similarity's health
		rep.SimilarityNoData++
	}
	return 0, false, true
}

func annotationEvent(now time.Time, a *dupRec, want map[string]string) *ledger.Event {
	ann := map[string]string{}
	for _, k := range []string{AnnDupCandidateOf, AnnDupSiblingOf, AnnDupScore, AnnDupCosine, AnnDupVeto, AnnDupContainment} {
		if a.rec.Annotations[k] != want[k] {
			ann[k] = want[k] // "" forgets a stale key
		}
	}
	if len(ann) == 0 {
		return nil
	}
	return &ledger.Event{V: ledger.SchemaVersion, At: now, Key: a.rec.Key, Status: a.rec.Status,
		Annotations: ann, Reason: "near-duplicate annotation"}
}

// keepSemanticReading copies into want the digested job-board posting's
// earlier semantic reading (a candidate with no shingle score, from
// semanticCandidate: dup.candidate_of, dup.cosine, dup.veto), so a semantic
// search that does not finish this run does not forget it. It reports
// whether there was one to keep.
func keepSemanticReading(want, had map[string]string) bool {
	if had[AnnDupCandidateOf] == "" || had[AnnDupScore] != "" || had[AnnDupSiblingOf] != "" {
		return false
	}
	for _, k := range []string{AnnDupCandidateOf, AnnDupCosine, AnnDupVeto} {
		if v := had[k]; v != "" {
			want[k] = v
		}
	}
	return true
}

// annotateDigestedSimilarity runs Phase 2 similarity for a non-demoted digested
// job-board posting i inside the digested similarity budget. It never changes
// Status from Digested to Duplicate (Rule 7).
func (d *nearDup) annotateDigestedSimilarity(i int) bool {
	dc, ok := d.digested[i]
	if !ok || (d.opt.Similarity == nil && d.opt.CachedVector == nil) {
		return true
	}
	if d.expired() {
		d.cut = true
		return false
	}
	a := d.recs[i]
	want := dc.want
	switch {
	case dc.haveCand:
		if d.opt.Similarity == nil {
			return true
		}
		cos, read, ok, skipped := d.digestedCosine(a.rec.Posting.Title, a.sourceDesc(), d.recs[dc.candJ].rec.Posting.Title, d.recs[dc.candJ].sourceDesc())
		if !ok {
			return false
		}
		switch {
		case read:
			want[AnnDupCosine] = strconv.FormatFloat(cos, 'f', 3, 64)
			d.rep.DigestedSimilarityRead++
			delete(want, AnnDupVeto)
			if cos >= NearDupVetoMinCos {
				if v := semantic.JobLexicalVeto(a.rec.Posting.Title, d.recs[dc.candJ].rec.Posting.Title); v != "" {
					want[AnnDupVeto] = v
					d.rep.DigestedVetoed++
				}
			}
		case !skipped:
			delete(want, AnnDupCosine)
			delete(want, AnnDupVeto)
		}
	case !dc.haveSib:
		if d.opt.CachedVector == nil {
			return true
		}
		// decide kept the earlier semantic reading in want
		// (keepSemanticReading): a search that does not finish leaves it, a
		// finished one replaces or clears it.
		if d.simOpen || d.digestedSimSpent >= d.digestedSimBudget {
			d.rep.DigestedSimilaritySkipped++
			return true
		}
		bestJ, bestCos, found, skipped, ok := d.semanticCandidate(i)
		if !ok {
			return false
		}
		if skipped {
			return true
		}
		delete(want, AnnDupCandidateOf)
		delete(want, AnnDupCosine)
		delete(want, AnnDupVeto)
		if dc.keptSemantic {
			// The finished search, not the kept reading, is the annotation now.
			d.rep.Candidates--
		}
		if found {
			want[AnnDupCandidateOf] = string(d.recs[bestJ].rec.Key)
			want[AnnDupCosine] = strconv.FormatFloat(bestCos, 'f', 3, 64)
			if v := semantic.JobLexicalVeto(a.rec.Posting.Title, d.recs[bestJ].rec.Posting.Title); v != "" {
				want[AnnDupVeto] = v
				d.rep.DigestedVetoed++
			}
			d.rep.Candidates++
			d.rep.DigestedSimilarityRead++
			d.rep.DigestedSemanticCandidates++
		}
	}
	d.out[i].event = annotationEvent(d.now, a, want)
	return true
}

// digestedCosine takes a similarity reading for a digested job-board lexical
// candidate within d.digestedSimBudget, sharing the circuit breaker with open
// postings but counting skips separately in DigestedSimilaritySkipped.
func (d *nearDup) digestedCosine(titleA, descA, titleB, descB string) (cos float64, read, ok, skipped bool) {
	rep := d.rep
	if d.simOpen || d.digestedSimSpent >= d.digestedSimBudget {
		rep.DigestedSimilaritySkipped++
		return 0, false, true, true
	}
	cctx, cancel := context.WithTimeout(d.sctx, d.digestedSimBudget-d.digestedSimSpent)
	start := d.opt.now()
	cos, has, err := d.opt.Similarity(cctx, titleA, descA, titleB, descB)
	elapsed := d.opt.now().Sub(start)
	d.digestedSimSpent += elapsed
	d.simSpent += elapsed
	budgetCut := cctx.Err() != nil
	cancel()
	taken := err == nil && has
	if d.expired() {
		d.simOverran = true
		if !taken {
			d.cut = true
			return 0, false, false, false
		}
	}
	switch {
	case taken:
		d.simFails = 0
		return cos, true, true, false
	case err != nil && budgetCut:
		d.digestedSimSpent = max(d.digestedSimSpent, d.digestedSimBudget)
		rep.DigestedSimilaritySkipped++
		return 0, false, true, true
	case err != nil:
		rep.SimilarityErrors++
		if rep.SimilarityFirstError == "" {
			rep.SimilarityFirstError = similarityErrorLine(err)
		}
		if d.simFails++; d.simFails >= NearDupSimilarityBreaker {
			d.simOpen = true
			rep.SimilarityBreakerOpen = true
		}
	default:
		rep.SimilarityNoData++
	}
	return 0, false, true, false
}

const (
	empVecMinPruneDim = 512
	empVecCheck1      = 128
	empVecCheck2      = 256
	empVecPruneEps    = 1e-5
	// empVecUnitTol is how far from 1 a row's squared norm may be for the
	// bound to prune it. Within it every |a_i b_i| is about 1 at most, so the
	// rounding of the sums is near 1e-13, far under empVecPruneEps.
	empVecUnitTol = 1e-3
)

// suffixNorms is the norms of v from empVecCheck1 and from empVecCheck2 on,
// for dot32Bounded's early exit. A row whose squared norm is not within
// empVecUnitTol of 1 gets +Inf for both, which dot32Bounded reads as "take
// dot32 whole": for such a row the rounding of the sums is not bounded by
// empVecPruneEps (the vector cache's decoder returns rows as stored).
func suffixNorms(v []float32) (tail1, tail2 float64) {
	if len(v) < empVecMinPruneDim {
		return 0, 0
	}
	var sum2 float64
	for i := empVecCheck2; i < len(v); i++ {
		x := float64(v[i])
		sum2 += x * x
	}
	var sumMid float64
	for i := empVecCheck1; i < empVecCheck2; i++ {
		x := float64(v[i])
		sumMid += x * x
	}
	var sumHead float64
	for i := range empVecCheck1 {
		x := float64(v[i])
		sumHead += x * x
	}
	if !(math.Abs(sumHead+sumMid+sum2-1) <= empVecUnitTol) {
		return math.Inf(1), math.Inf(1)
	}
	return math.Sqrt(sumMid + sum2), math.Sqrt(sum2)
}

// semanticCandidate searches cached employer vectors for the closest
// same-country (boardPlaceFit != placeConflict) employer posting to digested
// job-board posting i. Never invokes the embedder. It returns ok == false when
// the stage deadline expires during index construction or scan, and skipped
// when the digested budget stops the search before it finishes (neither is a
// finished search that found nothing).
func (d *nearDup) semanticCandidate(i int) (bestJ int, bestCos float64, found, skipped, ok bool) {
	a := d.recs[i]
	// The deferred charge is the only one: every budget skip below is taken
	// when the time so far reaches the budget, so charging that time leaves
	// the budget spent for the postings after this one.
	start := d.opt.now()
	defer func() {
		elapsed := d.opt.now().Sub(start)
		d.digestedSimSpent += elapsed
		d.simSpent += elapsed
	}()
	vecA, hasVec := d.opt.CachedVector(a.rec.Posting.Title, a.sourceDesc())
	if !hasVec || len(vecA) == 0 {
		return -1, 0, false, false, true
	}
	if !d.empVecsBuilt {
		var idx empVecIndex
		for j, b := range d.recs {
			// d.recs is sorted by nearDupRank, tier first and tierEmployer
			// lowest, so the employer records are a prefix and the first other
			// record ends them (TestNearDupRankPutsEmployersFirst).
			if b.tier != tierEmployer {
				break
			}
			if j&63 == 63 {
				if d.expired() {
					d.simOverran = true
					d.cut = true
					return -1, 0, false, false, false
				}
				if d.digestedSimSpent+d.opt.now().Sub(start) >= d.digestedSimBudget {
					d.rep.DigestedSimilaritySkipped++
					return -1, 0, false, true, true
				}
			}
			if d.out[j] != nil && d.out[j].demoted {
				continue
			}
			if v, ok := d.opt.CachedVector(b.rec.Posting.Title, b.sourceDesc()); ok && len(v) > 0 {
				t1, t2 := suffixNorms(v)
				bp := b.place()
				idx.add(empVec{j: j, vec: v, place: bp, tail1: t1, tail2: t2}, bp)
			}
		}
		if d.expired() {
			d.simOverran = true
			d.cut = true
			return -1, 0, false, false, false
		}
		if d.digestedSimSpent+d.opt.now().Sub(start) >= d.digestedSimBudget {
			d.rep.DigestedSimilaritySkipped++
			return -1, 0, false, true, true
		}
		d.empVecs = idx
		d.empVecsBuilt = true
	}
	qTail1, qTail2 := suffixNorms(vecA)
	ap := a.place()
	bestJ = -1
	scanned := 0
	abortedDeadline := false
	abortedBudget := false
	d.empVecs.forEachCandidate(ap, func(ev *empVec) bool {
		if scanned&255 == 255 {
			if d.expired() {
				abortedDeadline = true
				return false
			}
			if d.digestedSimSpent+d.opt.now().Sub(start) >= d.digestedSimBudget {
				abortedBudget = true
				return false
			}
		}
		scanned++
		if ev.j >= i || d.recs[ev.j].rec.Key == a.rec.Key {
			return true
		}
		// Enforce country isolation (boardPlaceFit != placeConflict) before scoring.
		if placeFitOf(ap, ev.place) == placeConflict {
			return true
		}
		if len(vecA) != len(ev.vec) {
			return true
		}
		thresh := NearDupSemanticCandidateCos
		if bestJ >= 0 && bestCos > thresh {
			thresh = bestCos
		}
		cos, pass := dot32Bounded(vecA, ev.vec, qTail1, qTail2, ev.tail1, ev.tail2, thresh)
		if !pass {
			return true
		}
		if bestJ < 0 || cos > bestCos || (cos == bestCos && ev.j < bestJ) {
			bestJ, bestCos = ev.j, cos
		}
		return true
	})
	if abortedDeadline {
		d.simOverran = true
		d.cut = true
		return -1, 0, false, false, false
	}
	// A walk that ends without abortedBudget visited every candidate, so its
	// best is the real best even when the walk itself ran past the budget (as
	// a similarity reading taken past it is kept, digestedCosine): it is
	// annotated, and the spent budget skips the postings after it.
	if abortedBudget {
		d.rep.DigestedSimilaritySkipped++
		return -1, 0, false, true, true
	}
	return bestJ, bestCos, bestJ >= 0, false, true
}

func dot32(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return math.Max(-1, math.Min(1, s))
}

// dot32Bounded is dot32(a, b) when that reaches thresh, and false when it
// cannot. Over vectors of empVecMinPruneDim or more it sums the same products
// in the same order as dot32, so a cosine it returns is bit-for-bit dot32's,
// and after the first empVecCheck1 and empVecCheck2 terms it stops when the
// sum so far plus the Cauchy-Schwarz bound on the rest (the product of the
// two suffix norms, from suffixNorms) cannot reach thresh. empVecPruneEps
// covers the rounding of the suffix norms and of the sum, so it never stops
// on a pair dot32 would pass. Shorter vectors, and a pair with a row that is
// not unit length (an infinite suffix norm), take dot32 whole.
func dot32Bounded(a, b []float32, qTail1, qTail2, eTail1, eTail2, thresh float64) (float64, bool) {
	if len(a) < empVecMinPruneDim || math.IsInf(qTail1, 1) || math.IsInf(eTail1, 1) {
		cos := dot32(a, b)
		if math.IsNaN(cos) || cos < thresh {
			return 0, false
		}
		return cos, true
	}
	var s float64
	for i := range empVecCheck1 {
		s += float64(a[i]) * float64(b[i])
	}
	if s+qTail1*eTail1+empVecPruneEps < thresh {
		return 0, false
	}
	for i := empVecCheck1; i < empVecCheck2; i++ {
		s += float64(a[i]) * float64(b[i])
	}
	if s+qTail2*eTail2+empVecPruneEps < thresh {
		return 0, false
	}
	for i := empVecCheck2; i < len(a); i++ {
		s += float64(a[i]) * float64(b[i])
	}
	cos := math.Max(-1, math.Min(1, s))
	if math.IsNaN(cos) || cos < thresh {
		return 0, false
	}
	return cos, true
}

// maxSimilarityErrorRunes bounds SimilarityFirstError.
const maxSimilarityErrorRunes = 200

// similarityErrorLine is err as one line of at most maxSimilarityErrorRunes
// runes: control characters become spaces, and a cut ends in "…".
func similarityErrorLine(err error) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, err.Error())
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxSimilarityErrorRunes {
		s = string(r[:maxSimilarityErrorRunes-1]) + "…"
	}
	if s == "" {
		s = "error with no text"
	}
	return s
}

func scoreText(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

func duplicateEvent(now time.Time, a, of *dupRec, m dupMatch) *ledger.Event {
	if m.exact {
		ann := map[string]string{
			DuplicateOfKey: string(of.rec.Key), AnnDupMethod: DupMethodExactIdentity,
		}
		for _, k := range []string{AnnDupCandidateOf, AnnDupSiblingOf, AnnDupScore, AnnDupCosine, AnnDupVeto, AnnDupContainment, AnnDupWidened} {
			if a.rec.Annotations[k] != "" {
				ann[k] = ""
			}
		}
		if a.subj == subjDigestedBoard || a.subj == subjDigestedEmployer {
			ann[DuplicateFromKey] = string(a.rec.Status)
		}
		return &ledger.Event{V: ledger.SchemaVersion, At: now, Key: a.rec.Key, Status: posting.Duplicate,
			Annotations: ann, Reason: "duplicate of " + string(of.rec.Key) + " (" + DupMethodExactIdentity + ")"}
	}
	method, score := DupMethodShingle, m.score
	switch {
	case m.widen&widenAgency != 0:
		method = DupMethodBoardTextFit
	case m.widen&(widenCompany|widenText|widenTitle) != 0:
		method = DupMethodBoardFit
	case m.widened || m.widen != 0:
		method = DupMethodShingleBoard
	}
	ann := map[string]string{
		DuplicateOfKey: string(of.rec.Key), AnnDupMethod: method, AnnDupScore: scoreText(score),
	}
	detail := method + " " + scoreText(score)
	if m.widen != 0 {
		ann[AnnDupWidened] = widenString(m.widen)
		detail += ", widened " + ann[AnnDupWidened]
	}
	if m.widen&widenText != 0 {
		ann[AnnDupContainment] = scoreText(m.contain)
		detail += ", containment " + ann[AnnDupContainment]
	}
	// The ledger keeps an annotation an event omits: clear what the record
	// carries from before (a candidate's, or an earlier fold's before a
	// revive) and this fold does not set.
	for _, k := range []string{AnnDupCandidateOf, AnnDupSiblingOf, AnnDupCosine, AnnDupVeto, AnnDupContainment, AnnDupWidened} {
		if _, set := ann[k]; !set && a.rec.Annotations[k] != "" {
			ann[k] = ""
		}
	}
	if a.subj == subjDigestedBoard || a.subj == subjDigestedEmployer {
		// Already shown: a revive with the same text goes back to it
		// (reviveEvent) rather than to Live, so it is not triaged or digested
		// again.
		ann[DuplicateFromKey] = string(a.rec.Status)
	}
	return &ledger.Event{V: ledger.SchemaVersion, At: now, Key: a.rec.Key, Status: posting.Duplicate,
		Annotations: ann, Reason: "duplicate of " + string(of.rec.Key) + " (" + detail + ")"}
}

// titleMatchScratch holds per-worker reusable maps for titleMatchesBoundedWithScratch.
// A scratch value must not be shared across goroutines.
type titleMatchScratch struct {
	shared map[int]int
	cut    map[int]int
	seen   map[int]int
}

// titleMatches are the postings of a's company ranked before it whose titles
// overlap a's by NearDupTitleMin, or share a's exact roleTitle (or normRoleTitle
// for a job board onto an employer posting), at most NearDupMaxCandidates of
// them. Before enforcing NearDupMaxCandidates, exact roleTitle matches and
// location-compatible matches (exact looseLocation, or a job board's
// non-conflicting boardPlaceFit onto an employer) are prioritized ahead of
// loose title matches so large employers with more than NearDupMaxCandidates
// open roles do not drop the true twin; capped says some were left out. A
// title its source cut inside a bracket (a.cutTitle) scores employer postings
// on the better of its title as served and its words without that bracket (so
// an identical 80-character employer title still matches), and any other
// posting by its title as served.
func titleMatches(a *dupRec, i int, recs []*dupRec, index map[titleToken][]int, roleIndex, normRoleIndex map[roleKey][]int) (out []dupMatch, capped bool) {
	out, capped, _ = titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, normRoleIndex, nil, nil)
	return out, capped
}

// titleMatchesBounded is titleMatches bounded by stop(): when stop returns
// true, scanning aborts immediately and ok is false so callers do not decide
// from a partial candidate scan.
func titleMatchesBounded(a *dupRec, i int, recs []*dupRec, index map[titleToken][]int, roleIndex, normRoleIndex map[roleKey][]int, stop func() bool) (out []dupMatch, capped, ok bool) {
	return titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, normRoleIndex, stop, nil)
}

// titleMatchesBoundedWithScratch is titleMatchesBounded with optional
// per-worker scratch maps to avoid per-call allocations. A nil scratch is safe.
func titleMatchesBoundedWithScratch(a *dupRec, i int, recs []*dupRec, index map[titleToken][]int, roleIndex, normRoleIndex map[roleKey][]int, stop func() bool, scratch *titleMatchScratch) (out []dupMatch, capped, ok bool) {
	var seen map[int]int
	if scratch != nil {
		if scratch.seen == nil {
			scratch.seen = map[int]int{}
		}
		seen = scratch.seen
	}

	// Fast path for digested employer postings: they are fold-only under strict
	// rules (same role and location, employer tier), so roleIndex already holds
	// every possible match in strictly ascending rank order without scanning
	// token posting lists.
	//
	// A digested employer posting with no roleTitle keeps the token path
	// below: there, postings that also lack one can still match it.
	if a.subj == subjDigestedEmployer && a.role != "" {
		if stop != nil && stop() {
			return nil, false, false
		}
		roleList := roleIndex[roleKey{a.company, a.role}]
		if len(roleList) == 0 || roleList[0] >= i {
			return nil, false, true
		}
		col := makeCandidateCollector(a, recs, NearDupMaxCandidates, stop, false, true, seen)
		for idx, j := range roleList {
			if j >= i {
				break
			}
			if idx&255 == 255 && stop != nil && stop() {
				return nil, false, false
			}
			if recs[j].rec.Key == a.rec.Key || recs[j].loc != a.loc {
				continue
			}
			sim := textsim.Jaccard(a.title, recs[j].title)
			if a.cutTitle != nil && recs[j].tier == tierEmployer {
				sim = max(sim, textsim.Jaccard(a.cutTitle, recs[j].title))
			}
			m := dupMatch{j: j, score: 0, exactRescue: true}
			if sim >= NearDupTitleMin {
				m = dupMatch{j: j, score: sim}
			}
			if !col.add(m) {
				return nil, false, false
			}
		}
		return col.finish()
	}

	count := func(words textsim.Set, dst map[int]int) (map[int]int, bool) {
		if dst == nil {
			dst = map[int]int{}
		} else if len(dst) > 0 {
			clear(dst)
		}
		for h := range words {
			if stop != nil && stop() {
				return nil, false
			}
			for idx, j := range index[titleToken{a.company, h}] {
				if j >= i {
					break
				}
				if idx&255 == 255 && stop != nil && stop() {
					return nil, false
				}
				dst[j]++
			}
		}
		return dst, true
	}
	var sharedDst map[int]int
	if scratch != nil {
		if scratch.shared == nil {
			scratch.shared = map[int]int{}
		}
		sharedDst = scratch.shared
	}
	shared, ok := count(a.title, sharedDst)
	if !ok {
		return nil, false, false
	}
	var cut map[int]int
	if a.cutTitle != nil {
		var cutDst map[int]int
		if scratch != nil {
			if scratch.cut == nil {
				scratch.cut = map[int]int{}
			}
			cutDst = scratch.cut
		}
		cut, ok = count(a.cutTitle, cutDst)
		if !ok {
			return nil, false, false
		}
		for j := range cut {
			if _, has := shared[j]; !has {
				shared[j] = 0
			}
		}
	}
	col := makeCandidateCollector(a, recs, NearDupMaxCandidates, stop, false, true, seen)
	for j, n := range shared {
		// A key a damaged ledger lists twice is never its own survivor; a
		// separate posting with the same text still is a candidate.
		if j >= i || recs[j].rec.Key == a.rec.Key {
			continue
		}
		// Digested employer postings are fold-only under strict rules, so only
		// postings with the same role and place can match them (the fast path
		// above takes those with a roleTitle).
		if a.subj == subjDigestedEmployer && (a.role != recs[j].role || a.loc != recs[j].loc) {
			continue
		}
		sim := 0.0
		if n > 0 {
			sim = float64(n) / float64(len(a.title)+len(recs[j].title)-n)
		}
		// A cut title scores an employer posting, or a same-company posting on
		// another job board (crossBoard), on the better of its served title and
		// its cut lookup.
		if cut != nil && (recs[j].tier == tierEmployer || isCrossBoard(a, recs[j])) {
			if cn := cut[j]; cn > 0 {
				sim = max(sim, float64(cn)/float64(len(a.cutTitle)+len(recs[j].title)-cn))
			}
		}
		if sim >= NearDupTitleMin {
			if !col.add(dupMatch{j: j, score: sim}) {
				return nil, false, false
			}
		}
	}
	// Direct exact-role lookup: NearDupTitleMin never excludes an identical
	// roleTitle at the same company.
	if a.role != "" {
		for _, j := range roleIndex[roleKey{a.company, a.role}] {
			if j >= i {
				break
			}
			if _, exists := col.seen[j]; exists || recs[j].rec.Key == a.rec.Key {
				continue
			}
			if a.subj == subjDigestedEmployer && a.loc != recs[j].loc {
				continue // fold-only, strict: the same place as well as the same role
			}
			if !col.add(dupMatch{j: j, score: 0, exactRescue: true}) {
				return nil, false, false
			}
		}
	}
	// Normalized-role lookup for job-board copies onto employer postings.
	if a.tier == tierJobBoard && a.normRole != "" {
		for _, j := range normRoleIndex[roleKey{a.company, a.normRole}] {
			if j >= i {
				break
			}
			if _, exists := col.seen[j]; exists || recs[j].rec.Key == a.rec.Key || recs[j].tier != tierEmployer {
				continue
			}
			if !col.add(dupMatch{j: j, score: 0}) {
				return nil, false, false
			}
		}
	}
	return col.finish()
}
