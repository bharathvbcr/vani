package pipeline

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// Calibrated semantic-assisted folding (Rule 7 compliant).
//
// Embeddings only write dup.cosine annotations. Folding a job-board posting
// onto a digested employer survivor via semantic assistance is an explicit
// deterministic engine rule (CanSemanticFold) requiring ALL of:
//   - a job-board posting onto a digested employer survivor;
//   - boardPlaceFit passing within the same country (no cross-country fold);
//   - a clear lexical contrast veto (seniority, season, track, clearance);
//   - dup.cosine at or above NearDupSemanticCosineMin;
//   - partial lexical overlap at or above NearDupSemanticLexMin.
//
// Every uncertain pair stays open (annotated when a candidate, never folded).

const (
	// DupMethodBoardSemanticFit is AnnDupMethod's value for a job board's copy
	// folded onto a digested employer posting by the calibrated semantic rule,
	// isolated in its own `vani audit` stratum (closed:duplicate:board-semantic-fit).
	DupMethodBoardSemanticFit = "board-semantic-fit"

	// Annotation keys for lexical corroboration and contrast veto signals on
	// same-country job-board/employer pairs.
	AnnDupLexOverlap   = "dup.lex_overlap"   // partial lexical overlap (3-shingle / content-word), two decimals
	AnnDupRareTokens   = "dup.rare_tokens"   // count of shared non-generic role tokens
	AnnDupContrastVeto = "dup.contrast_veto" // contrast veto reason ("seniority", "season", "track", "clearance")

	// NearDupSemanticCosineMin is the fixture-calibrated dup.cosine cutoff for
	// board-semantic-fit folds.
	NearDupSemanticCosineMin = 0.92
	// NearDupSemanticLexMin is the minimum partial lexical overlap required to
	// corroborate a high dup.cosine reading.
	NearDupSemanticLexMin = 0.25
	// NearDupSemanticMaxCandidates bounds the digested employer postings
	// evaluated semantically for one job-board posting.
	NearDupSemanticMaxCandidates = 10
	// NearDupSemanticMaxCompanyPool bounds the per-company digested employer
	// pool scanned for semantic candidate retrieval so huge employers stay fast.
	NearDupSemanticMaxCompanyPool = 200
	// NearDupDigestedSimilarityShare is the spillover share of NearDupDeadline
	// that remaining unfolded digested job-board postings may spend on
	// similarity readings after open untriaged postings finish.
	NearDupDigestedSimilarityShare = 0.25
)

// JobCorroboration holds the deterministic lexical corroboration signals and
// contrast veto verdict for a pair of job postings.
type JobCorroboration struct {
	RareRoleTokens        int
	PartialShingleOverlap float64
	WordOverlap           float64
	LexOverlap            float64 // max(PartialShingleOverlap, WordOverlap)
	Veto                  string  // "" when clear, else "seniority", "season", "track", or "clearance"
}

// CanSemanticFold is the deterministic engine rule for board-semantic-fit
// folds, keyed strictly on the calibrated cosine, lexical corroboration,
// contrast veto, country-isolated place fit, and digested-survivor guard.
func CanSemanticFold(placeFits, survivorDigested bool, cos float64, corr JobCorroboration) bool {
	return placeFits &&
		survivorDigested &&
		corr.Veto == "" &&
		cos >= NearDupSemanticCosineMin &&
		corr.LexOverlap >= NearDupSemanticLexMin
}

var (
	// Phrase normalizers so paraphrased equivalents share canonical tokens.
	semPhraseNorms = []struct {
		re *regexp.Regexp
		to string
	}{
		{regexp.MustCompile(`\bmachine\s+learning\b`), " ml "},
		{regexp.MustCompile(`\bartificial\s+intelligence\b`), " ai "},
		{regexp.MustCompile(`\bfront[\s-]+end\b`), " frontend "},
		{regexp.MustCompile(`\bback[\s-]+end\b`), " backend "},
		{regexp.MustCompile(`\bfull[\s-]+stack\b`), " fullstack "},
		{regexp.MustCompile(`\bsite\s+reliability\b`), " sre "},
		{regexp.MustCompile(`\btop[\s-]+secret\b`), " topsecret "},
		{regexp.MustCompile(`\bts\s*/\s*sci\b`), " ts sci "},
		{regexp.MustCompile(`\bnew\s+grad(uate)?\b`), " newgrad "},
		{regexp.MustCompile(`\bco[\s-]+op\b`), " coop "},
		{regexp.MustCompile(`\b(infra|infrastructure)\b`), " infrastructure "},
	}

	// Seniority words normalized to canonical forms.
	seniorityCanon = map[string]string{
		"intern":        "intern",
		"internship":    "intern",
		"coop":          "intern",
		"newgrad":       "newgrad",
		"graduate":      "newgrad",
		"campus":        "newgrad",
		"entry":         "entry",
		"junior":        "junior",
		"jr":            "junior",
		"associate":     "associate",
		"mid":           "mid",
		"senior":        "senior",
		"sr":            "senior",
		"staff":         "staff",
		"principal":     "principal",
		"distinguished": "distinguished",
		"fellow":        "fellow",
		"lead":          "lead",
		"manager":       "manager",
		"mgr":           "manager",
		"director":      "director",
		"vp":            "vp",
		"head":          "head",
		"chief":         "chief",
		"architect":     "architect",
		"i":             "level1",
		"ii":            "level2",
		"iii":           "level3",
		"iv":            "level4",
		"v":             "level5",
		"l3":            "l3",
		"l4":            "l4",
		"l5":            "l5",
		"l6":            "l6",
		"l7":            "l7",
		"l8":            "l8",
		"ic3":           "ic3",
		"ic4":           "ic4",
		"ic5":           "ic5",
		"ic6":           "ic6",
		"e3":            "e3",
		"e4":            "e4",
		"e5":            "e5",
		"e6":            "e6",
		"e7":            "e7",
	}

	// Season / cohort words normalized to canonical forms.
	seasonCanon = map[string]string{
		"spring": "spring",
		"summer": "summer",
		"fall":   "fall",
		"autumn": "fall",
		"winter": "winter",
		"q1":     "q1",
		"q2":     "q2",
		"q3":     "q3",
		"q4":     "q4",
	}

	// Track / domain / segment contrast words.
	trackCanon = map[string]string{
		"frontend":   "frontend",
		"backend":    "backend",
		"fullstack":  "fullstack",
		"mobile":     "mobile",
		"ios":        "ios",
		"android":    "android",
		"embedded":   "embedded",
		"firmware":   "firmware",
		"hardware":   "hardware",
		"silicon":    "silicon",
		"asic":       "asic",
		"fpga":       "fpga",
		"kernel":     "kernel",
		"compiler":   "compiler",
		"security":   "security",
		"appsec":     "security",
		"infosec":    "security",
		"sre":        "sre",
		"devops":     "devops",
		"qa":         "qa",
		"sdet":       "qa",
		"data":       "data",
		"analytics":  "analytics",
		"ml":         "ml",
		"ai":         "ai",
		"research":   "research",
		"applied":    "applied",
		"product":    "product",
		"design":     "design",
		"ux":         "ux",
		"sales":      "sales",
		"marketing":  "marketing",
		"federal":    "federal",
		"sled":       "sled",
		"public":     "public",
		"commercial": "commercial",
		"enterprise": "enterprise",
		"consumer":   "consumer",
		"defense":    "defense",
	}

	// Clearance contrast words (checked in titles and descriptions).
	clearanceCanon = map[string]string{
		"clearance": "clearance",
		"cleared":   "clearance",
		"topsecret": "topsecret",
		"ts":        "ts",
		"sci":       "sci",
		"polygraph": "poly",
		"poly":      "poly",
		"fsp":       "fsp",
		"itar":      "itar",
		"fedramp":   "fedramp",
		"govcloud":  "govcloud",
		"dod":       "dod",
	}

	// Generic words excluded from rare role token counts and content-word overlap.
	genericRoleWords = map[string]bool{
		"a": true, "an": true, "the": true, "and": true, "or": true, "of": true, "for": true,
		"in": true, "on": true, "at": true, "to": true, "with": true, "by": true, "from": true,
		"as": true, "is": true, "are": true, "be": true, "will": true, "we": true, "you": true,
		"your": true, "our": true, "this": true, "that": true, "their": true, "they": true,
		"have": true, "has": true, "can": true, "may": true, "must": true, "all": true,
		"engineer": true, "engineering": true, "developer": true, "development": true,
		"software": true, "systems": true, "system": true, "scientist": true, "specialist": true,
		"analyst": true, "remote": true, "hybrid": true, "onsite": true, "site": true,
		"role": true, "team": true, "teams": true, "work": true, "experience": true,
		"years": true, "skills": true, "strong": true, "ability": true, "about": true,
		"company": true, "join": true, "position": true, "job": true, "responsibilities": true,
		"requirements": true, "qualifications": true, "benefits": true, "equal": true,
		"opportunity": true, "employer": true, "including": true, "across": true, "using": true,
		"build": true, "building": true, "design": true, "working": true, "new": true,
	}
)

func normSemanticWords(s string, maxBytes int) []string {
	s = strings.ToLower(truncateBytes(s, maxBytes))
	for _, p := range semPhraseNorms {
		s = p.re.ReplaceAllString(s, p.to)
	}
	return textsim.Words(s, maxBytes)
}

func yearToken(w string) bool {
	return len(w) == 4 && w[0] == '2' && w[1] == '0' && w[2] >= '2' && w[2] <= '3' && w[3] >= '0' && w[3] <= '9'
}

func extractCategorySet(ws []string, table map[string]string, includeYears bool) map[string]bool {
	var out map[string]bool
	for _, w := range ws {
		if c, ok := table[w]; ok {
			if out == nil {
				out = map[string]bool{}
			}
			out[c] = true
		} else if includeYears && yearToken(w) {
			if out == nil {
				out = map[string]bool{}
			}
			out[w] = true
		}
	}
	return out
}

func setsDiffer(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return true
	}
	for k := range a {
		if !b[k] {
			return true
		}
	}
	return false
}

// JobContrastVeto checks whether two postings conflict on seniority, season,
// track, or clearance words. It returns "" when clear, or the first category
// that conflicts.
func JobContrastVeto(titleA, titleB, descA, descB string) string {
	ta := normSemanticWords(titleA, maxLooseTitleBytes)
	tb := normSemanticWords(titleB, maxLooseTitleBytes)

	if setsDiffer(extractCategorySet(ta, seniorityCanon, false), extractCategorySet(tb, seniorityCanon, false)) {
		return "seniority"
	}
	if setsDiffer(extractCategorySet(ta, seasonCanon, true), extractCategorySet(tb, seasonCanon, true)) {
		return "season"
	}
	if setsDiffer(extractCategorySet(ta, trackCanon, false), extractCategorySet(tb, trackCanon, false)) {
		return "track"
	}
	// Clearance is checked across both title and description.
	ca := extractCategorySet(ta, clearanceCanon, false)
	cb := extractCategorySet(tb, clearanceCanon, false)
	da := normSemanticWords(descA, textsim.DefaultMaxBytes)
	db := normSemanticWords(descB, textsim.DefaultMaxBytes)
	for k := range extractCategorySet(da, clearanceCanon, false) {
		if ca == nil {
			ca = map[string]bool{}
		}
		ca[k] = true
	}
	for k := range extractCategorySet(db, clearanceCanon, false) {
		if cb == nil {
			cb = map[string]bool{}
		}
		cb[k] = true
	}
	if setsDiffer(ca, cb) {
		return "clearance"
	}
	return ""
}

// LexicalCorroboration computes the deterministic lexical corroboration
// signals and contrast veto for a pair of job postings.
func LexicalCorroboration(titleA, titleB, descA, descB string) JobCorroboration {
	veto := JobContrastVeto(titleA, titleB, descA, descB)
	ta := normSemanticWords(titleA, maxLooseTitleBytes)
	tb := normSemanticWords(titleB, maxLooseTitleBytes)

	// Shared rare role tokens between titles.
	rareA := map[string]bool{}
	for _, w := range ta {
		if len(w) >= 2 && !genericRoleWords[w] && seniorityCanon[w] == "" {
			rareA[w] = true
		}
	}
	rareShared := map[string]bool{}
	for _, w := range tb {
		if rareA[w] {
			rareShared[w] = true
		}
	}

	// Partial shingle overlap (3-word shingles) and content-word overlap.
	wa := normSemanticWords(descA, textsim.DefaultMaxBytes)
	wb := normSemanticWords(descB, textsim.DefaultMaxBytes)
	partialShingle := textsim.Jaccard(textsim.Shingles(wa, 3), textsim.Shingles(wb, 3))

	contentWords := func(ws []string) []string {
		out := make([]string, 0, len(ws))
		for _, w := range ws {
			if len(w) >= 3 && !genericRoleWords[w] {
				out = append(out, w)
			}
		}
		return out
	}
	wordOverlap := textsim.Jaccard(textsim.TokenSet(contentWords(wa)), textsim.TokenSet(contentWords(wb)))
	lexOverlap := max(partialShingle, wordOverlap)

	return JobCorroboration{
		RareRoleTokens:        len(rareShared),
		PartialShingleOverlap: partialShingle,
		WordOverlap:           wordOverlap,
		LexOverlap:            lexOverlap,
		Veto:                  veto,
	}
}

// semIndex indexes digested employer postings by company for bounded
// same-country semantic candidate retrieval.
type semIndex struct {
	byCompany map[string][]int // looseCompany -> digested employer indices in rank order
	byPart    map[relKey][]string
	wide      map[relKey]bool
}

func buildSemIndex(recs []*dupRec) semIndex {
	ix := semIndex{
		byCompany: map[string][]int{},
		byPart:    map[relKey][]string{},
		wide:      map[relKey]bool{},
	}
	seenCo := map[string]bool{}
	for i, r := range recs {
		if r.tier != tierEmployer || r.rec.Status != posting.Digested || r.company == "" {
			continue
		}
		ix.byCompany[r.company] = append(ix.byCompany[r.company], i)
		if seenCo[r.company] {
			continue
		}
		seenCo[r.company] = true
		for _, k := range relKeys("", r.company) {
			if ix.wide[k] {
				continue
			}
			names := ix.byPart[k]
			if len(names) >= NearDupRelatedMaxNames {
				ix.wide[k] = true
				delete(ix.byPart, k)
				continue
			}
			ix.byPart[k] = append(names, r.company)
		}
	}
	return ix
}

func (ix semIndex) relatedCompanies(company string) []string {
	var seen, rel []string
	for _, k := range relKeys("", company) {
		if ix.wide[k] {
			continue
		}
		for _, name := range ix.byPart[k] {
			if slices.Contains(seen, name) {
				continue
			}
			seen = append(seen, name)
			if relatedCompany(company, name) {
				rel = append(rel, name)
				if len(rel) > NearDupRelatedMaxNames {
					return nil
				}
			}
		}
	}
	return rel
}

type semCand struct {
	j       int
	related bool
	fit     placeFit
	corr    JobCorroboration
}

// semanticCandidates finds up to NearDupSemanticMaxCandidates digested
// employer postings ranked before job-board posting a (same company, or a
// related company) that pass boardPlaceFit (same-country guard) and meet the
// lexical corroboration floor. Cross-country pairs are excluded before any
// similarity call.
func semanticCandidates(a *dupRec, i int, recs []*dupRec, ix semIndex, skip map[int]bool) []semCand {
	if a.tier != tierJobBoard || a.company == "" {
		return nil
	}
	a.text()
	if a.words < NearDupMinWords {
		return nil
	}
	var out []semCand
	scanCompany := func(co string, related bool) {
		pool := ix.byCompany[co]
		limit := min(len(pool), NearDupSemanticMaxCompanyPool)
		for _, j := range pool[:limit] {
			if j >= i || skip[j] || recs[j].rec.Key == a.rec.Key {
				continue
			}
			b := recs[j]
			// Country isolation gates semantic candidate retrieval.
			fit := placeFitOf(a.place(), b.place())
			if fit == placeConflict {
				continue
			}
			b.text()
			if b.words < NearDupMinWords {
				continue
			}
			corr := LexicalCorroboration(a.rec.Posting.Title, b.rec.Posting.Title, a.desc, b.desc)
			if corr.Veto != "" || corr.LexOverlap < NearDupSemanticLexMin {
				continue
			}
			out = append(out, semCand{j: j, related: related, fit: fit, corr: corr})
		}
	}
	scanCompany(a.company, false)
	for _, rco := range ix.relatedCompanies(a.company) {
		if rco != a.company {
			scanCompany(rco, true)
		}
	}
	slices.SortFunc(out, func(x, y semCand) int {
		return cmp.Or(
			cmp.Compare(boolRank(x.related), boolRank(y.related)),
			cmp.Compare(y.corr.LexOverlap, x.corr.LexOverlap),
			cmp.Compare(y.corr.RareRoleTokens, x.corr.RareRoleTokens),
			cmp.Compare(x.j, y.j),
		)
	})
	if len(out) > NearDupSemanticMaxCandidates {
		out = out[:NearDupSemanticMaxCandidates]
	}
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}
