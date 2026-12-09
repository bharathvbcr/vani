package himalayas

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

const underscoreGUID = "https://himalayas.app/companies/dikshatek-co/jobs/genai-nlp-data-scientist_remote-work"

func slugRow(guid string) string {
	return `{"title":"T","companyName":"C","guid":"` + guid + `","description":"<p>b</p>","pubDate":1794735000}`
}

// A real page carries job slugs with '_'. One such row beside good ones is
// read, not counted as a bad row (which would make the whole listing
// unreadable and stop its absent postings from closing).
func TestUnderscoreSlugRowIsRead(t *testing.T) {
	body := page(3, []string{row("1"), slugRow(underscoreGUID), row("2")})
	d := srctest.New(map[string]srctest.Reply{page1: {Status: 200, Body: []byte(body)}})
	got, err := withDoer(d).List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d postings, want 3 (the underscore row must be read)", len(got))
	}
	const want = "hm:himalayas:dikshatek-co:genai-nlp-data-scientist_remote-work"
	if got[1].Key != want || got[1].URL != underscoreGUID {
		t.Fatalf("posting key %q url %q, want key %q", got[1].Key, got[1].URL, want)
	}
}

// oldGUIDRE is the rule before '_' was admitted: the key-stability oracle.
var oldGUIDRE = regexp.MustCompile(`^https://himalayas\.app/companies/([a-z0-9](?:[a-z0-9-]{0,298}[a-z0-9])?)/jobs/([a-z0-9](?:[a-z0-9-]{0,298}[a-z0-9])?)$`)

func guidFor(company, jobSlug string) string {
	return "https://himalayas.app/companies/" + company + "/jobs/" + jobSlug
}

// Every guid the old rule accepted still matches and yields the key it
// always did, hm:himalayas:{company}:{job}.
func TestOldSlugsKeepTheirKeys(t *testing.T) {
	slugs := []string{"a", "z9", "acme-labs", "data-engineer-4821", "a--b", "0", "12345",
		"senior-machine-learning-engineer", strings.Repeat("a", 300), "a" + strings.Repeat("-", 298) + "b"}
	for _, c := range slugs {
		for _, j := range slugs {
			g := guidFor(c, j)
			if oldGUIDRE.FindStringSubmatch(g) == nil {
				t.Fatalf("test slug %q/%q not accepted by the old rule", c, j)
			}
			m := guidRE.FindStringSubmatch(g)
			if m == nil || m[1] != c || m[2] != j {
				t.Fatalf("guid %q no longer matches as %q/%q: %v", g, c, j, m)
			}
			key, err := posting.HimalayasKey(Token, m[1], m[2])
			if want := posting.Key("hm:himalayas:" + c + ":" + j); err != nil || key != want {
				t.Fatalf("key %q, %v; want %q", key, err, want)
			}
		}
	}
}

// '_' survives key building (no lower-casing or escape touches it), so slugs
// differing only by '_' versus '-' are two postings.
func TestUnderscoreAndHyphenSlugsAreDistinctKeys(t *testing.T) {
	var keys []posting.Key
	for _, j := range []string{"remote-work", "remote_work", "remote--work", "remote__work"} {
		m := guidRE.FindStringSubmatch(guidFor("acme", "role-"+j))
		if m == nil {
			t.Fatalf("slug %q not accepted", j)
		}
		k, err := posting.HimalayasKey(Token, m[1], m[2])
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	seen := map[posting.Key]bool{}
	for _, k := range keys {
		if seen[k] {
			t.Fatalf("keys collide: %v", keys)
		}
		seen[k] = true
	}
	if keys[1] != "hm:himalayas:acme:role-remote_work" {
		t.Fatalf("underscore key %q was rewritten", keys[1])
	}
}

func TestSlugRuleBounds(t *testing.T) {
	ok := map[string]string{
		"underscore inside":      guidFor("acme", "a_b"),
		"double underscore":      guidFor("acme", "a__b"),
		"mixed":                  guidFor("acme", "a_-_b"),
		"underscore in company":  guidFor("ac_me", "role"),
		"300 chars with unders.": guidFor("acme", "a"+strings.Repeat("_", 298)+"b"),
	}
	for name, g := range ok {
		if guidRE.FindStringSubmatch(g) == nil {
			t.Errorf("%s: %q rejected", name, g)
		}
	}
	bad := map[string]string{
		"leading underscore":     guidFor("acme", "_role"),
		"trailing underscore":    guidFor("acme", "role_"),
		"lone underscore":        guidFor("acme", "_"),
		"leading underscore co":  guidFor("_acme", "role"),
		"trailing underscore co": guidFor("acme_", "role"),
		"upper case":             guidFor("acme", "Role_X"),
		"percent-encoded":        guidFor("acme", "role%5Fx"),
		"percent-encoded slash":  guidFor("acme", "role%2f..%2fx"),
		"slash in job":           guidFor("acme", "a/b"),
		"slash in company":       guidFor("a/b", "role"),
		"dot dot job":            guidFor("acme", ".."),
		"dot dot in job":         guidFor("acme", "a_.._b"),
		"dot dot company":        guidFor("..", "role"),
		"traversal path":         "https://himalayas.app/companies/acme/jobs/../../x",
		"colon":                  guidFor("acme", "a_b:c"),
		"colon in company":       guidFor("ac:me", "role"),
		"empty job":              guidFor("acme", ""),
		"empty company":          guidFor("", "role"),
		"301 chars":              guidFor("acme", "a"+strings.Repeat("_", 299)+"b"),
		"301 chars company":      guidFor(strings.Repeat("a", 301), "role"),
		"other host":             "https://evil.example/companies/acme/jobs/a_b",
		"lookalike host":         "https://himalayas.app.evil.example/companies/acme/jobs/a_b",
		"http":                   "http://himalayas.app/companies/acme/jobs/a_b",
		"query suffix":           guidFor("acme", "a_b") + "?x=1",
		"fragment suffix":        guidFor("acme", "a_b") + "#x",
		"trailing slash":         guidFor("acme", "a_b") + "/",
		"newline":                guidFor("acme", "a_b") + "\n",
		"space":                  guidFor("acme", "a b"),
		"userinfo":               "https://x@himalayas.app/companies/acme/jobs/a_b",
		"extra path segment":     guidFor("acme", "a_b/c"),
		"unicode":                guidFor("acme", "r\u00f6le_x"),
	}
	for name, g := range bad {
		if guidRE.FindStringSubmatch(g) != nil {
			t.Errorf("%s: %q accepted", name, g)
		}
	}
}

// A row with a bad guid is still a row-level ErrShape, carrying no posting.
func TestBadSlugRowIsErrShape(t *testing.T) {
	for _, g := range []string{guidFor("acme", "_x"), guidFor("acme", "a%5Fb"), guidFor("acme", "a/../b")} {
		_, keep, err := job{Title: "T", CompanyName: "C", GUID: g}.posting(board, fixedNow)
		if keep || !errors.Is(err, ErrShape) {
			t.Errorf("%q: keep %v err %v, want ErrShape", g, keep, err)
		}
	}
}
