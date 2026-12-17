package semantic

import (
	"maps"
	"regexp"
	"strings"
	"unicode"
)

// JobLexicalVeto checks two job-posting titles for high-precision lexical
// contrasts that an embedding cosine often blurs together (seniority levels,
// internship seasons/cohort years, and engineering tracks/domains).
//
// Modeled on LexicalVeto for form labels: it never drops or demotes a posting
// (Rule 7); it returns a comma-separated list of mismatch categories in fixed
// order ("seniority", "season", "track"), or "" when the titles normalize to
// the same text or share the same contrast tokens.
func JobLexicalVeto(titleA, titleB string) string {
	pa, pb := prepareJobTitle(titleA), prepareJobTitle(titleB)
	if pa.norm == pb.norm {
		return ""
	}
	var reasons []string
	if !maps.Equal(pa.seniority, pb.seniority) {
		reasons = append(reasons, "seniority")
	}
	if !maps.Equal(pa.season, pb.season) {
		reasons = append(reasons, "season")
	}
	if !maps.Equal(pa.track, pb.track) {
		reasons = append(reasons, "track")
	}
	return strings.Join(reasons, ",")
}

// JobTitleSignals holds the deterministic normalized form and contrast tokens
// extracted from a job title by jobveto.go (seniority, season/cohort, track).
type JobTitleSignals struct {
	Norm      string
	Seniority map[string]bool
	Season    map[string]bool
	Track     map[string]bool
}

// ExtractTitleSignals returns the canonical seniority, season, and track
// signals extracted from a job title. It is pure Go and deterministic.
func ExtractTitleSignals(title string) JobTitleSignals {
	p := prepareJobTitle(title)
	return JobTitleSignals{
		Norm:      p.norm,
		Seniority: p.seniority,
		Season:    p.season,
		Track:     p.track,
	}
}

type preparedJobTitle struct {
	norm      string
	seniority map[string]bool
	season    map[string]bool
	track     map[string]bool
}

var (
	jobNonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	jobPhrases = []struct {
		re *regexp.Regexp
		to string
	}{
		{regexp.MustCompile(`\bfront\s*end\b`), " frontend "},
		{regexp.MustCompile(`\bback\s*end\b`), " backend "},
		{regexp.MustCompile(`\bfull\s*stack\b`), " fullstack "},
		{regexp.MustCompile(`\bnew\s*grad(uate)?\b`), " newgrad "},
		{regexp.MustCompile(`\bentry\s*level\b`), " entrylevel "},
		{regexp.MustCompile(`\bmid\s*level\b`), " midlevel "},
		{regexp.MustCompile(`\bco\s*op\b`), " coop "},
		{regexp.MustCompile(`\bmachine\s*learning\b`), " ml "},
		{regexp.MustCompile(`\bvice\s*president\b`), " vp "},
		{regexp.MustCompile(`\bon\s*site\b`), " "},
	}
	cohortYearRe = regexp.MustCompile(`^20[2-3]\d$`)
)

// Canonical seniority buckets: synonyms map to the same bucket so e.g.
// "Senior Software Engineer" and "Sr. Software Engineer" do not veto each other.
var jobSeniorityMap = map[string]string{
	"intern":        "intern",
	"internship":    "intern",
	"coop":          "intern",
	"junior":        "junior",
	"jr":            "junior",
	"entry":         "junior",
	"entrylevel":    "junior",
	"newgrad":       "junior",
	"graduate":      "junior",
	"associate":     "associate",
	"mid":           "mid",
	"midlevel":      "mid",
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
	"svp":           "svp",
	"evp":           "evp",
	"i":             "level_1",
	"1":             "level_1",
	"ii":            "level_2",
	"2":             "level_2",
	"iii":           "level_3",
	"3":             "level_3",
	"iv":            "level_4",
	"4":             "level_4",
	"v":             "level_5",
	"5":             "level_5",
	"l3":            "l3",
	"l4":            "l4",
	"l5":            "l5",
	"l6":            "l6",
	"l7":            "l7",
	"l8":            "l8",
}

var jobSeasonMap = map[string]string{
	"spring": "spring",
	"summer": "summer",
	"fall":   "fall",
	"autumn": "fall",
	"winter": "winter",
}

var jobTrackMap = map[string]string{
	"frontend":       "frontend",
	"ui":             "frontend",
	"backend":        "backend",
	"fullstack":      "fullstack",
	"mobile":         "mobile",
	"ios":            "ios",
	"android":        "android",
	"web":            "web",
	"embedded":       "embedded",
	"firmware":       "firmware",
	"hardware":       "hardware",
	"security":       "security",
	"ml":             "ml",
	"ai":             "ai",
	"data":           "data",
	"devops":         "devops",
	"sre":            "sre",
	"infra":          "infra",
	"infrastructure": "infra",
	"platform":       "platform",
	"qa":             "qa",
	"sdet":           "qa",
	"test":           "qa",
	"testing":        "qa",
	"federal":        "federal",
	"sled":           "sled",
	"commercial":     "commercial",
	"cleared":        "cleared",
	"gov":            "government",
	"government":     "government",
	"cloud":          "cloud",
	"network":        "network",
	"networking":     "network",
	"systems":        "systems",
	"robotics":       "robotics",
	"research":       "research",
	"solutions":      "solutions",
	"sales":          "sales",
	"support":        "support",
}

func normalizeJobTitle(s string) string {
	s, _ = clipBytes(s, MaxDupTitleBytes)
	s = foldCompat(s)
	s = strings.Map(func(r rune) rune {
		if r == '’' || r == '\'' {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	s = jobNonWord.ReplaceAllString(s, " ")
	for _, p := range jobPhrases {
		s = p.re.ReplaceAllString(s, p.to)
	}
	return strings.Join(strings.Fields(s), " ")
}

func prepareJobTitle(s string) preparedJobTitle {
	n := normalizeJobTitle(s)
	p := preparedJobTitle{
		norm:      n,
		seniority: map[string]bool{},
		season:    map[string]bool{},
		track:     map[string]bool{},
	}
	for _, tok := range strings.Fields(n) {
		if b, ok := jobSeniorityMap[tok]; ok {
			p.seniority[b] = true
		}
		if b, ok := jobSeasonMap[tok]; ok {
			p.season[b] = true
		} else if cohortYearRe.MatchString(tok) {
			p.season[tok] = true
		}
		if b, ok := jobTrackMap[tok]; ok {
			p.track[b] = true
		}
	}
	return p
}
