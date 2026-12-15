// Package jsonld reads schema.org JobPosting blocks from a career site's job
// page: the <script type="application/ld+json"> blocks of the page, ordered
// JSON decoding with @graph and array traversal, and the common JobPosting
// fields shared by every JSON-LD source (page, iCIMS, JazzHR, Meta, and
// TalentBrew). What a block must say to be a given site's job (its url
// matching, expiry rules, or adapter-specific formatting) stays with that
// site's source.
//
// The page is untrusted: nothing in it is executed, the scan and traversal are
// bounded (MaxBlocks, MaxDepth, MaxParseDepth), and blocks that are not
// readable JobPostings are passed over.
package jsonld

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/htmlscan"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// MaxBlocks bounds the JSON-LD blocks read from one page.
	MaxBlocks = 20

	// MaxDepth bounds the recursive walk looking for JobPosting nodes inside a
	// parsed JSON-LD value (depth 0 is the root).
	MaxDepth = 6

	// MaxParseDepth bounds the JSON decoder's recursion. The walk cap is lower:
	// a chosen node's location tree sits inside the node, so parsing stops later.
	MaxParseDepth = 64
)

// Blocks returns the bodies of the <script type="application/ld+json"> blocks
// of a page, at most MaxBlocks of them, in document order. Callers that need to
// distinguish a complete scan with zero blocks from an early stop on truncated
// markup should call BlocksStatus.
func Blocks(doc string) []string {
	blocks, _ := BlocksStatus(doc)
	return blocks
}

// BlocksStatus scans doc in linear time using the shared HTML tokenizer and
// returns up to MaxBlocks <script type="application/ld+json"> bodies in
// document order. It skips HTML comments, respects single- and double-quoted
// attribute values (including quoted '>'), and ignores rawtext/rcdata bodies
// (<script>, <style>, <textarea>, <title>). When an unterminated comment, tag,
// quote, or rawtext element stops the scan early, truncated describes where
// scanning stopped; otherwise truncated is empty.
func BlocksStatus(doc string) (blocks []string, truncated string) {
	foreign := 0 // open <svg> and <math> elements around the scan point
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := htmlscan.CommentEnd(doc, i+4)
			if !ok {
				truncated = fmt.Sprintf("unterminated comment at byte %d", i)
				break
			}
			i = next
			continue
		}
		if i+1 >= len(doc) || !htmlscan.IsLetter(doc[i+1]) {
			if foreign > 0 && strings.HasPrefix(doc[i:], "</") {
				if n := htmlscan.EndTagName(doc, i+2); n == "svg" || n == "math" {
					foreign--
				}
			}
			i++
			continue
		}
		name, k := htmlscan.TagName(doc, i+1)
		attrs, end, ok := htmlscan.ParseAttrs(doc, k, name == "script")
		if !ok {
			truncated = fmt.Sprintf("unterminated <%s> tag at byte %d", name, i)
			break
		}
		switch name {
		case "svg", "math":
			if !htmlscan.SelfClosed(doc, k, end) {
				foreign++
			}
		case "script", "style", "textarea", "title":
			if foreign > 0 && htmlscan.SelfClosed(doc, k, end) {
				break
			}
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				truncated = fmt.Sprintf("<%s> at byte %d has no closing tag", name, i)
				return blocks, truncated
			}
			if name == "script" && len(blocks) < MaxBlocks &&
				strings.EqualFold(strings.TrimSpace(attrs["type"]), "application/ld+json") {
				blocks = append(blocks, doc[end:end+closeAt])
			}
			end += closeAt
		}
		i = end
	}
	return blocks, truncated
}

// StringList is a JSON string or an array of strings, as schema.org allows
// for @type and employmentType.
type StringList []string

func (l *StringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = StringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("not a string or an array of strings")
	}
	*l = StringList(many)
	return nil
}

// Place is a schema.org Place of a JobPosting's jobLocation.
type Place struct {
	// Name is the place's own name when no structured address was present.
	Name string `json:"name,omitempty"`
	// AddressText is set when the jobLocation entry itself or its address field
	// was written as a plain string rather than a PostalAddress object.
	AddressText string `json:"-"`
	Address     struct {
		Locality string `json:"addressLocality"`
		Region   string `json:"addressRegion"`
		Country  string `json:"addressCountry"`
	} `json:"address"`
}

// PlaceList is a single schema.org Place or an array of Places, as schema.org
// allows for jobLocation (JazzHR writes a single object, iCIMS an array).
type PlaceList []Place

func (l *PlaceList) UnmarshalJSON(b []byte) error {
	var many []Place
	if err := json.Unmarshal(b, &many); err == nil {
		*l = PlaceList(many)
		return nil
	}
	var one Place
	if err := json.Unmarshal(b, &one); err != nil {
		return errors.New("not a Place or an array of Places")
	}
	*l = PlaceList{one}
	return nil
}

func cleanPlace(s string) string {
	return htmltext.Plain(srcutil.Title(s), srcutil.MaxTitle)
}

// FormatPlace formats a single schema.org Place as a sanitized display string.
// Structured PostalAddress fields (Locality, Region, Country) are joined with
// ", " while deduplicating comma-separated segments case-insensitively. When
// structured address fields are empty, it falls back to AddressText and then
// Name.
func FormatPlace(pl Place) string {
	var parts []string
	have := map[string]bool{}
	for _, raw := range []string{pl.Address.Locality, pl.Address.Region, pl.Address.Country} {
		part := cleanPlace(raw)
		if part == "" || have[strings.ToLower(part)] {
			continue
		}
		parts = append(parts, part)
		for _, seg := range strings.Split(part, ",") {
			if seg = strings.TrimSpace(seg); seg != "" {
				have[strings.ToLower(seg)] = true
			}
		}
		have[strings.ToLower(part)] = true
	}
	if len(parts) > 0 {
		return htmltext.Plain(strings.Join(parts, ", "), srcutil.MaxTitle)
	}
	if s := cleanPlace(pl.AddressText); s != "" {
		return s
	}
	return cleanPlace(pl.Name)
}

// Locations formats up to maxPlaces unique non-empty places using FormatPlace,
// deduplicated case-insensitively in first-seen order and joined with "; ".
func Locations(places []Place, maxPlaces int) string {
	if maxPlaces <= 0 {
		return ""
	}
	var out []string
	seen := map[string]bool{}
	for _, pl := range places {
		loc := FormatPlace(pl)
		if loc == "" {
			continue
		}
		key := strings.ToLower(loc)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, loc)
		if len(out) >= maxPlaces {
			break
		}
	}
	return strings.Join(out, "; ")
}

// ControlToSpace replaces the raw control characters (U+0000 to U+001F) of a
// JSON-LD block with spaces. Citi's pages write a raw tab inside the
// description string ("<p>●\tDesign and configure API proxies…", job
// 102455422752, 2026-10-28), which is not JSON, so the block was passed over and
// the board failed every run. Outside strings these characters are whitespace
// or invalid, and inside them the text is HTML, where a space reads the same.
func ControlToSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 {
			return ' '
		}
		return r
	}, s)
}

// sanitizeControlInStrings replaces raw control bytes (U+0000..U+001F) inside
// JSON string literals with spaces while leaving bytes outside strings
// untouched so invalid leading bytes (such as NUL) are still rejected.
func sanitizeControlInStrings(s string) string {
	hasCtrl := false
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 {
			hasCtrl = true
			break
		}
	}
	if !hasCtrl {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inStr := false
	esc := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				b.WriteByte(c)
				continue
			}
			switch {
			case c == '\\':
				esc = true
				b.WriteByte(c)
			case c == '"':
				inStr = false
				b.WriteByte(c)
			case c < 0x20:
				b.WriteByte(' ')
			default:
				b.WriteByte(c)
			}
			continue
		}
		if c == '"' {
			inStr = true
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Decode decodes one block into v after ControlToSpace.
func Decode(block string, v any) error {
	return json.Unmarshal([]byte(ControlToSpace(strings.TrimSpace(block))), v)
}

// schemaPrefixes are the forms a schema.org type is written in besides its
// bare name: "https://schema.org/JobPosting", "schema:JobPosting" and so on.
var schemaPrefixes = []string{
	"https://schema.org/",
	"http://schema.org/",
	"https://www.schema.org/",
	"http://www.schema.org/",
	"schema:",
}

// HasType reports whether a JSON-LD @type value (string or array of strings)
// names typ, ignoring common schema.org IRI/CURIE prefixes and ASCII case.
func HasType(v any, typ string) bool {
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
			if HasType(e, typ) {
				return true
			}
		}
	case []string:
		for _, e := range t {
			if HasType(e, typ) {
				return true
			}
		}
	case StringList:
		for _, e := range t {
			if HasType(e, typ) {
				return true
			}
		}
	}
	return false
}

// IsJobPosting reports whether an @type names JobPosting.
func IsJobPosting(t StringList) bool {
	return HasType(t, "JobPosting")
}

// JobPosting is the canonical parsed representation of a schema.org JobPosting
// node collected from JSON-LD or microdata. Common fields are normalized across
// Schema.org shapes while Raw preserves the full decoded object for
// adapter-specific keys.
type JobPosting struct {
	Title              string
	Description        string
	DatePosted         string
	ValidThrough       string
	HiringOrganization string
	Locations          []Place
	JobLocationType    []string
	EmploymentType     []string
	BaseSalary         json.RawMessage
	URL                []string
	SameAs             []string
	Raw                map[string]any
}

// IsRemote reports whether JobLocationType contains "TELECOMMUTE"
// (case-insensitive).
func (jp JobPosting) IsRemote() bool {
	for _, t := range jp.JobLocationType {
		if strings.EqualFold(strings.TrimSpace(t), "TELECOMMUTE") {
			return true
		}
	}
	return false
}

// String returns the string value of an adapter-specific key in Raw, or "".
func (jp JobPosting) String(key string) string {
	if jp.Raw == nil {
		return ""
	}
	s, _ := jp.Raw[key].(string)
	return s
}

// Refs returns the non-empty URL and SameAs strings on the posting.
func (jp JobPosting) Refs() []string {
	if len(jp.URL) == 0 && len(jp.SameAs) == 0 {
		return nil
	}
	out := make([]string, 0, len(jp.URL)+len(jp.SameAs))
	out = append(out, jp.URL...)
	out = append(out, jp.SameAs...)
	return out
}

// Extract scans doc for <script type="application/ld+json"> blocks and returns
// every JobPosting node found in document order.
func Extract(doc string) []JobPosting {
	return ExtractBlocks(Blocks(doc))
}

// ExtractBlocks parses each JSON-LD block in order and returns every
// JobPosting node found up to MaxDepth, in document order. Blocks that are
// invalid JSON or exceed MaxParseDepth are skipped.
func ExtractBlocks(blocks []string) []JobPosting {
	var nodes []map[string]any
	for _, raw := range blocks {
		v, err := unmarshalOrdered(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		collectJobPostings(v, 0, &nodes)
	}
	if len(nodes) == 0 {
		return nil
	}
	out := make([]JobPosting, len(nodes))
	for i, n := range nodes {
		out[i] = FromMap(n)
	}
	return out
}

// FromMap builds a canonical JobPosting from a plain decoded JSON object map.
func FromMap(m map[string]any) JobPosting {
	jp := JobPosting{
		Title:              strVal(m["title"]),
		DatePosted:         strVal(m["datePosted"]),
		ValidThrough:       strVal(m["validThrough"]),
		HiringOrganization: NameOf(m["hiringOrganization"]),
		Locations:          parsePlaces(m["jobLocation"]),
		JobLocationType:    StringListOf(m["jobLocationType"]),
		EmploymentType:     StringListOf(m["employmentType"]),
		URL:                appendStringRefs(nil, m["url"]),
		SameAs:             appendStringRefs(nil, m["sameAs"]),
		Raw:                m,
	}
	if s, ok := m["description"].(string); ok {
		jp.Description = s
	}
	if bs := m["baseSalary"]; bs != nil {
		if raw, err := json.Marshal(bs); err == nil {
			jp.BaseSalary = raw
		}
	}
	return jp
}

// NameOf reads a string or an object's name (Organization, Country, etc.).
func NameOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	if m, ok := v.(map[string]any); ok {
		return strVal(m["name"])
	}
	return ""
}

// StringListOf reads a JSON string or array of strings into a slice.
func StringListOf(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string(nil), t...)
	}
	return nil
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func appendStringRefs(out []string, v any) []string {
	switch t := v.(type) {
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
	case []string:
		for _, s := range t {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func parsePlaces(v any) []Place {
	var rawPlaces []any
	switch t := v.(type) {
	case []any:
		rawPlaces = t
	case nil:
		return nil
	default:
		rawPlaces = []any{t}
	}
	out := make([]Place, 0, len(rawPlaces))
	for _, p := range rawPlaces {
		if s, ok := p.(string); ok {
			out = append(out, Place{AddressText: strings.TrimSpace(s)})
			continue
		}
		m, ok := p.(map[string]any)
		if !ok {
			out = append(out, Place{})
			continue
		}
		var pl Place
		if addr, ok := m["address"].(map[string]any); ok {
			pl.Address.Locality = NameOf(addr["addressLocality"])
			pl.Address.Region = NameOf(addr["addressRegion"])
			pl.Address.Country = NameOf(addr["addressCountry"])
			if pl.Address.Locality == "" && pl.Address.Region == "" && pl.Address.Country == "" {
				pl.Name = strVal(m["name"])
			}
		} else if s := strVal(m["address"]); s != "" {
			pl.AddressText = s
		} else {
			loc := NameOf(m["addressLocality"])
			reg := NameOf(m["addressRegion"])
			cty := NameOf(m["addressCountry"])
			if loc != "" || reg != "" || cty != "" {
				pl.Address.Locality = loc
				pl.Address.Region = reg
				pl.Address.Country = cty
			} else {
				pl.Name = strVal(m["name"])
			}
		}
		out = append(out, pl)
	}
	return out
}

// ordMap is a JSON object whose keys stay in document order. encoding/json's
// map[string]any does not.
type ordMap struct {
	keys []string
	vals map[string]any
}

func unmarshalOrdered(raw string) (any, error) {
	if raw == "" {
		return nil, errors.New("jsonld: empty")
	}
	raw = sanitizeControlInStrings(raw)
	dec := json.NewDecoder(strings.NewReader(raw))
	v, err := parseJSONValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return nil, errors.New("jsonld: trailing value")
		}
		return nil, err
	}
	return v, nil
}

func parseJSONValue(dec *json.Decoder, depth int) (any, error) {
	if depth > MaxParseDepth {
		return nil, errors.New("jsonld: nested too deep")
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
		return parseJSONObject(dec, depth)
	case '[':
		return parseJSONArray(dec, depth)
	default:
		return nil, errors.New("jsonld: bad delimiter")
	}
}

func parseJSONObject(dec *json.Decoder, depth int) (*ordMap, error) {
	m := &ordMap{vals: make(map[string]any)}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("jsonld: object key")
		}
		val, err := parseJSONValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		if _, exists := m.vals[key]; !exists {
			m.keys = append(m.keys, key)
		}
		m.vals[key] = val
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('}') {
		return nil, errors.New("jsonld: object end")
	}
	return m, nil
}

func parseJSONArray(dec *json.Decoder, depth int) ([]any, error) {
	var arr []any
	for dec.More() {
		val, err := parseJSONValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim(']') {
		return nil, errors.New("jsonld: array end")
	}
	return arr, nil
}

// collectJobPostings appends every JobPosting no deeper than MaxDepth, in
// document order. Arrays, @graph, mainEntity and other nested objects are
// walked; @context is not. Depth 0 is the root, and a node deeper than
// MaxDepth is unread.
func collectJobPostings(v any, depth int, out *[]map[string]any) {
	if depth > MaxDepth || out == nil {
		return
	}
	switch n := v.(type) {
	case []any:
		for _, e := range n {
			collectJobPostings(e, depth+1, out)
		}
	case *ordMap:
		if HasType(n.vals["@type"], "JobPosting") {
			*out = append(*out, n.plain())
		}
		for _, k := range n.keys {
			if k == "@context" {
				continue
			}
			switch n.vals[k].(type) {
			case *ordMap, []any:
				collectJobPostings(n.vals[k], depth+1, out)
			}
		}
	}
}

func (m *ordMap) plain() map[string]any {
	out := make(map[string]any, len(m.vals))
	for k, v := range m.vals {
		out[k] = plainJSON(v)
	}
	return out
}

func plainJSON(v any) any {
	switch t := v.(type) {
	case *ordMap:
		return t.plain()
	case []any:
		arr := make([]any, len(t))
		for i, e := range t {
			arr[i] = plainJSON(e)
		}
		return arr
	default:
		return v
	}
}

// ParseDateKind reads a schema.org date: a bare date ("2026-10-27", taken as
// midnight UTC), an RFC 3339 time ("2026-10-01T17:10:09-07:00"), or a zoneless
// ISO-8601 date-time ("2026-10-01T17:10:09", taken as UTC). dateOnly reports
// the bare-date form. An empty string returns the zero time and nil error.
func ParseDateKind(s string) (t time.Time, dateOnly bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, true, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), false, nil
	}
	if t, err := time.Parse("2006-01-02T15:04:05", s); err == nil {
		return t.UTC(), false, nil
	}
	return time.Time{}, false, fmt.Errorf("datePosted %q is neither a date nor an ISO-8601 time", s)
}

// ParseDate reads datePosted: a date ("2026-10-27", taken as midnight UTC),
// an RFC 3339 time ("2026-10-01T17:10:09-07:00"), or a zoneless ISO-8601
// date-time ("2026-10-01T17:10:09", taken as UTC); empty is the zero time.
func ParseDate(s string) (time.Time, error) {
	t, _, err := ParseDateKind(s)
	return t, err
}

// amount is a JSON number or a numeric string.
type amount struct {
	v  float64
	ok bool
}

func (a *amount) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	a.v, a.ok = v, true
	return nil
}

// PayLine is the pay line for a schema.org baseSalary (MonetaryAmount: a
// currency and a QuantitativeValue with minValue, maxValue or value and a
// unitText), or "" when there is none or it is not well formed. Every
// TalentBrew page sampled carried the empty template (currency "", no amount,
// unitText ""), and Meta's pages carry no baseSalary, so a range was never seen
// in it live: the amount fields are schema.org's, read as unverified here.
// srcutil.PayLine refuses a currency that is not three letters, a non-positive
// amount and a bottom above the top.
func PayLine(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s struct {
		Currency string `json:"currency"`
		Value    struct {
			Min      amount `json:"minValue"`
			Max      amount `json:"maxValue"`
			Value    amount `json:"value"`
			UnitText string `json:"unitText"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	v := s.Value
	// srcutil.PayLine reads a bad bottom as a missing one and keeps the top;
	// here an amount that is given and unusable makes the whole range unwell
	// formed.
	for _, a := range []amount{v.Min, v.Max, v.Value} {
		if a.ok && (a.v <= 0 || math.IsInf(a.v, 0) || math.IsNaN(a.v)) {
			return ""
		}
	}
	var lo, hi *float64
	pick := func(a amount) *float64 {
		if a.ok {
			return &a.v
		}
		return nil
	}
	if v.Min.ok || v.Max.ok {
		lo, hi = pick(v.Min), pick(v.Max)
	} else {
		lo = pick(v.Value)
	}
	return srcutil.PayLine(s.Currency, lo, hi, v.UnitText)
}
