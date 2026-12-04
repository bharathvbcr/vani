package workday

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Workday serves a tenant's board on two host forms, and a stored posting's
// URL can be on either: a board that moved between them, or a detail whose
// externalUrl names the other form (PayPal's). They are the same postings
// under the same externalPath.

func TestOtherHostForm(t *testing.T) {
	for _, tc := range []struct{ host, tenant, want string }{
		{"paypal.wd1.myworkdayjobs.com", "paypal", "wd1.myworkdaysite.com"},
		{"PayPal.WD12.MyWorkdayJobs.com", "PAYPAL", "wd12.myworkdaysite.com"},
		{"wd1.myworkdaysite.com", "snapchat", "snapchat.wd1.myworkdayjobs.com"},
		{"wd108.myworkdaysite.com", "Snapchat", "snapchat.wd108.myworkdayjobs.com"},
		{"other.wd1.myworkdayjobs.com", "paypal", ""},  // another tenant's label
		{"paypal.wd1.example.com", "paypal", ""},       // not Workday
		{"paypal.wdx.myworkdayjobs.com", "paypal", ""}, // no data center number
		{"paypal.myworkdayjobs.com", "paypal", ""},
		{"wd1.myworkdaysite.com", "", ""},
		{"", "paypal", ""},
	} {
		if got := otherHostForm(tc.host, tc.tenant); got != tc.want {
			t.Errorf("otherHostForm(%q, %q) = %q, want %q", tc.host, tc.tenant, got, tc.want)
		}
	}
}

func TestStoredRowPathAcrossHostForms(t *testing.T) {
	const jobsHost = "snapchat.wd1.myworkdayjobs.com"
	for _, tc := range []struct {
		raw, host string
		want      string
		ok        bool
	}{
		// Stored on the site host, read on the jobs host.
		{"https://wd1.myworkdaysite.com/recruiting/snapchat/snap/job/a/ML_R1-1", jobsHost, "/job/a/ML_R1-1", true},
		{"https://wd1.myworkdaysite.com/en-US/recruiting/snapchat/snap/job/a/ML_R1-1", jobsHost, "/job/a/ML_R1-1", true},
		// Stored on the jobs host, read on the site host.
		{"https://snapchat.wd1.myworkdayjobs.com/snap/job/a/ML_R1-1", siteHost, "/job/a/ML_R1-1", true},
		{"https://snapchat.wd1.myworkdayjobs.com/en-US/snap/job/a/ML_R1-1", siteHost, "/job/a/ML_R1-1", true},
		// The board's own form is unchanged.
		{"https://snapchat.wd1.myworkdayjobs.com/snap/job/a/ML_R1-1", jobsHost, "/job/a/ML_R1-1", true},
		// Another data center, tenant or site is never the board's.
		{"https://wd5.myworkdaysite.com/recruiting/snapchat/snap/job/a/b", jobsHost, "", false},
		{"https://wd1.myworkdaysite.com/recruiting/othertenant/snap/job/a/b", jobsHost, "", false},
		{"https://wd1.myworkdaysite.com/recruiting/snapchat/other/job/a/b", jobsHost, "", false},
		{"https://snapchat.wd5.myworkdayjobs.com/snap/job/a/b", siteHost, "", false},
		{"https://other.wd1.myworkdayjobs.com/snap/job/a/b", siteHost, "", false},
		// The site host's shape on the jobs host, and the reverse, are not pages.
		{"https://wd1.myworkdaysite.com/snap/job/a/b", jobsHost, "", false},
		{"https://snapchat.wd1.myworkdayjobs.com/recruiting/snapchat/snap/job/a/b", siteHost, "", false},
		{"", jobsHost, "", false},
	} {
		got, ok := storedRowPath(tc.raw, tc.host, "snapchat", "snap")
		if got != tc.want || ok != tc.ok {
			t.Errorf("storedRowPath(%q, %q) = %q, %v; want %q, %v", tc.raw, tc.host, got, ok, tc.want, tc.ok)
		}
	}
}

// snapStoredOnSiteHost lists Snap's fixture board on the site host and returns
// its postings as stored, and a time on a day neither row is re-read.
func snapStoredOnSiteHost(t *testing.T) ([]posting.Posting, time.Time) {
	t.Helper()
	first, _ := newSource(snapHandler(t))
	stored, err := first.List(context.Background(), snapBoard)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range stored {
		if !strings.HasPrefix(p.URL, "https://"+siteHost+"/recruiting/") {
			t.Fatalf("fixture posting not stored on the site host: %s", p.URL)
		}
	}
	day := 0
	for srcutil.RefreshTurn("/job/Paris-France/Machine-Learning-Engineer_R0047006-1", day) ||
		srcutil.RefreshTurn("/job/Palo-Alto-California/Machine-Learning-Engineer--Level-5_Q426SWEML5-1", day) {
		day++
	}
	return stored, time.Unix(int64(day)*86400+3600, 0).UTC()
}

// The board moved to its tenant's myworkdayjobs host: the postings stored on
// the site host are reused, with no detail request.
func TestStoredOnSiteHostIsReusedOnJobsHost(t *testing.T) {
	stored, now := snapStoredOnSiteHost(t)
	const jobsHost = "snapchat.wd1.myworkdayjobs.com"
	b := snapBoard
	b.Host = jobsHost
	var st Stats
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method == "POST" {
			return ok(read(t, "snap_list.json")), r.URL == "https://"+jobsHost+"/wday/cxs/snapchat/snap/jobs"
		}
		t.Errorf("detail request for a stored posting: %s", r.URL)
		return srctest.Reply{}, false
	})
	s := &source{d: d, now: func() time.Time { return now }, opt: &Options{
		Stored: func(sources.Board) []posting.Posting { return stored },
		Report: func(_ sources.Board, x Stats) { st = x },
	}}
	out, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || st.Reused != 2 || st.Fetched != 0 {
		t.Fatalf("got %d postings, %d reused, %d fetched; want 2, 2, 0", len(out), st.Reused, st.Fetched)
	}
}

// The run that showed it: one stored posting on the old host form, one new
// row, and the new row's detail answered 429. The stored posting matches, so
// the new row is left for a later run (deferrable) and the listing is kept;
// before, the stored posting matched nothing, the row could not be deferred,
// and the 429 failed the board.
func TestDetail429KeepsListingAfterHostFormMove(t *testing.T) {
	restore := srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	defer restore()
	stored, now := snapStoredOnSiteHost(t)
	const jobsHost = "snapchat.wd1.myworkdayjobs.com"
	b := snapBoard
	b.Host = jobsHost
	keep := stored[:1] // the Paris posting is stored; the Palo Alto row is new
	var st Stats
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method == "POST" {
			return ok(read(t, "snap_list.json")), r.URL == "https://"+jobsHost+"/wday/cxs/snapchat/snap/jobs"
		}
		return srctest.Reply{Status: http.StatusTooManyRequests}, true
	})
	s := &source{d: d, now: func() time.Time { return now }, opt: &Options{
		Stored: func(sources.Board) []posting.Posting { return keep },
		Report: func(_ sources.Board, x Stats) { st = x },
	}}
	out, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatalf("a detail 429 failed the board: %v", err)
	}
	if len(out) != 1 || out[0].Key != keep[0].Key || st.Reused != 1 || st.Unanswered != 1 {
		t.Fatalf("got %d postings (%v), %d reused, %d unanswered; want the stored one, 1 reused, 1 unanswered",
			len(out), out, st.Reused, st.Unanswered)
	}
}

// PayPal's shape: the board reads its tenant's myworkdayjobs host, and the
// detail's externalUrl names the site host, so that is the URL stored. The
// next run's listing must reuse it, not fetch the detail again.
func TestExternalURLOnTheOtherHostFormIsReusedNextRun(t *testing.T) {
	const (
		jobsHost = "paypal.wd1.myworkdayjobs.com"
		listURL  = "https://" + jobsHost + "/wday/cxs/paypal/jobs/jobs"
		path     = "/job/San-Jose-California/Staff-ML-Engineer_R0139050"
		external = "https://wd1.myworkdaysite.com/recruiting/paypal/jobs" + path
	)
	b := sources.Board{ATS: posting.Workday, Token: "paypal/jobs", Company: "PayPal", Host: jobsHost}
	list := `{"total":1,"jobPostings":[{"title":"Staff ML Engineer","externalPath":"` + path + `","locationsText":"San Jose, California"}]}`
	detail := `{"jobPostingInfo":{"jobReqId":"R0139050","title":"Staff ML Engineer","location":"San Jose, California","jobDescription":"<p>Build models</p>","externalUrl":"` + external + `"}}`
	details := 0
	handler := func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method == "POST" {
			return ok(list), r.URL == listURL
		}
		details++
		return ok(detail), r.URL == "https://"+jobsHost+"/wday/cxs/paypal/jobs"+path
	}
	first, _ := newSource(handler)
	stored, err := first.List(context.Background(), b)
	if err != nil || len(stored) != 1 || stored[0].URL != external {
		t.Fatalf("first run: %v, %v; want one posting stored at %s", stored, err, external)
	}
	day := 0
	for srcutil.RefreshTurn(path, day) {
		day++
	}
	now := time.Unix(int64(day)*86400+3600, 0).UTC()
	details = 0
	var st Stats
	s := &source{d: srctest.NewFunc(handler), now: func() time.Time { return now }, opt: &Options{
		Stored: func(sources.Board) []posting.Posting { return stored },
		Report: func(_ sources.Board, x Stats) { st = x },
	}}
	out, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || st.Reused != 1 || details != 0 {
		t.Fatalf("second run: %d postings, %d reused, %d detail requests; want 1, 1, 0", len(out), st.Reused, details)
	}
}
