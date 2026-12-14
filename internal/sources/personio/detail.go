package personio

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	maxJSONLDDepth = 6
	maxPlaces      = 10
	maxSections    = 64
)

type pageDetail struct {
	company        string
	location       string
	remote         bool
	postedAt       time.Time
	employmentType []string
	payLine        string
	sections       []srcutil.Section
}

func buildPosting(b sources.Board, host string, lr listedRow, doc string, seen time.Time) posting.Posting {
	canonicalURL := "https://" + host + "/job/" + lr.id
	det := parseDetailPage(doc, host, lr.id, seen)

	company := lr.company
	if company == "" {
		company = det.company
	}
	location := lr.location
	if location == "" {
		location = det.location
	}
	remote := lr.remote || det.remote
	hybrid := lr.hybrid && !remote
	postedAt := lr.createdAt
	if !det.postedAt.IsZero() {
		postedAt = det.postedAt.UTC()
	}

	site := ""
	switch {
	case remote:
		site = "remote"
	case hybrid:
		site = "hybrid"
	}
	roleFlags := make([]string, 0, 4+len(det.employmentType))
	roleFlags = append(roleFlags, srcutil.EmploymentType(lr.schedule), srcutil.EmploymentType(lr.empType))
	for _, et := range det.employmentType {
		roleFlags = append(roleFlags, srcutil.EmploymentType(et))
	}
	roleFlags = append(roleFlags, lr.seniority, site)

	lead, room := srcutil.Lead(det.payLine, srcutil.RoleLine(roleFlags...))
	desc := lead + srcutil.Sections(room, det.sections...)

	return posting.Posting{
		Key:         lr.key,
		ATS:         posting.Personio,
		Company:     company,
		Title:       lr.title,
		Location:    location,
		Remote:      remote,
		Department:  lr.department,
		URL:         canonicalURL,
		PostedAt:    postedAt,
		Description: desc,
		SeenAt:      seen,
	}
}

func parseDetailPage(doc, host, id string, now time.Time) pageDetail {
	var det pageDetail
	if jp, ok := findJobPosting(doc, host, id, now); ok {
		det.company = jp.company
		det.location = jp.location
		det.remote = jp.remote
		det.postedAt = jp.postedAt
		det.employmentType = jp.employmentType
		det.payLine = jp.payLine
		if descHTML := unescapeDoubleEscapedHTML(jp.description); strings.TrimSpace(descHTML) != "" {
			det.sections = []srcutil.Section{{HTML: descHTML}}
		}
	}
	if len(det.sections) == 0 {
		det.sections = extractHTMLSections(doc)
	}
	return det
}

type parsedJobPosting struct {
	description    string
	company        string
	location       string
	remote         bool
	postedAt       time.Time
	validThrough   time.Time
	employmentType []string
	payLine        string
}

func (jp parsedJobPosting) expired(now time.Time) bool {
	return !jp.validThrough.IsZero() && jp.validThrough.Before(now)
}

// findJobPosting extracts the schema.org JobPosting for https://{host}/job/{id}
// following internal/sources/page/jsonld.go: among nodes whose url or sameAs
// names this job page, the first unexpired one in document order wins (else the
// first matched one); when none name this page and no other-URL JobPosting is
// present, a single bare JobPosting is used.
func findJobPosting(doc, host, id string, now time.Time) (parsedJobPosting, bool) {
	var nodes []map[string]any
	for _, block := range jsonld.Blocks(doc) {
		var v any
		if err := jsonld.Decode(block, &v); err != nil {
			continue
		}
		collectJobPostings(v, 0, &nodes)
	}
	return selectJobPosting(host, id, nodes, now)
}

func selectJobPosting(host, id string, nodes []map[string]any, now time.Time) (parsedJobPosting, bool) {
	var matched, bare []map[string]any
	others := 0
	for _, n := range nodes {
		refs := postingRefs(n)
		if len(refs) == 0 {
			bare = append(bare, n)
			continue
		}
		if refsMatchJob(host, id, refs) {
			matched = append(matched, n)
			continue
		}
		others++
	}
	if len(matched) > 0 {
		first := readJobPosting(matched[0])
		for _, n := range matched {
			jp := readJobPosting(n)
			if !jp.expired(now) {
				return jp, true
			}
		}
		return first, true
	}
	if others == 0 && len(bare) == 1 {
		return readJobPosting(bare[0]), true
	}
	return parsedJobPosting{}, false
}

func collectJobPostings(v any, depth int, out *[]map[string]any) {
	if depth > maxJSONLDDepth || out == nil {
		return
	}
	switch n := v.(type) {
	case []any:
		for _, e := range n {
			collectJobPostings(e, depth+1, out)
		}
	case map[string]any:
		if hasSchemaType(n["@type"], "JobPosting") {
			*out = append(*out, n)
		}
		for k, val := range n {
			if k == "@context" {
				continue
			}
			switch val.(type) {
			case map[string]any, []any:
				collectJobPostings(val, depth+1, out)
			}
		}
	}
}

var schemaPrefixes = []string{
	"https://schema.org/",
	"http://schema.org/",
	"https://www.schema.org/",
	"http://www.schema.org/",
	"schema:",
}

func hasSchemaType(v any, typ string) bool {
	switch t := v.(type) {
	case string:
		t = strings.TrimSpace(t)
		for _, p := range schemaPrefixes {
			if len(t) > len(p) && strings.EqualFold(t[:len(p)], p) {
				t = t[len(p):]
				break
			}
		}
		return strings.EqualFold(t, typ)
	case []any:
		for _, e := range t {
			if hasSchemaType(e, typ) {
				return true
			}
		}
	}
	return false
}

func postingRefs(m map[string]any) []string {
	var out []string
	for _, key := range []string{"url", "sameAs"} {
		switch t := m[key].(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				out = append(out, s)
			}
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					if s = strings.TrimSpace(s); s != "" {
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}

func refsMatchJob(host, id string, refs []string) bool {
	wantPath := "/job/" + id
	for _, raw := range refs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		if strings.TrimRight(u.EscapedPath(), "/") == wantPath {
			return true
		}
	}
	return false
}

func readJobPosting(m map[string]any) parsedJobPosting {
	var jp parsedJobPosting
	jp.description = strField(m["description"])
	jp.company = srcutil.Title(nameOf(m["hiringOrganization"]))
	jp.location = locationsOf(m["jobLocation"])
	for _, t := range stringListOf(m["jobLocationType"]) {
		if strings.EqualFold(strings.TrimSpace(t), "TELECOMMUTE") {
			jp.remote = true
		}
	}
	jp.employmentType = stringListOf(m["employmentType"])
	jp.postedAt, _ = parseJSONLDDate(strField(m["datePosted"]))
	vt, dateOnly := parseJSONLDDate(strField(m["validThrough"]))
	if dateOnly {
		vt = vt.AddDate(0, 0, 1)
	}
	jp.validThrough = vt
	if bs, ok := m["baseSalary"]; ok && bs != nil {
		if raw, err := json.Marshal(bs); err == nil {
			jp.payLine = jsonld.PayLine(raw)
		}
	}
	return jp
}

func unescapeDoubleEscapedHTML(s string) string {
	if !strings.Contains(s, "<") && strings.Contains(s, "&lt;") {
		return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&#39;", "'").Replace(s)
	}
	return s
}

func strField(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func nameOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	if m, ok := v.(map[string]any); ok {
		return strField(m["name"])
	}
	return ""
}

func stringListOf(v any) []string {
	switch t := v.(type) {
	case string:
		if s := strings.TrimSpace(t); s != "" {
			return []string{s}
		}
	case []any:
		var out []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}
	return nil
}

func locationsOf(v any) string {
	var places []any
	switch t := v.(type) {
	case []any:
		places = t
	case nil:
	default:
		places = []any{t}
	}
	var out []string
	seen := map[string]bool{}
	for i, p := range places {
		if i >= maxPlaces {
			break
		}
		s := placeOf(p)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return htmltext.Plain(strings.Join(out, "; "), 400)
}

func placeOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	addr, ok := m["address"].(map[string]any)
	if !ok {
		if s := strField(m["address"]); s != "" {
			return s
		}
		if s := addressOf(m); s != "" {
			return s
		}
		return strField(m["name"])
	}
	return addressOf(addr)
}

func addressOf(addr map[string]any) string {
	var parts []string
	have := map[string]bool{}
	for _, part := range []string{nameOf(addr["addressLocality"]), nameOf(addr["addressRegion"]), nameOf(addr["addressCountry"])} {
		if part == "" || have[strings.ToLower(part)] {
			continue
		}
		parts = append(parts, part)
		for _, seg := range strings.Split(part, ",") {
			have[strings.ToLower(strings.TrimSpace(seg))] = true
		}
		have[strings.ToLower(part)] = true
	}
	return strings.Join(parts, ", ")
}

func parseJSONLDDate(s string) (t time.Time, dateOnly bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		if parsed, err := time.Parse(layout, s); err == nil {
			return parsed.UTC(), layout == time.DateOnly
		}
	}
	return time.Time{}, false
}

// extractHTMLSections safely extracts structured description sections from a
// /job/{id} HTML document when JSON-LD is absent or has no description. It
// narrows to <main>, <article>, or <body>, drops non-content chrome
// (<script>, <style>, <noscript>, <header>, <nav>, <footer>, <aside>, <form>,
// <template>, <h1>, and comments), and splits on <h2>–<h4> headings for
// srcutil.Sections.
func extractHTMLSections(doc string) []srcutil.Section {
	region := doc
	for _, tag := range []string{"main", "article", "body"} {
		if inner, ok := extractElement(doc, tag); ok {
			region = inner
			break
		}
	}
	cleaned := stripNoiseElements(region)
	return splitHeadingSections(cleaned)
}

func extractElement(doc, tag string) (string, bool) {
	open := "<" + tag
	for i := 0; i < len(doc); {
		j := htmltext.IndexFold(doc[i:], open)
		if j < 0 {
			return "", false
		}
		start := i + j
		k := start + len(open)
		if k >= len(doc) || !isTagBoundary(doc[k]) {
			i = k
			continue
		}
		gt := strings.IndexByte(doc[k:], '>')
		if gt < 0 {
			return "", false
		}
		bodyStart := k + gt + 1
		closeAt := htmltext.IndexFold(doc[bodyStart:], "</"+tag)
		if closeAt < 0 {
			return "", false
		}
		return doc[bodyStart : bodyStart+closeAt], true
	}
	return "", false
}

func isTagBoundary(b byte) bool {
	return b == '>' || b == '/' || b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func stripNoiseElements(doc string) string {
	var sb strings.Builder
	sb.Grow(len(doc))
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			sb.WriteString(doc[i:])
			break
		}
		sb.WriteString(doc[i : i+j])
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			if end := strings.Index(doc[i+4:], "-->"); end >= 0 {
				i = i + 4 + end + 3
				continue
			}
			break
		}
		if name, tagEnd, ok := matchNoiseOpenTag(doc, i); ok {
			closeTag := "</" + name
			if c := htmltext.IndexFold(doc[tagEnd:], closeTag); c >= 0 {
				afterClose := tagEnd + c + len(closeTag)
				if gt := strings.IndexByte(doc[afterClose:], '>'); gt >= 0 {
					i = afterClose + gt + 1
					continue
				}
			}
			break
		}
		sb.WriteByte(doc[i])
		i++
	}
	return sb.String()
}

var noiseTags = map[string]bool{
	"script":   true,
	"style":    true,
	"noscript": true,
	"header":   true,
	"nav":      true,
	"footer":   true,
	"aside":    true,
	"form":     true,
	"template": true,
	"h1":       true,
}

func matchNoiseOpenTag(doc string, pos int) (name string, end int, ok bool) {
	k := pos + 1
	for k < len(doc) && isASCIIAlphaNum(doc[k]) {
		k++
	}
	if k == pos+1 {
		return "", 0, false
	}
	tag := htmltext.LowerASCII(doc[pos+1 : k])
	if !noiseTags[tag] || k >= len(doc) || !isTagBoundary(doc[k]) {
		return "", 0, false
	}
	gt := strings.IndexByte(doc[k:], '>')
	if gt < 0 {
		return "", 0, false
	}
	return tag, k + gt + 1, true
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func splitHeadingSections(doc string) []srcutil.Section {
	var sections []srcutil.Section
	curHeading := ""
	segStart := 0
	for i := 0; i < len(doc) && len(sections) < maxSections; {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		pos := i + j
		tag, openEnd, ok := matchHeadingOpenTag(doc, pos)
		if !ok {
			i = pos + 1
			continue
		}
		closeTag := "</" + tag
		closeRel := htmltext.IndexFold(doc[openEnd:], closeTag)
		if closeRel < 0 {
			i = openEnd
			continue
		}
		afterClose := openEnd + closeRel + len(closeTag)
		gt := strings.IndexByte(doc[afterClose:], '>')
		if gt < 0 {
			break
		}
		headingEnd := afterClose + gt + 1
		if body := doc[segStart:pos]; strings.TrimSpace(body) != "" {
			sections = append(sections, srcutil.Section{Heading: curHeading, HTML: body})
		}
		curHeading = doc[openEnd : openEnd+closeRel]
		segStart = headingEnd
		i = headingEnd
	}
	if segStart < len(doc) && len(sections) < maxSections {
		if body := doc[segStart:]; strings.TrimSpace(body) != "" {
			sections = append(sections, srcutil.Section{Heading: curHeading, HTML: body})
		}
	}
	return sections
}

func matchHeadingOpenTag(doc string, pos int) (tag string, end int, ok bool) {
	if pos+3 >= len(doc) {
		return "", 0, false
	}
	c1, c2 := doc[pos+1], doc[pos+2]
	if (c1 != 'h' && c1 != 'H') || (c2 != '2' && c2 != '3' && c2 != '4') {
		return "", 0, false
	}
	if !isTagBoundary(doc[pos+3]) {
		return "", 0, false
	}
	gt := strings.IndexByte(doc[pos+3:], '>')
	if gt < 0 {
		return "", 0, false
	}
	return "h" + string(c2), pos + 3 + gt + 1, true
}
