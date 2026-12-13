package pipeline

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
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
// query parameter or any posting segment after /job/ carries an id, the folded
// URL is returned. Otherwise n keeps its literal form only when one of its
// posting segments (those after the job or details segment that follows the
// site) carries an id; the locale, tenant and site segments never do, since
// every posting on the board shares them.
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
	for _, seg := range wdSegs[siteLen+1:] {
		if segmentID(seg, true) {
			return wd, true
		}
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
		for _, seg := range segs[i+siteLen+1:] {
			if segmentID(seg, true) {
				return n, true
			}
		}
		return "", false
	}
	return "", false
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
// urlOverlayEntry is the board-local state of a record written, revived, or
// demoted during the current board's reconcileIn loop.
type urlOverlayEntry struct {
	status     posting.Status
	sourceHost string
	urls       []string
}

// urlOverlay tracks postings written or revived as open (or demoted to
// Duplicate) during the current board's reconcileIn loop, keyed by identity
// URL, without mutating the board-start ledgerIndex. Its maps are allocated
// lazily so unchanged boards incur zero allocations.
type urlOverlay struct {
	byURL map[string][]posting.Key
	info  map[posting.Key]urlOverlayEntry
}

// addOpen records a posting written or revived as open during the current board
// loop so later postings in the same board listing see it under its urlKeys.
func (o *urlOverlay) addOpen(p posting.Posting, status posting.Status) {
	if o == nil || closed(status) {
		return
	}
	urls := urlKeys(p)
	if len(urls) == 0 {
		if _, tracked := o.info[p.Key]; !tracked {
			return
		}
	}
	if o.info == nil {
		o.info = map[posting.Key]urlOverlayEntry{}
	}
	o.info[p.Key] = urlOverlayEntry{status: status, sourceHost: p.SourceHost, urls: urls}
	if len(urls) == 0 {
		return
	}
	if o.byURL == nil {
		o.byURL = map[string][]posting.Key{}
	}
	for _, u := range urls {
		o.byURL[u] = insertSorted(o.byURL[u], p.Key)
	}
}

// markClosed records that k was demoted to Duplicate during the current board
// loop so later URL checks in the same board skip it.
func (o *urlOverlay) markClosed(k posting.Key) {
	if o == nil {
		return
	}
	if o.info == nil {
		o.info = map[posting.Key]urlOverlayEntry{}
	}
	in := o.info[k]
	in.status = posting.Duplicate
	in.urls = nil
	o.info[k] = in
}

// urlRecordInfo returns k's effective open status and sourceHost for URL u,
// applying any board-local overlay entry over the board-start index.
func urlRecordInfo(k posting.Key, u string, idx *ledgerIndex, overlay *urlOverlay) (status posting.Status, sourceHost string, ok bool) {
	if overlay != nil {
		if in, found := overlay.info[k]; found {
			if closed(in.status) || !slices.Contains(in.urls, u) {
				return in.status, in.sourceHost, false
			}
			return in.status, in.sourceHost, true
		}
	}
	if idx != nil {
		if in, found := idx.info[k]; found {
			return in.status, in.sourceHost, true
		}
	}
	return "", "", false
}

// urlCandidates returns all unique keys indexed under u across idx.byURL and
// overlay.byURL in sorted key order, without allocating when only one side has
// entries.
func urlCandidates(u string, idx *ledgerIndex, overlay *urlOverlay) []posting.Key {
	var base, extra []posting.Key
	if idx != nil {
		base = idx.byURL[u]
	}
	if overlay != nil {
		extra = overlay.byURL[u]
	}
	if len(extra) == 0 {
		return base
	}
	if len(base) == 0 {
		return extra
	}
	out := make([]posting.Key, 0, len(base)+len(extra))
	i, j := 0, 0
	for i < len(base) && j < len(extra) {
		switch cmp.Compare(base[i], extra[j]) {
		case -1:
			out = append(out, base[i])
			i++
		case 1:
			out = append(out, extra[j])
			j++
		default:
			out = append(out, base[i])
			i++
			j++
		}
	}
	out = append(out, base[i:]...)
	out = append(out, extra[j:]...)
	return out
}

func twinOf(p posting.Posting, now time.Time, idx *ledgerIndex, overlay *urlOverlay, policy survivorPolicy) (orig posting.Key, reason string, ok bool) {
	if k, found := urlTwin(p, idx, overlay, policy); found {
		return k, "same url", true
	}
	if weakKey(p.Key) {
		if fk, err := posting.FallbackKey(p.Company, p.Title, p.Location); err == nil {
			if k, found := idx.atsTwinSharing(p, fk, policy); found {
				return k, "", true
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
// Two of p's links naming different records name none.
func urlClaim(p posting.Posting, idx *ledgerIndex, overlay *urlOverlay) (posting.Key, bool) {
	var found posting.Key
	for _, u := range urlKeys(p) {
		var claim posting.Key
		n := 0
		for _, k := range urlCandidates(u, idx, overlay) {
			if k == p.Key || weakKey(k) {
				continue
			}
			st, _, ok := urlRecordInfo(k, u, idx, overlay)
			if !ok || closed(st) {
				continue
			}
			claim, n = k, n+1
		}
		switch {
		case n != 1:
			continue // nobody claims it, or several do
		case found == "":
			found = claim
		case found != claim:
			return "", false
		}
	}
	return found, found != ""
}

// urlTwin is rule 1. Two of p's links naming different records name none.
// An employer-tier posting beats a job-board record that does not retain
// immutable survivor status under policy (markURLTwins demotes non-terminal
// job-board records when an ATS-keyed p is written live; unworked Digested
// job-board records wait for handoff in AnnotateNearDuplicates). That holds for
// a weakly keyed employer careers page too: it stays live beside such a record
// rather than folding onto it, as wrong-way repair would reopen it (PR #379).
func urlTwin(p posting.Posting, idx *ledgerIndex, overlay *urlOverlay, policy survivorPolicy) (posting.Key, bool) {
	found, ok := urlClaim(p, idx, overlay)
	if !ok {
		return "", false
	}
	var st posting.Status
	var sourceHost string
	if overlay != nil {
		if in, has := overlay.info[found]; has {
			st, sourceHost = in.status, in.sourceHost
		} else {
			in := idx.info[found]
			st, sourceHost = in.status, in.sourceHost
		}
	} else {
		in := idx.info[found]
		st, sourceHost = in.status, in.sourceHost
	}
	if tierOfPosting(p.Key, p.SourceHost) < identityTier(found, st, sourceHost, p.Key, policy) {
		return "", false
	}
	return found, true
}

// markURLTwins is rule 1 from the other side: an employer-tier ATS posting p
// written live beats all eligible non-terminal, unprotected records sharing its
// identity link (including multi-copy job-board URLs and weakKey job-board
// scrapes) unless another open employer-tier ATS record or a protected/worked-on
// survivor claims that URL. Digested job-board records are left untouched here
// so handoff waits until p is Digested.
func markURLTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, now time.Time, idx *ledgerIndex, overlay *urlOverlay, policy survivorPolicy) (int, error) {
	if weakKey(p.Key) || tierOfPosting(p.Key, p.SourceHost) != tierEmployer {
		return 0, nil
	}
	pTier := tierOfPosting(p.Key, p.SourceHost)
	var demoteKeys []posting.Key
	var demoteSeen map[posting.Key]bool
	for _, u := range urlKeys(p) {
		cands := urlCandidates(u, idx, overlay)
		if len(cands) == 0 {
			continue
		}
		var urlDemote []posting.Key
		blocked := false
		for _, k := range cands {
			if k == p.Key {
				continue
			}
			st, sourceHost, ok := urlRecordInfo(k, u, idx, overlay)
			if !ok || closed(st) {
				continue
			}
			if (!weakKey(k) && tierOfPosting(k, sourceHost) == tierEmployer) ||
				policy.isProtected(k) ||
				policy.jobBoardRetainsSurvivor(k, st, sourceHost, p.Key) {
				blocked = true
				break
			}
			if st.Terminal() || tierOfPosting(k, sourceHost) < pTier {
				continue
			}
			urlDemote = append(urlDemote, k)
		}
		if blocked || len(urlDemote) == 0 {
			continue
		}
		if demoteSeen == nil {
			demoteSeen = map[posting.Key]bool{}
		}
		for _, k := range urlDemote {
			if !demoteSeen[k] {
				demoteSeen[k] = true
				demoteKeys = append(demoteKeys, k)
			}
		}
	}
	if len(demoteKeys) == 0 {
		return 0, nil
	}
	var evs, reparents []ledger.Event
	reparentSeen := map[posting.Key]bool{}
	for _, k := range demoteKeys {
		r, ok := l.Get(k)
		if !ok || r.Status.Terminal() || policy.isProtected(k) || policy.jobBoardRetainsSurvivor(k, r.Status, r.Posting.SourceHost, p.Key) {
			continue
		}
		evs = append(evs, ledger.Event{
			V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)},
			Reason:      "duplicate of " + string(p.Key) + " (same url)",
		})
		reparents = append(reparents, reparentEvents(l, idx, k, p.Key, now, reparentSeen)...)
	}
	demoted := len(evs)
	if demoted == 0 {
		return 0, nil
	}
	evs = append(evs, reparents...)
	n, err := appendBatched(ctx, l, evs)
	n = min(n, demoted)
	if overlay != nil {
		for i := range n {
			overlay.markClosed(evs[i].Key)
		}
	}
	return n, err
}

// crossCandidates are the live records under a different ATS with p's tuple
// that also share a requisition id with p (requisitionIDs). The tuple alone is
// not proof: a company reuses a title across requisitions, and one role opened
// twice is two jobs. A posting with no requisition id has no candidate.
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
// before the same role under another ATS, which arrived first, so those
// records become p's duplicates, whatever order the boards ran in. A record
// that is terminal now or that policy protects is left alone. rank is when p
// was first seen, which orders it against the candidates: now for a record
// written this run, its own first sighting for a revived one.
func markCrossTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, rank, now time.Time, idx *ledgerIndex, overlay *urlOverlay, policy survivorPolicy) (int, error) {
	if weakKey(p.Key) {
		return 0, nil
	}
	if survivor, ok := crossSurvivor(p, rank, idx, policy); !ok || survivor != p.Key {
		return 0, nil
	}
	var evs, reparents []ledger.Event
	seen := map[posting.Key]bool{}
	for _, k := range crossCandidates(p, idx) {
		r, ok := l.Get(k)
		if !ok || r.Status.Terminal() || policy.isProtected(k) || policy.jobBoardRetainsSurvivor(k, r.Status, r.Posting.SourceHost, p.Key) {
			continue
		}
		evs = append(evs, ledger.Event{V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)}, Reason: "duplicate of " + string(p.Key) + " (same role on another ats)"})
		reparents = append(reparents, reparentEvents(l, idx, k, p.Key, now, seen)...)
	}
	demoted := len(evs)
	evs = append(evs, reparents...)
	n, err := appendBatched(ctx, l, evs)
	n = min(n, demoted)
	if overlay != nil {
		for i := range n {
			overlay.markClosed(evs[i].Key)
		}
	}
	return n, err
}
