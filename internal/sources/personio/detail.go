package personio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	htmlAccept = "text/html,application/xhtml+xml"

	maxJSONLDDepth      = 6
	maxJSONLDParseDepth = 64
	maxPlaces           = 20
	maxHTMLSections     = 64
)

// errDetailGone marks a job page that returned HTTP 404/410 or redirected back
// to the site's root/listing page (closed since the listing was read).
var errDetailGone = errors.New("detail is gone")

func isGoneStatus(err error) bool {
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return true
	}
	var se *egress.StatusError
	return errors.As(err, &se) && se.Code == http.StatusGone
}

// candidate holds the validated listing metadata for one position prior to
// detail fetching.
type candidate struct {
	id             string
	key            posting.Key
	company        string
	title          string
	location       string
	remote         bool
	hybrid         bool
	department     string
	schedule       string
	employmentType string
	seniority      string
	postedAt       time.Time
	url            string
	// fallbackDesc is the already-built XML role line / description when the
	// candidate originated from XML and its detail page has no body text.
	fallbackDesc string
}

func (c candidate) listedPosting() posting.Posting {
	return posting.Posting{
		ATS:        posting.Personio,
		Company:    c.company,
		Title:      c.title,
		Location:   c.location,
		Remote:     c.remote,
		Department: c.department,
	}
}

func (c candidate) workSite() string {
	switch {
	case c.remote:
		return "remote"
	case c.hybrid:
		return "hybrid"
	default:
		return ""
	}
}

func (s *source) fetchDetail(ctx context.Context, pace *srcutil.Pacer, b sources.Board, h string, c candidate, seen time.Time) (*posting.Posting, error) {
	if err := srcutil.HostBlocked(ctx, h, http.MethodGet, c.url); err != nil {
		return nil, err
	}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	tr := srcutil.NewTracker(s.d)
	raw, err := srcutil.GetBodyLimit(ctx, tr, c.url, htmlAccept, maxDetailBody)
	if err != nil {
		if isGoneStatus(err) {
			return nil, errDetailGone
		}
		return nil, err
	}
	if final := tr.Final(); final != nil {
		if !strings.EqualFold(final.Hostname(), h) {
			return nil, fmt.Errorf("detail redirected off host %s to %s", h, final.Hostname())
		}
		if sentBackToListing(final, c.id) {
			return nil, errDetailGone
		}
	}
	p := buildDetailPosting(b, c, string(raw), seen)
	return &p, nil
}

func sentBackToListing(final *url.URL, id string) bool {
	p := strings.TrimRight(final.EscapedPath(), "/")
	if p == "" || p == "/jobs" || p == "/en" || p == "/de" {
		return true
	}
	return !strings.Contains(p, "/job/"+id) && !strings.Contains(p, "/"+id)
}

type ldJobPosting struct {
	description    string
	payLine        string
	postedAt       time.Time
	employmentType []string
	remote         bool
	location       string
	company        string
}

func buildDetailPosting(b sources.Board, c candidate, doc string, seen time.Time) posting.Posting {
	jp, hasLD := extractJobPostingLD(doc)

	company := c.company
	if company == "" {
		company = srcutil.Title(jp.company)
	}
	location := c.location
	if location == "" && jp.location != "" {
		location = jp.location
	}
	remote := c.remote || jp.remote
	hybrid := c.hybrid && !remote
	postedAt := c.postedAt
	if postedAt.IsZero() && !jp.postedAt.IsZero() {
		postedAt = jp.postedAt.UTC()
	}

	site := ""
	switch {
	case remote:
		site = "remote"
	case hybrid:
		site = "hybrid"
	}
	empType := srcutil.EmploymentType(c.employmentType)
	if empType == "" && len(jp.employmentType) > 0 {
		empType = srcutil.EmploymentType(jp.employmentType[0])
	}
	roleLine := srcutil.RoleLine(srcutil.EmploymentType(c.schedule), empType, c.seniority, site)
	lead, room := srcutil.Lead(jp.payLine, roleLine)

	var body string
	if hasLD && strings.TrimSpace(jp.description) != "" {
		body = srcutil.Sections(room, srcutil.Section{HTML: maybeUnescapeHTML(jp.description)})
	}
	if body == "" {
		sections := extractHTMLSections(doc)
		if len(sections) > 0 {
			body = srcutil.Sections(room, sections...)
		}
	}

	desc := lead + body
	if desc == "" && c.fallbackDesc != "" {
		desc = c.fallbackDesc
	}

	return posting.Posting{
		Key:         c.key,
		ATS:         posting.Personio,
		Company:     company,
		Title:       c.title,
		Location:    location,
		Remote:      remote,
		Department:  c.department,
		URL:         c.url,
		PostedAt:    postedAt,
		Description: desc,
		SeenAt:      seen,
	}
}

func maybeUnescapeHTML(s string) string {
	if !strings.Contains(s, "<") && strings.Contains(s, "&lt;") {
		return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&#39;", "'").Replace(s)
	}
	return s
}

// extractJobPostingLD scans <script type="application/ld+json"> blocks in doc
// for a schema.org JobPosting (supporting direct objects, arrays, and @graph),
// mirroring internal/sources/page/jsonld.go's bounded walk.
func extractJobPostingLD(doc string) (ldJobPosting, bool) {
	var nodes []map[string]any
	for _, block := range jsonld.Blocks(doc) {
		raw := strings.TrimSpace(jsonld.ControlToSpace(block))
		if raw == "" {
			continue
		}
		v, err := unmarshalBounded(raw)
		if err != nil {
			continue
		}
		collectJobPostings(v, 0, &nodes)
	}
	for _, n := range nodes {
		jp := readLDJobPosting(n)
		if strings.TrimSpace(jp.description) != "" {
			return jp, true
		}
	}
	if len(nodes) > 0 {
		return readLDJobPosting(nodes[0]), true
	}
	return ldJobPosting{}, false
}

func unmarshalBounded(raw string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	v, err := parseJSONValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing json value")
		}
		return nil, err
	}
	return v, nil
}

func parseJSONValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxJSONLDParseDepth {
		return nil, errors.New("json-ld nested too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch d {
	case '{':
		m := make(map[string]any)
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := kt.(string)
			if !ok {
				return nil, errors.New("json-ld object key")
			}
			val, err := parseJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			m[k] = val
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errors.New("json-ld object end")
		}
		return m, nil
	case '[':
		var arr []any
		for dec.More() {
			val, err := parseJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errors.New("json-ld array end")
		}
		return arr, nil
	default:
		return nil, errors.New("json-ld bad delimiter")
	}
}

var schemaPrefixes = []string{
	"https://schema.org/",
	"http://schema.org/",
	"https://www.schema.org/",
	"http://www.schema.org/",
	"schema:",
}

func hasSchemaType(v any, want string) bool {
	switch t := v.(type) {
	case string:
		t = strings.TrimSpace(t)
		for _, p := range schemaPrefixes {
			if len(t) > len(p) && strings.EqualFold(t[:len(p)], p) {
				t = t[len(p):]
				break
			}
		}
		return strings.EqualFold(t, want)
	case []any:
		for _, e := range t {
			if hasSchemaType(e, want) {
				return true
			}
		}
	}
	return false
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

func readLDJobPosting(m map[string]any) ldJobPosting {
	var jp ldJobPosting
	if s, ok := m["description"].(string); ok {
		jp.description = strings.TrimSpace(s)
	}
	if org, ok := m["hiringOrganization"].(map[string]any); ok {
		if s, ok := org["name"].(string); ok {
			jp.company = strings.TrimSpace(s)
		}
	} else if s, ok := m["hiringOrganization"].(string); ok {
		jp.company = strings.TrimSpace(s)
	}
	if s, ok := m["datePosted"].(string); ok {
		if t, err := jsonld.ParseDate(strings.TrimSpace(s)); err == nil {
			jp.postedAt = t
		}
	}
	jp.employmentType = anyStringList(m["employmentType"])
	for _, t := range anyStringList(m["jobLocationType"]) {
		if strings.EqualFold(strings.TrimSpace(t), "TELECOMMUTE") {
			jp.remote = true
		}
	}
	if locRaw, ok := m["jobLocation"]; ok && locRaw != nil {
		if b, err := json.Marshal(locRaw); err == nil {
			var pl jsonld.PlaceList
			if json.Unmarshal(b, &pl) == nil {
				jp.location = jsonld.Locations(pl, maxPlaces)
			}
		}
	}
	if salRaw, ok := m["baseSalary"]; ok && salRaw != nil {
		if b, err := json.Marshal(salRaw); err == nil {
			jp.payLine = jsonld.PayLine(b)
		}
	}
	return jp
}

func anyStringList(v any) []string {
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

// extractHTMLSections extracts structured sections from a Personio job page
// when no JobPosting JSON-LD description is available. Work is linear in len(doc).
func extractHTMLSections(doc string) []srcutil.Section {
	region := selectDescriptionRegion(doc)
	if strings.TrimSpace(region) == "" {
		return nil
	}
	cleaned := stripNonContentBlocks(region)
	return splitHeadingSections(cleaned)
}

// selectDescriptionRegion picks the most specific Personio job description
// container, falling back to <article>, <main>, or <body>.
func selectDescriptionRegion(doc string) string {
	for _, classHint := range []string{"job-detail-description", "job-description", "description-wrapper"} {
		if frag := extractElementByClass(doc, classHint); frag != "" {
			return frag
		}
	}
	for _, tag := range []string{"article", "main", "body"} {
		if frag := extractFirstTagBody(doc, tag); frag != "" {
			return frag
		}
	}
	return doc
}

func extractElementByClass(doc, classHint string) string {
	lower := htmltext.LowerASCII(doc)
	pos := 0
	for pos < len(lower) {
		idx := strings.Index(lower[pos:], classHint)
		if idx < 0 {
			return ""
		}
		hit := pos + idx
		open := strings.LastIndexByte(lower[:hit], '<')
		if open < 0 || open+1 >= len(lower) || lower[open+1] == '/' || lower[open+1] == '!' {
			pos = hit + len(classHint)
			continue
		}
		gt := strings.IndexByte(lower[hit:], '>')
		if gt < 0 {
			return ""
		}
		tagEnd := hit + gt + 1
		// Read tag name right after '<'.
		k := open + 1
		for k < len(lower) && isTagNameByte(lower[k]) {
			k++
		}
		tag := lower[open+1 : k]
		if tag == "" || !strings.Contains(lower[open:tagEnd], "class") {
			pos = tagEnd
			continue
		}
		end := findMatchingClose(lower, tag, tagEnd)
		if end > tagEnd {
			return doc[tagEnd:end]
		}
		pos = tagEnd
	}
	return ""
}

func extractFirstTagBody(doc, tag string) string {
	lower := htmltext.LowerASCII(doc)
	needle := "<" + tag
	pos := 0
	for pos < len(lower) {
		idx := strings.Index(lower[pos:], needle)
		if idx < 0 {
			return ""
		}
		open := pos + idx
		after := open + len(needle)
		if after >= len(lower) {
			return ""
		}
		c := lower[after]
		if c != '>' && c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '/' {
			pos = after
			continue
		}
		gt := strings.IndexByte(lower[after:], '>')
		if gt < 0 {
			return ""
		}
		tagEnd := after + gt + 1
		end := findMatchingClose(lower, tag, tagEnd)
		if end > tagEnd {
			return doc[tagEnd:end]
		}
		return doc[tagEnd:]
	}
	return ""
}

func findMatchingClose(lower, tag string, start int) int {
	openNeedle := "<" + tag
	closeNeedle := "</" + tag
	depth := 1
	i := start
	for i < len(lower) {
		j := strings.IndexByte(lower[i:], '<')
		if j < 0 {
			return -1
		}
		i += j
		if strings.HasPrefix(lower[i:], closeNeedle) {
			after := i + len(closeNeedle)
			if after < len(lower) && (lower[after] == '>' || lower[after] == ' ' || lower[after] == '\t' || lower[after] == '\n' || lower[after] == '\r') {
				depth--
				if depth == 0 {
					return i
				}
			}
			i = after
			continue
		}
		if strings.HasPrefix(lower[i:], openNeedle) {
			after := i + len(openNeedle)
			if after < len(lower) && (lower[after] == '>' || lower[after] == ' ' || lower[after] == '\t' || lower[after] == '\n' || lower[after] == '\r') {
				depth++
			}
			i = after
			continue
		}
		i++
	}
	return -1
}

func stripNonContentBlocks(doc string) string {
	lower := htmltext.LowerASCII(doc)
	var b strings.Builder
	b.Grow(len(doc))
	i := 0
	for i < len(doc) {
		j := strings.IndexByte(lower[i:], '<')
		if j < 0 {
			b.WriteString(doc[i:])
			break
		}
		b.WriteString(doc[i : i+j])
		i += j
		tag, tagEnd := readOpenTag(lower, i)
		if tag != "" && isNonContentTag(tag) {
			closeIdx := findMatchingClose(lower, tag, tagEnd)
			if closeIdx < 0 {
				break
			}
			gt := strings.IndexByte(lower[closeIdx:], '>')
			if gt < 0 {
				break
			}
			i = closeIdx + gt + 1
			continue
		}
		b.WriteByte(doc[i])
		i++
	}
	return b.String()
}

func isNonContentTag(tag string) bool {
	switch tag {
	case "script", "style", "noscript", "nav", "header", "footer", "form":
		return true
	default:
		return false
	}
}

func splitHeadingSections(doc string) []srcutil.Section {
	lower := htmltext.LowerASCII(doc)
	var sections []srcutil.Section
	var curHeading string
	contentStart := 0
	i := 0
	for i < len(doc) && len(sections) < maxHTMLSections {
		j := strings.IndexByte(lower[i:], '<')
		if j < 0 {
			break
		}
		i += j
		tag, tagEnd := readOpenTag(lower, i)
		if isHeadingTag(tag) {
			closeTag := "</" + tag
			closeRel := strings.Index(lower[tagEnd:], closeTag)
			if closeRel < 0 {
				i = tagEnd
				continue
			}
			closePos := tagEnd + closeRel
			gt := strings.IndexByte(lower[closePos:], '>')
			if gt < 0 {
				break
			}
			if chunk := doc[contentStart:i]; strings.TrimSpace(chunk) != "" {
				sections = append(sections, srcutil.Section{Heading: curHeading, HTML: chunk})
			}
			curHeading = doc[tagEnd:closePos]
			contentStart = closePos + gt + 1
			i = contentStart
			continue
		}
		i++
	}
	if contentStart < len(doc) && len(sections) < maxHTMLSections {
		if chunk := doc[contentStart:]; strings.TrimSpace(chunk) != "" {
			sections = append(sections, srcutil.Section{Heading: curHeading, HTML: chunk})
		}
	}
	return sections
}

func isHeadingTag(tag string) bool {
	return len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '4'
}

func readOpenTag(lower string, pos int) (tag string, tagEnd int) {
	if pos+1 >= len(lower) || lower[pos] != '<' || !isTagNameByte(lower[pos+1]) {
		return "", pos + 1
	}
	k := pos + 1
	for k < len(lower) && isTagNameByte(lower[k]) {
		k++
	}
	gt := strings.IndexByte(lower[k:], '>')
	if gt < 0 {
		return "", len(lower)
	}
	return lower[pos+1 : k], k + gt + 1
}

func isTagNameByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
}
