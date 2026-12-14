package page

import (
	"fmt"
	"html"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
)

// Declarative extraction preset names for page boards.
const (
	PresetSuccessFactors = "successfactors"
	PresetTaleo          = "taleo"
	PresetJSONLD         = "jsonld"
)

// PresetNames lists every supported page-board preset name.
var PresetNames = []string{
	PresetSuccessFactors,
	PresetTaleo,
	PresetJSONLD,
}

type presetSpec struct {
	extract      *sources.PageExtract
	waitSelector string
	nextPattern  string
}

var presets = map[string]presetSpec{
	PresetSuccessFactors: {
		extract: &sources.PageExtract{
			Title:       `h1[itemprop="title"], span[itemprop="title"], .jobTitle h1, h1.jobTitle, #job-title`,
			Location:    `.jobGeoLocation, span[itemprop="jobLocation"], .jobLocation, [data-careersite-propertyid="location"]`,
			Description: `span[itemprop="description"], .jobdescription, #job-description, [data-careersite-propertyid="description"]`,
			Company:     `[itemprop="hiringOrganization"], [data-careersite-propertyid="company"]`,
		},
		waitSelector: `span[itemprop="title"], h1[itemprop="title"], .jobdescription, #job-description`,
		nextPattern:  `[?&]startrow=[0-9]+`,
	},
	PresetTaleo: {
		extract: &sources.PageExtract{
			Title:       `[id="requisitionDescriptionInterface.reqTitleLinkAction.row1"], .titlepage, h1.jobTitle, .oracletaleocwsv2-head-title, #taleoContent h1`,
			Location:    `[id="requisitionDescriptionInterface.ID1700.row1"], .job-location, .location, [data-taleo-location], .oracletaleocwsv2-accordion-head-info`,
			Description: `[id="requisitionDescriptionInterface.ID1467.row1"], .editablesection, .oracletaleocwsv2-accordion-block, #taleoContent`,
			Company:     `[data-taleo-company], .companyname`,
		},
		waitSelector: `#taleoContent, .editablesection, .oracletaleocwsv2-head-title, .titlepage`,
		nextPattern:  `[?&](?:page|p|pageNo)=[0-9]+`,
	},
	PresetJSONLD: {
		waitSelector: `script[type="application/ld+json"], main, h1`,
	},
}

// ValidPreset reports whether name is a recognized page-board preset.
func ValidPreset(name string) bool {
	_, ok := presets[name]
	return ok
}

// PresetExtract returns a copy of the PageExtract selectors for a named preset,
// or nil when the preset relies on structured data or is unknown.
func PresetExtract(name string) *sources.PageExtract {
	spec, ok := presets[name]
	if !ok || spec.extract == nil {
		return nil
	}
	cp := *spec.extract
	return &cp
}

// resolveBoardPreset combines the board's optional preset with explicit board
// overrides. Operator-specified Extract fields, WaitSelector, and NextPattern
// always take precedence over preset defaults.
func resolveBoardPreset(b sources.Board) (ext *sources.PageExtract, waitSelector, nextPattern string, err error) {
	waitSelector = strings.TrimSpace(b.WaitSelector)
	nextPattern = b.NextPattern
	if b.Extract != nil {
		cp := *b.Extract
		ext = &cp
	}
	if b.Preset == "" {
		return ext, waitSelector, nextPattern, nil
	}
	spec, ok := presets[b.Preset]
	if !ok {
		return nil, "", "", fmt.Errorf("page: board preset %q is not one of %s", b.Preset, strings.Join(PresetNames, ", "))
	}
	if spec.extract != nil {
		merged := *spec.extract
		if ext != nil {
			if strings.TrimSpace(ext.Title) != "" {
				merged.Title = ext.Title
			}
			if strings.TrimSpace(ext.Description) != "" {
				merged.Description = ext.Description
			}
			if strings.TrimSpace(ext.Location) != "" {
				merged.Location = ext.Location
			}
			if strings.TrimSpace(ext.Company) != "" {
				merged.Company = ext.Company
			}
		}
		ext = &merged
	}
	if waitSelector == "" {
		waitSelector = spec.waitSelector
	}
	if nextPattern == "" && b.SitemapURL == "" {
		nextPattern = spec.nextPattern
	}
	return ext, waitSelector, nextPattern, nil
}

// extractHTMLFields extracts text for any selector in ext not already present
// in existing, scanning doc in pure Go. It is a fail-soft fallback when
// Lightpanda's extract tool did not populate a field (or in fake-browser tests
// using recorded HTML fixtures).
func extractHTMLFields(doc string, ext *sources.PageExtract, existing map[string]string) map[string]string {
	if ext == nil || doc == "" {
		return existing
	}
	fields := []struct {
		key string
		sel string
	}{
		{"title", ext.Title},
		{"description", ext.Description},
		{"location", ext.Location},
		{"company", ext.Company},
	}
	var out map[string]string
	for _, f := range fields {
		if strings.TrimSpace(f.sel) == "" {
			continue
		}
		if existing != nil && strings.TrimSpace(existing[f.key]) != "" {
			continue
		}
		val := extractBySelectorList(doc, f.sel)
		if val == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(existing)+4)
			for k, v := range existing {
				out[k] = v
			}
		}
		out[f.key] = val
	}
	if out == nil {
		return existing
	}
	return out
}

// simpleSelector matches one HTML element by optional tag, id, classes, and
// attribute presence/equality checks.
type simpleSelector struct {
	tag     string
	id      string
	classes []string
	attrs   []attrMatch
}

type attrMatch struct {
	name   string
	hasVal bool
	val    string
}

// extractBySelectorList evaluates a comma-separated CSS selector list against
// doc and returns the inner HTML of the first matching element (trying
// selectors in order so higher-priority selectors win).
func extractBySelectorList(doc, selectorList string) string {
	parts := splitSelectorList(selectorList)
	for _, raw := range parts {
		chain := parseDescendantChain(raw)
		if len(chain) == 0 {
			continue
		}
		if inner, ok := matchChainInHTML(doc, chain); ok {
			return inner
		}
	}
	return ""
}

func splitSelectorList(s string) []string {
	var out []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ',' {
			if part := strings.TrimSpace(s[start:i]); part != "" {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	if part := strings.TrimSpace(s[start:]); part != "" {
		out = append(out, part)
	}
	return out
}

func parseDescendantChain(sel string) []simpleSelector {
	var tokens []string
	var quote byte
	inBracket := false
	start := -1
	for i := 0; i < len(sel); i++ {
		c := sel[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			if start < 0 {
				start = i
			}
			continue
		}
		if c == '[' {
			inBracket = true
			if start < 0 {
				start = i
			}
			continue
		}
		if c == ']' {
			inBracket = false
			continue
		}
		if !inBracket && (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '>') {
			if start >= 0 {
				tokens = append(tokens, sel[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		tokens = append(tokens, sel[start:])
	}
	if len(tokens) == 0 {
		return nil
	}
	chain := make([]simpleSelector, 0, len(tokens))
	for _, tok := range tokens {
		ss, ok := parseSimpleSelector(tok)
		if !ok {
			return nil
		}
		chain = append(chain, ss)
	}
	return chain
}

func parseSimpleSelector(tok string) (simpleSelector, bool) {
	var ss simpleSelector
	i := 0
	for i < len(tok) {
		switch tok[i] {
		case '#':
			i++
			val, next := readIdent(tok, i)
			if val == "" {
				return simpleSelector{}, false
			}
			ss.id = val
			i = next
		case '.':
			i++
			val, next := readIdent(tok, i)
			if val == "" {
				return simpleSelector{}, false
			}
			ss.classes = append(ss.classes, val)
			i = next
		case '[':
			i++
			closeIdx := findBracketClose(tok, i)
			if closeIdx < 0 {
				return simpleSelector{}, false
			}
			inside := strings.TrimSpace(tok[i:closeIdx])
			if inside == "" {
				return simpleSelector{}, false
			}
			if eq := strings.IndexByte(inside, '='); eq >= 0 {
				name := htmltext.LowerASCII(strings.TrimSpace(inside[:eq]))
				val := strings.TrimSpace(inside[eq+1:])
				if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
					val = val[1 : len(val)-1]
				}
				if name == "" {
					return simpleSelector{}, false
				}
				ss.attrs = append(ss.attrs, attrMatch{name: name, hasVal: true, val: val})
			} else {
				ss.attrs = append(ss.attrs, attrMatch{name: htmltext.LowerASCII(inside)})
			}
			i = closeIdx + 1
		default:
			if ss.tag != "" {
				return simpleSelector{}, false
			}
			val, next := readIdent(tok, i)
			if val == "" {
				return simpleSelector{}, false
			}
			ss.tag = htmltext.LowerASCII(val)
			i = next
		}
	}
	if ss.tag == "" && ss.id == "" && len(ss.classes) == 0 && len(ss.attrs) == 0 {
		return simpleSelector{}, false
	}
	return ss, true
}

func readIdent(s string, i int) (string, int) {
	var b strings.Builder
	for i < len(s) {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		if c == '#' || c == '.' || c == '[' || c == ']' || c == ':' || c == ' ' || c == '\t' {
			break
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), i
}

func findBracketClose(s string, i int) int {
	var quote byte
	for ; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ']' {
			return i
		}
	}
	return -1
}

func (ss simpleSelector) matches(tag string, attrs map[string]string) bool {
	if ss.tag != "" && ss.tag != tag {
		return false
	}
	if ss.id != "" && html.UnescapeString(attrs["id"]) != ss.id {
		return false
	}
	if len(ss.classes) > 0 {
		cls := strings.Fields(html.UnescapeString(attrs["class"]))
		for _, want := range ss.classes {
			found := false
			for _, have := range cls {
				if have == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	for _, a := range ss.attrs {
		val, ok := attrs[a.name]
		if !ok {
			return false
		}
		if a.hasVal && html.UnescapeString(val) != a.val {
			return false
		}
	}
	return true
}

var voidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

type elemFrame struct {
	tag   string
	attrs map[string]string
}

// matchChainInHTML scans doc in a single linear pass and returns the inner
// HTML of the first element matching the descendant selector chain.
func matchChainInHTML(doc string, chain []simpleSelector) (string, bool) {
	var stack []elemFrame
	last := chain[len(chain)-1]
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := commentEnd(doc, i+4)
			if !ok {
				break
			}
			i = next
			continue
		}
		if strings.HasPrefix(doc[i:], "</") {
			name := endTagName(doc, i+2)
			for idx := len(stack) - 1; idx >= 0; idx-- {
				if stack[idx].tag == name {
					stack = stack[:idx]
					break
				}
			}
			gt := strings.IndexByte(doc[i:], '>')
			if gt < 0 {
				break
			}
			i += gt + 1
			continue
		}
		if i+1 >= len(doc) || !isLetter(doc[i+1]) {
			i++
			continue
		}
		k := i + 1
		for k < len(doc) && isNameByte(doc[k]) {
			k++
		}
		name := htmltext.LowerASCII(doc[i+1 : k])
		attrs, end, ok := parseAttrs(doc, k, true)
		if !ok {
			break
		}
		if name == "script" || name == "style" || name == "textarea" || name == "title" {
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				break
			}
			gt := strings.IndexByte(doc[end+closeAt:], '>')
			if gt < 0 {
				break
			}
			i = end + closeAt + gt + 1
			continue
		}
		if last.matches(name, attrs) && ancestorsMatch(stack, chain[:len(chain)-1]) {
			if selfClosed(doc, k, end) || voidElements[name] {
				if content := strings.TrimSpace(html.UnescapeString(attrs["content"])); content != "" {
					return content, true
				}
				i = end
				continue
			}
			inner := extractElementInnerHTML(doc, name, end)
			if strings.TrimSpace(inner) != "" {
				return inner, true
			}
		}
		if !selfClosed(doc, k, end) && !voidElements[name] {
			stack = append(stack, elemFrame{tag: name, attrs: attrs})
		}
		i = end
	}
	return "", false
}

func ancestorsMatch(stack []elemFrame, prefix []simpleSelector) bool {
	if len(prefix) == 0 {
		return true
	}
	pi := len(prefix) - 1
	for si := len(stack) - 1; si >= 0 && pi >= 0; si-- {
		if prefix[pi].matches(stack[si].tag, stack[si].attrs) {
			pi--
		}
	}
	return pi < 0
}

// extractElementInnerHTML returns doc[start:end] up to the matching closing
// </tag>, tracking nested <tag> elements and skipping comments/scripts.
func extractElementInnerHTML(doc, tag string, start int) string {
	depth := 1
	for i := start; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			return doc[start:]
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := commentEnd(doc, i+4)
			if !ok {
				return doc[start:i]
			}
			i = next
			continue
		}
		if strings.HasPrefix(doc[i:], "</") {
			name := endTagName(doc, i+2)
			if name == tag {
				depth--
				if depth == 0 {
					return doc[start:i]
				}
			}
			gt := strings.IndexByte(doc[i:], '>')
			if gt < 0 {
				return doc[start:i]
			}
			i += gt + 1
			continue
		}
		if i+1 >= len(doc) || !isLetter(doc[i+1]) {
			i++
			continue
		}
		k := i + 1
		for k < len(doc) && isNameByte(doc[k]) {
			k++
		}
		name := htmltext.LowerASCII(doc[i+1 : k])
		_, end, ok := parseAttrs(doc, k, false)
		if !ok {
			return doc[start:i]
		}
		if name == "script" || name == "style" || name == "textarea" || name == "title" {
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				return doc[start:i]
			}
			gt := strings.IndexByte(doc[end+closeAt:], '>')
			if gt < 0 {
				return doc[start:i]
			}
			i = end + closeAt + gt + 1
			continue
		}
		if name == tag && !selfClosed(doc, k, end) && !voidElements[name] {
			depth++
		}
		i = end
	}
	return doc[start:]
}
