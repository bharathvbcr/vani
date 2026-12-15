package jazzhr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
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
	const robotsURL = "https://brightvisiontechnologies.applytojob.com/robots.txt"
	for name, tc := range map[string]struct {
		reply   srctest.Reply
		wantErr error
	}{
		"disallows apply":       {reply: okText("User-agent: *\nDisallow: /apply\n")},
		"crawl delay > 10s":     {reply: okText("User-agent: *\nCrawl-delay: 15\n"), wantErr: page.ErrCrawlDelayTooLong},
		"malformed crawl delay": {reply: okText("User-agent: *\nCrawl-delay: soon\n")},
		"unreadable 503":        {reply: srctest.Reply{Status: 503}},
	} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				robotsURL: tc.reply,
				"https://brightvisiontechnologies.applytojob.com/apply": okText(listHTML),
				"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer": okText(
					detailHTML("Analytics Engineer", "<p>Build data pipelines.</p>", "2026-12-11", "TELECOMMUTE", "Dallas", "TX")),
				"https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer": okText(
					detailHTML("ML Systems Engineer", "<p>Build ML systems.</p>", "2026-12-10", "", "Austin", "TX")),
			})
			s := &source{d: d, now: time.Now, wait: noWait}
			_, err := s.List(srcutil.WithRetryBudget(context.Background(), 0), board)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: err = %v, want %v", name, err, tc.wantErr)
			}
			if urls := d.URLs(); len(urls) != 1 || urls[0] != robotsURL {
				t.Fatalf("%s: requested %v, want only [%s]", name, urls, robotsURL)
			}
		})
	}
}

func TestCrawlDelayPacing(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt": okText("User-agent: *\nCrawl-delay: 5\n"),
		"https://brightvisiontechnologies.applytojob.com/apply":      okText(listHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer": okText(
			detailHTML("Analytics Engineer", "<p>Build data pipelines.</p>", "2026-12-11", "TELECOMMUTE", "Dallas", "TX")),
		"https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer": okText(
			detailHTML("ML Systems Engineer", "<p>Build ML systems.</p>", "2026-12-10", "", "Austin", "TX")),
	})
	var waits []time.Duration
	s := &source{
		d:   d,
		now: time.Now,
		wait: func(_ context.Context, dur time.Duration) error {
			waits = append(waits, dur)
			return nil
		},
	}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d postings, err %v", len(got), err)
	}
	// 4 requests (robots.txt, /apply, 2 details) -> 3 waits, each 5s.
	if len(waits) != 3 {
		t.Fatalf("got %d waits (%v), want 3", len(waits), waits)
	}
	for i, w := range waits {
		if w != 5*time.Second {
			t.Errorf("wait[%d] = %s, want 5s", i, w)
		}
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

	for name, tc := range map[string]struct {
		body             string
		wantBotChallenge bool
	}{
		"empty": {
			body: "",
		},
		"non jazzhr": {
			body: "<html><body>502 Bad Gateway</body></html>",
		},
		"generic error echoing host": {
			body: "<html><body><h1>Service Temporarily Unavailable</h1><p>brightvisiontechnologies.applytojob.com is temporarily unavailable.</p></body></html>",
		},
		"cloudflare challenge echoing host": {
			body:             "<html><head><title>Just a moment...</title></head><body><h1>Checking your browser before accessing brightvisiontechnologies.applytojob.com</h1><p>Enable JavaScript and cookies to continue.</p></body></html>",
			wantBotChallenge: true,
		},
		"waf challenge echoing jazzhr marker": {
			body:             `<html><head><title>Attention Required!</title></head><body class="jobs-list"><p>Verify you are human to access brightvisiontechnologies.applytojob.com</p></body></html>`,
			wantBotChallenge: true,
		},
		"loading placeholder": {
			body:             `<html><body class="resumator"><div class="jobs-list">Loading jobs...</div></body></html>`,
			wantBotChallenge: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				"https://brightvisiontechnologies.applytojob.com/robots.txt": {Status: 404},
				"https://brightvisiontechnologies.applytojob.com/apply":      okText(tc.body),
			})
			s := &source{d: d, now: time.Now, wait: noWait}
			_, err := s.List(context.Background(), board)
			if !errors.Is(err, ErrShape) {
				t.Errorf("%s: err = %v, want ErrShape", name, err)
			}
			if got := errors.Is(err, page.ErrBotChallenge); got != tc.wantBotChallenge {
				t.Errorf("%s: errors.Is(err, page.ErrBotChallenge) = %v, want %v (err = %v)", name, got, tc.wantBotChallenge, err)
			}
		})
	}

	// Detail redirects to another job, another host, http, non-default port,
	// or non-job path fail with ErrShape.
	for name, tc := range map[string]struct {
		dest       string
		badRowOnly bool
	}{
		"redirect another job":      {dest: "https://brightvisiontechnologies.applytojob.com/apply/other999/Other-Role", badRowOnly: true},
		"redirect another host":     {dest: "https://other.applytojob.com/apply/id1111/Role-A"},
		"redirect look-alike host":  {dest: "https://brightvisiontechnologies.applytojob.com.evil.test/apply/id1111/Role-A"},
		"redirect http":             {dest: "http://brightvisiontechnologies.applytojob.com/apply/id1111/Role-A"},
		"redirect non-default port": {dest: "https://brightvisiontechnologies.applytojob.com:8443/apply/id1111/Role-A"},
		"redirect non-job path":     {dest: "https://brightvisiontechnologies.applytojob.com/login"},
		"redirect dot slug":         {dest: "https://brightvisiontechnologies.applytojob.com/apply/id1111/.."},
	} {
		t.Run(name, func(t *testing.T) {
			jobURL := "https://brightvisiontechnologies.applytojob.com/apply/id1111/Role-A"
			d := followed{
				d: srctest.New(map[string]srctest.Reply{
					"https://brightvisiontechnologies.applytojob.com/robots.txt": {Status: 404},
					"https://brightvisiontechnologies.applytojob.com/apply":      okText(`<html class="job-board-list"><a href="/apply/id1111/Role-A">Role A</a></html>`),
					jobURL: okText(detailHTML("Other Role", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
				}),
				to: map[string]string{jobURL: tc.dest},
			}
			s := &source{d: d, now: time.Now, wait: noWait}
			if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
				t.Errorf("%s: err = %v, want ErrShape", name, err)
			}
			if !tc.badRowOnly {
				var reported int
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
				if _, err := s.List(ctx, board); !errors.Is(err, ErrShape) {
					t.Errorf("%s with sink: err = %v, want ErrShape", name, err)
				}
				if reported != 0 {
					t.Errorf("%s with sink: reported %d bad rows, want 0", name, reported)
				}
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

type followed struct {
	d  *srctest.Doer
	to map[string]string
}

func (f followed) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := f.d.Do(ctx, req)
	if dest, hit := f.to[req.URL.String()]; hit && resp != nil {
		u, perr := url.Parse(dest)
		if perr != nil {
			return nil, perr
		}
		resp.Request = &http.Request{Method: req.Method, URL: u}
	}
	return resp, err
}

func TestDetailRedirectSameJobAndGone(t *testing.T) {
	for name, goneDest := range map[string]string{
		"sent back to /apply": "https://brightvisiontechnologies.applytojob.com/apply",
		"sent back to /":      "https://brightvisiontechnologies.applytojob.com/",
	} {
		t.Run(name, func(t *testing.T) {
			html := `<html class="job-board-list">
				<a href="/apply/id1111/Old-Slug">Renamed Role</a>
				<a href="/apply/id2222/Closed-Role">Closed Role</a>
			</html>`
			job1URL := "https://brightvisiontechnologies.applytojob.com/apply/id1111/Old-Slug"
			job2URL := "https://brightvisiontechnologies.applytojob.com/apply/id2222/Closed-Role"
			d := followed{
				d: srctest.New(map[string]srctest.Reply{
					"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
					"https://brightvisiontechnologies.applytojob.com/apply":      okText(html),
					job1URL: okText(detailHTML("Renamed Role", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
					job2URL: okText(html),
				}),
				to: map[string]string{
					job1URL: "https://brightvisiontechnologies.applytojob.com/apply/id1111/New-Slug",
					job2URL: goneDest,
				},
			}
			var reported Stats
			s, err := NewWith(d, Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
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
			if len(got) != 1 || got[0].Title != "Renamed Role" {
				t.Fatalf("got = %+v, want 1 posting (Renamed Role)", got)
			}
			if reported.Listed != 2 || reported.Fetched != 1 || reported.Gone != 1 || reported.Bad != 0 {
				t.Errorf("stats = %+v, want Listed=2 Fetched=1 Gone=1 Bad=0", reported)
			}
		})
	}
}

// A detail page redirected to another job on the same board is that one row's
// fault: with a sink it is skipped within the bound, not the board's failure.
func TestDetailRedirectToAnotherJobIsBadRow(t *testing.T) {
	const n = 10
	var list strings.Builder
	list.WriteString(`<html class="job-board-list"><ul>`)
	replies := map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
	}
	for i := 0; i < n; i++ {
		path := fmt.Sprintf("/apply/job%04d/Role-%d", i, i)
		loc := "https://brightvisiontechnologies.applytojob.com" + path
		fmt.Fprintf(&list, `<li><a href="%s">Role %d</a></li>`, path, i)
		replies[loc] = okText(detailHTML(fmt.Sprintf("Role %d", i), "<p>Desc</p>", "2026-12-01", "", "Austin", "TX"))
	}
	list.WriteString(`</ul></html>`)
	replies["https://brightvisiontechnologies.applytojob.com/apply"] = okText(list.String())
	d := followed{
		d: srctest.New(replies),
		to: map[string]string{
			"https://brightvisiontechnologies.applytojob.com/apply/job0000/Role-0": "https://brightvisiontechnologies.applytojob.com/apply/job9999/Merged-Role",
		},
	}
	var reported Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, st Stats) { reported = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, c int, _ string) { skipped += c })
	got, err := s.List(ctx, board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != n-1 || skipped != 1 || reported.Bad != 1 {
		t.Fatalf("got %d postings, sink %d, stats %+v; want %d, 1, Bad=1", len(got), skipped, reported, n-1)
	}
	// Without a sink the same redirect still fails the board.
	s2 := &source{d: d, now: time.Now, wait: noWait}
	if _, err := s2.List(context.Background(), board); !errors.Is(err, ErrShape) {
		t.Fatalf("without sink: err = %v, want ErrShape", err)
	}
}

func TestDetailBadRowIsolation(t *testing.T) {
	const n = 10
	var list strings.Builder
	list.WriteString(`<html class="job-board-list"><ul>`)
	urls := make([]string, n)
	for i := 0; i < n; i++ {
		path := fmt.Sprintf("/apply/job%04d/Role-%d", i, i)
		urls[i] = "https://brightvisiontechnologies.applytojob.com" + path
		fmt.Fprintf(&list, `<li><a href="%s">Role %d</a></li>`, path, i)
	}
	list.WriteString(`</ul></html>`)

	makeSource := func(overrides map[int]srctest.Reply) (sources.Source, *[]Stats) {
		replies := map[string]srctest.Reply{
			"https://brightvisiontechnologies.applytojob.com/robots.txt": okText(robotsOK),
			"https://brightvisiontechnologies.applytojob.com/apply":      okText(list.String()),
		}
		for i, u := range urls {
			if rep, ok := overrides[i]; ok {
				replies[u] = rep
				continue
			}
			replies[u] = okText(detailHTML(fmt.Sprintf("Role %d", i), "<p>Desc</p>", "2026-12-01", "", "Austin", "TX"))
		}
		var reps []Stats
		s, err := NewWith(srctest.New(replies), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, &reps
	}

	badDate := okText(detailHTML("Role", "<p>Desc</p>", "not-a-date", "", "Austin", "TX"))

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		s, reps := makeSource(map[int]srctest.Reply{0: badDate})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != n-1 {
			t.Fatalf("got %d postings, want %d", len(got), n-1)
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails closed", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: badDate})
		if _, err := s.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: badDate, 1: badDate})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		if _, err := s.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("missing JobPosting fails the board even with sink", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: okText("<html><body>no jsonld</body></html>")})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		if _, err := s.List(ctx, board); !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on missing JobPosting, got %d", reported)
		}
	})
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

func TestLocationFallbacks(t *testing.T) {
	plainLocHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@type": "JobPosting",
		"title": "Plain Location Role",
		"description": "<p>Desc.</p>",
		"datePosted": "2026-12-11",
		"jobLocation": "Dallas, TX"
	}</script></head><body></body></html>`
	namedLocHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@type": "JobPosting",
		"title": "Named Location Role",
		"description": "<p>Desc.</p>",
		"datePosted": "2026-12-10",
		"jobLocation": {"@type": "Place", "name": "Austin Office", "address": {"@type": "PostalAddress"}}
	}</script></head><body></body></html>`

	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":                           okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":                                okText(listHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer":  okText(plainLocHTML),
		"https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer": okText(namedLocHTML),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got[0].Location != "Dallas, TX" {
		t.Errorf("p0.Location = %q, want %q", got[0].Location, "Dallas, TX")
	}
	if got[1].Location != "Austin Office" {
		t.Errorf("p1.Location = %q, want %q", got[1].Location, "Austin Office")
	}
}

func TestDetailHandlesLongScriptsCommentsAndQuotedAngles(t *testing.T) {
	page := `<!doctype html><html><head>` +
		`<script data-track="` + strings.Repeat("z", 2048) + `">var x=1;</script>` +
		`<!-- <script type="application/ld+json">{"@type":"JobPosting","title":"Commented"}</script> -->` +
		`<script data-expr="a>b" type="application/ld+json">{
			"@type": "JobPosting",
			"title": "Resilient JazzHR Role",
			"description": "<p>Build pipelines.</p>",
			"datePosted": "2026-12-11",
			"jobLocation": "Dallas, TX"
		}</script></head><body></body></html>`

	oneList := `<!doctype html><html><body class="job-board-list"><ul class="jobs-list">
		<li><a href="/apply/OeXTxBNGsn/Analytics-Engineer">Analytics Engineer</a></li>
	</ul></body></html>`
	d := srctest.New(map[string]srctest.Reply{
		"https://brightvisiontechnologies.applytojob.com/robots.txt":                          okText(robotsOK),
		"https://brightvisiontechnologies.applytojob.com/apply":                               okText(oneList),
		"https://brightvisiontechnologies.applytojob.com/apply/OeXTxBNGsn/Analytics-Engineer": okText(page),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 || got[0].Title != "Resilient JazzHR Role" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
