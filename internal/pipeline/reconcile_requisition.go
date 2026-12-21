package pipeline

import (
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A requisition id is the company's own number for a job, the one thing that
// proves two records under different ATSes are one job when their links differ
// (the same company, title and place alone can be two requisitions: one role
// opened twice, or a title a company reuses). A posting carries one in two
// places:
//
//   - its key, for the ATSes whose key id is the requisition number: Workday
//     (wd:tenant:site:JR-123), Oracle HCM, Jibe (req_id) and IBM (jobId);
//   - its link, in a job-naming query parameter (req_id, career_job_req_id,
//     job_id, jobid/jobId, jid) that the joburl form keeps. gh_jid is left
//     out: it is Greenhouse's own id, which the Greenhouse record already
//     carries as its key.
//
// Two ids match when their letters and digits do, ignoring case, so "JR-123" is
// "jr123". An id needs at least minReqChars characters and a digit: "1" and
// "new" name no job.

// minReqChars is the fewest letters and digits a requisition id has.
const minReqChars = 3

// reqKeyATS are the ATSes whose key ends in the requisition number.
var reqKeyATS = map[posting.ATS]bool{posting.Workday: true, posting.OracleHCM: true, posting.Jibe: true, posting.IBM: true}

// reqParams are the lower-cased link parameters that hold a requisition id,
// aligned with joburl.IDParams (excluding gh_jid and currentJobId).
var reqParams = []string{"req_id", "career_job_req_id", "job_id", "jobid", "jid"}

// classifiedRequisitions separates a posting's extracted requisition ids by
// provenance. Each slice is folded, deduplicated, and sorted (nil when empty):
//
//   - auth: authoritative employer requisition ids — employer ATS keys from
//     reqKeyATS (keyRequisition), explicit req_id and career_job_req_id query
//     parameters on any host, and job_id/jobid/jid query parameters on
//     non-aggregator (employer/ATS) hosts.
//   - boardLocal: board-local listing ids — job_id, jobid (including jobId),
//     and jid query parameters on third-party job-board hosts
//     (posting.IsAggregatorHost).
//   - all: union of auth and boardLocal, matching requisitionIDs.
//
// auth is further split by source strength: strong holds the key's requisition
// and req_id/career_job_req_id parameters, the employer's own requisition
// wherever it is written; link holds job_id/jobid/jid parameters on
// non-aggregator hosts, a careers site's own job number (keyRequisition),
// which is compared only with another link's job number, never against a
// strong id.
//
// Both exact-URL reconciliation (urlClaim, markURLTwins, sharesIdentity,
// exactIdentityCandidates) and lexical near-duplicate folds
// (conflictingLexicalRequisitions) share conflictingClassifiedRequisitions so
// a job board's own numeric ?job_id= does not block cross-tier deduplication
// onto an employer while same-board and employer requisition conflicts remain
// intact.
type classifiedRequisitions struct {
	auth       []string
	strong     []string
	link       []string
	boardLocal []string
	all        []string
}

// isPlainReqValue reports whether v matches joburl's plain identifier value
// rule (^[A-Za-z0-9_-]{1,64}$).
func isPlainReqValue(v string) bool {
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	for i := range len(v) {
		c := v[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// classifyRequisitions extracts and classifies the requisition ids a posting
// carries by provenance. key is the record's key (p.Key may be empty on a
// posting read from elsewhere).
func classifyRequisitions(key posting.Key, p posting.Posting) classifiedRequisitions {
	var out classifiedRequisitions
	add := func(dst *[]string, id string) {
		if !slices.Contains(*dst, id) {
			*dst = append(*dst, id)
		}
	}
	if id := keyRequisition(key); id != "" {
		add(&out.auth, id)
		add(&out.strong, id)
		add(&out.all, id)
	}
	for _, raw := range []string{p.URL, p.ApplyURL} {
		n, err := joburl.Normalize(raw)
		if err != nil || !strings.Contains(raw, "?") {
			continue
		}
		uNorm, err := url.Parse(n)
		if err != nil {
			continue
		}
		uRaw, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		boardHost := posting.IsAggregatorHost(uNorm.Hostname())
		for k, vs := range uRaw.Query() {
			name := strings.ToLower(k)
			if !slices.Contains(reqParams, name) {
				continue
			}
			for _, v := range vs {
				if !isPlainReqValue(v) {
					continue
				}
				id := foldReq(v)
				if id == "" {
					continue
				}
				switch {
				case name == "req_id" || name == "career_job_req_id":
					add(&out.auth, id)
					add(&out.strong, id)
				case !boardHost:
					add(&out.auth, id)
					add(&out.link, id)
				default:
					add(&out.boardLocal, id)
				}
				add(&out.all, id)
			}
		}
	}
	slices.Sort(out.auth)
	slices.Sort(out.strong)
	slices.Sort(out.link)
	slices.Sort(out.boardLocal)
	slices.Sort(out.all)
	return out
}

// requisitionIDs are the requisition ids a posting carries, folded and sorted,
// each once; nil when it has none. key is the record's key (p.Key may be empty
// on a posting read from elsewhere).
func requisitionIDs(key posting.Key, p posting.Posting) []string {
	return classifyRequisitions(key, p).all
}

// keyRequisition is the folded requisition id a key of a reqKeyATS ATS ends
// in, or "". Unlike an id read from a link parameter, which can be a job
// board's or a careers site's own job number, it is the employer's requisition.
func keyRequisition(key posting.Key) string {
	if !reqKeyATS[key.ATS()] {
		return ""
	}
	i := strings.LastIndexByte(string(key), ':')
	if i < 0 {
		return ""
	}
	return foldReq(string(key)[i+1:])
}

// foldReq is a requisition id's letters and digits in lower case, or "" when
// it is too short or holds no digit to be one.
func foldReq(s string) string {
	var b strings.Builder
	digit := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsDigit(r):
			digit = true
			b.WriteRune(r)
		case unicode.IsLetter(r):
			b.WriteRune(r)
		}
	}
	if !digit || b.Len() < minReqChars {
		return ""
	}
	return b.String()
}

// sharesIdentity reports whether record in and posting p have a link
// (urlKeys) or a requisition id in common: the proof a weakly keyed posting
// and an ATS record of one tuple are one job. The tuple alone is not.
// Disjoint comparable requisition ids (conflictingClassifiedRequisitions)
// prove the two postings are different requisitions and prevent a shared URL
// match.
func sharesIdentity(p posting.Posting, in recInfo) bool {
	pReqs := classifyRequisitions(p.Key, p)
	_, pBoard := boardOfPosting(p.Key, p.SourceHost)
	if conflictingClassifiedRequisitions(pReqs, pBoard, in.reqs, in.board) {
		return false
	}
	for _, u := range urlKeys(p) {
		if slices.Contains(in.urls, u) {
			return true
		}
	}
	return sharesRequisition(pReqs.all, in.reqs.all)
}

// atsTwinSharing is the first open ATS-keyed record of tuple (or Duplicate
// ATS-keyed record whose resolved root is open) that shares a link or
// requisition id with p (rule 3 of twinOf). If that record is itself a
// Duplicate, its non-Duplicate root is returned (provided the root exists and
// is not closed) so no multi-hop duplicate_of chain is created. An
// employer-tier weak-keyed posting never folds onto a job-board record that
// does not retain survivor status under policy, matching urlTwin and wrong-way
// repair.
func (x *ledgerIndex) atsTwinSharing(p posting.Posting, tuple posting.Key, policy survivorPolicy) (posting.Key, bool) {
	for _, k := range x.ats[tuple] {
		in := x.info[k]
		if in.status == posting.Dead || in.status == posting.Dropped || !sharesIdentity(p, in) {
			continue
		}
		target, status, host := k, in.status, in.sourceHost
		if in.status == posting.Duplicate {
			root, ok := x.dupRoot(k)
			if !ok {
				continue
			}
			r, exists := x.info[root]
			if !exists || closed(r.status) {
				continue
			}
			target, status, host = root, r.status, r.sourceHost
		}
		if tierOfPosting(p.Key, p.SourceHost) < identityTier(target, status, host, p.Key, policy) {
			continue
		}
		return target, true
	}
	return "", false
}

// sharesRequisition reports whether two sorted id lists have an id in common.
func sharesRequisition(a, b []string) bool {
	for _, x := range a {
		if _, ok := slices.BinarySearch(b, x); ok {
			return true
		}
	}
	return false
}

// conflictingRequisitions reports whether two sorted requisition id lists are
// both non-empty and disjoint, proving the two records are different
// requisitions.
func conflictingRequisitions(a, b []string) bool {
	return len(a) > 0 && len(b) > 0 && !sharesRequisition(a, b)
}

// conflictingClassifiedRequisitions reports whether two postings with
// classified requisition IDs (a, b) and canonical job-board identities
// (boardA, boardB from boardOfPosting; "" for employer postings) carry
// disjoint comparable requisition IDs:
//
//   - Shared authoritative requisition IDs (auth) prove the same employer
//     requisition and clear conflicts, even when board-local listing IDs differ.
//   - Disjoint strong requisition IDs (strong: key requisition, req_id, or
//     career_job_req_id) always conflict across every tier.
//   - Disjoint careers-site job numbers (link) conflict with each other, never
//     with a strong ID: a careers site's ?job_id= is its own number, not the
//     requisition a key carries.
//   - For same-source job-board pairs (both non-empty with the same canonical
//     board name), disjoint board-local query-parameter IDs (boardLocal) also
//     conflict.
//   - For cross-tier (job board onto employer) and cross-board pairs,
//     board-local query-parameter IDs are ignored so board-internal job numbers
//     do not block deduplication.
func conflictingClassifiedRequisitions(a classifiedRequisitions, boardA string, b classifiedRequisitions, boardB string) bool {
	if sharesRequisition(a.auth, b.auth) {
		return false
	}
	if conflictingRequisitions(a.strong, b.strong) {
		return true
	}
	if conflictingRequisitions(a.link, b.link) {
		return true
	}
	if boardA != "" && boardA == boardB && conflictingRequisitions(a.boardLocal, b.boardLocal) {
		return true
	}
	return false
}
