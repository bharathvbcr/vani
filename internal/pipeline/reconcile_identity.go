package pipeline

import (
	"cmp"
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// Exact identity across sources. Reconcile keys a posting by its own ATS, so
// the same job reached through two routes (a company page that links to its
// Greenhouse posting, or one role listed on both Greenhouse and Lever) lands
// as two records. These rules fold the cases where the two records are
// provably one job, by the posting's own link or by an identical
// company|title|location tuple. Anything less than that stays two records:
// the same company and title in two cities is two requisitions.

// minIDDigits is how many digits a path segment needs to count as a job id. A
// segment such as "v2" or "web3" names a section of a site, not a posting.
const minIDDigits = 3

// identityURL reduces a posting link to the form identity is compared on: the
// joburl form (tracking parameters, fragment and default port gone, Greenhouse
// hosts folded) with http read as https, application sub-page tails stripped
// (joburl.ApplyBase), and Workday routes folded (joburl.WorkdayPosting) when
// the folded posting carries a job-naming query parameter or a posting id
// segment after /job/. On a Workday route only the query and posting segments
// count (workdayIdentity): the site segment names a board, so a numeric site
// such as recruiting/acme/1234 is not an id. ok is false for a
// link that does not parse, and for one that names no posting: a careers
// homepage is shared by every job a company lists, so only a link whose path
// holds an id segment (at least minIDDigits digits or a structured short
// alphanumeric posting id) or one that keeps a job-naming parameter counts.
func identityURL(raw string) (string, bool) {
	n, err := joburl.Normalize(raw)
	if err != nil {
		return "", false
	}
	n = "https://" + strings.TrimPrefix(strings.TrimPrefix(n, "https://"), "http://")
	if base, ok := joburl.ApplyBase(n); ok {
		n = base
	}
	if wd, ok := joburl.WorkdayPosting(n); ok {
		return workdayIdentity(n, wd)
	}
	if !carriesID(n) {
		return "", false
	}
	return n, true
}

// workdayIdentity is identityURL for a recognised Workday posting route: n is
// the normalised link, wd its WorkdayPosting fold. When wd keeps a job-naming
// query parameter, a kept intermediate ID segment, or a final slug carrying a
// structured requisition suffix, the folded URL is returned. Otherwise n keeps
// its literal form only when an intermediate posting segment (between job/ or
// details/ and the final slug) carries an id or the final slug carries a
// structured requisition suffix; bare numeric tokens in a title slug (such as
// "-2026" or "-365") never count as standalone posting ids, and the locale,
// tenant and site segments never do, since every posting on the board shares
// them.
func workdayIdentity(n, wd string) (string, bool) {
	rest, query, _ := strings.Cut(wd, "?")
	if query != "" {
		return wd, true // joburl keeps only job-naming parameters (gh_jid, req_id, ...)
	}
	scheme, afterScheme, ok := strings.Cut(rest, "://")
	if !ok {
		return "", false
	}
	host, wdPath, ok := strings.Cut(afterScheme, "/")
	if !ok {
		return "", false
	}
	u, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return "", false
	}
	siteLen := 1
	if sources.WorkdaySiteHost(u.Hostname()) {
		siteLen = 3
	}
	wdSegs := strings.Split(wdPath, "/")
	if len(wdSegs) < siteLen+2 || wdSegs[siteLen] != "job" {
		return "", false
	}
	wdPosting := wdSegs[siteLen+1:]
	// WorkdayPosting keeps only intermediate segments that passed
	// joburl.WorkdaySegmentIsID, followed by the final slug.
	if len(wdPosting) > 1 || workdaySlugHasID(wdPosting[len(wdPosting)-1]) {
		return wd, true
	}
	// wdSegs[:siteLen] is the site path; n holds the same site path, possibly
	// after a locale segment, followed by job/ or details/.
	sitePath := strings.Join(wdSegs[:siteLen], "/")
	nRest, _, _ := strings.Cut(n, "?")
	_, nAfterScheme, _ := strings.Cut(nRest, "://")
	_, nPath, _ := strings.Cut(nAfterScheme, "/")
	segs := strings.Split(nPath, "/")
	for i := 0; i+siteLen < len(segs); i++ {
		if strings.Join(segs[i:i+siteLen], "/") != sitePath {
			continue
		}
		if route := segs[i+siteLen]; route != "job" && route != "details" {
			continue
		}
		postingSegs := segs[i+siteLen+1:]
		for j, seg := range postingSegs {
			if strings.EqualFold(seg, "apply") {
				postingSegs = postingSegs[:j]
				break
			}
		}
		if len(postingSegs) == 0 {
			return "", false
		}
		for _, seg := range postingSegs[:len(postingSegs)-1] {
			if segmentID(seg, true) {
				return n, true
			}
		}
		if workdaySlugHasID(postingSegs[len(postingSegs)-1]) {
			return n, true
		}
		return "", false
	}
	return "", false
}

// workdaySlugHasID reports whether a Workday final title slug carries a
// structured requisition or posting identifier (as the whole slug, after an "_"
// separator, or as the final "-" token), while rejecting bare numeric title
// tokens such as four-digit years ("-2026") or three-digit numbers ("-365").
func workdaySlugHasID(slug string) bool {
	if joburl.WorkdaySegmentIsID(slug) {
		return true
	}
	for i := range len(slug) {
		if slug[i] == '_' && joburl.WorkdaySegmentIsID(slug[i+1:]) {
			return true
		}
	}
	if i := strings.LastIndexByte(slug, '-'); i >= 0 && joburl.WorkdaySegmentIsID(slug[i+1:]) {
		return true
	}
	return false
}

// carriesID reports whether a normalised link names one posting.
func carriesID(n string) bool {
	rest, query, _ := strings.Cut(n, "?")
	if query != "" {
		return true // joburl keeps only job-naming parameters (gh_jid, req_id, ...)
	}
	_, afterScheme, _ := strings.Cut(rest, "://")
	_, path, _ := strings.Cut(afterScheme, "/")
	for k, seg := range strings.Split(path, "/") {
		// A short alphanumeric token counts only below the first path segment:
		// the first names a board, team or company (jobs.ashbyhq.com/Team17 is
		// a board homepage shared by every job it lists).
		if segmentID(seg, k > 0) {
			return true
		}
	}
	return false
}

// segmentID reports whether one path segment is a posting id: at least
// minIDDigits digits, or, when allowShort, a structured short alphanumeric id.
func segmentID(seg string, allowShort bool) bool {
	digits := 0
	for _, r := range seg {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits >= minIDDigits || allowShort && isShortAlnumID(seg)
}

// minShortAlnumIDLen is the shortest compact alphanumeric path segment that
// can count as a posting id when it has fewer than minIDDigits digits.
const minShortAlnumIDLen = 6

// isShortAlnumID reports whether seg is a structured short alphanumeric
// posting id with fewer than minIDDigits digits (such as a Workable uppercase
// shortcode, a mixed-case base62/nanoid token, an interleaved alphanumeric id,
// an uppercase prefix-number req id like "JR-12", or a low-digit UUID), while
// rejecting generic path segments such as "v2", "web3", "k8s", "i18n", "12",
// "en-us", "phase2", "base64", or "level-2".
func isShortAlnumID(seg string) bool {
	if len(seg) < 4 {
		return false
	}
	var digits, upper, lower, seps, transitions int
	allHex := true
	lastKind := 0 // 1 = digit, 2 = letter
	for i := range len(seg) {
		c := seg[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
			if lastKind == 2 {
				transitions++
			}
			lastKind = 1
		case c >= 'A' && c <= 'Z':
			upper++
			if c > 'F' {
				allHex = false
			}
			if lastKind == 1 {
				transitions++
			}
			lastKind = 2
		case c >= 'a' && c <= 'z':
			lower++
			if c > 'f' {
				allHex = false
			}
			if lastKind == 1 {
				transitions++
			}
			lastKind = 2
		case c == '-' || c == '_':
			seps++
			if c == '_' {
				allHex = false
			}
		default:
			return false
		}
	}
	letters := upper + lower
	if digits == 0 || letters == 0 {
		return false
	}
	if seps == 0 {
		if len(seg) < minShortAlnumIDLen {
			return false
		}
		// Mixed-case token (base62/nanoid), all-uppercase token (Workable
		// shortcode), or lowercase token with interleaved digits.
		return (upper > 0 && lower > 0) || lower == 0 || (digits >= 2 && transitions >= 2)
	}
	// Low-digit hyphenated hex UUID-like id.
	if allHex && letters+digits >= 16 {
		return true
	}
	// Structured uppercase prefix + separator + at least two digits (e.g. "JR-12", "REQ_42").
	if seps == 1 && lower == 0 && digits >= 2 && upper >= 1 && upper <= 4 {
		sep := strings.IndexAny(seg, "-_")
		if sep == upper && len(seg)-sep-1 == digits {
			return true
		}
	}
	return false
}

// urlKeys are the identity links of a posting (its URL and its ApplyURL), each
// once, in a fixed order; nil when it has none.
func urlKeys(p posting.Posting) []string {
	var out []string
	for _, raw := range []string{p.URL, p.ApplyURL} {
		if u, ok := identityURL(raw); ok && (len(out) == 0 || out[0] != u) {
			out = append(out, u)
		}
	}
	return out
}

// identityTier is the exact-identity survivor tier of an existing open record:
// tierJobBoard for a job-board record that does not retain immutable survivor
// status (unprotected non-terminal, or unworked Digested), and tierEmployer for
// an employer record or an owner-protected / worked-on job-board record.
func identityTier(k posting.Key, status posting.Status, sourceHost string, rival posting.Key, policy survivorPolicy) int8 {
	return policy.identityTier(k, status, sourceHost, rival)
}

// twinOf says which existing record the new posting p repeats, and why. now is
// the time p will be first seen, which ranks it against records written in
// the same run. Rules, first match wins:
//
//  1. p shares an identity link (identityURL) with exactly one live ATS-keyed
//     record: a link two or more records claim identifies none of them. An
//     employer-tier ATS posting beats any job-board record that does not retain
//     immutable survivor status under policy (markURLTwins demotes non-terminal
//     unprotected job-board records when p is written live; unworked Digested
//     job-board records stay Digested until AnnotateNearDuplicates completes
//     the handoff after p is Digested).
//  2. p is ATS-keyed and its company|title|location tuple equals that of a
//     live record under a different ATS (the same ATS lists distinct
//     requisitions as distinct ids, so it is not a twin) and the two share a
//     requisition id (reconcile_requisition.go): the same tuple alone is not
//     proof, so without a shared id they stay two records (near-duplicate
//     detection may still fold them on their text). The survivor is the
//     employer tier (and immutable owner-protected/worked-on job-board records)
//     before other job-board records, then earliest first seen, ties by key; p
//     is the twin only when it is not it. Records already folded by an earlier
//     build stay folded: nothing here unfolds a Duplicate, and one comes back
//     only when its survivor is gone (reviveDuplicate), judged by these rules.
//  3. p is weakly keyed (fallback or careers page) and a live ATS record has
//     its tuple and shares a link or requisition id with it (the tuple alone is
//     not proof, as in rule 2).
//
// ok is false when p repeats nothing. It decides p alone; markURLTwins and
// markCrossTwins are its mirror for the record that arrives second but ranks
// first.
func twinOf(p posting.Posting, now time.Time, idx *ledgerIndex, policy survivorPolicy) (orig posting.Key, reason string, ok bool) {
	if k, found := urlTwin(p, idx, policy); found {
		return k, "same url", true
	}
	if weakKey(p.Key) {
		if fk, err := posting.FallbackKey(p.Company, p.Title, p.Location); err == nil {
			if k, found := idx.atsTwinSharing(p, fk, policy); found {
				return k, "", true
			}
		}
		if isScrapedAggregator(p.Key, p.SourceHost) {
			if survivor, found := crossSurvivor(p, now, idx, policy); found && survivor != p.Key {
				return survivor, "same role on another board", true
			}
		}
		return "", "", false
	}
	if survivor, found := crossSurvivor(p, now, idx, policy); found && survivor != p.Key {
		return survivor, "same role on another ats", true
	}
	return "", "", false
}

// urlClaim finds the unique live ATS-keyed record claiming p's identity links.
// When multiple open ATS-keyed records share a link, it resolves to the unique
// open tierEmployer claimant if every other open claimant on that link is an
// unworked Digested tierJobBoard record waiting for handoff under policy. When
// no ATS-keyed record claims p's links and p is a scraped aggregator Page
// posting, it falls back to a unique open tierJobBoard Page claimant from a
// different canonical board, subject to !conflictingRequisitions,
// !crossCountryConflict, directionalPlaceFit != placeConflict, and
// !workModesConflict. Two of p's links naming different records name none, and
// two records carrying non-empty, disjoint requisition id sets never claim each
// other by URL.
func urlClaim(p posting.Posting, idx *ledgerIndex, policy survivorPolicy) (posting.Key, bool) {
	urls := urlKeys(p)
	var found posting.Key
	var atsAmbiguous map[string]bool
	for _, u := range urls {
		var open []posting.Key
		for _, k := range idx.byURL[u] {
			if k == p.Key || weakKey(k) || closed(idx.info[k].status) {
				continue
			}
			open = append(open, k)
		}
		var claim posting.Key
		switch len(open) {
		case 0:
			continue
		case 1:
			claim = open[0]
		default:
			var emp posting.Key
			empCount := 0
			for _, k := range open {
				if tierOfPosting(k, idx.info[k].sourceHost) == tierEmployer {
					emp, empCount = k, empCount+1
				}
			}
			if empCount != 1 {
				if atsAmbiguous == nil {
					atsAmbiguous = map[string]bool{}
				}
				atsAmbiguous[u] = true
				continue // no unique employer claimant: link is ambiguous
			}
			allUnworkedDigestedBoard := true
			for _, k := range open {
				if k == emp {
					continue
				}
				in := idx.info[k]
				if tierOfPosting(k, in.sourceHost) != tierJobBoard ||
					in.status != posting.Digested ||
					policy.jobBoardRetainsSurvivor(k, in.status, in.sourceHost, emp) {
					allUnworkedDigestedBoard = false
					break
				}
			}
			if !allUnworkedDigestedBoard {
				if atsAmbiguous == nil {
					atsAmbiguous = map[string]bool{}
				}
				atsAmbiguous[u] = true
				continue
			}
			claim = emp
		}
		switch {
		case found == "":
			found = claim
		case found != claim:
			return "", false
		}
	}
	if found != "" {
		if conflictingRequisitions(requisitionIDs(p.Key, p), idx.info[found].reqs) {
			return "", false
		}
		return found, true
	}
	if !isScrapedAggregator(p.Key, p.SourceHost) {
		return "", false
	}
	_, pBoard := boardOfPosting(p.Key, p.SourceHost)
	for _, u := range urls {
		if atsAmbiguous[u] {
			continue
		}
		var boardOpen []posting.Key
		for _, k := range idx.byURL[u] {
			in := idx.info[k]
			if k == p.Key || !in.weak || k.ATS() != posting.Page || in.board == "" || closed(in.status) {
				continue
			}
			boardOpen = append(boardOpen, k)
		}
		if len(boardOpen) != 1 {
			continue
		}
		claim := boardOpen[0]
		if idx.info[claim].board == pBoard {
			continue // same-board isolation: never fold onto the same canonical board
		}
		switch {
		case found == "":
			found = claim
		case found != claim:
			return "", false
		}
	}
	if found == "" {
		return "", false
	}
	in := idx.info[found]
	if conflictingRequisitions(requisitionIDs(p.Key, p), in.reqs) {
		return "", false
	}
	pPlace := parsePlace(p)
	if crossCountryConflict(pPlace, in.place) || directionalPlaceFit(pPlace, in.place, true) == placeConflict {
		return "", false
	}
	if workModesConflict(titleWorkModes(p.Title), in.workModes) {
		return "", false
	}
	return found, true
}

// urlTwin is rule 1. Two of p's links naming different records name none.
// An employer-tier posting beats a job-board record that does not retain
// immutable survivor status under policy (markURLTwins demotes non-terminal
// job-board records when an ATS-keyed p is written live; unworked Digested
// job-board records wait for handoff in AnnotateNearDuplicates). That holds for
// a weakly keyed employer careers page too: it stays live beside such a record
// rather than folding onto it, as wrong-way repair would reopen it (PR #379).
func urlTwin(p posting.Posting, idx *ledgerIndex, policy survivorPolicy) (posting.Key, bool) {
	found, ok := urlClaim(p, idx, policy)
	if !ok {
		return "", false
	}
	if tierOfPosting(p.Key, p.SourceHost) < identityTier(found, idx.info[found].status, idx.info[found].sourceHost, p.Key, policy) {
		return "", false
	}
	return found, true
}

// markURLTwins is rule 1 from the other side: an employer-tier ATS posting p
// written live beats every non-terminal, unprotected job-board record and
// weakly keyed copy that shares one of its identity links, demoting those
// records to p's duplicates with their children reparented in the same batch.
// A link that another open non-weak employer-tier record (or a non-weak
// job-board record that retains survivor status under policy) also claims
// identifies no one and demotes nothing, as in urlClaim. Unlike urlClaim,
// several job-board or weak copies claiming one link do not make it ambiguous
// here: p is the employer's own posting at that link, so each of them is a
// copy of it, unless its requisition ids and p's are both non-empty and
// disjoint (conflictingRequisitions), which names another job (two job-board
// copies left split by earlier runs are the common case: one listing never
// sees its own writes). Digested records are left untouched
// (blocksExactDemotion) so handoff waits until p is Digested.
func markURLTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, now time.Time, idx *ledgerIndex, policy survivorPolicy) (int, error) {
	if weakKey(p.Key) || tierOfPosting(p.Key, p.SourceHost) != tierEmployer {
		return 0, nil
	}
	var cands []posting.Key
	added := map[posting.Key]bool{}
	pReqs := requisitionIDs(p.Key, p)
	for _, u := range urlKeys(p) {
		var urlCands []posting.Key
		blocked := false
		for _, k := range idx.byURL[u] {
			in := idx.info[k]
			if k == p.Key || closed(in.status) {
				continue
			}
			if !weakKey(k) && identityTier(k, in.status, in.sourceHost, p.Key, policy) <= tierEmployer {
				blocked = true // another employer-tier claim: the link identifies no one
				break
			}
			// A record naming a different requisition is another job at
			// the same link, as in urlClaim: it is never p's copy.
			if conflictingRequisitions(pReqs, in.reqs) {
				continue
			}
			urlCands = append(urlCands, k)
		}
		if blocked {
			continue
		}
		for _, k := range urlCands {
			if !added[k] {
				added[k] = true
				cands = append(cands, k)
			}
		}
	}
	var evs, reparents []ledger.Event
	seen := map[posting.Key]bool{}
	for _, k := range cands {
		r, ok := l.Get(k)
		if !ok || policy.blocksExactDemotion(r, p.Key) {
			continue
		}
		evs = append(evs, ledger.Event{
			V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)},
			Reason:      "duplicate of " + string(p.Key) + " (same url)",
		})
		reparents = append(reparents, reparentEvents(l, idx, k, p.Key, now, seen)...)
	}
	if len(evs) == 0 {
		return 0, nil
	}
	demoted := len(evs)
	evs = append(evs, reparents...)
	n, err := appendBatched(ctx, l, evs)
	return min(n, demoted), err
}

// reqTitlesAgree reports whether two titles agree for a link-derived
// requisition ID match, mirroring reqTitleAgrees in neardup.go.
func reqTitlesAgree(keyA posting.Key, titleA string, keyB posting.Key, titleB string) bool {
	roleA, roleB := roleTitle(titleA), roleTitle(titleB)
	if roleA != "" && roleA == roleB {
		return true
	}
	wa, wb := textsim.TokenSet(looseTitleWords(titleA)), textsim.TokenSet(looseTitleWords(titleB))
	sim := textsim.Jaccard(wa, wb)
	if cut := cutTitleLookup(keyA, titleA); cut != "" {
		sim = max(sim, textsim.Jaccard(textsim.TokenSet(looseTitleWords(cut)), wb))
	}
	if cut := cutTitleLookup(keyB, titleB); cut != "" {
		sim = max(sim, textsim.Jaccard(wa, textsim.TokenSet(looseTitleWords(cut))))
	}
	return sim >= NearDupTitleMin
}

// sharesKeyRequisitionID reports whether reqs holds the requisition id that
// key carries in its own ATS key (keyRequisition).
func sharesKeyRequisitionID(reqs []string, key posting.Key) bool {
	id := keyRequisition(key)
	if id == "" {
		return false
	}
	return sharesRequisition(reqs, []string{id})
}

// crossCandidates are the live records under a different ATS with p's tuple
// that also share a requisition id with p (requisitionIDs). For a scraped
// aggregator posting (isScrapedAggregator), candidates are open tierJobBoard
// Page records from a distinct canonical job board sharing p's tuple and a
// requisition id, passing !workModesConflict, !crossCountryConflict,
// directionalPlaceFit != placeConflict, and reqTitlesAgree for link-derived
// IDs. The tuple alone is not proof: a company reuses a title across
// requisitions, and one role opened twice is two jobs. A posting with no
// requisition id has no candidate.
func crossCandidates(p posting.Posting, idx *ledgerIndex) []posting.Key {
	fk, err := posting.FallbackKey(p.Company, p.Title, p.Location)
	if err != nil {
		return nil
	}
	reqs := requisitionIDs(p.Key, p)
	if len(reqs) == 0 {
		return nil
	}
	var out []posting.Key
	if isScrapedAggregator(p.Key, p.SourceHost) {
		_, pBoard := boardOfPosting(p.Key, p.SourceHost)
		pPlace := parsePlace(p)
		pModes := titleWorkModes(p.Title)
		for _, k := range idx.boardPages[fk] {
			in := idx.info[k]
			if k == p.Key || closed(in.status) || in.board == "" || in.board == pBoard {
				continue
			}
			if !sharesRequisition(reqs, in.reqs) || workModesConflict(pModes, in.workModes) {
				continue
			}
			if crossCountryConflict(pPlace, in.place) || directionalPlaceFit(pPlace, in.place, true) == placeConflict {
				continue
			}
			if !sharesKeyRequisitionID(reqs, k) && !sharesKeyRequisitionID(in.reqs, p.Key) && !reqTitlesAgree(p.Key, p.Title, k, in.title) {
				continue
			}
			out = append(out, k)
		}
		return out
	}
	for _, k := range idx.ats[fk] {
		if k != p.Key && k.ATS() != p.Key.ATS() && !closed(idx.info[k].status) && sharesRequisition(reqs, idx.info[k].reqs) {
			out = append(out, k)
		}
	}
	return out
}

// crossSurvivor is rule 2's survivor among p and its candidates: employer tier
// (and immutable owner-protected/worked-on job-board records) before other
// job-board records, then earliest first seen, ties by key. ok is false when p
// has no candidate.
func crossSurvivor(p posting.Posting, now time.Time, idx *ledgerIndex, policy survivorPolicy) (posting.Key, bool) {
	cands := crossCandidates(p, idx)
	if len(cands) == 0 {
		return "", false
	}
	best, bestTier, bestAt := p.Key, tierOfPosting(p.Key, p.SourceHost), now
	for _, k := range cands {
		in := idx.info[k]
		tier := identityTier(k, in.status, in.sourceHost, p.Key, policy)
		if cmp.Or(cmp.Compare(tier, bestTier), in.firstSeen.Compare(bestAt), cmp.Compare(k, best)) < 0 {
			best, bestTier, bestAt = k, tier, in.firstSeen
		}
	}
	return best, true
}

// markCrossTwins is rule 2 from the other side: p was written live and ranks
// before the same role under another ATS (or another scraped job board when
// isScrapedAggregator(p)), which arrived first, so those records become p's
// duplicates, whatever order the boards ran in. A record that is terminal now,
// is tierEmployer when p is a scraped aggregator, or that policy protects is
// left alone. rank is when p was first seen, which orders it against the
// candidates: now for a record written this run, its own first sighting for a
// revived one.
func markCrossTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, rank, now time.Time, idx *ledgerIndex, policy survivorPolicy) (int, error) {
	scraped := isScrapedAggregator(p.Key, p.SourceHost)
	if weakKey(p.Key) && !scraped {
		return 0, nil
	}
	if survivor, ok := crossSurvivor(p, rank, idx, policy); !ok || survivor != p.Key {
		return 0, nil
	}
	reasonSuffix := " (same role on another ats)"
	if scraped {
		reasonSuffix = " (same role on another board)"
	}
	var evs, reparents []ledger.Event
	seen := map[posting.Key]bool{}
	for _, k := range crossCandidates(p, idx) {
		r, ok := l.Get(k)
		if !ok || policy.blocksExactDemotion(r, p.Key) {
			continue
		}
		if scraped && tierOfPosting(k, r.Posting.SourceHost) == tierEmployer {
			continue
		}
		evs = append(evs, ledger.Event{V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)}, Reason: "duplicate of " + string(p.Key) + reasonSuffix})
		reparents = append(reparents, reparentEvents(l, idx, k, p.Key, now, seen)...)
	}
	demoted := len(evs)
	evs = append(evs, reparents...)
	n, err := appendBatched(ctx, l, evs)
	return min(n, demoted), err
}
