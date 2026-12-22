// Package posting is the one model every Vani stage agrees on: a job posting,
// its canonical identity, and where it stands in the pipeline.
package posting

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode"
)

// ATS names the system a posting came from. The value is part of the
// canonical key, so it never changes once written to a ledger.
type ATS string

const (
	Greenhouse ATS = "gh"
	Lever      ATS = "lv"
	Ashby      ATS = "ab"
	Workday    ATS = "wd"
	// Amazon is amazon.jobs's own search API.
	Amazon ATS = "az"
	// Google is Google's careers site (google.com/about/careers).
	Google ATS = "gg"
	// Apple is jobs.apple.com.
	Apple ATS = "ap"
	// Eightfold is an Eightfold "PCSX" careers site (Microsoft, Qualcomm).
	Eightfold ATS = "ef"
	// Jibe is an iCIMS Jibe careers site (AMD).
	Jibe ATS = "jb"
	// Gem is a Gem job board (api.gem.com/job_board/v0). The token is the
	// vanity path on jobs.gem.com, for example groq or modular.
	Gem ATS = "gm"
	// SmartRecruiters is a SmartRecruiters company's public postings.
	SmartRecruiters ATS = "sr"
	// IBM is IBM's careers site (careers.ibm.com), which also lists Confluent.
	IBM ATS = "ib"
	// Avature is an Avature careers portal (Two Sigma).
	Avature ATS = "av"
	// DEShaw is D. E. Shaw's own careers page (deshaw.com/careers).
	DEShaw ATS = "ds"
	// Atlassian is Atlassian's own careers endpoint (atlassian.com/careers).
	Atlassian ATS = "at"
	// Meta is Meta's own careers site (www.metacareers.com).
	Meta ATS = "mt"
	// Jobvite is a Jobvite careers site (jobs.jobvite.com/{company}).
	Jobvite ATS = "jv"
	// OracleHCM is an Oracle Recruiting Cloud candidate-experience site.
	OracleHCM ATS = "oc"
	// Rippling is a Rippling board (api.rippling.com). The token is the
	// board slug.
	Rippling ATS = "rp"
	// Workable is a Workable account (apply.workable.com). The token is the
	// account slug.
	Workable ATS = "wk"
	// Recruitee is a Recruitee board ({token}.recruitee.com). The token is
	// the subdomain.
	Recruitee ATS = "rc"
	// Pinpoint is a Pinpoint board ({token}.pinpointhq.com). The token is
	// the subdomain.
	Pinpoint ATS = "pp"
	// BambooHR is a BambooHR careers page ({token}.bamboohr.com/careers).
	// The token is the subdomain.
	BambooHR ATS = "bh"
	// Personio is a Personio career site ({token}.jobs.personio.com). The
	// token is the subdomain.
	Personio ATS = "ps"
	// Breezy is a Breezy HR board ({token}.breezy.hr). The token is the
	// subdomain. The key id is the posting's id, not its friendly_id.
	Breezy ATS = "bz"
	// Teamtailor is a Teamtailor board ({token}.teamtailor.com). The token is
	// the subdomain. The key id is the JSON Feed item id.
	Teamtailor ATS = "tm"
	// HireHive is a HireHive board ({token}.hirehive.com). The token is the
	// subdomain. The key id is the posting's id, not the slug in its URL.
	HireHive ATS = "hv"
	// HiBob is a HiBob career site ({token}.careers.hibob.com). The token is
	// the subdomain. The key id is the job ad's id.
	HiBob ATS = "hb"
	// Manatal is a Manatal career page (www.careers-page.com/{token}, read
	// from api.manatal.com). The token is the career-page slug and the key id
	// is the job's hash.
	Manatal ATS = "mn"
	// JazzHR is a JazzHR careers site ({token}.applytojob.com). The token is
	// the subdomain and the key id is the job's alphanumeric id (case-escaped).
	JazzHR ATS = "jz"
	// ICIMS is a classic iCIMS careers portal ({token}.icims.com). The token
	// is the subdomain (e.g. careers-simventions) and the key id is the numeric
	// job id.
	ICIMS ATS = "ic"
	// TikTok is TikTok's careers site (lifeattiktok.com). The token is
	// "tiktok", the one site the adapter knows.
	TikTok ATS = "tt"
	// TalentBrew is a Radancy TalentBrew career site (jobs.intuit.com,
	// jobs.citi.com). The token is the owner's slug for the company, the board
	// names the site's host, and the posting id is the number in the job URL.
	TalentBrew ATS = "tb"
	// SuccessFactors is a SAP SuccessFactors career site, either a Career Site
	// Builder (CSB) custom domain (seagatecareers.com) or a vendor-hosted
	// Recruiting Management (RCM) portal (*.successfactors.com,
	// *.successfactors.eu, *.sapsf.com, *.sapsf.eu). The board names the site's
	// host; the token is the owner's slug (CSB) or the ?company= parameter
	// (RCM), and the posting id is the job/requisition id.
	SuccessFactors ATS = "sf"
	// Himalayas is the himalayas.app remote-jobs search API, a job board that
	// lists many employers. The token is "himalayas"; the key id is the
	// company slug and job slug of the job's himalayas.app page.
	Himalayas ATS = "hm"
	// RemoteOK is the remoteok.com remote-jobs API, a job board that lists
	// many employers. The token is "remoteok"; the key id is its job id.
	RemoteOK ATS = "ro"
	// ZipRecruiter is ZipRecruiter's job-search MCP server
	// (api.ziprecruiter.com/mcp), a job board that lists many employers. The
	// token is "ziprecruiter"; the key id is the row's listing key, decoded
	// from base64url and written as hex so case survives the lower-cased key.
	ZipRecruiter ATS = "zr"
	// Dice is Dice's job-search MCP server (mcp.dice.com/mcp), a job board
	// that lists many employers. The token is "dice"; the key id is the job's
	// guid, the id in its dice.com/job-detail/{guid} page.
	Dice ATS = "dc"
	// Adzuna is Adzuna's job-search API (api.adzuna.com), a job aggregator
	// that lists many employers, read with the owner's own app id and key. The
	// token is the country code the API searches ("us", "gb"); the key id is
	// Adzuna's advert id.
	Adzuna ATS = "ad"
	// Feed is one https XML job feed the owner names. The token is a short
	// slug; the posting id is the feed's partner job id.
	Feed ATS = "fd"
	// Page marks a posting read from a company's own careers page (no ATS
	// API), keyed by board and posting URL.
	Page ATS = "pg"
	// Other marks a posting with no ATS identity; its key is the fallback hash.
	Other ATS = "x"
)

// AllATS lists every concrete ATS constant (every ATS except Other).
// Exhaustive registry and validation tests iterate this list so no new ATS
// can be added without updating the adapter registry.
var AllATS = []ATS{
	Greenhouse,
	Lever,
	Ashby,
	Workday,
	Amazon,
	Google,
	Apple,
	Eightfold,
	Jibe,
	Gem,
	SmartRecruiters,
	IBM,
	Avature,
	DEShaw,
	Atlassian,
	Meta,
	Jobvite,
	OracleHCM,
	Rippling,
	Workable,
	Recruitee,
	Pinpoint,
	BambooHR,
	Personio,
	Breezy,
	Teamtailor,
	HireHive,
	HiBob,
	Manatal,
	JazzHR,
	ICIMS,
	TikTok,
	TalentBrew,
	SuccessFactors,
	Himalayas,
	RemoteOK,
	ZipRecruiter,
	Dice,
	Adzuna,
	Feed,
	Page,
}

// Posting is one job posting as a source reported it. Description is
// untrusted text: it is shown, hashed and classified, never executed or
// followed.
type Posting struct {
	Key        Key       `json:"key"`
	ATS        ATS       `json:"ats"`
	Company    string    `json:"company"`
	Title      string    `json:"title"`
	Location   string    `json:"location,omitempty"`
	Remote     bool      `json:"remote,omitempty"`
	Department string    `json:"department,omitempty"`
	URL        string    `json:"url"`
	ApplyURL   string    `json:"apply_url,omitempty"`
	PostedAt   time.Time `json:"posted_at,omitzero"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
	// Description is plain text (HTML already reduced by the source adapter).
	Description string `json:"description,omitempty"`
	// SeenAt is when Vani observed this version of the posting.
	SeenAt time.Time `json:"seen_at"`
	// Form summarises the public application form (ApplyForm); nil means the
	// form was not read. Additive: an older reader ignores the key.
	Form *ApplyForm `json:"apply_form,omitempty"`
	// SourceHost is the lower-case hostname a browser-scraped posting came
	// from (e.g. "www.indeed.co.uk", "my-dice.com"), empty for ATS/API/feed
	// postings and legacy records. Additive: an older reader ignores the key.
	SourceHost string `json:"source_host,omitempty"`
}

// DescriptionHash identifies the content of a posting's description after
// whitespace normalisation, so cosmetic re-renders do not count as a change.
func (p Posting) DescriptionHash() string {
	return hashOf(strings.Join(strings.Fields(p.Description), " "))
}

// Status is a posting's position in the pipeline. The order of the constants
// is the forward order of the happy path; Dead, Duplicate and Dropped are
// terminal side exits.
type Status string

const (
	Discovered Status = "discovered"
	Live       Status = "live"
	Triaged    Status = "triaged"
	Unsure     Status = "unsure" // triage could not decide; kept, flagged in the digest
	Scored     Status = "scored"
	Explained  Status = "explained"
	Digested   Status = "digested"
	Dead       Status = "dead"
	Duplicate  Status = "duplicate"
	Dropped    Status = "dropped" // removed by an engine rule keyed on a triage annotation
)

// Terminal reports whether no further stage runs for this status.
func (s Status) Terminal() bool {
	switch s {
	case Dead, Duplicate, Dropped, Digested:
		return true
	}
	return false
}

// Browsable reports whether a posting passed triage and is listed for the
// owner to browse (the Jobs views and the digest): Triaged, Unsure, Scored,
// Explained or Digested. The owner can work on such a posting (a resume, a
// letter, a re-triage reading) before it is digested.
func (s Status) Browsable() bool {
	switch s {
	case Triaged, Unsure, Scored, Explained, Digested:
		return true
	}
	return false
}

// Valid reports whether s is one of the declared statuses.
func (s Status) Valid() bool {
	switch s {
	case Discovered, Live, Triaged, Unsure, Scored, Explained, Digested, Dead, Duplicate, Dropped:
		return true
	}
	return false
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// norm lowercases, folds every run of non-letter/digit characters to one
// space, and trims. It is the normalisation the fallback key uses, so it is
// deliberately simple and stable: changing it re-keys every fallback posting.
func norm(s string) string { return fold(s, false) }

// NormTitle is norm for job titles, which keeps the punctuation that names a
// language: "++" right after a word (C++, G++), "#" right after a one-letter
// word (C#, F#, J#) and a "." that begins a word before a letter (.NET).
// Without it "Senior C++ Engineer" and "Senior C# Engineer" fold to one title
// and dedupe as one role. Every other character folds as in norm: a single "+"
// is a seniority mark ("Staff+") or a joiner ("Data+AI"), and "Sr. Engineer"
// still matches "Sr Engineer". Titles that hold none of these keep the key
// they had before.
func NormTitle(s string) string { return fold(s, true) }

func fold(s string, tech bool) string {
	rs := []rune(strings.ToLower(s))
	isAlnum := func(j int) bool { return j >= 0 && j < len(rs) && (unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j])) }
	var b strings.Builder
	space := false
	word := 0 // runes in the word being written
	put := func(r rune) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			word = 0
		}
		b.WriteRune(r)
		word++
		space = false
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			put(r)
		case tech && r == '+' && isAlnum(i-1) && i+1 < len(rs) && rs[i+1] == '+':
			b.WriteString("++")
			i++
			for i+1 < len(rs) && rs[i+1] == '+' {
				i++ // "c+++" is "c++"
			}
		case tech && r == '#' && isAlnum(i-1) && word == 1:
			b.WriteByte('#')
		case tech && r == '.' && !isAlnum(i-1) && i+1 < len(rs) && unicode.IsLetter(rs[i+1]):
			put(r)
		default:
			space = true
		}
	}
	return b.String()
}
