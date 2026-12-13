package jazzhr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMain(m *testing.M) {
	os.Exit(srcutil.RunWithoutWaits(m))
}

var (
	board    = sources.Board{ATS: posting.JazzHR, Token: "brightvisiontechnologies", Company: "Bright Vision Technologies"}
	noWait   = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	okText   = func(s string) srctest.Reply { return srctest.Reply{Status: 200, Body: []byte(s)} }
	robotsOK = "User-agent: *\nDisallow: /cb\n"
	listHTML = `<!doctype html><html><body class="job-board-list"><ul class="jobs-list">
		<li class="list-group-item">
			<h3 class="list-group-item-heading">
				<a href="https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer">Analytics Engineer</a>
			</h3>
		</li>
		<li class="list-group-item">
			<h3 class="list-group-item-heading">
				<a href="/apply/aGh6pP1Lol/ML-Systems-Engineer">ML Systems Engineer</a>
			</h3>
		</li>
		<li class="list-group-item">
			<a href="https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer">Duplicate Link</a>
		</li>
	</ul></body></html>`
)

func detailHTML(title, desc, date, locType, city, state string) string {
	return fmt.Sprintf(`<!doctype html><html><head>
	<script type="application/ld+json">{"@type": "Organization", "name": "Bright Vision Technologies"}</script>
	<script type="application/ld+json">{
		"@context": "http://schema.org/",
		"@type": "JobPosting",
		"title": %q,
		"description": %q,
		"datePosted": %q,
		"employmentType": "FULL_TIME",
		"jobLocationType": %q,
		"hiringOrganization": {"@type": "Organization", "name": "Bright Vision Technologies"},
		"jobLocation": {"@type": "Place", "address": {"addressLocality": %q, "addressRegion": %q, "addressCountry": "US"}}
	}</script></head><body></body></html>`, title, desc, date, locType, city, state)
}

func TestListBasic(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":      okText(listHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer": okText(
			detailHTML("Analytics Engineer", "<p>Build data pipelines.</p>", "2026-12-11", "TELECOMMUTE", "Dallas", "TX")),
		"https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer": okText(
			detailHTML("ML Systems Engineer", "<p>Build ML systems.</p>", "2026-12-10", "", "Austin", "TX")),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2", len(got))
	}
	p0 := got[0]
	wantKey0, _ := posting.JazzHRKey("brightvisiontechnologies", "OeXTxBNGsn")
	if p0.Key != wantKey0 || p0.ATS != posting.JazzHR || p0.Title != "Analytics Engineer" ||
		p0.Company != "Bright Vision Technologies" || !p0.Remote || p0.Location != "Dallas, TX, US" ||
		!strings.Contains(p0.Description, "Build data pipelines.") {
		t.Errorf("p0 = %+v", p0)
	}
	wantKey1, _ := posting.JazzHRKey("brightvisiontechnologies", "aGh6pP1Lol")
	if got[1].Key != wantKey1 || got[1].Remote || got[1].Location != "Austin, TX, US" {
		t.Errorf("p1 = %+v", got[1])
	}
}

func TestEmptyLegitimateBoardReturnsZero(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":      okText(`<html class="resumator"><div class="jobs-list">No open positions</div></html>`),
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 0 {
		t.Fatalf("got=%v err=%v, want empty non-error", got, err)
	}
}

func TestNewWithReuseDropListedAndGone(t *testing.T) {
	html := `<html class="job-board-list">
		<a href="/apply/id1111/Stored-Role">Stored Role</a>
		<a href="/apply/id2222/Sales-Intern">Sales Intern</a>
		<a href="/apply/id3333/Closed-Role">Closed Role</a>
		<a href="/apply/id4444/New-Engineer">New Engineer</a>
	</html>`
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":               okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":                    okText(html),
		"https://brightvisiontechnologies.applytojob.com/apply/id3333/Closed-Role": {Status: http.StatusGone},
		"https://brightvisiontechnologies.applytojob.com/apply/id4444/New-Engineer": okText(
			detailHTML("New Engineer", "<p>Body</p>", "2026-12-01", "", "Austin", "TX")),
	})
	k1, _ := posting.JazzHRKey("brightvisiontechnologies", "id1111")
	var reported Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting {
			return []posting.Posting{{Key: k1, ATS: posting.JazzHR, Title: "Stored Role", Description: "Cached"}}
		},
		DropListed: func(p posting.Posting) bool {
			return strings.Contains(strings.ToLower(p.Title), "intern")
		},
		Report: func(_ sources.Board, st Stats) { reported = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2", len(got))
	}
	if reported.Listed != 4 || reported.Reused != 1 || reported.Prefiltered != 1 || reported.Gone != 1 || reported.Fetched != 1 {
		t.Errorf("stats = %+v", reported)
	}
}

func TestTooManyGoneFailsBoard(t *testing.T) {
	html := `<html class="job-board-list">
		<a href="/apply/id1111/Role-A">Role A</a>
		<a href="/apply/id2222/Role-B">Role B</a>
	</html>`
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":          okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":               okText(html),
		"https://brightvisiontechnologies.applytojob.com/apply/id1111/Role-A": {Status: 404},
		"https://brightvisiontechnologies.applytojob.com/apply/id2222/Role-B": {Status: 410},
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	if _, err := s.List(context.Background(), board); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("err = %v, want gone failure", err)
	}
}

func TestRobotsEnforcement(t *testing.T) {
	for name, reply := range map[string]srctest.Reply{
		"disallows apply":   okText("User-agent: *\nDisallow: /apply\n"),
		"crawl delay > 10s": okText("User-agent: *\nCrawl-delay: 15\n"),
		"unreadable 503":    {Status: 503},
	} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				"https://brightvisiontechnologies.applytojob.com/robots.txt": reply,
			})
			s := &source{d: d, now: time.Now, wait: noWait}
			if _, err := s.List(context.Background(), board); err == nil {
				t.Fatalf("%s: expected error, got nil", name)
			}
		})
	}
}

func TestAdversarialPayloadsAndValidation(t *testing.T) {
	if New(nil).ATS() != posting.JazzHR {
		t.Fatal("wrong ATS")
	}
	if _, err := NewWith(nil, Options{}); err == nil {
		t.Fatal("NewWith without Stored should fail")
	}
	for name, b := range map[string]sources.Board{
		"wrong ats":    {ATS: posting.Greenhouse, Token: "acme"},
		"empty token":  {ATS: posting.JazzHR},
		"dot in token": {ATS: posting.JazzHR, Token: "a.b"},
		"with search":  {ATS: posting.JazzHR, Token: "acme", Search: "ml"},
		"with host":    {ATS: posting.JazzHR, Token: "acme", Host: "evil.test"},
	} {
		if _, err := New(nil).List(context.Background(), b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(nil).List(ctx, board); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: %v", err)
	}

	for name, body := range map[string]string{
		"empty":      "",
		"non jazzhr": "<html><body>502 Bad Gateway</body></html>",
	} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				"https://brightvisiontechnologies.applytojob.com/robots.txt": {Status: 404},
				"https://brightvisiontechnologies.applytojob.com/apply":      okText(body),
			})
			s := &source{d: d, now: time.Now, wait: noWait}
			if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
				t.Errorf("%s: err = %v, want ErrShape", name, err)
			}
		})
	}

	// Missing JobPosting JSON-LD fails with ErrShape.
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":          {Status: 404},
		"https://brightvisiontechnologies.applytojob.com/apply":               okText(`<html class="job-board-list"><a href="/apply/id1111/Role-A">Role A</a></html>`),
		"https://brightvisiontechnologies.applytojob.com/apply/id1111/Role-A": okText("<html><body>no jsonld</body></html>"),
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
		t.Errorf("missing jsonld: err = %v, want ErrShape", err)
	}
}

func TestSchemaOrgEdgeCases(t *testing.T) {
	graphHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@context": "https://schema.org",
		"@graph": [
			{"@type": "Organization", "name": "Bright Vision Technologies"},
			{
				"@type": "https://schema.org/JobPosting",
				"title": "Graph Analytics Engineer",
				"description": "<p>Build` + "\t" + `graph` + "\n" + `pipelines.</p>",
				"datePosted": "2026-12-11T09:45:00",
				"jobLocation": {"@type": "Place", "address": {"addressLocality": "Dallas", "addressRegion": "TX", "addressCountry": {"@type": "Country", "name": "US"}}}
			}
		]
	}</script></head><body></body></html>`
	arrayHTML := `<!doctype html><html><head><script type="application/ld+json">[
		{"@type": "schema:JobPosting",
		 "title": "Array ML Engineer",
		 "description": "<p>Train` + "\t" + `models.</p>",
		 "datePosted": "2026-12-10T11:20:00",
		 "jobLocation": {"@type": "Place", "address": {"addressLocality": "Austin", "addressRegion": "TX", "addressCountry": {"@type": "Country", "name": "US"}}}}
	]</script></head><body></body></html>`

	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":                           okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":                                okText(listHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer":  okText(graphHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer": okText(arrayHTML),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got[0].Title != "Graph Analytics Engineer" || got[0].Location != "Dallas, TX, US" ||
		!strings.Contains(got[0].Description, "Build graph pipelines.") ||
		!got[0].PostedAt.Equal(time.Date(2026, 12, 11, 9, 45, 0, 0, time.UTC)) {
		t.Errorf("p0 = %+v", got[0])
	}
	if got[1].Title != "Array ML Engineer" || got[1].Location != "Austin, TX, US" ||
		!strings.Contains(got[1].Description, "Train models.") ||
		!got[1].PostedAt.Equal(time.Date(2026, 12, 10, 11, 20, 0, 0, time.UTC)) {
		t.Errorf("p1 = %+v", got[1])
	}
}

func TestDetailBadRowIsolation(t *testing.T) {
	var list strings.Builder
	list.WriteString(`<html class="job-board-list">`)
	urls := make([]string, 10)
	for i := range urls {
		path := fmt.Sprintf("/apply/id%04d/Role-%d", i, i)
		urls[i] = "https://brightvisiontechnologies.applytojob.com" + path
		fmt.Fprintf(&list, `<a href="%s">Role %d</a>`, path, i)
	}
	list.WriteString("</html>")

	makeReplies := func(overrides map[int]srctest.Reply) *srctest.Doer {
		m := map[string]srctest.Reply{
			"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
			"https://brightvisiontechnologies.applytojob.com/apply":      okText(list.String()),
		}
		for i, u := range urls {
			if rp, ok := overrides[i]; ok {
				m[u] = rp
			} else {
				m[u] = okText(detailHTML(fmt.Sprintf("Role %d", i), "<p>Body</p>", "2026-12-01", "", "Austin", "TX"))
			}
		}
		return srctest.New(m)
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		for name, badReply := range map[string]srctest.Reply{
			"missing jobposting": okText("<html><body>no jsonld</body></html>"),
			"bad date":           okText(detailHTML("Role 0", "<p>Body</p>", "not-a-date", "", "Austin", "TX")),
		} {
			t.Run(name, func(t *testing.T) {
				var rep Stats
				s, err := NewWith(makeReplies(map[int]srctest.Reply{0: badReply}), Options{
					Stored: func(sources.Board) []posting.Posting { return nil },
					Report: func(_ sources.Board, st Stats) { rep = st },
					Wait:   noWait,
				})
				if err != nil {
					t.Fatal(err)
				}
				var reported int
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
				got, err := s.List(ctx, board)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(got) != 9 || reported != 1 || rep.Bad != 1 {
					t.Fatalf("got=%d reported=%d stats=%+v", len(got), reported, rep)
				}
			})
		}
	})

	t.Run("exceeding MaxGone fails board even with sink", func(t *testing.T) {
		bad := okText("<html><body>no jsonld</body></html>")
		s, err := NewWith(makeReplies(map[int]srctest.Reply{0: bad, 1: bad}), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {})
		if _, err := s.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
	})
}
