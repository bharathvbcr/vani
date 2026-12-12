package page

import (
	"html"
	"net/http"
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

var botWallPhrases = []string{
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
	// Common WAF and bot-challenge interstitials.
	"verify you are human",
	"verifying you are human",
	"verify that you are human",
	"verify you're human",
	"human verification",
	"attention required",
	"access denied",
	"access to this page has been denied",
	"ddos protection",
	"bot protection",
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
	"captcha",
	"unusual traffic",
	"automated access",
	"you have been blocked",
	"sorry, you have been blocked",
}

// highConfidenceBotWallPhrases are interstitial phrases specific to bot walls
// and JS gates, excluding security-domain terms ("ddos protection", "bot
// protection", "captcha", "access denied") that routinely appear in genuine
// short security job postings.
var highConfidenceBotWallPhrases = []string{
	"please wait",
	"enable javascript",
	"javascript is required",
	"requires javascript",
	"javascript must be enabled",
	"turn on javascript",
	"without javascript",
	"just a moment",
	"checking your browser",
	"verify you are human",
	"verifying you are human",
	"verify that you are human",
	"verify you're human",
	"human verification",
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
	"not a robot",
	"complete the captcha",
	"solve the captcha",
	"unusual traffic",
	"automated access",
	"you have been blocked",
	"sorry, you have been blocked",
}

var challengeIframeMarkers = []string{
	"captcha",
	"recaptcha",
	"hcaptcha",
	"turnstile",
	"challenges.cloudflare.com",
	"arkoselabs",
	"funcaptcha",
	"geetest",
	"datadome",
	"px-captcha",
	"aws-waf",
	"challenge",
}

var challengeFormMarkers = []string{
	"challenge-form",
	"cf-challenge",
	"captcha",
	"recaptcha",
	"hcaptcha",
	"turnstile",
	"bot-challenge",
	"__cf_chl",
	"cdn-cgi/challenge",
}

type shellMetrics struct {
	hasLink          bool
	hasChallengeDOM  bool
	totalBytes       int
	chromeBytes      int
	mainArticleBytes int
	headingBytes     int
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
	return inspectShell(doc).isListingBotWall()
}

// isPostingBotWall reports whether a posting page is a bot challenge or WAF
// interstitial using HTTP status, challenge DOM markers (captcha iframe,
// challenge form, or <meta http-equiv="refresh">), or a high-confidence
// interstitial phrase with no semantic job content (<main>, <article>, or
// heading plus body text). StatusCode 0 falls back to DOM signals only.
func isPostingBotWall(doc string, statusCode int) bool {
	return inspectShell(doc).isPostingBotWall(statusCode)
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
		headingDepth     int
		hasLink          bool
		hasChallengeDOM  bool
		totalBytes       int
		chromeBytes      int
		mainArticleBytes int
		headingBytes     int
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
			headingBytes:     headingBytes,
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
				if headingDepth > 0 {
					if headingBytes > 0 {
						headingBytes++
					}
					headingBytes += n
				}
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
			case "h1", "h2", "h3":
				if headingDepth > 0 {
					headingDepth--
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
		keepAttrs := name == "a" || name == "iframe" || name == "form" || name == "meta"
		attrs, end, ok := parseAttrs(doc, k, keepAttrs)
		if !ok {
			break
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
		case "h1", "h2", "h3":
			if !inHead && !sc && navDepth == 0 && headerDepth == 0 && footerDepth == 0 {
				headingDepth++
			}
		case "meta":
			if strings.EqualFold(strings.TrimSpace(attrs["http-equiv"]), "refresh") {
				hasChallengeDOM = true
			}
		case "iframe":
			if !inHead && isChallengeIframe(attrs) {
				hasChallengeDOM = true
			}
		case "form":
			if !inHead && isChallengeForm(attrs) {
				hasChallengeDOM = true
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
	return m.isListingBotWall()
}

func (m shellMetrics) isListingBotWall() bool {
	if m.hasChallengeDOM {
		return true
	}
	if m.nonChromeBytes > botWallMaxBytes {
		return false
	}
	return hasBotWallPhrase(m.nonChromeText) || hasBotWallPhrase(m.titleText)
}

func (m shellMetrics) isPostingBotWall(statusCode int) bool {
	if isChallengeStatus(statusCode) {
		return true
	}
	if m.hasChallengeDOM {
		return true
	}
	if m.nonChromeBytes > botWallMaxBytes {
		return false
	}
	if m.hasSemanticJobContent() {
		return false
	}
	return hasHighConfidenceBotWallPhrase(m.nonChromeText) || hasHighConfidenceBotWallPhrase(m.titleText)
}

func (m shellMetrics) hasSemanticJobContent() bool {
	return m.mainArticleBytes > 0 || (m.headingBytes > 0 && m.nonChromeBytes > m.headingBytes)
}

func isChallengeStatus(statusCode int) bool {
	if statusCode == 0 {
		return false
	}
	switch statusCode {
	case http.StatusAccepted, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	}
	return statusCode >= 400
}

func isChallengeIframe(attrs map[string]string) bool {
	for _, key := range []string{"src", "title", "id", "class"} {
		val := htmltext.LowerASCII(strings.TrimSpace(attrs[key]))
		if val == "" {
			continue
		}
		for _, marker := range challengeIframeMarkers {
			if strings.Contains(val, marker) {
				return true
			}
		}
	}
	return false
}

func isChallengeForm(attrs map[string]string) bool {
	for _, key := range []string{"id", "class", "action"} {
		val := htmltext.LowerASCII(strings.TrimSpace(attrs[key]))
		if val == "" {
			continue
		}
		for _, marker := range challengeFormMarkers {
			if strings.Contains(val, marker) {
				return true
			}
		}
	}
	return false
}

func hasHighConfidenceBotWallPhrase(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, pat := range highConfidenceBotWallPhrases {
		if strings.Contains(lc, pat) {
			return true
		}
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

func hasBotWallPhrase(s string) bool {
	lc := strings.ToLower(strings.TrimSpace(s))
	if lc == "" {
		return false
	}
	for _, pat := range botWallPhrases {
		if strings.Contains(lc, pat) {
			return true
		}
	}
	return false
}
