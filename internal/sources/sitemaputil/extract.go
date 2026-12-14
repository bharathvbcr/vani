package sitemaputil

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

var (
	// TokenRE matches a lower-case board slug (letters, digits, '-').
	TokenRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// HostRE matches a bare lower-case host name of two or more labels.
	HostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
)

// ValidToken reports whether token matches TokenRE.
func ValidToken(token string) bool { return TokenRE.MatchString(token) }

// ValidHost reports whether host (already lower-cased/trimmed) matches HostRE.
func ValidHost(host string) bool { return len(host) <= 253 && HostRE.MatchString(host) }

// Line cleans untrusted site text into one single-line display string.
func Line(s string) string { return htmltext.Plain(srcutil.Title(s), srcutil.MaxTitle) }

// BoardCompany picks the company display name for a posting.
func BoardCompany(b sources.Board, pageName string) string {
	if c := strings.TrimSpace(b.Company); c != "" {
		return c
	}
	if c := Line(pageName); c != "" {
		return c
	}
	return b.Token
}

// SlugText converts a URL path segment into space-separated title-cased words.
func SlugText(seg string) string {
	if dec, err := url.PathUnescape(seg); err == nil {
		seg = dec
	}
	words := strings.FieldsFunc(seg, func(r rune) bool { return r == '-' || r == '_' || unicode.IsSpace(r) })
	for i, w := range words {
		rs := []rune(w)
		rs[0] = unicode.ToUpper(rs[0])
		words[i] = string(rs)
	}
	return Line(strings.Join(words, " "))
}

// Trunc truncates s to at most 120 bytes for safe error reporting.
func Trunc(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// JobPosting is a schema.org JobPosting decoded from JSON-LD.
type JobPosting struct {
	Type                 jsonld.StringList `json:"@type"`
	Title                string            `json:"title"`
	Description          string            `json:"description"`
	DatePosted           string            `json:"datePosted"`
	EmploymentType       jsonld.StringList `json:"employmentType"`
	JobLocationType      string            `json:"jobLocationType"`
	OccupationalCategory string            `json:"occupationalCategory"`
	HiringOrganization   struct {
		Name string `json:"name"`
	} `json:"hiringOrganization"`
	JobLocation jsonld.PlaceList `json:"jobLocation"`
	BaseSalary  json.RawMessage  `json:"baseSalary"`
}

// ExtractJSONLD finds the first schema.org JobPosting JSON-LD block in doc,
// including inside a JSON array or @graph container.
func ExtractJSONLD(doc string) (JobPosting, bool) {
	for _, block := range jsonld.Blocks(doc) {
		var jp JobPosting
		if err := jsonld.Decode(block, &jp); err == nil && jsonld.IsJobPosting(jp.Type) {
			return jp, true
		}
		var arr []json.RawMessage
		if err := jsonld.Decode(block, &arr); err == nil {
			for _, item := range arr {
				var jp JobPosting
				if err := json.Unmarshal(item, &jp); err == nil && jsonld.IsJobPosting(jp.Type) {
					return jp, true
				}
			}
		}
		var graph struct {
			Graph []json.RawMessage `json:"@graph"`
		}
		if err := jsonld.Decode(block, &graph); err == nil {
			for _, item := range graph.Graph {
				var jp JobPosting
				if err := json.Unmarshal(item, &jp); err == nil && jsonld.IsJobPosting(jp.Type) {
					return jp, true
				}
			}
		}
	}
	return JobPosting{}, false
}

// ToPosting converts a decoded JSON-LD JobPosting into a Vani posting.Posting.
func (jp JobPosting) ToPosting(ats posting.ATS, b sources.Board, key posting.Key, canonicalURL, id string, seen time.Time, shapeErr error) (posting.Posting, error) {
	if shapeErr == nil {
		shapeErr = ErrShape
	}
	title := Line(jp.Title)
	if title == "" {
		return posting.Posting{}, fmt.Errorf("%w: job %s has an empty title", shapeErr, id)
	}
	if err := srcutil.CheckURL("url", canonicalURL); err != nil {
		return posting.Posting{}, err
	}
	postedAt, err := jsonld.ParseDate(strings.TrimSpace(jp.DatePosted))
	if err != nil {
		return posting.Posting{}, fmt.Errorf("%w: job %s: %v", shapeErr, id, err)
	}
	loc := jsonld.Locations(jp.JobLocation, MaxPlaces)
	remote := strings.EqualFold(strings.TrimSpace(jp.JobLocationType), "TELECOMMUTE")
	if remote && loc == "" {
		loc = "Remote"
	}
	dept := Line(jp.OccupationalCategory)
	flags := make([]string, 0, len(jp.EmploymentType)+1)
	for _, e := range jp.EmploymentType {
		flags = append(flags, srcutil.EmploymentType(e))
	}
	if remote {
		flags = append(flags, "remote")
	}
	lead, room := srcutil.Lead(jsonld.PayLine(jp.BaseSalary), srcutil.RoleLine(flags...))
	desc := lead + htmltext.Text(jp.Description, room)
	return posting.Posting{
		Key:         key,
		ATS:         ats,
		Company:     BoardCompany(b, jp.HiringOrganization.Name),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		Department:  dept,
		URL:         canonicalURL,
		PostedAt:    postedAt,
		Description: desc,
		SeenAt:      seen,
	}, nil
}

// HTMLFields holds structured job fields extracted from labelled HTML or
// semantic attributes when JSON-LD is absent.
type HTMLFields struct {
	Title         string
	Description   string
	Location      string
	Company       string
	Department    string
	RequisitionID string
	DatePosted    string
}

// ParseFlexibleDate parses common job-page date formats (ISO date, RFC3339,
// English month names, and US numeric dates). Empty input returns the zero time.
func ParseFlexibleDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, true
	}
	if t, err := jsonld.ParseDate(s); err == nil {
		return t, true
	}
	for _, layout := range []string{
		"Jan 2, 2006",
		"January 2, 2006",
		"2 Jan 2006",
		"2 January 2006",
		"01/02/2006",
		"1/2/2006",
		"2006/01/02",
		"02-Jan-2006",
		"2-Jan-2006",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// ExtractHTMLFields extracts job fields from an HTML document using optional
// PageExtract rules, semantic HTML attributes (itemprop,
// data-careersite-propertyid), common career-site classes, and labelled HTML
// patterns (dt/dd, th/td, strong/label/span pairs).
func ExtractHTMLFields(doc string, rules *sources.PageExtract) HTMLFields {
	var f HTMLFields

	// 1. Explicit operator-configured rules take precedence when provided.
	if rules != nil {
		if s := strings.TrimSpace(rules.Title); s != "" {
			f.Title = Line(extractByRule(doc, s, srcutil.MaxTitle))
		}
		if s := strings.TrimSpace(rules.Description); s != "" {
			f.Description = extractByRuleHTML(doc, s, srcutil.MaxDescription)
		}
		if s := strings.TrimSpace(rules.Location); s != "" {
			f.Location = Line(extractByRule(doc, s, srcutil.MaxTitle))
		}
		if s := strings.TrimSpace(rules.Company); s != "" {
			f.Company = Line(extractByRule(doc, s, srcutil.MaxTitle))
		}
	}

	// 2. Semantic attributes and SuccessFactors CSB conventions.
	if f.Title == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="title"]`,
			`[itemprop="title"]`,
			`.jobTitle`,
			`h1`,
		} {
			if v := Line(extractSelectorText(doc, sel, srcutil.MaxTitle)); v != "" {
				f.Title = v
				break
			}
		}
	}
	if f.Description == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="description"]`,
			`[itemprop="description"]`,
			`.jobdescription`,
			`.joqReqDescription`,
			`.job-description`,
		} {
			if v := extractSelectorHTMLText(doc, sel, srcutil.MaxDescription); v != "" {
				f.Description = v
				break
			}
		}
	}
	if f.Location == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="location"]`,
			`[data-careersite-propertyid="city"]`,
			`[data-careersite-propertyid="facility"]`,
			`[itemprop="jobLocation"]`,
			`.jobGeoLocation`,
			`.jobLocation`,
			`.job-location`,
		} {
			if v := Line(extractSelectorText(doc, sel, srcutil.MaxTitle)); v != "" {
				f.Location = v
				break
			}
		}
	}
	if f.DatePosted == "" {
		if v := extractMetaContent(doc, "itemprop", "datePosted"); v != "" {
			f.DatePosted = Line(v)
		}
	}
	if f.DatePosted == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="date"]`,
			`[itemprop="datePosted"]`,
			`.jobDate`,
		} {
			if v := Line(extractSelectorText(doc, sel, srcutil.MaxTitle)); v != "" {
				f.DatePosted = v
				break
			}
		}
	}
	if f.Department == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="department"]`,
			`[data-careersite-propertyid="shifttype"]`,
			`[data-careersite-propertyid="category"]`,
			`.jobDepartment`,
		} {
			if v := Line(extractSelectorText(doc, sel, srcutil.MaxTitle)); v != "" {
				f.Department = v
				break
			}
		}
	}
	if f.RequisitionID == "" {
		for _, sel := range []string{
			`[data-careersite-propertyid="reqid"]`,
			`[itemprop="identifier"]`,
		} {
			if v := Line(extractSelectorText(doc, sel, srcutil.MaxTitle)); v != "" {
				f.RequisitionID = v
				break
			}
		}
	}

	// 3. Labelled HTML fields (e.g. "Posting Date: Nov 17, 2026", <dt>/<dd>, <th>/<td>).
	labels := extractLabelledFields(doc)
	if f.Title == "" {
		f.Title = Line(firstLabel(labels, "title", "job title", "position", "role"))
	}
	if f.Location == "" {
		f.Location = Line(firstLabel(labels, "location", "work location", "city", "job location", "primary location"))
	}
	if f.DatePosted == "" {
		f.DatePosted = Line(firstLabel(labels, "posting date", "date posted", "posted date", "date", "posted on"))
	}
	if f.RequisitionID == "" {
		f.RequisitionID = Line(firstLabel(labels, "requisition id", "req id", "job id", "requisition number", "job requisition id"))
	}
	if f.Department == "" {
		f.Department = Line(firstLabel(labels, "department", "job category", "category", "team", "function"))
	}
	if f.Company == "" {
		f.Company = Line(firstLabel(labels, "company", "organization", "employer"))
	}
	if f.Description == "" {
		if raw := firstLabel(labels, "job description", "description"); raw != "" {
			f.Description = htmltext.Plain(raw, srcutil.MaxDescription)
		}
	}

	// 4. Meta og:title fallback for title.
	if f.Title == "" {
		if v := extractMetaContent(doc, "property", "og:title"); v != "" {
			f.Title = Line(v)
		}
	}

	return f
}

func firstLabel(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(m[k]); v != "" {
			return v
		}
	}
	return ""
}

func extractByRule(doc, rule string, maxBytes int) string {
	if lbl, ok := strings.CutPrefix(strings.ToLower(rule), "label:"); ok {
		labels := extractLabelledFields(doc)
		return labels[strings.TrimSpace(lbl)]
	}
	return extractSelectorText(doc, rule, maxBytes)
}

func extractByRuleHTML(doc, rule string, maxBytes int) string {
	if lbl, ok := strings.CutPrefix(strings.ToLower(rule), "label:"); ok {
		labels := extractLabelledFields(doc)
		return htmltext.Plain(labels[strings.TrimSpace(lbl)], maxBytes)
	}
	return extractSelectorHTMLText(doc, rule, maxBytes)
}

// simpleSelector represents a single CSS selector supported without external deps:
// tag, #id, .class, tag.class, [attr], [attr="val"], tag[attr="val"].
type simpleSelector struct {
	tag       string
	id        string
	class     string
	attrName  string
	attrValue string
	hasAttr   bool
}

func parseSimpleSelector(sel string) (simpleSelector, bool) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return simpleSelector{}, false
	}
	var s simpleSelector
	// Handle [attr] or [attr="val"]
	if lb := strings.IndexByte(sel, '['); lb >= 0 {
		rb := strings.IndexByte(sel[lb:], ']')
		if rb < 0 {
			return simpleSelector{}, false
		}
		inner := strings.TrimSpace(sel[lb+1 : lb+rb])
		if eq := strings.IndexByte(inner, '='); eq >= 0 {
			s.attrName = strings.ToLower(strings.TrimSpace(inner[:eq]))
			val := strings.TrimSpace(inner[eq+1:])
			val = strings.Trim(val, `"'`)
			s.attrValue = val
		} else {
			s.attrName = strings.ToLower(inner)
		}
		s.hasAttr = s.attrName != ""
		sel = strings.TrimSpace(sel[:lb])
	}
	if sel != "" {
		if strings.HasPrefix(sel, "#") {
			s.id = sel[1:]
		} else if dot := strings.IndexByte(sel, '.'); dot >= 0 {
			s.tag = strings.ToLower(sel[:dot])
			s.class = sel[dot+1:]
		} else {
			s.tag = strings.ToLower(sel)
		}
	}
	if s.tag == "" && s.id == "" && s.class == "" && !s.hasAttr {
		return simpleSelector{}, false
	}
	return s, true
}

func (s simpleSelector) matches(tag string, attrs map[string]string) bool {
	if s.tag != "" && s.tag != tag {
		return false
	}
	if s.id != "" && attrs["id"] != s.id {
		return false
	}
	if s.class != "" {
		found := false
		for _, c := range strings.Fields(attrs["class"]) {
			if c == s.class {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if s.hasAttr {
		val, ok := attrs[s.attrName]
		if !ok {
			return false
		}
		if s.attrValue != "" && !strings.EqualFold(strings.TrimSpace(val), s.attrValue) {
			return false
		}
	}
	return true
}

func extractSelectorText(doc, sel string, maxBytes int) string {
	inner, ok := extractSelectorInnerHTML(doc, sel)
	if !ok {
		return ""
	}
	return htmltext.Plain(htmltext.Text(inner, maxBytes), maxBytes)
}

func extractSelectorHTMLText(doc, sel string, maxBytes int) string {
	inner, ok := extractSelectorInnerHTML(doc, sel)
	if !ok {
		return ""
	}
	return htmltext.Text(inner, maxBytes)
}

func extractSelectorInnerHTML(doc, sel string) (string, bool) {
	parsed, ok := parseSimpleSelector(sel)
	if !ok {
		return "", false
	}
	for i := 0; i < len(doc); {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		if strings.HasPrefix(doc[i:], "<!--") {
			if end := strings.Index(doc[i+4:], "-->"); end >= 0 {
				i += 4 + end + 3
				continue
			}
			break
		}
		if i+1 >= len(doc) || !isASCIILetter(doc[i+1]) {
			i++
			continue
		}
		nameStart := i + 1
		k := nameStart
		for k < len(doc) && isTagNameByte(doc[k]) {
			k++
		}
		tag := htmltext.LowerASCII(doc[nameStart:k])
		attrs, tagEnd, selfClose, ok := parseTagAttrs(doc, k)
		if !ok {
			break
		}
		if tag == "script" || tag == "style" || tag == "noscript" {
			if !selfClose {
				if closeAt := htmltext.IndexFold(doc[tagEnd:], "</"+tag); closeAt >= 0 {
					if gt := strings.IndexByte(doc[tagEnd+closeAt:], '>'); gt >= 0 {
						i = tagEnd + closeAt + gt + 1
						continue
					}
				}
				break
			}
			i = tagEnd
			continue
		}
		if parsed.matches(tag, attrs) {
			if selfClose || isVoidTag(tag) {
				if c := strings.TrimSpace(attrs["content"]); c != "" {
					return html.UnescapeString(c), true
				}
				i = tagEnd
				continue
			}
			inner, _ := readBalancedInner(doc, tagEnd, tag)
			if strings.TrimSpace(inner) != "" {
				return inner, true
			}
		}
		i = tagEnd
	}
	return "", false
}

func extractMetaContent(doc, attrName, attrVal string) string {
	for i := 0; i < len(doc); {
		lt := htmltext.IndexFold(doc[i:], "<meta")
		if lt < 0 {
			break
		}
		i += lt
		k := i + len("<meta")
		if k < len(doc) && isTagNameByte(doc[k]) {
			i = k
			continue
		}
		attrs, tagEnd, _, ok := parseTagAttrs(doc, k)
		if !ok {
			break
		}
		if strings.EqualFold(strings.TrimSpace(attrs[attrName]), attrVal) {
			if c := strings.TrimSpace(attrs["content"]); c != "" {
				return html.UnescapeString(c)
			}
		}
		i = tagEnd
	}
	return ""
}

// extractLabelledFields scans dt/dd, th/td, and inline/sibling labelled pairs
// (e.g. "<strong>Posting Date:</strong> Nov 17, 2026" or
// "<span>Requisition ID:</span> <span>260123</span>").
func extractLabelledFields(doc string) map[string]string {
	out := map[string]string{}
	add := func(label, val string) {
		k := normalizeLabel(label)
		v := strings.TrimSpace(val)
		if k == "" || v == "" || len(k) > 48 {
			return
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}

	// Pass 1: <dt>label</dt><dd>value</dd> and <th>label</th><td>value</td>.
	for _, pair := range [][2]string{{"dt", "dd"}, {"th", "td"}} {
		for i := 0; i < len(doc); {
			pos := htmltext.IndexFold(doc[i:], "<"+pair[0])
			if pos < 0 {
				break
			}
			i += pos
			k := i + 1 + len(pair[0])
			if k < len(doc) && isTagNameByte(doc[k]) {
				i = k
				continue
			}
			_, tagEnd, sc, ok := parseTagAttrs(doc, k)
			if !ok || sc {
				i = k
				continue
			}
			labelHTML, afterLabel := readBalancedInner(doc, tagEnd, pair[0])
			labelText := htmltext.Plain(htmltext.Text(labelHTML, 120), 120)
			// Find next sibling <dd> or <td> within a bounded window.
			windowEnd := min(len(doc), afterLabel+256)
			if nextPos := htmltext.IndexFold(doc[afterLabel:windowEnd], "<"+pair[1]); nextPos >= 0 {
				vk := afterLabel + nextPos + 1 + len(pair[1])
				if _, vEnd, vsc, vok := parseTagAttrs(doc, vk); vok && !vsc {
					valHTML, afterVal := readBalancedInner(doc, vEnd, pair[1])
					valText := htmltext.Text(valHTML, srcutil.MaxDescription)
					add(labelText, valText)
					i = afterVal
					continue
				}
			}
			i = afterLabel
		}
	}

	// Pass 2: <strong>/<b>/<label>/<span> ending with ":" followed by text or a sibling tag.
	for _, tag := range []string{"strong", "b", "label", "span"} {
		for i := 0; i < len(doc); {
			pos := htmltext.IndexFold(doc[i:], "<"+tag)
			if pos < 0 {
				break
			}
			i += pos
			k := i + 1 + len(tag)
			if k < len(doc) && isTagNameByte(doc[k]) {
				i = k
				continue
			}
			_, tagEnd, sc, ok := parseTagAttrs(doc, k)
			if !ok || sc {
				i = k
				continue
			}
			inner, after := readBalancedInner(doc, tagEnd, tag)
			rawLabel := strings.TrimSpace(htmltext.Plain(htmltext.Text(inner, 120), 120))
			if strings.HasSuffix(rawLabel, ":") && len(rawLabel) <= 50 {
				val := readFollowingValue(doc, after)
				add(rawLabel, val)
			}
			i = after
		}
	}

	return out
}

func readFollowingValue(doc string, pos int) string {
	// Skip whitespace after closing label tag.
	for pos < len(doc) && (doc[pos] == ' ' || doc[pos] == '\t' || doc[pos] == '\n' || doc[pos] == '\r') {
		pos++
	}
	if pos >= len(doc) {
		return ""
	}
	// Case A: direct text before next tag.
	if doc[pos] != '<' {
		end := strings.IndexByte(doc[pos:], '<')
		chunk := doc[pos:]
		if end >= 0 {
			chunk = doc[pos : pos+end]
		}
		if v := strings.TrimSpace(htmltext.Plain(html.UnescapeString(chunk), srcutil.MaxTitle)); v != "" {
			return v
		}
	}
	// Case B: immediate sibling inline element (<span>, <p>, <div>, <a>, <time>).
	if doc[pos] == '<' && pos+1 < len(doc) && isASCIILetter(doc[pos+1]) {
		k := pos + 1
		for k < len(doc) && isTagNameByte(doc[k]) {
			k++
		}
		nextTag := htmltext.LowerASCII(doc[pos+1 : k])
		switch nextTag {
		case "span", "p", "div", "a", "time", "dd", "td":
			if _, tagEnd, sc, ok := parseTagAttrs(doc, k); ok && !sc {
				inner, _ := readBalancedInner(doc, tagEnd, nextTag)
				return strings.TrimSpace(htmltext.Text(inner, srcutil.MaxTitle))
			}
		}
	}
	return ""
}

func normalizeLabel(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, ": \t\r\n")
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func readBalancedInner(doc string, start int, tag string) (string, int) {
	depth := 1
	i := start
	openPrefix := "<" + tag
	closePrefix := "</" + tag
	for i < len(doc) {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			return doc[start:], len(doc)
		}
		i += lt
		if strings.HasPrefix(doc[i:], "<!--") {
			if end := strings.Index(doc[i+4:], "-->"); end >= 0 {
				i += 4 + end + 3
				continue
			}
			return doc[start:i], len(doc)
		}
		if len(doc[i:]) >= len(closePrefix) && strings.EqualFold(doc[i:i+len(closePrefix)], closePrefix) {
			after := i + len(closePrefix)
			if after < len(doc) && !isTagNameByte(doc[after]) {
				gt := strings.IndexByte(doc[after:], '>')
				if gt < 0 {
					return doc[start:i], len(doc)
				}
				depth--
				if depth == 0 {
					return doc[start:i], after + gt + 1
				}
				i = after + gt + 1
				continue
			}
		}
		if len(doc[i:]) >= len(openPrefix) && strings.EqualFold(doc[i:i+len(openPrefix)], openPrefix) {
			after := i + len(openPrefix)
			if after < len(doc) && !isTagNameByte(doc[after]) {
				_, tagEnd, sc, ok := parseTagAttrs(doc, after)
				if !ok {
					return doc[start:i], len(doc)
				}
				if !sc {
					depth++
				}
				i = tagEnd
				continue
			}
		}
		i++
	}
	return doc[start:], len(doc)
}

func parseTagAttrs(doc string, pos int) (attrs map[string]string, end int, selfClose bool, ok bool) {
	attrs = map[string]string{}
	limit := min(len(doc), pos+4096)
	i := pos
	for i < limit {
		for i < limit && (doc[i] == ' ' || doc[i] == '\t' || doc[i] == '\n' || doc[i] == '\r' || doc[i] == '\f') {
			i++
		}
		if i >= limit {
			return nil, 0, false, false
		}
		if doc[i] == '>' {
			return attrs, i + 1, false, true
		}
		if doc[i] == '/' && i+1 < limit && doc[i+1] == '>' {
			return attrs, i + 2, true, true
		}
		nameStart := i
		for i < limit && doc[i] != '=' && doc[i] != '>' && doc[i] != '/' && doc[i] != ' ' && doc[i] != '\t' && doc[i] != '\n' && doc[i] != '\r' {
			i++
		}
		name := htmltext.LowerASCII(doc[nameStart:i])
		for i < limit && (doc[i] == ' ' || doc[i] == '\t' || doc[i] == '\n' || doc[i] == '\r') {
			i++
		}
		val := ""
		if i < limit && doc[i] == '=' {
			i++
			for i < limit && (doc[i] == ' ' || doc[i] == '\t' || doc[i] == '\n' || doc[i] == '\r') {
				i++
			}
			if i < limit && (doc[i] == '"' || doc[i] == '\'') {
				q := doc[i]
				i++
				valStart := i
				for i < limit && doc[i] != q {
					i++
				}
				val = html.UnescapeString(doc[valStart:i])
				if i < limit {
					i++
				}
			} else {
				valStart := i
				for i < limit && doc[i] != ' ' && doc[i] != '\t' && doc[i] != '\n' && doc[i] != '\r' && doc[i] != '>' {
					i++
				}
				val = html.UnescapeString(doc[valStart:i])
			}
		}
		if name != "" {
			attrs[name] = val
		}
	}
	return nil, 0, false, false
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameByte(b byte) bool {
	return isASCIILetter(b) || (b >= '0' && b <= '9') || b == '-' || b == ':' || b == '_'
}

func isVoidTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}
