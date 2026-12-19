package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/cover"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/track"
)

const (
	diagnosticCaptureVersion   = 1
	maxDiagnosticStdinBytes    = 4 * 1024 * 1024
	maxDiagnosticHTMLBytes     = 2 * 1024 * 1024
	maxDiagnosticInventoryRows = 80
	maxDiagnosticTraceBytes    = 64 * 1024
	maxDiagnosticBankWords     = 4000
	maxDiagnosticHostRunes     = 253
	maxDiagnosticPortalRunes   = 32
)

// diagnosticCaptureInput is the bounded JSON payload read from stdin by
// `vani support bundle --diagnostic-stdin`. BankIdentifyingWords are used
// strictly in memory for redaction screening and are never persisted or logged.
type diagnosticCaptureInput struct {
	Version              int                  `json:"version"`
	Portal               string               `json:"portal"`
	Host                 string               `json:"host"`
	CapturedAt           string               `json:"captured_at,omitempty"`
	HTML                 string               `json:"html"`
	Inventory            []diagnosticFieldRow `json:"inventory"`
	Trace                json.RawMessage      `json:"trace,omitempty"`
	BankIdentifyingWords []string             `json:"bank_identifying_words,omitempty"`
}

// diagnosticFieldRow is one redacted field entry in field-inventory.json.
type diagnosticFieldRow struct {
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Cls          string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automationId"`
	Autocomplete string `json:"autocomplete"`
	Required     bool   `json:"required"`
	Options      int    `json:"options"`
}

type diagnosticInventoryFile struct {
	Version    int                  `json:"version"`
	CapturedAt string               `json:"captured_at"`
	Portal     string               `json:"portal"`
	Host       string               `json:"host"`
	Fields     []diagnosticFieldRow `json:"fields"`
}

type diagnosticTraceFile struct {
	Version    int             `json:"version"`
	CapturedAt string          `json:"captured_at"`
	Portal     string          `json:"portal"`
	Host       string          `json:"host"`
	Trace      json.RawMessage `json:"trace"`
}

type diagnosticManifestEntry struct {
	Portal         string `json:"portal"`
	File           string `json:"file"`
	Host           string `json:"host"`
	CapturedAt     string `json:"capturedAt"`
	SanitizedBy    string `json:"sanitizedBy"`
	SourceKind     string `json:"sourceKind"`
	DOMFingerprint string `json:"domFingerprint"`
}

type diagnosticManifest struct {
	Version  int                       `json:"version"`
	Fixtures []diagnosticManifestEntry `json:"fixtures"`
}

type supportDiagnosticSection struct {
	Version        int    `json:"version"`
	Portal         string `json:"portal"`
	Host           string `json:"host"`
	CapturedAt     string `json:"captured_at"`
	DOMFingerprint string `json:"dom_fingerprint"`
	FixtureFile    string `json:"fixture_file"`
	InventoryFile  string `json:"inventory_file"`
	TraceFile      string `json:"trace_file"`
	ManifestFile   string `json:"manifest_file"`
	InventoryCount int    `json:"inventory_count"`
	HasTrace       bool   `json:"has_trace"`
	JarvisScreened bool   `json:"jarvis_screened"`
	BankWordsCount int    `json:"bank_words_count"`
}

type diagViolation struct {
	Kind   string
	Detail string
}

type diagSanitizeStats struct {
	ScriptsRemoved       int
	EventHandlersRemoved int
	RemoteURLsStripped   int
	CSRFTokensRemoved    int
	ValuesCleared        int
	StateBlocksRemoved   int
	ButtonTextCleared    int
}

type htmlAttr struct {
	name     string
	value    string
	hasValue bool
	start    int
	end      int
}

var (
	diagPortalRe = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	diagHostRe   = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)

	diagCSRFNameRe = regexp.MustCompile(`(?i)(?:^|[_.\-\[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|__viewstate|__eventvalidation|viewstate|samlrequest|relaystate|g-recaptcha-response|h-captcha-response|cf-turnstile-response|captcha|turnstile|nonce|signature|session_?id|jsessionid|phpsessid|li_at|jwt|bearer|auth_?token|access_?token|id_?token)(?:$|[_.\-\]])`)
	diagPersonalRe = regexp.MustCompile(`(?i)(?:first|last|full|given|family|email|mail|phone|tel|mobile|cell|address|street|city|zip|postal|ssn|social|linkedin|github|portfolio|website|name)`)

	diagStateContainerIDRe   = regexp.MustCompile(`(?i)^(?:__NEXT_DATA__|__NUXT_DATA__|__INITIAL_STATE__|__APOLLO_STATE__|__PRELOADED_STATE__|initial-state|app-state|user-profile-state)$`)
	diagStateContainerAttrRe = regexp.MustCompile(`(?i)^data-(?:initial-state|apollo-state|preloaded-state|hydration|user-profile|session-state)$`)
	diagStateAttrNameRe      = regexp.MustCompile(`(?i)^data-(?:react-props|props|initial-state|state|hydration|apollo-state|page|user|current-user|session|profile|candidate|applicant|auth|config|bootstrap|preloaded-state|nuxt|next)$`)
	diagSensitiveStateAttrRe = regexp.MustCompile(`(?i)^data-(?:user|current-user|session|profile|candidate|applicant|auth|initial-state|apollo-state|preloaded-state|hydration)$`)

	diagMetaNameRe    = regexp.MustCompile(`(?i)csrf|xsrf|token|nonce|session|auth|user|profile|candidate|applicant|cookie|api[-_]?key|sentry|datadog|segment|recaptcha|turnstile|hcaptcha`)
	diagMetaPropRe    = regexp.MustCompile(`(?i)csrf|xsrf|token|session|auth`)
	diagMetaEquivRe   = regexp.MustCompile(`(?i)^(?:refresh|set-cookie)$`)
	diagIframeTrackRe = regexp.MustCompile(`(?i)recaptcha|hcaptcha|turnstile|googletagmanager|doubleclick|analytics`)

	diagInlineHandlerRe   = regexp.MustCompile(`(?i)^on[a-z]+$`)
	diagCSRFAttrRe        = regexp.MustCompile(`(?i)^(?:nonce|data-csrf|data-csrf-token|data-token|integrity)$`)
	diagSelectionAriaRe   = regexp.MustCompile(`(?i)^aria-(?:checked|selected|pressed|activedescendant|valuetext|valuenow)$`)
	diagSessionCookieRe   = regexp.MustCompile(`(?i)\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}`)
	diagCSSImportRemoteRe = regexp.MustCompile(`(?i)@import\s+(?:url\()?\s*['"]?(?:https?:|//)[^'")\s;]+['"]?\s*\)?\s*;?`)
	diagCSSUrlRemoteRe    = regexp.MustCompile(`(?i)url\(\s*['"]?(?:https?:|//)[^'")]+['"]?\s*\)`)
	diagHTMLCommentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)

	diagSecretPatterns = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
		{"AWS access key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
		{"GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`)},
		{"API key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)},
		{"Stripe key", regexp.MustCompile(`\b(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}\b`)},
		{"Slack token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
		{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
		{"Bearer token", regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{20,}\b`)},
		{"Session cookie", diagSessionCookieRe},
		{"Set-Cookie header", regexp.MustCompile(`(?i)\bSet-Cookie\s*:\s*[^;\r\n]{8,}`)},
	}

	diagSSNRe        = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	diagCreditCardRe = regexp.MustCompile(`\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b`)
	diagEmailRe      = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	diagPhoneRe      = regexp.MustCompile(`(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}`)
	diagSynthetic555 = regexp.MustCompile(`555[-.\s]?01\d{2}`)
	diagExampleEmail = regexp.MustCompile(`@example\.(?:com|org|net)$`)
)

var diagChoiceInputTypes = map[string]bool{
	"radio":    true,
	"checkbox": true,
	"submit":   true,
	"button":   true,
	"reset":    true,
	"image":    true,
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

// findTagEnd returns the index of the closing '>' of an HTML tag starting at
// start (where s[start] == '<'), ignoring '>' inside single or double quotes.
func findTagEnd(s string, start int) int {
	n := len(s)
	var quote byte
	for i := start + 1; i < n; i++ {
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
		if c == '>' {
			return i
		}
	}
	return -1
}

// parseTagName returns the lower-cased tag name and whether it is a closing tag.
func parseTagName(tag string) (name string, closing bool) {
	if len(tag) < 2 || tag[0] != '<' {
		return "", false
	}
	i := 1
	if tag[i] == '/' {
		closing = true
		i++
	}
	start := i
	for i < len(tag) && !isHTMLSpace(tag[i]) && tag[i] != '/' && tag[i] != '>' {
		i++
	}
	return strings.ToLower(tag[start:i]), closing
}

// parseHTMLTagAttrs tokenizes a start tag's attributes quote-aware, matching
// extension/scripts/sanitize-fixture.ts parseTagAttrs.
func parseHTMLTagAttrs(tag string) []htmlAttr {
	var attrs []htmlAttr
	n := len(tag)
	i := 0
	if i < n && tag[i] == '<' {
		i++
		for i < n && !isHTMLSpace(tag[i]) && tag[i] != '/' && tag[i] != '>' {
			i++
		}
	}
	for i < n {
		for i < n && (isHTMLSpace(tag[i]) || tag[i] == '/') {
			i++
		}
		if i >= n || tag[i] == '>' {
			break
		}
		start := i
		i++
		for i < n && !isHTMLSpace(tag[i]) && tag[i] != '/' && tag[i] != '>' && tag[i] != '=' {
			i++
		}
		name := strings.ToLower(tag[start:i])
		j := i
		for j < n && isHTMLSpace(tag[j]) {
			j++
		}
		if j >= n || tag[j] != '=' {
			attrs = append(attrs, htmlAttr{name: name, start: start, end: i})
			continue
		}
		j++
		for j < n && isHTMLSpace(tag[j]) {
			j++
		}
		if j >= n {
			attrs = append(attrs, htmlAttr{name: name, hasValue: true, start: start, end: n})
			break
		}
		q := tag[j]
		if q == '"' || q == '\'' {
			closeIdx := strings.IndexByte(tag[j+1:], q)
			if closeIdx < 0 {
				attrs = append(attrs, htmlAttr{name: name, value: tag[j+1:], hasValue: true, start: start, end: n})
				i = n
			} else {
				valEnd := j + 1 + closeIdx
				attrs = append(attrs, htmlAttr{name: name, value: tag[j+1 : valEnd], hasValue: true, start: start, end: valEnd + 1})
				i = valEnd + 1
			}
		} else {
			k := j
			for k < n && !isHTMLSpace(tag[k]) && tag[k] != '>' {
				k++
			}
			attrs = append(attrs, htmlAttr{name: name, value: tag[j:k], hasValue: true, start: start, end: k})
			i = k
		}
	}
	return attrs
}

func findHTMLAttr(attrs []htmlAttr, name string) (htmlAttr, bool) {
	want := strings.ToLower(name)
	for _, a := range attrs {
		if a.name == want {
			return a, true
		}
	}
	return htmlAttr{}, false
}

func normalizeURIForSchemeCheck(rawVal string) string {
	decoded := html.UnescapeString(rawVal)
	var b strings.Builder
	b.Grow(len(decoded))
	for i := 0; i < len(decoded); i++ {
		if decoded[i] <= 0x20 {
			continue
		}
		b.WriteByte(decoded[i])
	}
	return strings.ToLower(b.String())
}

func isDangerousScriptURI(rawVal string) bool {
	norm := normalizeURIForSchemeCheck(rawVal)
	return strings.HasPrefix(norm, "javascript:") ||
		strings.HasPrefix(norm, "vbscript:") ||
		strings.HasPrefix(norm, "data:text/html")
}

func isRemoteAssetURL(rawVal string, allowEmbedded bool) bool {
	decoded := strings.TrimSpace(html.UnescapeString(rawVal))
	norm := normalizeURIForSchemeCheck(rawVal)
	if strings.HasPrefix(norm, "http:") || strings.HasPrefix(norm, "https:") || strings.HasPrefix(norm, "//") {
		return true
	}
	if allowEmbedded {
		lower := strings.ToLower(decoded)
		return strings.Contains(lower, "http://") || strings.Contains(lower, "https://")
	}
	return false
}

// removeElementBlock skips from the end of an opening tag through its matching
// closing tag (handling nested same-name tags), returning the index after the
// closing tag. If no closing tag exists, returns afterOpen.
func findMatchingCloseEnd(s, tagName string, afterOpen int) (closeStart, closeEnd int, found bool) {
	depth := 1
	i := afterOpen
	n := len(s)
	for i < n {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			return -1, -1, false
		}
		pos := i + lt
		if strings.HasPrefix(s[pos:], "<!--") {
			end := strings.Index(s[pos+4:], "-->")
			if end < 0 {
				return -1, -1, false
			}
			i = pos + 4 + end + 3
			continue
		}
		gt := findTagEnd(s, pos)
		if gt < 0 {
			return -1, -1, false
		}
		name, closing := parseTagName(s[pos : gt+1])
		if name == tagName {
			if closing {
				depth--
				if depth == 0 {
					return pos, gt + 1, true
				}
			} else if !strings.HasSuffix(strings.TrimSpace(s[pos:gt]), "/") {
				depth++
			}
		}
		i = gt + 1
	}
	return -1, -1, false
}

// rebuildTag rewrites a start tag's attributes according to sanitization rules.
func rewriteStartTag(tag, tagName string, stats *diagSanitizeStats) string {
	attrs := parseHTMLTagAttrs(tag)
	selfClose := strings.HasSuffix(strings.TrimSpace(tag[:len(tag)-1]), "/")
	inputType := "text"
	if tagName == "input" {
		if a, ok := findHTMLAttr(attrs, "type"); ok && strings.TrimSpace(a.value) != "" {
			inputType = strings.ToLower(strings.TrimSpace(a.value))
		}
	}

	var b strings.Builder
	b.Grow(len(tag))
	b.WriteByte('<')
	b.WriteString(tagName)

	for _, a := range attrs {
		// Strip inline event handlers.
		if diagInlineHandlerRe.MatchString(a.name) {
			stats.EventHandlersRemoved++
			continue
		}
		// Strip CSRF / nonce / integrity attributes.
		if diagCSRFAttrRe.MatchString(a.name) {
			stats.CSRFTokensRemoved++
			continue
		}
		// Strip SPA state data-* attributes.
		if diagStateAttrNameRe.MatchString(a.name) {
			stats.StateBlocksRemoved++
			continue
		}
		// Strip selection / choice ARIA states everywhere.
		if diagSelectionAriaRe.MatchString(a.name) {
			stats.ValuesCleared++
			continue
		}
		// Strip <option selected> and <input checked>.
		if tagName == "option" && a.name == "selected" {
			stats.ValuesCleared++
			continue
		}
		if tagName == "input" && a.name == "checked" {
			stats.ValuesCleared++
			continue
		}
		// Clear prefilled value on non-choice inputs.
		if tagName == "input" && a.name == "value" && !diagChoiceInputTypes[inputType] && inputType != "hidden" {
			if len(a.value) > 0 {
				stats.ValuesCleared++
			}
			b.WriteString(` value=""`)
			continue
		}
		// Neutralize href/action/formaction.
		if a.name == "href" || a.name == "action" || a.name == "formaction" {
			val := strings.TrimSpace(a.value)
			norm := normalizeURIForSchemeCheck(val)
			if isDangerousScriptURI(val) || isRemoteAssetURL(val, false) || strings.HasPrefix(norm, "mailto:") || strings.HasPrefix(norm, "tel:") {
				stats.RemoteURLsStripped++
				b.WriteByte(' ')
				b.WriteString(a.name)
				b.WriteString(`="#"`)
				continue
			}
		}
		// Strip remote/dangerous src/srcset/poster/data-src/data-href/data-url/data-endpoint/background.
		if a.name == "src" || a.name == "srcset" || a.name == "poster" || a.name == "data-src" ||
			a.name == "data-href" || a.name == "data-url" || a.name == "data-endpoint" || a.name == "background" {
			val := strings.TrimSpace(a.value)
			if isDangerousScriptURI(val) || isRemoteAssetURL(val, true) {
				stats.RemoteURLsStripped++
				continue
			}
		}
		// Strip remote CSS url(...) inside style attribute.
		if a.name == "style" && a.hasValue {
			cleaned := diagCSSUrlRemoteRe.ReplaceAllStringFunc(a.value, func(string) string {
				stats.RemoteURLsStripped++
				return "none"
			})
			cleaned = diagCSSImportRemoteRe.ReplaceAllStringFunc(cleaned, func(string) string {
				stats.RemoteURLsStripped++
				return ""
			})
			b.WriteString(` style="`)
			b.WriteString(escapeAttrVal(cleaned))
			b.WriteByte('"')
			continue
		}
		b.WriteByte(' ')
		b.WriteString(tag[a.start:a.end])
	}
	if selfClose {
		b.WriteString(" />")
	} else {
		b.WriteByte('>')
	}
	return b.String()
}

func escapeAttrVal(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "&", "&amp;"), `"`, "&quot;")
}

func isChoiceTextClearingElement(tagName string, attrs []htmlAttr) bool {
	if tagName == "button" {
		return true
	}
	if role, ok := findHTMLAttr(attrs, "role"); ok {
		r := strings.ToLower(strings.TrimSpace(role.value))
		if r == "button" || r == "combobox" {
			return true
		}
	}
	if autoID, ok := findHTMLAttr(attrs, "data-automation-id"); ok {
		if strings.EqualFold(strings.TrimSpace(autoID.value), "selectedItemList") {
			return true
		}
	}
	return false
}

// sanitizeDiagnosticHTML strips active content, remote URLs, CSRF/session tokens,
// SPA state blocks, prefilled values, selection/ARIA states, and interactive button
// or choice text labels from raw or pre-stripped HTML, and prepends a provenance
// header compatible with cmd/autofill-eval.
func sanitizeDiagnosticHTML(rawHTML, portal, host, capturedAt string) (string, diagSanitizeStats) {
	var stats diagSanitizeStats
	// First drop HTML comments so they never hide tags or leak PII/tokens.
	src := diagHTMLCommentRe.ReplaceAllString(rawHTML, "")

	var out strings.Builder
	out.Grow(len(src))
	i := 0
	n := len(src)

	for i < n {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			out.WriteString(src[i:])
			break
		}
		if lt > 0 {
			out.WriteString(src[i : i+lt])
		}
		pos := i + lt
		// Preserve <!doctype ...> declarations.
		if strings.HasPrefix(strings.ToLower(src[pos:]), "<!doctype") {
			gt := findTagEnd(src, pos)
			if gt < 0 {
				break
			}
			out.WriteString(src[pos : gt+1])
			i = gt + 1
			continue
		}
		gt := findTagEnd(src, pos)
		if gt < 0 {
			out.WriteString(src[pos:])
			break
		}
		tag := src[pos : gt+1]
		tagName, closing := parseTagName(tag)
		if tagName == "" {
			out.WriteString(tag)
			i = gt + 1
			continue
		}
		if closing {
			// Skip stray closing tags of removed active elements.
			if tagName == "script" || tagName == "noscript" || tagName == "object" || tagName == "embed" || tagName == "applet" {
				i = gt + 1
				continue
			}
			out.WriteString(tag)
			i = gt + 1
			continue
		}

		attrs := parseHTMLTagAttrs(tag)

		// 1. Remove active blocks: script, noscript, object, embed, applet, base.
		if tagName == "script" || tagName == "noscript" || tagName == "object" || tagName == "embed" || tagName == "applet" {
			stats.ScriptsRemoved++
			if _, closeEnd, ok := findMatchingCloseEnd(src, tagName, gt+1); ok {
				i = closeEnd
			} else {
				i = gt + 1
			}
			continue
		}
		if tagName == "base" {
			stats.RemoteURLsStripped++
			i = gt + 1
			continue
		}

		// 2. Remove embedded JSON state containers.
		if tagName == "template" || tagName == "pre" || tagName == "code" || tagName == "div" || tagName == "span" {
			isState := false
			if idAttr, ok := findHTMLAttr(attrs, "id"); ok && diagStateContainerIDRe.MatchString(strings.TrimSpace(idAttr.value)) {
				isState = true
			}
			if !isState {
				for _, a := range attrs {
					if diagStateContainerAttrRe.MatchString(a.name) {
						isState = true
						break
					}
				}
			}
			if isState {
				if _, closeEnd, ok := findMatchingCloseEnd(src, tagName, gt+1); ok {
					stats.StateBlocksRemoved++
					i = closeEnd
					continue
				}
			}
		}

		// 3. Remove external <link> tags.
		if tagName == "link" {
			if href, ok := findHTMLAttr(attrs, "href"); ok && isRemoteAssetURL(href.value, false) {
				stats.RemoteURLsStripped++
				i = gt + 1
				continue
			}
		}

		// 4. Remove CSRF/session/tracking/remote-URL <meta> tags.
		if tagName == "meta" {
			nameAttr, _ := findHTMLAttr(attrs, "name")
			propAttr, _ := findHTMLAttr(attrs, "property")
			equivAttr, _ := findHTMLAttr(attrs, "http-equiv")
			contentAttr, _ := findHTMLAttr(attrs, "content")
			if diagMetaNameRe.MatchString(nameAttr.value) ||
				diagMetaPropRe.MatchString(propAttr.value) ||
				diagMetaEquivRe.MatchString(strings.TrimSpace(equivAttr.value)) ||
				isRemoteAssetURL(contentAttr.value, true) {
				stats.CSRFTokensRemoved++
				i = gt + 1
				continue
			}
		}

		// 5. Remove third-party captcha/tracking/remote/srcdoc <iframe> tags.
		if tagName == "iframe" {
			srcAttr, _ := findHTMLAttr(attrs, "src")
			_, hasSrcdoc := findHTMLAttr(attrs, "srcdoc")
			if hasSrcdoc || diagIframeTrackRe.MatchString(srcAttr.value) || isRemoteAssetURL(srcAttr.value, false) || isDangerousScriptURI(srcAttr.value) {
				if hasSrcdoc {
					stats.ScriptsRemoved++
				} else {
					stats.RemoteURLsStripped++
				}
				if _, closeEnd, ok := findMatchingCloseEnd(src, "iframe", gt+1); ok {
					i = closeEnd
				} else {
					i = gt + 1
				}
				continue
			}
		}

		// 6. Remove hidden CSRF/state <input> elements.
		if tagName == "input" {
			typeAttr, _ := findHTMLAttr(attrs, "type")
			inputType := strings.ToLower(strings.TrimSpace(typeAttr.value))
			if inputType == "hidden" {
				nameAttr, _ := findHTMLAttr(attrs, "name")
				idAttr, _ := findHTMLAttr(attrs, "id")
				valAttr, _ := findHTMLAttr(attrs, "value")
				val := strings.TrimSpace(valAttr.value)
				looksLikeState := (strings.HasPrefix(val, "{") && strings.HasSuffix(val, "}")) ||
					(strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]")) ||
					isRemoteAssetURL(val, true)
				if diagCSRFNameRe.MatchString(nameAttr.value) || diagCSRFNameRe.MatchString(idAttr.value) || looksLikeState {
					stats.CSRFTokensRemoved++
					i = gt + 1
					continue
				}
			}
		}

		// 7. Clear <textarea> content (or drop captcha/CSRF textareas).
		if tagName == "textarea" {
			nameAttr, _ := findHTMLAttr(attrs, "name")
			idAttr, _ := findHTMLAttr(attrs, "id")
			closeStart, closeEnd, ok := findMatchingCloseEnd(src, "textarea", gt+1)
			if diagCSRFNameRe.MatchString(nameAttr.value) || diagCSRFNameRe.MatchString(idAttr.value) {
				stats.CSRFTokensRemoved++
				if ok {
					i = closeEnd
				} else {
					i = gt + 1
				}
				continue
			}
			out.WriteString(rewriteStartTag(tag, tagName, &stats))
			if ok {
				if strings.TrimSpace(src[gt+1:closeStart]) != "" {
					stats.ValuesCleared++
				}
				out.WriteString("</textarea>")
				i = closeEnd
			} else {
				i = gt + 1
			}
			continue
		}

		// 8. Clear contenteditable text.
		if ceAttr, ok := findHTMLAttr(attrs, "contenteditable"); ok {
			ceVal := strings.ToLower(strings.TrimSpace(ceAttr.value))
			if !ceAttr.hasValue || ceVal == "" || ceVal == "true" || ceVal == "plaintext-only" {
				out.WriteString(rewriteStartTag(tag, tagName, &stats))
				if closeStart, closeEnd, found := findMatchingCloseEnd(src, tagName, gt+1); found {
					if strings.TrimSpace(src[gt+1:closeStart]) != "" {
						stats.ValuesCleared++
					}
					out.WriteString("</")
					out.WriteString(tagName)
					out.WriteByte('>')
					i = closeEnd
					continue
				}
				i = gt + 1
				continue
			}
		}

		// 9. Strip remote CSS inside <style> blocks.
		if tagName == "style" {
			out.WriteString(rewriteStartTag(tag, tagName, &stats))
			if closeStart, closeEnd, found := findMatchingCloseEnd(src, "style", gt+1); found {
				css := src[gt+1 : closeStart]
				css = diagCSSImportRemoteRe.ReplaceAllStringFunc(css, func(string) string {
					stats.RemoteURLsStripped++
					return ""
				})
				css = diagCSSUrlRemoteRe.ReplaceAllStringFunc(css, func(string) string {
					stats.RemoteURLsStripped++
					return "none"
				})
				out.WriteString(css)
				out.WriteString("</style>")
				i = closeEnd
				continue
			}
			i = gt + 1
			continue
		}

		// 10. Clear interactive button / combobox / selected-item-list text labels
		// (prevents Workday dropdown chosen values and self-ID/sponsorship picks from leaking).
		if isChoiceTextClearingElement(tagName, attrs) {
			out.WriteString(rewriteStartTag(tag, tagName, &stats))
			if closeStart, closeEnd, found := findMatchingCloseEnd(src, tagName, gt+1); found {
				if strings.TrimSpace(src[gt+1:closeStart]) != "" {
					stats.ButtonTextCleared++
				}
				out.WriteString("</")
				out.WriteString(tagName)
				out.WriteByte('>')
				i = closeEnd
				continue
			}
			i = gt + 1
			continue
		}

		out.WriteString(rewriteStartTag(tag, tagName, &stats))
		i = gt + 1
	}

	cleaned := out.String()
	// Strip inline session cookie assignments.
	cleaned = diagSessionCookieRe.ReplaceAllStringFunc(cleaned, func(string) string {
		stats.CSRFTokensRemoved++
		return ""
	})

	// Prepend provenance comment header.
	datePart := capturedAt
	if len(datePart) >= 10 {
		datePart = datePart[:10]
	}
	if datePart == "" {
		datePart = time.Now().UTC().Format("2006-01-02")
	}
	hostPart := ""
	if host != "" {
		hostPart = fmt.Sprintf(" (%s)", host)
	}
	header := fmt.Sprintf("<!-- Sanitized %s application form fixture%s, captured %s via vani support bundle. Scripts, remote URLs, CSRF tokens, and personal data removed. -->\n",
		portal, hostPart, datePart)
	cleaned = header + strings.TrimLeftFunc(cleaned, unicode.IsSpace)
	return cleaned, stats
}

// scanDiagnosticViolations checks sanitized HTML for forbidden scripts, remote URLs,
// CSRF tokens, SPA state attributes, secrets, and PII patterns, matching
// extension/scripts/sanitize-fixture.ts scanFixtureViolations.
func scanDiagnosticViolations(rawHTML string) []diagViolation {
	var violations []diagViolation
	withoutComments := diagHTMLCommentRe.ReplaceAllString(rawHTML, "")

	i := 0
	n := len(withoutComments)
	for i < n {
		lt := strings.IndexByte(withoutComments[i:], '<')
		if lt < 0 {
			break
		}
		pos := i + lt
		gt := findTagEnd(withoutComments, pos)
		if gt < 0 {
			break
		}
		tag := withoutComments[pos : gt+1]
		tagName, closing := parseTagName(tag)
		i = gt + 1
		if closing || tagName == "" {
			continue
		}
		attrs := parseHTMLTagAttrs(tag)

		if tagName == "script" {
			violations = append(violations, diagViolation{Kind: "script", Detail: "contains <script> tag"})
		}
		if tagName == "iframe" {
			if _, ok := findHTMLAttr(attrs, "srcdoc"); ok {
				violations = append(violations, diagViolation{Kind: "script", Detail: "contains iframe srcdoc attribute"})
			}
		}

		for _, a := range attrs {
			if diagInlineHandlerRe.MatchString(a.name) {
				violations = append(violations, diagViolation{Kind: "script", Detail: "contains inline event handler " + a.name})
			}
			if a.name == "href" || a.name == "src" || a.name == "action" || a.name == "formaction" {
				if isDangerousScriptURI(a.value) {
					violations = append(violations, diagViolation{Kind: "script", Detail: "contains dangerous script URI in " + a.name})
				}
			}
			if a.name == "src" || a.name == "srcset" || a.name == "poster" || a.name == "data-src" ||
				a.name == "background" || a.name == "action" || a.name == "formaction" {
				if isRemoteAssetURL(a.value, true) {
					violations = append(violations, diagViolation{Kind: "remote_url", Detail: "remote URL in " + a.name})
				}
			}
			if (tagName == "link" || tagName == "base" || tagName == "a") && a.name == "href" {
				if isRemoteAssetURL(a.value, false) {
					violations = append(violations, diagViolation{Kind: "remote_url", Detail: "remote href in <" + tagName + ">"})
				}
			}
			if diagSensitiveStateAttrRe.MatchString(a.name) {
				violations = append(violations, diagViolation{Kind: "embedded_state", Detail: "contains serialized state attribute " + a.name})
			}
		}

		if tagName == "input" {
			typeAttr, _ := findHTMLAttr(attrs, "type")
			inputType := strings.ToLower(strings.TrimSpace(typeAttr.value))
			if inputType == "" {
				inputType = "text"
			}
			nameAttr, _ := findHTMLAttr(attrs, "name")
			idAttr, _ := findHTMLAttr(attrs, "id")
			if inputType == "hidden" && (diagCSRFNameRe.MatchString(nameAttr.value) || diagCSRFNameRe.MatchString(idAttr.value)) {
				violations = append(violations, diagViolation{Kind: "csrf_token", Detail: "hidden security input"})
			}
			if !diagChoiceInputTypes[inputType] && inputType != "hidden" {
				valAttr, _ := findHTMLAttr(attrs, "value")
				if strings.TrimSpace(valAttr.value) != "" && (diagPersonalRe.MatchString(nameAttr.value) || diagPersonalRe.MatchString(idAttr.value)) {
					violations = append(violations, diagViolation{Kind: "pii", Detail: "prefilled personal input has value"})
				}
			}
		}
		if tagName == "meta" {
			nameAttr, _ := findHTMLAttr(attrs, "name")
			if strings.Contains(strings.ToLower(nameAttr.value), "csrf") || strings.Contains(strings.ToLower(nameAttr.value), "xsrf") {
				violations = append(violations, diagViolation{Kind: "csrf_token", Detail: "meta token tag"})
			}
		}
	}

	if diagCSSUrlRemoteRe.MatchString(withoutComments) || diagCSSImportRemoteRe.MatchString(withoutComments) {
		violations = append(violations, diagViolation{Kind: "remote_url", Detail: "remote CSS asset"})
	}

	// Scan HTML-entity-decoded text (including comments) for secrets and PII.
	decoded := html.UnescapeString(rawHTML)
	violations = append(violations, scanTextSecretsAndPII(decoded)...)
	return violations
}

// scanTextSecretsAndPII checks arbitrary text for secrets and PII patterns.
// Never echoes matched values in violation details.
func scanTextSecretsAndPII(text string) []diagViolation {
	var violations []diagViolation
	for _, p := range diagSecretPatterns {
		if p.re.MatchString(text) {
			violations = append(violations, diagViolation{Kind: "secret", Detail: "contains " + p.name + " pattern"})
		}
	}
	if diagSSNRe.MatchString(text) {
		violations = append(violations, diagViolation{Kind: "pii", Detail: "contains SSN-like pattern"})
	}
	if diagCreditCardRe.MatchString(text) {
		violations = append(violations, diagViolation{Kind: "pii", Detail: "contains credit-card-like pattern"})
	}
	for _, loc := range diagPhoneRe.FindAllStringIndex(text, -1) {
		if loc[0] > 0 && text[loc[0]-1] >= '0' && text[loc[0]-1] <= '9' {
			continue
		}
		if loc[1] < len(text) && text[loc[1]] >= '0' && text[loc[1]] <= '9' {
			continue
		}
		m := text[loc[0]:loc[1]]
		if !diagSynthetic555.MatchString(m) {
			violations = append(violations, diagViolation{Kind: "pii", Detail: "contains phone number pattern"})
			break
		}
	}
	for _, m := range diagEmailRe.FindAllString(text, -1) {
		if diagExampleEmail.MatchString(strings.ToLower(m)) {
			continue
		}
		violations = append(violations, diagViolation{Kind: "pii", Detail: "contains email address"})
		break
	}
	return violations
}

// computeDiagnosticDOMFingerprint computes a deterministic 16-hex-char structural
// DOM fingerprint matching extension/scripts/sanitize-fixture.ts.
func computeDiagnosticDOMFingerprint(rawHTML string) string {
	withoutComments := diagHTMLCommentRe.ReplaceAllString(rawHTML, "")
	var controls []string
	i := 0
	n := len(withoutComments)
	for i < n {
		lt := strings.IndexByte(withoutComments[i:], '<')
		if lt < 0 {
			break
		}
		pos := i + lt
		gt := findTagEnd(withoutComments, pos)
		if gt < 0 {
			break
		}
		tag := withoutComments[pos : gt+1]
		tagName, closing := parseTagName(tag)
		i = gt + 1
		if closing {
			continue
		}
		switch tagName {
		case "form", "input", "select", "textarea", "fieldset", "legend", "button", "div", "span", "ul":
		default:
			continue
		}
		attrs := parseHTMLTagAttrs(tag)
		roleAttr, _ := findHTMLAttr(attrs, "role")
		role := strings.ToLower(strings.TrimSpace(roleAttr.value))
		isInteractive := tagName == "form" || tagName == "input" || tagName == "select" ||
			tagName == "textarea" || tagName == "fieldset" || tagName == "legend" ||
			tagName == "button" || role == "combobox" || role == "listbox" ||
			role == "radiogroup" || role == "radio" || role == "checkbox" ||
			role == "switch" || role == "textbox" || role == "group"
		if !isInteractive {
			continue
		}
		typeAttr, _ := findHTMLAttr(attrs, "type")
		nameAttr, _ := findHTMLAttr(attrs, "name")
		idAttr, _ := findHTMLAttr(attrs, "id")
		ariaLabelAttr, _ := findHTMLAttr(attrs, "aria-label")
		autoIDAttr, _ := findHTMLAttr(attrs, "data-automation-id")
		qaAttr, _ := findHTMLAttr(attrs, "data-qa")
		testIDAttr, _ := findHTMLAttr(attrs, "data-testid")
		_, req := findHTMLAttr(attrs, "required")
		ariaReqAttr, _ := findHTMLAttr(attrs, "aria-required")
		reqStr := ""
		if req || strings.EqualFold(strings.TrimSpace(ariaReqAttr.value), "true") {
			reqStr = "req"
		}
		parts := []string{
			tagName,
			strings.ToLower(strings.TrimSpace(typeAttr.value)),
			role,
			strings.ToLower(strings.TrimSpace(nameAttr.value)),
			strings.ToLower(strings.TrimSpace(idAttr.value)),
			strings.ToLower(strings.TrimSpace(ariaLabelAttr.value)),
			strings.ToLower(strings.TrimSpace(autoIDAttr.value)),
			strings.ToLower(strings.TrimSpace(qaAttr.value)),
			strings.ToLower(strings.TrimSpace(testIDAttr.value)),
			reqStr,
		}
		controls = append(controls, strings.Join(parts, "|"))
	}
	sum := sha256.Sum256([]byte(strings.Join(controls, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

// diagnosticScreener fails closed unless identifying-words.txt (with personal terms),
// live Jarvis contacts (when configured), letterhead terms (when configured), and
// bank identifying words are all loaded and compiled without overflow.
type diagnosticScreener struct {
	words          track.Words
	scrubber       *llmbackend.Scrubber
	jarvisScreened bool
	bankWordsCount int
}

func (e *env) loadDiagnosticScreener(ctx context.Context, cfg config.Config, cfgLoaded bool, bankWords []string) (*diagnosticScreener, error) {
	trackDir := track.Dir(cfg, e.stateDir)
	if !cfgLoaded {
		trackDir = filepath.Join(e.stateDir, "tracks")
	}
	words, err := track.LoadWords(trackDir)
	if err != nil {
		return nil, fmt.Errorf("diagnostic capture refused: identifying-words.txt is unreadable: %w", err)
	}
	if !words.Personal {
		return nil, errors.New("diagnostic capture refused: identifying-words.txt is missing or has no personal terms")
	}

	var letterhead []string
	if cfgLoaded {
		lh, err := cover.LetterheadScrubTermsStrict(cfg.KB.BaseSelection, cfg.KB.Bank)
		if err != nil {
			return nil, fmt.Errorf("diagnostic capture refused: letterhead terms unreadable: %w", err)
		}
		letterhead = lh
	}

	jarvisValues, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, fmt.Errorf("diagnostic capture refused: %w", err)
	}
	jarvisTerms := jarvisContactStrings(jarvisValues)

	var cleanBank []string
	seen := map[string]bool{}
	for _, raw := range bankWords {
		s := strings.TrimSpace(raw)
		n := utf8.RuneCountInString(s)
		if n < minJarvisScrubRunes || n > maxJarvisScrubRunes {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		cleanBank = append(cleanBank, s)
	}

	var terms []string
	terms = append(terms, words.OwnerTerms()...)
	terms = append(terms, letterhead...)
	terms = append(terms, jarvisTerms...)
	terms = append(terms, cleanBank...)

	scrubber := llmbackend.NewScrubber(terms)
	if scrubber.Overflow() {
		return nil, errors.New("diagnostic capture refused: identifying-word list exceeded scrubber capacity")
	}

	return &diagnosticScreener{
		words:          words,
		scrubber:       scrubber,
		jarvisScreened: len(jarvisTerms) > 0,
		bankWordsCount: len(cleanBank),
	}, nil
}

func (s *diagnosticScreener) hasIdentifying(text string) bool {
	if text == "" {
		return false
	}
	if !utf8.ValidString(text) {
		return true
	}
	if len(s.words.Found(text)) > 0 {
		return true
	}
	return s.scrubber.MatchesOwner(text)
}

func screenJSONValueStrings(v any, check func(string) error) error {
	switch x := v.(type) {
	case string:
		return check(x)
	case []any:
		for _, item := range x {
			if err := screenJSONValueStrings(item, check); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, val := range x {
			if err := check(k); err != nil {
				return err
			}
			if err := screenJSONValueStrings(val, check); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *env) runDiagnosticSupportBundle(ctx context.Context, at time.Time, runsLimit int, outDir string, asJSON bool) error {
	in := e.stdin
	if in == nil {
		in = os.Stdin
	}
	rawIn, err := io.ReadAll(io.LimitReader(in, maxDiagnosticStdinBytes+1))
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: read diagnostic stdin: %w", err), nil)
	}
	if len(rawIn) > maxDiagnosticStdinBytes {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: diagnostic stdin exceeds %d bytes", maxDiagnosticStdinBytes), nil)
	}

	var payload diagnosticCaptureInput
	dec := json.NewDecoder(strings.NewReader(string(rawIn)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: invalid diagnostic JSON: %w", err), nil)
	}
	if payload.Version != diagnosticCaptureVersion {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: unsupported diagnostic version %d (want %d)", payload.Version, diagnosticCaptureVersion), nil)
	}
	if len(payload.HTML) == 0 || len(payload.HTML) > maxDiagnosticHTMLBytes {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: diagnostic HTML must be 1..%d bytes", maxDiagnosticHTMLBytes), nil)
	}
	if len(payload.Inventory) > maxDiagnosticInventoryRows {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: diagnostic inventory exceeds %d rows", maxDiagnosticInventoryRows), nil)
	}
	if len(payload.Trace) > maxDiagnosticTraceBytes {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: diagnostic trace exceeds %d bytes", maxDiagnosticTraceBytes), nil)
	}
	if len(payload.BankIdentifyingWords) > maxDiagnosticBankWords {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: bank identifying words exceed %d entries", maxDiagnosticBankWords), nil)
	}

	portal := strings.ToLower(strings.TrimSpace(payload.Portal))
	if portal == "" {
		portal = "other"
	}
	if !diagPortalRe.MatchString(portal) {
		return e.reply(asJSON, nil, errors.New("support bundle: invalid diagnostic portal identifier"), nil)
	}
	host := strings.ToLower(strings.TrimSpace(payload.Host))
	if !diagHostRe.MatchString(host) {
		return e.reply(asJSON, nil, errors.New("support bundle: invalid diagnostic host"), nil)
	}

	var cfg config.Config
	_, cfgLoaded := e.collectSupportConfig(&cfg)

	screener, err := e.loadDiagnosticScreener(ctx, cfg, cfgLoaded, payload.BankIdentifyingWords)
	if err != nil {
		return e.reply(asJSON, nil, err, nil)
	}

	capturedAt := strings.TrimSpace(payload.CapturedAt)
	if capturedAt == "" {
		capturedAt = at.Format(time.RFC3339)
	}

	// Sanitize HTML and run all violation + identifying-word checks (fail closed).
	sanitizedHTML, _ := sanitizeDiagnosticHTML(payload.HTML, portal, host, capturedAt)
	if violations := scanDiagnosticViolations(sanitizedHTML); len(violations) > 0 {
		parts := make([]string, 0, len(violations))
		for _, v := range violations {
			parts = append(parts, fmt.Sprintf("[%s] %s", v.Kind, v.Detail))
		}
		return e.reply(asJSON, nil, fmt.Errorf("diagnostic capture refused: sanitized HTML failed validation (%d violation(s)): %s", len(violations), strings.Join(parts, "; ")), nil)
	}

	decodedHTML := html.UnescapeString(sanitizedHTML)
	if screener.hasIdentifying(decodedHTML) {
		return e.reply(asJSON, nil, errors.New("diagnostic capture refused: sanitized HTML still contains identifying word(s)"), nil)
	}
	if screener.hasIdentifying(host) || screener.hasIdentifying(portal) {
		return e.reply(asJSON, nil, errors.New("diagnostic capture refused: host or portal contains identifying word(s)"), nil)
	}

	screenField := func(where, val string) error {
		if val == "" {
			return nil
		}
		if vs := scanTextSecretsAndPII(val); len(vs) > 0 {
			return fmt.Errorf("diagnostic capture refused: %s contains [%s] %s", where, vs[0].Kind, vs[0].Detail)
		}
		if screener.hasIdentifying(val) {
			return fmt.Errorf("diagnostic capture refused: %s contains identifying word(s)", where)
		}
		return nil
	}

	for idx, row := range payload.Inventory {
		if row.Cls != "standard" && (row.Label != "" || row.Name != "" || row.AutomationID != "" || row.Autocomplete != "") {
			return e.reply(asJSON, nil, fmt.Errorf("diagnostic capture refused: inventory[%d] withheld class carries text", idx), nil)
		}
		for _, s := range []string{row.Kind, row.Widget, row.Cls, row.Label, row.Name, row.AutomationID, row.Autocomplete} {
			if err := screenField("inventory["+strconv.Itoa(idx)+"]", s); err != nil {
				return e.reply(asJSON, nil, err, nil)
			}
		}
	}

	hasTrace := false
	traceRaw := json.RawMessage("null")
	if len(payload.Trace) > 0 && strings.TrimSpace(string(payload.Trace)) != "null" {
		var parsed any
		if err := json.Unmarshal(payload.Trace, &parsed); err != nil {
			return e.reply(asJSON, nil, fmt.Errorf("diagnostic capture refused: invalid trace JSON: %w", err), nil)
		}
		if err := screenJSONValueStrings(parsed, func(s string) error { return screenField("attempt trace", s) }); err != nil {
			return e.reply(asJSON, nil, err, nil)
		}
		hasTrace = true
		traceRaw = payload.Trace
	}

	domFP := computeDiagnosticDOMFingerprint(sanitizedHTML)
	bundle := e.buildSupportBundle(at, runsLimit)
	if bundle.Redaction.FreeTextWithheld {
		return e.reply(asJSON, nil, errors.New("diagnostic capture refused: support bundle could not screen identifying words"), nil)
	}

	bundle.DiagnosticCapture = &supportDiagnosticSection{
		Version:        diagnosticCaptureVersion,
		Portal:         portal,
		Host:           host,
		CapturedAt:     capturedAt,
		DOMFingerprint: domFP,
		FixtureFile:    "fixture.html",
		InventoryFile:  "field-inventory.json",
		TraceFile:      "attempt-trace.json",
		ManifestFile:   "manifest.json",
		InventoryCount: len(payload.Inventory),
		HasTrace:       hasTrace,
		JarvisScreened: screener.jarvisScreened,
		BankWordsCount: screener.bankWordsCount,
	}

	bundleJSON, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: encode bundle json: %w", err), nil)
	}
	bundleJSON = append(bundleJSON, '\n')

	invFile := diagnosticInventoryFile{
		Version:    diagnosticCaptureVersion,
		CapturedAt: capturedAt,
		Portal:     portal,
		Host:       host,
		Fields:     payload.Inventory,
	}
	if invFile.Fields == nil {
		invFile.Fields = []diagnosticFieldRow{}
	}
	invJSON, err := json.MarshalIndent(invFile, "", "  ")
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: encode inventory json: %w", err), nil)
	}
	invJSON = append(invJSON, '\n')

	traceFile := diagnosticTraceFile{
		Version:    diagnosticCaptureVersion,
		CapturedAt: capturedAt,
		Portal:     portal,
		Host:       host,
		Trace:      traceRaw,
	}
	traceJSON, err := json.MarshalIndent(traceFile, "", "  ")
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: encode trace json: %w", err), nil)
	}
	traceJSON = append(traceJSON, '\n')

	datePart := capturedAt
	if len(datePart) >= 10 {
		datePart = datePart[:10]
	}
	manifest := diagnosticManifest{
		Version: 1,
		Fixtures: []diagnosticManifestEntry{
			{
				Portal:         portal,
				File:           "fixture.html",
				Host:           host,
				CapturedAt:     datePart,
				SanitizedBy:    "vani support bundle",
				SourceKind:     "real_capture",
				DOMFingerprint: domFP,
			},
		},
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: encode manifest json: %w", err), nil)
	}
	manifestJSON = append(manifestJSON, '\n')

	destDir := strings.TrimSpace(outDir)
	if destDir == "" {
		destDir = filepath.Join(e.stateDir, "support", "vani-diagnostic-"+at.Format("20060102T150405Z"))
	}

	files := map[string][]byte{
		"support-bundle.json":  bundleJSON,
		"field-inventory.json": invJSON,
		"attempt-trace.json":   traceJSON,
		"fixture.html":         []byte(sanitizedHTML),
		"manifest.json":        manifestJSON,
	}
	totalBytes, err := writeDiagnosticBundleDir(destDir, files)
	if err != nil {
		return e.reply(asJSON, nil, fmt.Errorf("support bundle: write diagnostic dir %s: %w", destDir, err), nil)
	}

	fileNames := make([]string, 0, len(files))
	for name := range files {
		fileNames = append(fileNames, name)
	}
	slices.Sort(fileNames)

	reply := supportBundleReply{
		Version:  supportBundleVersion,
		Path:     destDir,
		Dir:      destDir,
		Files:    fileNames,
		Bytes:    totalBytes,
		Warnings: bundle.Redaction.Warnings,
	}
	return e.reply(asJSON, reply, nil, func() {
		fmt.Fprintf(e.stdout, "wrote diagnostic archive: %s (%d bytes, %d files)\n", destDir, totalBytes, len(fileNames))
	})
}

func writeDiagnosticBundleDir(destDir string, files map[string][]byte) (int, error) {
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return 0, err
	}
	tmpDir, err := os.MkdirTemp(parent, ".vani-diag-*.tmp")
	if err != nil {
		return 0, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return 0, err
	}
	total := 0
	for name, data := range files {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return 0, err
		}
		total += len(data)
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		return 0, err
	}
	cleanup = false
	return total, nil
}
