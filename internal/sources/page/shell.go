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
	"please wait",
	"enable javascript",
	"javascript is required",
	"requires javascript",
	"javascript must be enabled",
	"turn on javascript",
	"without javascript",
	"just a moment",
	"checking your browser",
	"initializing...",
	"initializing…",
}

// botWallHighPhrases are unambiguous WAF/challenge interstitial sentences that
// trigger bot-wall detection on their own under botWallMaxBytes.
var botWallHighPhrases = []string{
	// Challenge and JS-gate phrases shared with loadingPlaceholders.
	"please wait",
	"enable javascript",
	"javascript is required",
	"requires javascript",
	"javascript must be enabled",
	"turn on javascript",
	"without javascript",
	"just a moment",
	"checking your browser",
	// Unambiguous WAF and bot-challenge interstitials.
	"verify you are human",
	"verifying you are human",
	"verify that you are human",
	"verify you're human",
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
	"not a robot",
	"complete the captcha",
	"solve the captcha",
	"you have been blocked",
	"sorry, you have been blocked",
}

// botWallAmbiguousPhrases are terms that appear on both WAF block pages and
// legitimate security/anti-abuse job postings. They only trigger bot-wall
// detection when corroborated by structural or contextual signals.
var botWallAmbiguousPhrases = []string{
	"bot protection",
	"ddos protection",
	"captcha",
	"access denied",
	"human verification",
	"attention required",
	"unusual traffic",
	"automated access",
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
	hasMainHeading   bool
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
		mainHeadingDepth int
		hasLink          bool
		hasChallengeDOM  bool
		hasMainHeading   bool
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
			hasMainHeading:   hasMainHeading,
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
		if inMain && mainHeadingDepth > 0 {
			hasMainHeading = true
		}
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
					if mainDepth == 0 {
						mainHeadingDepth = 0
					}
				}
			case "h1", "h2", "h3", "h4", "h5", "h6":
				if mainHeadingDepth > 0 {
					mainHeadingDepth--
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
		case "h1", "h2", "h3", "h4", "h5", "h6":
			if !inHead && !sc && mainDepth > 0 {
				mainHeadingDepth++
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
	if hasHighConfidenceBotWallPhrase(m.nonChromeText) || hasHighConfidenceBotWallPhrase(m.titleText) {
		return true
	}
	ambiguous := countDistinctAmbiguousPhrases(m.nonChromeText, m.titleText)
	if ambiguous == 0 {
		return false
	}
	if ambiguous >= 2 || hasWAFVendorToken(m.titleText) {
		return true
	}
	return !m.hasJobContent()
}

func (m shellMetrics) hasJobContent() bool {
	if m.hasMainHeading && m.mainArticleBytes >= shellMinVisibleBytes {
		return true
	}
	return m.nonChromeBytes >= shellPlaceholderMaxBytes
}

// isExtractedBotWall validates owner-declared CSS-extracted title/description
// fields against bot-wall and placeholder-shell signals so generic selectors
// (such as h1/p) on a WAF interstitial still fail with ErrBotChallenge while
// legitimate concise security postings pass.
func isExtractedBotWall(m shellMetrics, title, desc string) bool {
	if m.nonChromeBytes <= botWallMaxBytes && m.hasChallengeDOM {
		return true
	}
	if hasHighConfidenceBotWallPhrase(title) {
		return true
	}
	if len(desc) <= botWallMaxBytes && hasHighConfidenceBotWallPhrase(desc) {
		return true
	}
	if m.nonChromeBytes <= botWallMaxBytes && hasHighConfidenceBotWallPhrase(m.titleText) {
		return true
	}
	if hasLoadingPlaceholder(title) {
		return true
	}
	if desc != "" && len(desc) < shellPlaceholderMaxBytes && hasLoadingPlaceholder(desc) {
		return true
	}
	ambiguousInTitle := countDistinctAmbiguousPhrases(title) > 0
	ambiguousInDesc := len(desc) <= botWallMaxBytes && countDistinctAmbiguousPhrases(desc) > 0
	if ambiguousInTitle || ambiguousInDesc {
		if hasWAFVendorToken(m.titleText) || hasWAFVendorToken(title) {
			return true
		}
		if desc != "" && len(desc) < shellMinVisibleBytes {
			return true
		}
		if isBareAmbiguousTitle(title) {
			return true
		}
	}
	if desc == "" {
		return m.isBotWall() || m.isPlaceholderShell()
	}
	return false
}

func hasLoadingPlaceholder(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "loading" || lc == "loading." || lc == "loading.." {
		return true
	}
	for _, pat := range loadingPlaceholders {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

func hasHighConfidenceBotWallPhrase(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, pat := range botWallHighPhrases {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

func countDistinctAmbiguousPhrases(texts ...string) int {
	var lower []string
	for _, s := range texts {
		if lc := strings.ToLower(strings.TrimSpace(s)); lc != "" {
			lower = append(lower, lc)
		}
	}
	if len(lower) == 0 {
		return 0
	}
	n := 0
	for _, pat := range botWallAmbiguousPhrases {
		for _, lc := range lower {
			if strings.Contains(lc, pat) {
				n++
				break
			}
		}
	}
	return n
}

func isBareAmbiguousTitle(title string) bool {
	lc := strings.Trim(strings.ToLower(strings.TrimSpace(title)), " !.:-–—|")
	if lc == "" {
		return false
	}
	for _, pat := range botWallAmbiguousPhrases {
		if lc == pat {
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
