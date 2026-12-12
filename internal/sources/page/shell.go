package page

import (
	"html"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
)

const (
	shellMinVisibleBytes     = 120
	shellPlaceholderMaxBytes = 300
	shellChromePercent       = 85
	botWallMaxBytes          = 1024
	shellTextCap             = botWallMaxBytes
)

var loadingPlaceholders = []string{
	"loading...",
	"loading…",
	"loading jobs",
	"loading positions",
	"loading roles",
	"loading careers",
	"loading openings",
	"loading opportunities",
	"loading page",
	"loading content",
	"loading data",
	"loading results",
	"fetching jobs",
	"fetching roles",
	"enable javascript",
	"javascript is required",
	"javascript must be enabled",
	"turn on javascript",
	"just a moment",
	"checking your browser",
	"initializing...",
	"initializing…",
}

// exactLoadingPlaceholders only match when the entire trimmed text is the
// placeholder itself (no surrounding prose), avoiding false positives on short
// job descriptions that mention "please wait" or "loading" in normal sentences.
var exactLoadingPlaceholders = []string{
	"loading",
	"loading.",
	"loading..",
	"please wait",
	"please wait.",
	"please wait..",
	"please wait...",
	"please wait…",
}

// strongBotWallPhrases are unmistakable WAF, bot-challenge, or JS-gate
// interstitial directives that warrant immediate rejection within
// botWallMaxBytes.
var strongBotWallPhrases = []string{
	// Explicit JS-gate and browser-check directives.
	"enable javascript",
	"javascript is required",
	"javascript must be enabled",
	"turn on javascript",
	"just a moment",
	"checking your browser",
	// Unambiguous WAF and bot-challenge interstitials.
	"verify you are human",
	"verifying you are human",
	"verify that you are human",
	"verify you're human",
	"attention required",
	"access to this page has been denied",
	"checking if the site connection is secure",
	"performing security verification",
	"please enable cookies",
	"enable javascript and cookies",
	"complete the security check",
	"security check to access",
	"press & hold",
	"press and hold",
	"are you a robot",
	"complete the captcha",
	"solve the captcha",
	"you have been blocked",
	"sorry, you have been blocked",
	// Standalone JS-gate notices. "requires javascript" and "without
	// javascript" alone are ambiguous (a web role may say either), but a page
	// or site that says it needs JavaScript to show itself is the gate.
	"this page requires javascript",
	"this site requires javascript",
	"this website requires javascript",
	"this app requires javascript",
	"this application requires javascript",
	"requires javascript to display",
	"requires javascript to view",
	"requires javascript to load",
	"cannot be displayed without javascript",
	"can't be displayed without javascript",
	"this page does not work without javascript",
	"this page doesn't work without javascript",
	"this site does not work without javascript",
	"this site doesn't work without javascript",
}

// ambiguousBotWallPhrases can legitimately appear in concise security or web
// engineering postings and therefore require corroboration (a challenge title,
// WAF vendor token, loading placeholder, or a second distinct challenge
// indicator) before isBotWall returns true.
var ambiguousBotWallPhrases = []string{
	"captcha",
	"ddos protection",
	"bot protection",
	"unusual traffic",
	"automated access",
	"access denied",
	"human verification",
	"not a robot",
	"requires javascript",
	"without javascript",
	"please wait",
}

// botWallTitlePhrases identify interstitial <title> headings that corroborate
// an ambiguous bot-wall keyword without matching normal job titles.
var botWallTitlePhrases = []string{
	"access denied",
	"security check",
	"human verification",
	"bot verification",
	"robot or human",
	"pardon our interruption",
	"one more step",
	"please wait",
	"ddos-guard",
	"request blocked",
	"access blocked",
	"403 forbidden",
	"429 too many requests",
	"captcha verification",
	"captcha challenge",
}

// wafTitleTokens are WAF/bot-mitigation vendor names in <title> that
// corroborate an ambiguous bot-wall phrase.
var wafTitleTokens = []string{
	"cloudflare",
	"akamai",
	"perimeterx",
	"datadome",
	"incapsula",
	"imperva",
	"sucuri",
	"aws waf",
	"ddos-guard",
	"kasada",
}

var challengeScriptSubstrings = []string{
	"/cdn-cgi/challenge-platform",
	"/cdn-cgi/bm/cv/",
	"challenges.cloudflare.com/turnstile",
	"challenges.cloudflare.com/cdn-cgi",
	"recaptcha/api.js",
	"js.hcaptcha.com",
	"captcha.px-cdn.net",
	"geo.captcha-delivery.com",
	"ct.captcha-delivery.com",
	"awswaf.com/challenge",
	"client.perimeterx.net",
}

var challengeIframeSubstrings = []string{
	"/cdn-cgi/challenge-platform",
	"challenges.cloudflare.com",
	"geo.captcha-delivery.com",
	"recaptcha/api2",
	"hcaptcha.com",
	"arkoselabs.com",
}

var challengeIDPrefixes = []string{
	"cf-challenge",
	"cf-turnstile",
	"px-captcha",
	"g-recaptcha",
	"h-captcha",
	"aws-waf-captcha",
	"dd-captcha",
	"datadome-",
}

var challengeIDExact = map[string]bool{
	"cf-wrapper":            true,
	"cf-error-details":      true,
	"challenge-running":     true,
	"challenge-form":        true,
	"challenge-stage":       true,
	"challenge-body-text":   true,
	"challenge-error-title": true,
	"turnstile-wrapper":     true,
	"datadome":              true,
	"captcha-container":     true,
	"captcha-box":           true,
}

var challengeClassTokens = map[string]bool{
	"cf-turnstile":      true,
	"cf-challenge":      true,
	"challenge-running": true,
	"challenge-form":    true,
	"g-recaptcha":       true,
	"h-captcha":         true,
	"frc-captcha":       true,
	"px-captcha":        true,
	"aws-waf-captcha":   true,
	"dd-captcha":        true,
	"datadome":          true,
	"turnstile":         true,
}

type shellMetrics struct {
	hasLink          bool
	hasChallengeDOM  bool
	totalBytes       int
	chromeBytes      int
	mainArticleBytes int
	nonChromeBytes   int
	nonChromeText    string
	titleText        string
}

// looksLikeShell reports whether doc resembles an unhydrated JS/SPA shell or a
// nav-only chrome page where the main content has not rendered yet. Work is
// linear in len(doc) and safe against truncated or hostile HTML.
func looksLikeShell(doc string) bool {
	return inspectShell(doc).isShell()
}

// looksLikeBotWall reports whether doc resembles an HTTP 200 bot wall or WAF
// interstitial based on visible non-chrome body text and <title>, bounded by
// botWallMaxBytes so long job descriptions mentioning challenge terms pass.
// Work is linear in len(doc) and safe against truncated or hostile HTML.
func looksLikeBotWall(doc string) bool {
	return inspectShell(doc).isBotWall()
}

// looksLikePlaceholderShell reports whether doc is an unresolved loading
// placeholder shell (rather than a valid short job description). Work is
// linear in len(doc) and safe against truncated or hostile HTML.
func looksLikePlaceholderShell(doc string) bool {
	return inspectShell(doc).isPlaceholderShell()
}

func inspectShell(doc string) shellMetrics {
	var (
		inHead           bool
		navDepth         int
		headerDepth      int
		footerDepth      int
		mainDepth        int
		hasLink          bool
		hasChallengeDOM  bool
		totalBytes       int
		chromeBytes      int
		mainArticleBytes int
		nonChromeBytes   int
		nonChrome        strings.Builder
		titleText        string
	)

	finish := func() shellMetrics {
		return shellMetrics{
			hasLink:          hasLink,
			hasChallengeDOM:  hasChallengeDOM,
			totalBytes:       totalBytes,
			chromeBytes:      chromeBytes,
			mainArticleBytes: mainArticleBytes,
			nonChromeBytes:   nonChromeBytes,
			nonChromeText:    nonChrome.String(),
			titleText:        titleText,
		}
	}

	addVisible := func(chunk string) {
		if inHead || len(strings.TrimSpace(chunk)) == 0 {
			return
		}
		if strings.IndexByte(chunk, '&') >= 0 {
			chunk = html.UnescapeString(chunk)
		}
		inMain := mainDepth > 0
		inChrome := !inMain && (navDepth > 0 || headerDepth > 0 || footerDepth > 0)
		for _, field := range strings.Fields(chunk) {
			n := len(field)
			if totalBytes > 0 {
				totalBytes++
			}
			totalBytes += n
			if inMain {
				if mainArticleBytes > 0 {
					mainArticleBytes++
				}
				mainArticleBytes += n
			}
			if inChrome {
				if chromeBytes > 0 {
					chromeBytes++
				}
				chromeBytes += n
			} else {
				if nonChromeBytes > 0 {
					nonChromeBytes++
				}
				nonChromeBytes += n
				if nonChrome.Len() < shellTextCap {
					if nonChrome.Len() > 0 {
						nonChrome.WriteByte(' ')
					}
					room := shellTextCap - nonChrome.Len()
					if n <= room {
						nonChrome.WriteString(field)
					} else {
						nonChrome.WriteString(field[:room])
					}
				}
			}
		}
	}

	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			addVisible(doc[i:])
			break
		}
		if j > 0 {
			addVisible(doc[i : i+j])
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
		if i+1 >= len(doc) {
			break
		}
		if doc[i+1] == '/' {
			end := strings.IndexByte(doc[i:], '>')
			if end < 0 {
				break
			}
			name := endTagName(doc, i+2)
			switch name {
			case "head":
				inHead = false
			case "nav":
				if navDepth > 0 {
					navDepth--
				}
			case "header":
				if headerDepth > 0 {
					headerDepth--
				}
			case "footer":
				if footerDepth > 0 {
					footerDepth--
				}
			case "main", "article":
				if mainDepth > 0 {
					mainDepth--
				}
			}
			i += end + 1
			continue
		}
		if !isLetter(doc[i+1]) {
			if doc[i+1] == '!' || doc[i+1] == '?' {
				if end := strings.IndexByte(doc[i:], '>'); end >= 0 {
					i += end + 1
					continue
				}
				break
			}
			addVisible("<")
			i++
			continue
		}

		k := i + 1
		for k < len(doc) && isNameByte(doc[k]) {
			k++
		}
		name := htmltext.LowerASCII(doc[i+1 : k])
		keepAttrs := name == "a" || (!hasChallengeDOM && wantsChallengeAttrs(name))
		attrs, end, ok := parseAttrs(doc, k, keepAttrs)
		if !ok {
			break
		}
		if !hasChallengeDOM && len(attrs) > 0 && hasChallengeElementAttr(attrs) {
			hasChallengeDOM = true
		}
		sc := selfClosed(doc, k, end)
		switch name {
		case "title":
			if !sc {
				closeAt := htmltext.IndexFold(doc[end:], "</title")
				if closeAt < 0 {
					return finish()
				}
				if titleText == "" {
					titleText = htmltext.Text(doc[end:end+closeAt], 300)
				}
				if closeEnd := strings.IndexByte(doc[end+closeAt:], '>'); closeEnd >= 0 {
					i = end + closeAt + closeEnd + 1
					continue
				}
				return finish()
			}
		case "meta":
			if !hasChallengeDOM && strings.EqualFold(strings.TrimSpace(attrs["http-equiv"]), "refresh") {
				hasChallengeDOM = true
			}
		case "iframe":
			if !hasChallengeDOM && isChallengeIframeSrc(attrs["src"]) {
				hasChallengeDOM = true
			}
		case "script":
			if !hasChallengeDOM && isChallengeScriptSrc(attrs["src"]) {
				hasChallengeDOM = true
			}
			if !sc {
				closeAt := htmltext.IndexFold(doc[end:], "</"+name)
				if closeAt < 0 {
					return finish()
				}
				if closeEnd := strings.IndexByte(doc[end+closeAt:], '>'); closeEnd >= 0 {
					i = end + closeAt + closeEnd + 1
					continue
				}
				return finish()
			}
		case "style", "noscript", "template", "svg", "math":
			if !sc {
				closeAt := htmltext.IndexFold(doc[end:], "</"+name)
				if closeAt < 0 {
					return finish()
				}
				if closeEnd := strings.IndexByte(doc[end+closeAt:], '>'); closeEnd >= 0 {
					i = end + closeAt + closeEnd + 1
					continue
				}
				return finish()
			}
		case "head":
			if !sc {
				inHead = true
			}
		case "body":
			inHead = false
		case "nav":
			if !inHead && !sc {
				navDepth++
			}
		case "header":
			if !inHead && !sc && mainDepth == 0 {
				headerDepth++
			}
		case "footer":
			if !inHead && !sc {
				footerDepth++
			}
		case "main", "article":
			if !inHead && !sc {
				mainDepth++
			}
		case "a":
			if !inHead {
				if href := strings.TrimSpace(attrs["href"]); href != "" &&
					!strings.HasPrefix(href, "#") &&
					!strings.HasPrefix(htmltext.LowerASCII(href), "javascript:") {
					hasLink = true
				}
			}
		}
		i = end
	}

	return finish()
}

func (m shellMetrics) isShell() bool {
	if !m.hasLink && m.totalBytes < shellMinVisibleBytes {
		return true
	}
	if m.nonChromeBytes > 0 && m.nonChromeBytes < shellPlaceholderMaxBytes && hasLoadingPlaceholder(m.nonChromeText) {
		return true
	}
	if m.totalBytes > 0 && m.mainArticleBytes == 0 && m.chromeBytes*100 > m.totalBytes*shellChromePercent {
		return true
	}
	return false
}

func (m shellMetrics) isPlaceholderShell() bool {
	if m.nonChromeBytes >= shellPlaceholderMaxBytes {
		return false
	}
	if m.nonChromeBytes > 0 && hasLoadingPlaceholder(m.nonChromeText) {
		return true
	}
	return hasLoadingPlaceholder(m.titleText)
}

func (m shellMetrics) isBotWall() bool {
	if m.nonChromeBytes > botWallMaxBytes {
		return false
	}
	if m.hasChallengeDOM {
		return true
	}
	if hasStrongBotWallPhrase(m.nonChromeText) || hasStrongBotWallPhrase(m.titleText) {
		return true
	}
	// A short page titled exactly "Access Denied" (or another bare denial) is
	// the denial itself; its body need not repeat an indicator.
	if isExactDenialTitle(m.titleText) {
		return true
	}
	bodyAmbig := countAmbiguousBotWallPhrases(m.nonChromeText)
	if bodyAmbig >= 2 {
		return true
	}
	if bodyAmbig == 1 {
		if hasChallengeTitle(m.titleText) || hasWAFVendorToken(m.titleText) || hasLoadingPlaceholder(m.nonChromeText) || hasLoadingPlaceholder(m.titleText) {
			return true
		}
		if countDistinctAmbiguousBotWallPhrases(m.nonChromeText, m.titleText) >= 2 {
			return true
		}
	}
	if bodyAmbig == 0 {
		titleAmbig := countAmbiguousBotWallPhrases(m.titleText)
		if titleAmbig >= 1 && hasWAFVendorToken(m.titleText) {
			return true
		}
		if hasChallengeTitle(m.titleText) && titleAmbig >= 2 {
			return true
		}
	}
	return false
}

// isExtractedBotWall validates owner-declared CSS-extracted title/description
// fields against bot-wall and placeholder-shell signals so generic selectors
// (such as h1/p) on a WAF interstitial or loading shell still fail with
// ErrBotChallenge while legitimate concise security postings pass.
func isExtractedBotWall(dm shellMetrics, docTitle, extTitle, extDesc string) bool {
	if dm.nonChromeBytes <= botWallMaxBytes && dm.hasChallengeDOM {
		return true
	}
	// Placeholder evidence is weighed where it comes from: the extracted
	// fields against their own size, and the document's <title> against the
	// document's size. A loading title on a page whose body rendered says
	// nothing about a short extracted description.
	xm := shellMetrics{titleText: extTitle, nonChromeText: extDesc, nonChromeBytes: len(extDesc)}
	if xm.isPlaceholderShell() {
		return true
	}
	if extTitle == "" {
		if (shellMetrics{titleText: docTitle, nonChromeBytes: dm.nonChromeBytes}).isPlaceholderShell() {
			return true
		}
	}
	effectiveTitle := firstNonEmpty(extTitle, docTitle)
	if hasStrongBotWallPhrase(effectiveTitle) {
		return true
	}
	if len(extDesc) <= botWallMaxBytes && hasStrongBotWallPhrase(extDesc) {
		return true
	}
	if isExactDenialTitle(effectiveTitle) {
		return true
	}
	if extTitle != "" && hasChallengeTitle(extTitle) && dm.isBotWall() {
		return true
	}
	if len(extDesc) <= botWallMaxBytes {
		descAmbig := countAmbiguousBotWallPhrases(extDesc)
		titleAmbig := countAmbiguousBotWallPhrases(effectiveTitle)
		if descAmbig > 0 || titleAmbig > 0 {
			if hasChallengeTitle(effectiveTitle) || hasWAFVendorToken(effectiveTitle) || hasWAFVendorToken(docTitle) {
				return true
			}
			if descAmbig >= 2 && len(extDesc) < shellMinVisibleBytes {
				return true
			}
		}
	}
	return false
}

// exactDenialTitles are <title> headings that are a denial page and nothing
// else (compared whole, after trimming trailing "." and "!", alone or beside a
// bounded site name; see isExactDenialTitle). A title that merely contains
// one, such as a security role named after it, is not matched.
var exactDenialTitles = []string{
	"access denied",
	"403 forbidden",
	"forbidden",
	"error 403",
	"403",
	"request blocked",
	"access blocked",
	"blocked",
}

// denialTitleSeparators split a page title from the site name a template adds
// ("Access Denied | Example Careers").
var denialTitleSeparators = []string{" | ", " - ", " – ", " — ", " :: ", " · ", " • ", " : "}

// denialSiteMaxBytes bounds the site name beside a denial heading, so a long
// title that merely starts with one is not read as a denial.
const denialSiteMaxBytes = 80

// isExactDenialTitle reports whether s is, as a whole, a denial page title, or
// a denial heading with a site name before or after it, split by a separator
// (" | ", " - ", ...) and at most denialSiteMaxBytes long. A title that only
// starts with denial words, such as a role named after them, is not matched.
func isExactDenialTitle(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if isDenialHeading(lc) {
		return true
	}
	for _, sep := range denialTitleSeparators {
		if head, site, ok := strings.Cut(lc, sep); ok && len(strings.TrimSpace(site)) <= denialSiteMaxBytes && isDenialHeading(head) {
			return true
		}
		if at := strings.LastIndex(lc, sep); at >= 0 && at <= denialSiteMaxBytes && isDenialHeading(lc[at+len(sep):]) {
			return true
		}
	}
	return false
}

// isDenialHeading reports whether s (lower case) is one of exactDenialTitles,
// after trimming spaces and a trailing "." or "!".
func isDenialHeading(s string) bool {
	lc := strings.TrimRight(strings.TrimSpace(s), ".! ")
	for _, t := range exactDenialTitles {
		if lc == t {
			return true
		}
	}
	return false
}

func hasLoadingPlaceholder(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, exact := range exactLoadingPlaceholders {
		if lc == exact {
			return true
		}
	}
	for _, pat := range loadingPlaceholders {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

func hasStrongBotWallPhrase(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, pat := range strongBotWallPhrases {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

func countAmbiguousBotWallPhrases(s string) int {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return 0
	}
	n := 0
	for _, pat := range ambiguousBotWallPhrases {
		if strings.Contains(lc, pat) {
			n++
		}
	}
	return n
}

func countDistinctAmbiguousBotWallPhrases(a, b string) int {
	lca := strings.ToLower(strings.TrimSpace(a))
	lcb := strings.ToLower(strings.TrimSpace(b))
	if lca == "" && lcb == "" {
		return 0
	}
	n := 0
	for _, pat := range ambiguousBotWallPhrases {
		if (lca != "" && strings.Contains(lca, pat)) || (lcb != "" && strings.Contains(lcb, pat)) {
			n++
		}
	}
	return n
}

func hasChallengeTitle(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	if lc == "blocked" || lc == "captcha" || lc == "forbidden" {
		return true
	}
	for _, pat := range botWallTitlePhrases {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

func hasWAFVendorToken(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, tok := range wafTitleTokens {
		if strings.Contains(lc, tok) {
			return true
		}
	}
	return false
}

func wantsChallengeAttrs(name string) bool {
	switch name {
	case "script", "meta", "iframe", "div", "form", "section", "main", "article", "body", "span", "p", "button":
		return true
	}
	return false
}

func isChallengeScriptSrc(src string) bool {
	if src == "" {
		return false
	}
	if strings.IndexByte(src, '&') >= 0 {
		src = html.UnescapeString(src)
	}
	lc := strings.ToLower(strings.TrimSpace(src))
	for _, sub := range challengeScriptSubstrings {
		if strings.Contains(lc, sub) {
			return true
		}
	}
	return false
}

func isChallengeIframeSrc(src string) bool {
	if src == "" {
		return false
	}
	if strings.IndexByte(src, '&') >= 0 {
		src = html.UnescapeString(src)
	}
	lc := strings.ToLower(strings.TrimSpace(src))
	for _, sub := range challengeIframeSubstrings {
		if strings.Contains(lc, sub) {
			return true
		}
	}
	return false
}

func hasChallengeElementAttr(attrs map[string]string) bool {
	if id := strings.TrimSpace(attrs["id"]); id != "" {
		if strings.IndexByte(id, '&') >= 0 {
			id = html.UnescapeString(id)
		}
		lc := strings.ToLower(id)
		if challengeIDExact[lc] {
			return true
		}
		for _, pref := range challengeIDPrefixes {
			if strings.HasPrefix(lc, pref) {
				return true
			}
		}
	}
	if cls := strings.TrimSpace(attrs["class"]); cls != "" {
		if strings.IndexByte(cls, '&') >= 0 {
			cls = html.UnescapeString(cls)
		}
		for _, tok := range strings.Fields(strings.ToLower(cls)) {
			if challengeClassTokens[tok] {
				return true
			}
		}
	}
	return false
}
