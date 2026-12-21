package successfactors

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmlscan"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

var (
	// rcmJobIDRE matches an RCM job requisition ID in query parameters.
	rcmJobIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

	// htmlTagRE strips tags for lightweight labelled-field value extraction.
	titleTagRE = regexp.MustCompile(`(?is)<h1\b[^>]*>(.*?)</h1>`)
	ogTitleRE  = regexp.MustCompile(`(?is)<meta\b[^>]*\b(?:property|name)\s*=\s*["']og:title["'][^>]*\bcontent\s*=\s*["']([^"']+)["'][^>]*>`)
	ogTitle2RE = regexp.MustCompile(`(?is)<meta\b[^>]*\bcontent\s*=\s*["']([^"']+)["'][^>]*\b(?:property|name)\s*=\s*["']og:title["'][^>]*>`)

	// labelledPairRE matches common CSB/RCM labelled metadata patterns such as:
	//   <span class="joblayouttoken-label">Requisition ID:</span><span>250123</span>
	//   <strong>Posting Date:</strong> <span>Nov 17, 2026</span>
	//   <dt>Location</dt><dd>Fremont, CA</dd>
	//   <th>Requisition ID</th><td>250123</td>
	labelledDTRE  = regexp.MustCompile(`(?is)<dt\b[^>]*>(.*?)</dt>\s*<dd\b[^>]*>(.*?)</dd>`)
	labelledTHRE  = regexp.MustCompile(`(?is)<th\b[^>]*>(.*?)</th>\s*<td\b[^>]*>(.*?)</td>`)
	labelledTagRE = regexp.MustCompile(`(?is)<(?:span|strong|b|label|div|p)\b[^>]*>([^<]{1,60}:?)</(?:span|strong|b|label|div|p)>\s*(?:<br\s*/?>\s*)?<(?:span|div|p|dd|td|time)\b[^>]*>(.*?)</(?:span|div|p|dd|td|time)>`)
	inlineLabelRE = regexp.MustCompile(`(?is)<(?:span|strong|b|label)\b[^>]*>([^<]{1,60}:)\s*</(?:span|strong|b|label)>\s*([^<\r\n]{1,200})`)

	rcmEmptyMarkers = []string{
		"job_listing_summary",
		"career_ns",
		"jobsearchresults",
		"rcm-job",
		"no jobs found",
		"no open positions",
		"0 jobs",
		"0 results",
		"there are currently no open positions",
	}
)

// parseRCMListing extracts job rows and an optional next-page URL from a
// vendor-hosted SAP SuccessFactors RCM career listing HTML page.
func parseRCMListing(doc, host, company string, firstPage bool) ([]row, string, error) {
	baseURL := &url.URL{Scheme: "https", Host: host, Path: "/career"}
	var (
		rows    []row
		seenIDs = map[string]bool{}
		nextURL string
	)

	// Scan <a> tags with htmlscan so comments, scripts, and quoted attributes
	// are handled safely in linear time.
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := htmlscan.CommentEnd(doc, i+4)
			if !ok {
				break
			}
			i = next
			continue
		}
		if i+1 >= len(doc) || !htmlscan.IsLetter(doc[i+1]) {
			i++
			continue
		}
		name, k := htmlscan.TagName(doc, i+1)
		keep := name == "a" || name == "link"
		attrs, end, ok := htmlscan.ParseAttrs(doc, k, keep)
		if !ok {
			break
		}
		switch name {
		case "script", "style", "textarea", "title":
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				return nil, "", fmt.Errorf("%w: unterminated <%s> in RCM listing", ErrShape, name)
			}
			end += closeAt
		case "a":
			href := strings.TrimSpace(html.UnescapeString(attrs["href"]))
			closeAt := htmltext.IndexFold(doc[end:], "</a>")
			linkText := ""
			if closeAt >= 0 {
				linkText = htmltext.Plain(doc[end:end+closeAt], srcutil.MaxTitle)
				end += closeAt + 4
			}
			if href != "" && !strings.HasPrefix(strings.ToLower(href), "javascript:") {
				if u := resolveSameHost(href, baseURL, host); u != nil {
					if id, ok := extractRCMJobID(u, company); ok && !seenIDs[id] {
						seenIDs[id] = true
						rows = append(rows, row{
							id:    id,
							loc:   u.String(),
							title: linkText,
						})
					} else if nextURL == "" && isRCMNextLink(attrs, linkText, u) {
						nextURL = u.String()
					}
				}
			}
		case "link":
			if nextURL == "" && strings.EqualFold(strings.TrimSpace(attrs["rel"]), "next") {
				href := strings.TrimSpace(html.UnescapeString(attrs["href"]))
				if u := resolveSameHost(href, baseURL, host); u != nil {
					nextURL = u.String()
				}
			}
		}
		i = end
	}

	if len(rows) == 0 && firstPage {
		lower := strings.ToLower(doc)
		hasMarker := false
		for _, m := range rcmEmptyMarkers {
			if strings.Contains(lower, m) {
				hasMarker = true
				break
			}
		}
		if !hasMarker {
			return nil, "", fmt.Errorf("%w: hosted RCM listing page on %s has no job links or RCM markers", ErrShape, host)
		}
	}
	return rows, nextURL, nil
}

func resolveSameHost(raw string, base *url.URL, host string) *url.URL {
	if len(raw) > maxLocLen {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	u = base.ResolveReference(u)
	if u.Scheme != "https" || !strings.EqualFold(u.Hostname(), host) || u.User != nil || u.Port() != "" {
		return nil
	}
	u.Fragment, u.RawFragment = "", ""
	if strings.HasPrefix(strings.ToLower(u.EscapedPath()), "/services/") {
		return nil
	}
	return u
}

func extractRCMJobID(u *url.URL, company string) (string, bool) {
	q := u.Query()
	if c := queryGetFold(q, "company"); c != "" && !strings.EqualFold(c, company) {
		return "", false
	}
	id := strings.TrimSpace(queryGetFold(q, "career_job_req_id"))
	if id == "" {
		id = strings.TrimSpace(queryGetFold(q, "jobId"))
	}
	if id == "" || !rcmJobIDRE.MatchString(id) || !hasASCII(id, isASCIIDigit) {
		return "", false
	}
	return id, true
}

func isRCMNextLink(attrs map[string]string, text string, u *url.URL) bool {
	if strings.EqualFold(strings.TrimSpace(attrs["rel"]), "next") {
		return true
	}
	cls := strings.ToLower(attrs["class"])
	if strings.Contains(cls, "next") && (u.Query().Has("startRow") || u.Query().Has("page") || u.Query().Has("jobOffset")) {
		return true
	}
	lt := strings.ToLower(strings.TrimSpace(text))
	if (lt == "next" || lt == "next page") && (u.Query().Has("startRow") || u.Query().Has("page") || u.Query().Has("jobOffset")) {
		return true
	}
	return false
}

func queryGetFold(q url.Values, key string) string {
	if v := q.Get(key); v != "" {
		return v
	}
	for k, vs := range q {
		if strings.EqualFold(k, key) && len(vs) > 0 && vs[0] != "" {
			return vs[0]
		}
	}
	return ""
}

// parseDetail parses a CSB or RCM job detail HTML page. It tries JSON-LD
// JobPosting blocks first (internal/sources/jsonld), then falls back to
// labelled HTML fields and URL slug metadata when JSON-LD is absent.
func parseDetail(pageHTML string, b sources.Board, r row, key posting.Key, seen time.Time, isRCM bool) (posting.Posting, error) {
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	if jps := jsonld.Extract(pageHTML); len(jps) > 0 {
		return fromJSONLD(jps[0], b, r, key, seen)
	}
	return fromHTMLDetail(pageHTML, b, r, key, seen, isRCM)
}

func fromJSONLD(jp jsonld.JobPosting, b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	title := line(jp.Title)
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty title in JobPosting JSON-LD", ErrShape))
	}
	var posted time.Time
	if rawDate := strings.TrimSpace(jp.DatePosted); rawDate != "" {
		t, err := jsonld.ParseDate(rawDate)
		if err != nil {
			return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: %v", ErrShape, err))
		}
		posted = t
	}
	loc := jsonld.Locations(jp.Locations, maxPlaces)
	remote := jp.IsRemote()
	if !remote && strings.EqualFold(loc, "remote") {
		remote = true
		loc = ""
	}
	flags := make([]string, 0, len(jp.EmploymentType)+1)
	for _, e := range jp.EmploymentType {
		flags = append(flags, srcutil.EmploymentType(e))
	}
	if remote {
		flags = append(flags, "remote")
	}
	lead, room := srcutil.Lead(jsonld.PayLine(jp.BaseSalary), srcutil.RoleLine(flags...))
	return posting.Posting{
		Key:         key,
		ATS:         posting.SuccessFactors,
		Company:     boardCompany(b, jp.HiringOrganization),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		URL:         r.loc,
		PostedAt:    posted,
		Description: lead + htmltext.Text(jp.Description, room),
		SeenAt:      seen,
	}, nil
}

type htmlFields struct {
	title         string
	hasTitleField bool
	dateRaw       string
	reqID         string
	location      string
	description   string
	hasJobMarkup  bool
}

func fromHTMLDetail(pageHTML string, b sources.Board, r row, key posting.Key, seen time.Time, isRCM bool) (posting.Posting, error) {
	f := extractHTMLFields(pageHTML)

	// Require recognizable CSB/RCM job detail content; otherwise fail loudly
	// with ErrShape instead of emitting a partial/corrupt posting.
	if !f.hasJobMarkup && f.description == "" {
		return posting.Posting{}, fmt.Errorf("%w: page has no JobPosting JSON-LD or SAP SuccessFactors job fields", ErrShape)
	}

	title := line(f.title)
	if title == "" && f.hasTitleField {
		// An explicit CSB/RCM title element was present but empty.
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty title", ErrShape))
	}
	if title == "" {
		title = line(r.title)
	}
	if title == "" && r.slug != "" {
		title = slugText(r.slug)
	}
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty title", ErrShape))
	}

	var posted time.Time
	if rawDate := strings.TrimSpace(f.dateRaw); rawDate != "" {
		t, err := parseFlexibleDate(rawDate)
		if err != nil {
			return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: invalid posting date %q", ErrShape, rawDate))
		}
		posted = t
	}

	loc := line(f.location)
	if loc == "" && r.location != "" {
		loc = line(r.location)
	}
	if loc == "" && !isRCM && r.slug != "" {
		loc = slugLocationHint(r.slug, title)
	}
	remote := strings.Contains(strings.ToLower(loc), "remote")

	var leadLines []string
	if reqID := line(f.reqID); reqID != "" {
		leadLines = append(leadLines, "Requisition ID: "+reqID)
	}
	if remote {
		leadLines = append(leadLines, srcutil.RoleLine("remote"))
	}
	lead, room := srcutil.Lead(leadLines...)
	desc := htmltext.Text(f.description, room)
	if desc == "" && !f.hasJobMarkup {
		return posting.Posting{}, fmt.Errorf("%w: empty job description", ErrShape)
	}

	return posting.Posting{
		Key:         key,
		ATS:         posting.SuccessFactors,
		Company:     boardCompany(b, ""),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		URL:         r.loc,
		PostedAt:    posted,
		Description: lead + desc,
		SeenAt:      seen,
	}, nil
}

// extractHTMLFields extracts title, date, requisition id, location, and
// description from SAP SuccessFactors CSB and RCM HTML detail pages.
func extractHTMLFields(doc string) htmlFields {
	var f htmlFields

	// Pass 1: Scan tags for CSB data-careersite-propertyid, itemprop, and
	// standard CSB/RCM class attributes.
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := htmlscan.CommentEnd(doc, i+4)
			if !ok {
				break
			}
			i = next
			continue
		}
		if i+1 >= len(doc) || !htmlscan.IsLetter(doc[i+1]) {
			i++
			continue
		}
		name, k := htmlscan.TagName(doc, i+1)
		attrs, end, ok := htmlscan.ParseAttrs(doc, k, true)
		if !ok {
			break
		}
		if name == "script" || name == "style" || name == "textarea" {
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				break
			}
			i = end + closeAt
			continue
		}

		propID := strings.ToLower(strings.TrimSpace(attrs["data-careersite-propertyid"]))
		itemProp := strings.ToLower(strings.TrimSpace(attrs["itemprop"]))
		cls := strings.ToLower(attrs["class"])
		idAttr := strings.ToLower(strings.TrimSpace(attrs["id"]))

		isDesc := propID == "description" || itemProp == "description" ||
			hasClass(cls, "jobdescription") || hasClass(cls, "joqreqdescription") ||
			hasClass(cls, "job-description") || idAttr == "job-description"
		isTitle := propID == "title" || itemProp == "title" ||
			hasClass(cls, "jobtitle") || idAttr == "job-title"
		isDate := propID == "date" || itemProp == "dateposted" ||
			hasClass(cls, "jobdate") || idAttr == "job-date"
		isLoc := propID == "location" || itemProp == "joblocation" ||
			hasClass(cls, "jobgeolocation") || hasClass(cls, "joblocation") || idAttr == "job-location"
		isReq := itemProp == "identifier" || propID == "reqid" || propID == "requisitionid" ||
			hasClass(cls, "jobreqid") || idAttr == "job-req-id"

		if isDesc || isTitle || isDate || isLoc || isReq {
			f.hasJobMarkup = true
			inner, nextPos := readElementInner(doc, name, end, htmlscan.SelfClosed(doc, k, end))
			if name == "meta" {
				inner = attrs["content"]
			}
			switch {
			case isDesc && f.description == "":
				f.description = inner
			case isTitle && !f.hasTitleField:
				f.hasTitleField = true
				f.title = line(htmltext.Text(inner, srcutil.MaxTitle))
			case isDate && f.dateRaw == "":
				if dt := strings.TrimSpace(attrs["datetime"]); dt != "" {
					f.dateRaw = dt
				} else {
					f.dateRaw = line(htmltext.Text(inner, 128))
				}
			case isLoc && f.location == "":
				f.location = line(htmltext.Text(inner, srcutil.MaxTitle))
			case isReq && f.reqID == "":
				f.reqID = line(htmltext.Text(inner, 128))
			}
			i = nextPos
			continue
		}
		i = end
	}

	// Pass 2: Extract labelled HTML fields (e.g. Seagate CSB pages with
	// Requisition ID, Posting Date, Title, Location).
	applyLabel := func(rawLabel, rawVal string) {
		lbl := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(htmltext.Plain(rawLabel, 80), ":")))
		val := strings.TrimSpace(htmltext.Plain(rawVal, srcutil.MaxTitle))
		if lbl == "" || val == "" {
			return
		}
		switch lbl {
		case "title", "job title":
			f.hasJobMarkup = true
			if f.title == "" {
				f.title = val
			}
		case "date", "posting date", "posted date", "date posted":
			f.hasJobMarkup = true
			if f.dateRaw == "" {
				f.dateRaw = val
			}
		case "requisition id", "job requisition id", "req id", "job id", "requisition number":
			f.hasJobMarkup = true
			if f.reqID == "" {
				f.reqID = val
			}
		case "location", "locations", "primary location", "work location", "city":
			f.hasJobMarkup = true
			if f.location == "" {
				f.location = val
			}
		case "description", "job description":
			f.hasJobMarkup = true
			if f.description == "" {
				f.description = rawVal
			}
		}
	}

	for _, re := range []*regexp.Regexp{labelledDTRE, labelledTHRE, labelledTagRE, inlineLabelRE} {
		for _, m := range re.FindAllStringSubmatch(doc, 64) {
			applyLabel(m[1], m[2])
		}
	}

	// Pass 3: Fallback title from <h1> or og:title if job markup was found.
	if f.hasJobMarkup && f.title == "" && !f.hasTitleField {
		if m := titleTagRE.FindStringSubmatch(doc); m != nil {
			f.title = htmltext.Plain(m[1], srcutil.MaxTitle)
		}
	}
	if f.hasJobMarkup && f.title == "" && !f.hasTitleField {
		if m := ogTitleRE.FindStringSubmatch(doc); m != nil {
			f.title = htmltext.Plain(html.UnescapeString(m[1]), srcutil.MaxTitle)
		} else if m := ogTitle2RE.FindStringSubmatch(doc); m != nil {
			f.title = htmltext.Plain(html.UnescapeString(m[1]), srcutil.MaxTitle)
		}
	}

	return f
}

func hasClass(classAttr, want string) bool {
	for _, c := range strings.Fields(classAttr) {
		if c == want {
			return true
		}
	}
	return false
}

// readElementInner reads the inner HTML of an element whose opening tag ended
// at start, tracking nested tags of the same name so nested <div>/<span>
// containers (like CSB jobdescription blocks) are captured completely.
func readElementInner(doc, tag string, start int, selfClosed bool) (string, int) {
	if selfClosed || tag == "meta" || tag == "input" || tag == "br" || tag == "img" || tag == "hr" || tag == "link" {
		return "", start
	}
	depth := 1
	i := start
	for i < len(doc) {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			return doc[start:], len(doc)
		}
		pos := i + j
		if strings.HasPrefix(doc[pos:], "<!--") {
			next, ok := htmlscan.CommentEnd(doc, pos+4)
			if !ok {
				return doc[start:pos], len(doc)
			}
			i = next
			continue
		}
		if strings.HasPrefix(doc[pos:], "</") {
			endName := htmlscan.EndTagName(doc, pos+2)
			gt := strings.IndexByte(doc[pos+2:], '>')
			nextPos := len(doc)
			if gt >= 0 {
				nextPos = pos + 2 + gt + 1
			}
			if endName == tag {
				depth--
				if depth == 0 {
					return doc[start:pos], nextPos
				}
			}
			i = nextPos
			continue
		}
		if pos+1 < len(doc) && htmlscan.IsLetter(doc[pos+1]) {
			subName, k := htmlscan.TagName(doc, pos+1)
			_, end, ok := htmlscan.ParseAttrs(doc, k, false)
			if !ok {
				return doc[start:pos], len(doc)
			}
			if subName == tag && !htmlscan.SelfClosed(doc, k, end) {
				depth++
			}
			i = end
			continue
		}
		i = pos + 1
	}
	return doc[start:], len(doc)
}

var dateLayouts = []string{
	"Jan 2, 2006",
	"January 2, 2006",
	"2 Jan 2006",
	"2 January 2006",
	"01/02/2006",
	"1/2/2006",
	"2006/01/02",
}

func parseFlexibleDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := jsonld.ParseDate(s); err == nil {
		return t, nil
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized date %q", s)
}

// slugLocationHint extracts the leading city prefix from a CSB URL slug when
// the page has no location field (e.g. Seagate's /job/Fremont-Staff-Engineer/123/
// when the page title is "Staff Engineer" -> "Fremont").
func slugLocationHint(slug, title string) string {
	slugWords := strings.Fields(slugText(slug))
	titleWords := strings.Fields(line(title))
	if len(slugWords) <= len(titleWords) || len(titleWords) == 0 {
		return ""
	}
	// Check if slugWords ends with titleWords (case-insensitive).
	offset := len(slugWords) - len(titleWords)
	if offset <= 0 || offset > 4 {
		return ""
	}
	for i := 0; i < len(titleWords); i++ {
		if !strings.EqualFold(slugWords[offset+i], titleWords[i]) {
			return ""
		}
	}
	return line(strings.Join(slugWords[:offset], " "))
}
