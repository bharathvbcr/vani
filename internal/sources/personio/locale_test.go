package personio

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const defaultFeedEndpoint = "https://deskbird.jobs.personio.com/xml"

// localeSource answers the English feed with en and the default-locale feed
// with def (a zero Reply leaves that URL unanswered).
func localeSource(en string, def srctest.Reply) (*source, *srctest.Doer) {
	replies := map[string]srctest.Reply{feedEndpoint: {Status: 200, Body: []byte(en)}}
	if def.Status != 0 {
		replies[defaultFeedEndpoint] = def
	}
	d := srctest.New(replies)
	return &source{d: d, now: func() time.Time { return fixedNow }}, d
}

func okXML(body string) srctest.Reply { return srctest.Reply{Status: 200, Body: []byte(body)} }

// A position with no English body takes its body from the site's
// default-locale feed, matched by id; the rest of the posting is the English
// feed's.
func TestBodylessPositionTakesTheDefaultLocaleBody(t *testing.T) {
	en := feed(
		positionXML("1", "<schedule>full-time</schedule><jobDescriptions></jobDescriptions>"),
		positionXML("2", "<jobDescriptions>"+jd("Mission", "<p>English body</p>")+"</jobDescriptions>"),
	)
	def := feed(
		"<position><id>1</id><office>Berlin</office><name>Ignored name</name><jobDescriptions>"+jd("Deine Aufgaben", "<p>Deutscher Text</p>")+"</jobDescriptions></position>",
		"<position><id>2</id><name>T</name><jobDescriptions>"+jd("Mission", "<p>Default body</p>")+"</jobDescriptions></position>",
	)
	s, d := localeSource(en, okXML(def))
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings", len(got))
	}
	if want := "Role: full-time\n\nDeine Aufgaben\nDeutscher Text"; got[0].Description != want {
		t.Errorf("merged description %q, want %q", got[0].Description, want)
	}
	if got[0].Title != "T" {
		t.Errorf("title %q: the default feed must only lend the body", got[0].Title)
	}
	if !strings.Contains(got[1].Description, "English body") || strings.Contains(got[1].Description, "Default body") {
		t.Errorf("an English body was replaced: %q", got[1].Description)
	}
	urls := d.URLs()
	if len(urls) != 2 || urls[0] != feedEndpoint || urls[1] != defaultFeedEndpoint {
		t.Fatalf("requests %v, want the English then the default-locale feed", urls)
	}
}

// A board whose every position has an English body costs one request.
func TestAllEnglishBoardMakesOneRequest(t *testing.T) {
	s, d := localeSource(feed(positionXML("1", "<jobDescriptions>"+jd("A", "<p>x</p>")+"</jobDescriptions>")), okXML(feed()))
	if _, err := s.List(context.Background(), board); err != nil {
		t.Fatal(err)
	}
	if urls := d.URLs(); len(urls) != 1 {
		t.Fatalf("requests %v, want only the English feed", urls)
	}
}

// A body of markup or whitespace alone is no body.
func TestMarkupOnlyBodyAsksTheDefaultLocale(t *testing.T) {
	en := feed(positionXML("1", "<jobDescriptions>"+jd("A", " <br> <p></p> ")+"</jobDescriptions>"))
	def := feed(positionXML("1", "<jobDescriptions>"+jd("B", "<p>Text</p>")+"</jobDescriptions>"))
	s, _ := localeSource(en, okXML(def))
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Description != "B\nText" {
		t.Fatalf("description %q", got[0].Description)
	}
}

// The default-locale feed only adds text: when it fails, is not a feed, is
// over its caps, or lacks the position, the board lists as the English feed
// says, each body-less position with its role line only.
func TestDefaultLocaleFeedFailureKeepsTheEnglishListing(t *testing.T) {
	en := feed(positionXML("1", "<schedule>full-time</schedule>"), positionXML("2", "<jobDescriptions>"+jd("A", "<p>x</p>")+"</jobDescriptions>"))
	for name, def := range map[string]srctest.Reply{
		"unanswered":    {},
		"404":           {Status: 404},
		"500":           {Status: 500, Header: map[string][]string{"Retry-After": {"0"}}},
		"not xml":       okXML("{}"),
		"truncated":     okXML("<workzag-jobs><position><id>1</id>"),
		"other ids":     okXML(feed(positionXML("9", "<jobDescriptions>"+jd("A", "<p>other</p>")+"</jobDescriptions>"))),
		"also bodyless": okXML(feed(positionXML("1", ""))),
		"empty":         okXML(feed()),
		"oversized":     okXML(feed(positionXML("1", "<jobDescriptions>"+jd("A", strings.Repeat("y", 3<<10))+"</jobDescriptions>"))),
	} {
		t.Run(name, func(t *testing.T) {
			old := maxFeedBody
			maxFeedBody = 2 << 10
			defer func() { maxFeedBody = old }()
			s, _ := localeSource(en, def)
			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].Description != "Role: full-time\n\n" || !strings.Contains(got[1].Description, "x") {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// Two default-locale positions with one id: the first with a body lends it.
func TestDefaultLocaleDuplicateIDsFirstBodyWins(t *testing.T) {
	en := feed(positionXML("1", ""))
	def := feed(positionXML("1", ""), positionXML("1", "<jobDescriptions>"+jd("A", "<p>first</p>")+"</jobDescriptions>"), positionXML("1", "<jobDescriptions>"+jd("A", "<p>second</p>")+"</jobDescriptions>"))
	s, _ := localeSource(en, okXML(def))
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Description != "A\nfirst" {
		t.Fatalf("description %q", got[0].Description)
	}
}

// A run cancelled during the default-locale request stops with the context's
// error rather than listing a half-read board.
func TestDefaultLocaleRequestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.URL == feedEndpoint {
			return okXML(feed(positionXML("1", ""))), true
		}
		cancel()
		return srctest.Reply{Status: 500}, true
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(ctx, board)
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v; want context.Canceled", got, err)
	}
}

// A board that fails its row checks spends no second request.
func TestBadBoardSpendsNoDefaultLocaleRequest(t *testing.T) {
	s, d := localeSource(feed(positionXML("1", ""), "<position><id>2</id></position>"), okXML(feed()))
	if _, err := s.List(context.Background(), board); err == nil {
		t.Fatal("want an error")
	}
	if urls := d.URLs(); len(urls) != 1 {
		t.Fatalf("requests %v", urls)
	}
}

// Descriptions that start with a 2-, 3-, or 4-byte UTF-8 rune are recognized
// as non-empty on both feeds: English bodies are neither refetched nor
// overwritten, and default-locale fallback bodies are lent instead of dropped.
func TestMultibyteUTF8LeadingRuneBodies(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"2-byte umlaut", "Über uns"},
		{"3-byte bullet", "• Aufgabe"},
		{"3-byte curly quote", "“Quoted mission”"},
		{"4-byte emoji", "🚀 Launch team"},
	}
	for _, tc := range cases {
		t.Run("english/"+tc.name, func(t *testing.T) {
			en := feed(positionXML("1", "<jobDescriptions>"+jd("Mission", "<p>"+tc.body+"</p>")+"</jobDescriptions>"))
			def := feed(positionXML("1", "<jobDescriptions>"+jd("Mission", "<p>Default body</p>")+"</jobDescriptions>"))
			s, d := localeSource(en, okXML(def))
			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Description != "Mission\n"+tc.body {
				t.Fatalf("got %+v, want English body %q", got, "Mission\n"+tc.body)
			}
			if urls := d.URLs(); len(urls) != 1 {
				t.Fatalf("requests %v, want only the English feed", urls)
			}
		})
		t.Run("default-locale/"+tc.name, func(t *testing.T) {
			en := feed(positionXML("1", "<jobDescriptions></jobDescriptions>"))
			def := feed(positionXML("1", "<jobDescriptions>"+jd("Mission", "<p>"+tc.body+"</p>")+"</jobDescriptions>"))
			s, d := localeSource(en, okXML(def))
			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Description != "Mission\n"+tc.body {
				t.Fatalf("got %+v, want fallback body %q", got, "Mission\n"+tc.body)
			}
			if urls := d.URLs(); len(urls) != 2 {
				t.Fatalf("requests %v, want English and default-locale feeds", urls)
			}
		})
	}
}

// A board with skippable bad rows that is cancelled during the default-locale
// request must not report a bad-row shortfall to the sink.
func TestDefaultLocaleRequestCancelledReportsNoBadRows(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var sinkCalls int
	ctx = srcutil.WithBadRowSink(ctx, func(_ sources.Board, _ int, _ string) {
		sinkCalls++
	})
	// 1 bad row out of 10 stays within MaxGone(10) = 1 so rows.Bad skips it;
	// position 1 is bodyless so lendDefaultLocaleBodies fetches the default feed.
	positions := []string{
		positionXML("1", ""),
		`<position><id>2</id><office>Berlin</office><name>  </name></position>`,
	}
	for i := 3; i <= 10; i++ {
		positions = append(positions, positionXML(strings.Repeat("1", i), "<jobDescriptions>"+jd("A", "<p>x</p>")+"</jobDescriptions>"))
	}
	en := feed(positions...)
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.URL == feedEndpoint {
			return okXML(en), true
		}
		cancel()
		return srctest.Reply{Status: 500}, true
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(ctx, board)
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v; want context.Canceled", got, err)
	}
	if sinkCalls != 0 {
		t.Fatalf("bad-row sink called %d times on cancelled board, want 0", sinkCalls)
	}
}
