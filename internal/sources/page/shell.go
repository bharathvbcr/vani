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

// strongBotWallPhrases are unambiguous WAF, bot-challenge, and JS-gate
// interstitial phrases that do not appear in ordinary job descriptions.
var strongBotWallPhrases = []string{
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

// ambiguousBotWallPhrases are keywords that appear in both WAF interstitials
// and legitimate security, infrastructure, or trust-and-safety job postings.
// They only trigger bot-wall classification when corroborated by a structural
// challenge signal (challenge markup, meta refresh, or an interstitial title).
var ambiguousBotWallPhrases = []string{
	"human verification",
	"attention required",
	"access denied",
	"ddos protection",
	"bot protection",
	"captcha",
	"unusual traffic",
	"automated access",
}

// challengeTitlePrefixes are interstitial <title> prefixes that corroborate an
// ambiguous bot-wall phrase without matching role titles such as
// "Senior Security Engineer — Bot & DDoS Protection".
var challengeTitlePrefixes = []string{
	"access denied",
	"attention required",
	"human verification",
	"ddos protection",
	"bot protection",
	"security check",
	"robot or human",
	"are you a robot",
	"pardon our interruption",
	"one more step",
}

// challengeMarkupMarkers are well-known WAF/CAPTCHA widget markers in HTML tag
// attributes (<script>, <iframe>, <form>, <div>, <section>).
var challengeMarkupMarkers = []string{
	"cdn-cgi/challenge-platform",
	"cf-challenge",
	"cf_chl_",
	"cf-turnstile",
	"cf-browser-verification",
	"challenge-form",
	"challenge-running",
	"px-captcha",
	"captcha-delivery",
	"datadome",
	"g-recaptcha",
	"h-captcha",
	"hcaptcha",
	"arkoselabs",
	"funcaptcha",
	"aws-waf",
	"awswaf",
}

type shellMetrics struct {
	hasLink            bool
	hasChallengeMarkup bool
	hasMetaRefresh     bool
	totalBytes         int
	chromeBytes        int
	mainArticleBytes   int
	nonChromeBytes     int
	nonChromeText      string
	titleText          string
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
		inHead             bool
		navDepth           int
		headerDepth        int
		footerDepth        int
		mainDepth          int
		hasLink            bool
		hasChallengeMarkup bool
		hasMetaRefresh     bool
		totalBytes         int
		chromeBytes        int
		mainArticleBytes   int
		nonChromeBytes     int
		nonChrome          strings.Builder
		titleText          string
	)

	finish := func() shellMetrics {
		return shellMetrics{
			hasLink:            hasLink,
			hasChallengeMarkup: hasChallengeMarkup,
			hasMetaRefresh:     hasMetaRefresh,
			totalBytes:         totalBytes,
			chromeBytes:        chromeBytes,
			mainArticleBytes:   mainArticleBytes,
			nonChromeBytes:     nonChromeBytes,
			nonChromeText:      nonChrome.String(),
			titleText:          titleText,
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
		attrs, end, ok := parseAttrs(doc, k, name == "a")
		if !ok {
			break
		}
		sc := selfClosed(doc, k, end)
		if !hasChallengeMarkup && (name == "script" || name == "iframe" || name == "form" || name == "div" || name == "section") {
			if hasChallengeMarkupAttr(doc[k:end]) {
				hasChallengeMarkup = true
			}
		}
		if !hasMetaRefresh && name == "meta" && hasMetaRefreshAttr(doc[k:end]) {
			hasMetaRefresh = true
		}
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
		case "script", "style", "noscript", "template", "svg", "math":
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
	if hasStrongBotWallPhrase(m.nonChromeText) || hasStrongBotWallPhrase(m.titleText) {
		return true
	}
	if hasAmbiguousBotWallPhrase(m.nonChromeText) || hasAmbiguousBotWallPhrase(m.titleText) {
		return m.hasChallengeMarkup || m.hasMetaRefresh || hasChallengeTitle(m.titleText)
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

func hasStrongBotWallPhrase(s string) bool {
	return hasAnyPhrase(s, strongBotWallPhrases)
}

func hasAmbiguousBotWallPhrase(s string) bool {
	return hasAnyPhrase(s, ambiguousBotWallPhrases)
}

func hasAnyPhrase(s string, phrases []string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, pat := range phrases {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}

// hasChallengeTitle reports whether title resembles a WAF or bot-challenge
// interstitial title (e.g. "Access Denied", "Attention Required! | Cloudflare",
// "DDoS protection by Cloudflare") rather than a job posting title.
func hasChallengeTitle(title string) bool {
	lc := strings.ToLower(strings.TrimSpace(title))
	if lc == "" {
		return false
	}
	for _, prefix := range challengeTitlePrefixes {
		if !strings.HasPrefix(lc, prefix) {
			continue
		}
		rest := lc[len(prefix):]
		if rest == "" {
			return true
		}
		switch rest[0] {
		case '!', '?', '|', '-', ':', '.', '/':
			return true
		}
		if strings.HasPrefix(rest, " |") || strings.HasPrefix(rest, " -") ||
			strings.HasPrefix(rest, " —") || strings.HasPrefix(rest, " –") ||
			strings.HasPrefix(rest, " by ") || strings.HasPrefix(rest, "—") ||
			strings.HasPrefix(rest, "–") {
			return true
		}
	}
	return false
}

func hasChallengeMarkupAttr(rawAttrs string) bool {
	for _, marker := range challengeMarkupMarkers {
		if htmltext.IndexFold(rawAttrs, marker) >= 0 {
			return true
		}
	}
	return false
}

func hasMetaRefreshAttr(rawAttrs string) bool {
	return htmltext.IndexFold(rawAttrs, "http-equiv") >= 0 &&
		htmltext.IndexFold(rawAttrs, "refresh") >= 0
}

// extractedLooksLikeChallenge reports whether owner-declared extracted title or
// description fields themselves hold bot-challenge or loading-placeholder text.
func extractedLooksLikeChallenge(title, desc string) bool {
	if hasStrongBotWallPhrase(title) || hasLoadingPlaceholder(title) || hasChallengeTitle(title) {
		return true
	}
	if len(desc) <= botWallMaxBytes && hasStrongBotWallPhrase(desc) {
		return true
	}
	if len(desc) < shellPlaceholderMaxBytes && hasLoadingPlaceholder(desc) {
		return true
	}
	return false
}
