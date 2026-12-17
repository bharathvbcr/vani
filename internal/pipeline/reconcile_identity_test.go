package pipeline

import (
	"fmt"
	"hash/fnv"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

var lvBoard = sources.Board{ATS: posting.Lever, Token: "acmelv", Company: "Acme"}

// roleReq is a requisition id the same role (title and place) has on every
// ATS, as a company that lists one requisition on two boards gives it. The
// helpers below put it in a posting's link when a test names none, so two
// postings of one role share an id (rule 2 folds them) and a different role
// does not. roleLink is that link; its path is per-posting, so only the id
// ties two of them (rule 1 needs the whole link to match).
// foldAlnum keeps a string's letters and digits, lower case: the same role
// written two ways ("engineer 1!", "Engineer 1") has one requisition.
func foldAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func roleReq(title, loc string) string {
	h := fnv.New32a()
	h.Write([]byte(foldAlnum(title) + "|" + foldAlnum(loc)))
	return fmt.Sprintf("RQ%08x", h.Sum32())
}

func roleLink(host, id, title, loc string) string {
	return "https://" + host + "/job/" + id + "?req_id=" + roleReq(title, loc)
}

func ghJob(t *testing.T, id, title, loc, url string) posting.Posting {
	t.Helper()
	k, err := posting.GreenhouseKey("acme", id)
	if err != nil {
		t.Fatal(err)
	}
	if url == "" {
		url = roleLink("boards.greenhouse.io", id, title, loc)
	}
	return posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
}

func lvJob(t *testing.T, id, title, loc, url string) posting.Posting {
	t.Helper()
	k, err := posting.LeverKey("acmelv", id)
	if err != nil {
		t.Fatal(err)
	}
	if url == "" {
		url = roleLink("jobs.lever.co", id, title, loc)
	}
	return posting.Posting{Key: k, ATS: posting.Lever, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
}

// ghBare and lvBare are the same postings with no requisition id anywhere: a
// key, a company, a title and a place, and a link that names no job.
func ghBare(t *testing.T, id, title, loc string) posting.Posting {
	p := ghJob(t, id, title, loc, "https://boards.greenhouse.io/acme")
	return p
}

func lvBare(t *testing.T, id, title, loc string) posting.Posting {
	p := lvJob(t, id, title, loc, "https://jobs.lever.co/acmelv")
	return p
}

func reconcileOne(t *testing.T, l ledger.Ledger, b sources.Board, now time.Time, ps ...posting.Posting) Summary {
	t.Helper()
	s, err := Reconcile(ctx, l, b, ps, now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantDuplicate(t *testing.T, l ledger.Ledger, dup, of posting.Key) {
	t.Helper()
	r := rec(t, l, dup)
	if r.Status != posting.Duplicate || r.Annotations[DuplicateOfKey] != string(of) {
		t.Fatalf("%s: %s %v, want a duplicate of %s", dup, r.Status, r.Annotations, of)
	}
}

func wantLive(t *testing.T, l ledger.Ledger, ks ...posting.Key) {
	t.Helper()
	for _, k := range ks {
		if r := rec(t, l, k); r.Status != posting.Live {
			t.Fatalf("%s: %s %v, want live", k, r.Status, r.Annotations)
		}
	}
}

// One role listed on two ATSes is one job: the later-ranked record is the
// duplicate, whichever board ran first.
func TestSameRoleOnTwoATSesIsOneDuplicate(t *testing.T) {
	gh := func(t *testing.T) posting.Posting { return ghJob(t, "1", "Staff Engineer", "Remote", "") }
	lv := func(t *testing.T) posting.Posting { return lvJob(t, "a1", "Staff Engineer", "Remote", "") }
	t.Run("gh then lv, one shared time", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, board, t0, gh(t))
		s := reconcileOne(t, l, lvBoard, t0, lv(t))
		if s.Duplicate != 1 || s.New != 0 {
			t.Fatalf("summary %+v", s)
		}
		wantDuplicate(t, l, lv(t).Key, gh(t).Key)
		wantLive(t, l, gh(t).Key)
	})
	t.Run("lv then gh, one shared time", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		s := reconcileOne(t, l, board, t0, gh(t))
		if s.Duplicate != 1 || s.New != 1 {
			t.Fatalf("summary %+v", s)
		}
		wantDuplicate(t, l, lv(t).Key, gh(t).Key)
		wantLive(t, l, gh(t).Key)
	})
	t.Run("the earlier first seen survives", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		reconcileOne(t, l, board, t0.Add(time.Hour), gh(t))
		wantDuplicate(t, l, gh(t).Key, lv(t).Key)
		wantLive(t, l, lv(t).Key)
	})
	t.Run("rerun is idempotent", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		reconcileOne(t, l, board, t0, gh(t))
		before := l.All()
		for run := 1; run <= 2; run++ {
			now := t0.Add(time.Duration(run) * time.Hour)
			a := reconcileOne(t, l, board, now, gh(t))
			b := reconcileOne(t, l, lvBoard, now, lv(t))
			if a.Duplicate+b.Duplicate != 0 {
				t.Fatalf("rerun %d marked again: %+v %+v", run, a, b)
			}
		}
		if !reflect.DeepEqual(l.All(), before) {
			t.Fatalf("rerun changed the ledger\nbefore %+v\nafter  %+v", before, l.All())
		}
	})
}

// A role is a multi-city requisition, not a duplicate, when the places differ;
// and two ids on one ATS are two requisitions even at one place.
func TestSameTitleOtherLocationOrSameATSStaysSeparate(t *testing.T) {
	l := openLedger(t)
	ny := ghJob(t, "1", "Staff Engineer", "New York", "")
	ny2 := ghJob(t, "2", "Staff Engineer", "New York", "") // same ATS: another requisition
	sf := lvJob(t, "a1", "Staff Engineer", "San Francisco", "")
	nyLv := lvJob(t, "a2", "Staff Engineer", "New York", "")
	reconcileOne(t, l, board, t0, ny, ny2)
	s := reconcileOne(t, l, lvBoard, t0, sf, nyLv)
	if s.Duplicate != 1 || s.New != 1 {
		t.Fatalf("summary %+v", s)
	}
	wantLive(t, l, ny.Key, ny2.Key, sf.Key)
	wantDuplicate(t, l, nyLv.Key, ny.Key)
}

// Only a live, unmarked record of another ATS can be demoted by a later
// arrival; a dead record never absorbs a new one.
func TestCrossATSTwinSparesProtectedDigestedAndDeadRecords(t *testing.T) {
	gh := func(t *testing.T) posting.Posting { return ghJob(t, "1", "Staff Engineer", "Remote", "") }
	lv := func(t *testing.T) posting.Posting { return lvJob(t, "a1", "Staff Engineer", "Remote", "") }
	t.Run("marked", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		rc := NewReconciler(l)
		rc.Protect(func(k posting.Key) bool { return k == lv(t).Key })
		if _, err := rc.Reconcile(ctx, board, []posting.Posting{gh(t)}, t0); err != nil {
			t.Fatal(err)
		}
		wantLive(t, l, lv(t).Key, gh(t).Key)
	})
	t.Run("digested", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: lv(t).Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, board, t0, gh(t))
		if r := rec(t, l, lv(t).Key); r.Status != posting.Digested {
			t.Fatalf("digested record re-marked: %s", r.Status)
		}
		wantLive(t, l, gh(t).Key)
	})
	t.Run("dead", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, board, t0, gh(t))
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh(t).Key, Status: posting.Dead}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, t0, lv(t))
		if s.Duplicate != 0 {
			t.Fatalf("a dead record absorbed a live posting: %+v", s)
		}
		wantLive(t, l, lv(t).Key)
	})
}

// The same posting link, however decorated, is the same job.
func TestSameURLIsADuplicate(t *testing.T) {
	const canonical = "https://boards.greenhouse.io/acme/jobs/4012345"
	for _, tc := range []struct{ name, url string }{
		{"tracking params", canonical + "?utm_source=li&ref=abc&utm_campaign=x"},
		{"http", "http://boards.greenhouse.io/acme/jobs/4012345"},
		{"job-boards host", "https://job-boards.greenhouse.io/acme/jobs/4012345/"},
		{"all of it", "HTTP://Job-Boards.Greenhouse.io/acme/jobs/4012345?utm_medium=x#apply"},
		{"embed form", "https://boards.greenhouse.io/embed/job_app?for=acme&token=4012345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			gh := ghJob(t, "4012345", "Staff Engineer", "Remote", canonical)
			other := lvJob(t, "a1", "Platform Lead", "Berlin", tc.url) // a different tuple: only the link ties them
			reconcileOne(t, l, board, t0, gh)
			s := reconcileOne(t, l, lvBoard, t0.Add(time.Hour), other)
			if s.Duplicate != 1 {
				t.Fatalf("summary %+v", s)
			}
			wantDuplicate(t, l, other.Key, gh.Key)
			wantLive(t, l, gh.Key)
		})
	}
	t.Run("apply url", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "4012345", "Staff Engineer", "Remote", canonical)
		other := lvJob(t, "a1", "Platform Lead", "Berlin", "https://jobs.lever.co/acmelv/a1")
		other.ApplyURL = canonical + "?gh_src=x"
		reconcileOne(t, l, board, t0, gh)
		reconcileOne(t, l, lvBoard, t0.Add(time.Hour), other)
		wantDuplicate(t, l, other.Key, gh.Key)
	})
	t.Run("a careers page posting that links the ATS posting", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "4012345", "Staff Engineer", "Remote", canonical)
		pg := pagePost(t, "https://acme.example/careers/9", "Engineering Manager")
		pg.ApplyURL = canonical
		reconcileOne(t, l, board, t0, gh)
		reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		wantDuplicate(t, l, pg.Key, gh.Key)
	})
}

func TestURLThatIsAmbiguousOrNotAPostingIsNotIdentity(t *testing.T) {
	const shared = "https://boards.greenhouse.io/acme/jobs/4012345"
	t.Run("claimed by two records", func(t *testing.T) {
		l := openLedger(t)
		a := ghJob(t, "1", "Staff Engineer", "Remote", shared)
		b := ghJob(t, "2", "Staff Designer", "Remote", shared) // same listing: neither sees the other
		reconcileOne(t, l, board, t0, a, b)
		c := lvJob(t, "a1", "Platform Lead", "Berlin", shared+"?utm_source=x")
		s := reconcileOne(t, l, lvBoard, t0.Add(time.Hour), c)
		if s.Duplicate != 0 {
			t.Fatalf("an ambiguous link marked a duplicate: %+v", s)
		}
		wantLive(t, l, a.Key, b.Key, c.Key)
	})
	for _, home := range []string{
		"https://acme.example/careers",
		"https://acme.example/careers/?utm_source=x",
		"https://acme.example/",
		"https://acme.example/jobs/v2/web3",
		"https://acme.example/careers/en-us",
	} {
		t.Run("homepage "+home, func(t *testing.T) {
			l := openLedger(t)
			a := ghJob(t, "1", "Staff Engineer", "Remote", home)
			b := lvJob(t, "a1", "Platform Lead", "Berlin", home)
			reconcileOne(t, l, board, t0, a)
			reconcileOne(t, l, lvBoard, t0.Add(time.Hour), b)
			wantLive(t, l, a.Key, b.Key)
		})
	}
	for _, bad := range []string{"", "   ", "not a url", "ftp://acme.example/jobs/4012345", "https://", "javascript:alert(1)//4012345", "https://acme.example/jobs/4012345 x"} {
		t.Run("unusable "+bad, func(t *testing.T) {
			l := openLedger(t)
			a := ghJob(t, "1", "Staff Engineer", "Remote", bad)
			b := lvJob(t, "a1", "Platform Lead", "Berlin", bad)
			reconcileOne(t, l, board, t0, a)
			reconcileOne(t, l, lvBoard, t0.Add(time.Hour), b)
			wantLive(t, l, a.Key, b.Key)
		})
	}
	t.Run("a dead record does not claim", func(t *testing.T) {
		l := openLedger(t)
		a := ghJob(t, "1", "Staff Engineer", "Remote", shared)
		reconcileOne(t, l, board, t0, a)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Dead}); err != nil {
			t.Fatal(err)
		}
		b := lvJob(t, "a1", "Platform Lead", "Berlin", shared)
		reconcileOne(t, l, lvBoard, t0.Add(time.Hour), b)
		wantLive(t, l, b.Key)
	})
}

func TestIdentityURL(t *testing.T) {
	for raw, want := range map[string]string{
		"http://job-boards.greenhouse.io/acme/jobs/4012345?utm_source=x": "https://boards.greenhouse.io/acme/jobs/4012345",
		"https://acme.example/careers?gh_jid=77&utm_source=x":            "https://acme.example/careers?gh_jid=77",
		"https://acme.example/careers":                                   "",
		"https://acme.example/jobs/12":                                   "", // two digits name no posting
		"":                                                               "",
		// Apply-tail stripping (Lever, Ashby, Greenhouse, generic).
		"https://jobs.lever.co/acme/942e0930-5641-4c9a-9f8e-0123456789ab/apply": "https://jobs.lever.co/acme/942e0930-5641-4c9a-9f8e-0123456789ab",
		"https://jobs.ashbyhq.com/acme/aB3dEf9g/application":                    "https://jobs.ashbyhq.com/acme/aB3dEf9g",
		"https://boards.greenhouse.io/acme/jobs/4012345/apply":                  "https://boards.greenhouse.io/acme/jobs/4012345",
		"https://acme.example/careers/apply?gh_jid=77&utm_source=x":             "https://acme.example/careers?gh_jid=77",
		"https://acme.example/careers/apply":                                    "", // base has no posting id
		// Workday route folding preserves query-string job IDs and intermediate requisition IDs,
		// and requires a posting ID outside the site segment.
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Senior-Software-Engineer_JR123/apply/applyManually": "https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Software-Engineer_JR123",
		"https://acme.wd5.myworkdayjobs.com/careers/details/Senior-Software-Engineer_JR123":                                 "https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Software-Engineer_JR123",
		"https://wd5.myworkdaysite.com/en-US/recruiting/acme/careers/job/Austin-TX/Senior-Engineer_JR123/apply":             "https://wd5.myworkdaysite.com/recruiting/acme/careers/job/Senior-Engineer_JR123",
		"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Senior-Software-Engineer":                          "",
		"https://acme.wd5.myworkdayjobs.com/en-GB/External/job/London-UK/Senior-Software-Engineer":                          "",
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Senior-Software-Engineer":                           "",
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer":                                           "",
		"https://wd5.myworkdaysite.com/en-US/recruiting/acme/careers/job/Austin-TX/Senior-Engineer/apply":                   "",
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer?req_id=R101":                               "https://acme.wd5.myworkdayjobs.com/careers/job/Software-Engineer?req_id=R101",
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer?req_id=R202":                               "https://acme.wd5.myworkdayjobs.com/careers/job/Software-Engineer?req_id=R202",
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Senior-Software-Engineer_JR123?jid=7":                        "https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Software-Engineer_JR123?jid=7",
		"https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer":                                   "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer",
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Senior-Software-Engineer/apply":             "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer",
		"https://acme.wd5.myworkdayjobs.com/careers/job/JR-2002/Senior-Software-Engineer":                                   "https://acme.wd5.myworkdayjobs.com/careers/job/JR-2002/Senior-Software-Engineer",
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin-78701/Software-Engineer":                                     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-78701/Software-Engineer",
		"https://acme.wd5.myworkdayjobs.com/External/job/JR-1001/Senior-Software-Engineer_JR123":                            "https://acme.wd5.myworkdayjobs.com/External/job/JR-1001/Senior-Software-Engineer_JR123",
		"https://acme.wd5.myworkdayjobs.com/en-US/External/details/JR-1001/Senior-Software-Engineer_JR123/apply":            "https://acme.wd5.myworkdayjobs.com/External/job/JR-1001/Senior-Software-Engineer_JR123",
		"https://acme.wd5.myworkdayjobs.com/careers/login":                                                                  "",
		// A numeric Workday site names a board, not a posting: only the posting
		// segments (location and slug) can carry the id.
		"https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin/Software-Engineer":           "",
		"https://wd5.myworkdaysite.com/en-US/recruiting/acme/1234/details/Dallas/Software-Engineer": "",
		"https://acme.wd5.myworkdayjobs.com/External1234/job/Austin/Software-Engineer":              "",
		"https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin/Software-Engineer_JR123":     "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Software-Engineer_JR123",
		"https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin-78701/Software-Engineer":     "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin-78701/Software-Engineer",
		"https://acme.wd5.myworkdayjobs.com/careers/job/apply":                                      "",
		// Bare numeric tokens in Workday title slugs (years, 3-digit numbers) are not standalone posting IDs.
		"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Software-Engineer-Intern-2026":       "",
		"https://acme.wd5.myworkdayjobs.com/en-GB/External/job/London-UK/Software-Engineer-Intern-2026":       "",
		"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Support-Engineer-365/apply":          "",
		"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Software-Engineer-US-2026":           "",
		"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Software-Engineer-Intern-2026_JR123": "https://acme.wd5.myworkdayjobs.com/External/job/Software-Engineer-Intern-2026_JR123",
		// Region-suffixed intermediate requisition IDs stay distinct; a 6-digit postal segment (IN-560001) still reads as an ID (FOLLOWUPS, safe direction).
		"https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-US/Senior-Engineer-2026":             "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-US/Senior-Engineer-2026",
		"https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-UK/Senior-Engineer-2026":             "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-UK/Senior-Engineer-2026",
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/IN-560001/Senior-Engineer_JR-1001":     "https://acme.wd5.myworkdayjobs.com/careers/job/IN-560001/Senior-Engineer_JR-1001",
		"https://acme.wd5.myworkdayjobs.com/careers/details/Senior-Engineer_JR-1001":                 "https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Engineer_JR-1001",
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/IN-560001/Senior-Engineer_JR-1001-US":  "https://acme.wd5.myworkdayjobs.com/careers/job/IN-560001/Senior-Engineer_JR-1001-US",
		"https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Forward-Deployed_R_00049483": "https://acme.wd5.myworkdayjobs.com/careers/job/Forward-Deployed_R_00049483",
		// Structured short alphanumeric posting IDs (< 3 digits).
		"https://apply.workable.com/acme/j/A7BCDEFAFE":                   "https://apply.workable.com/acme/j/A7BCDEFAFE",
		"https://apply.workable.com/acme/j/AB12CD":                       "https://apply.workable.com/acme/j/AB12CD",
		"https://acme.example/jobs/aB3dEf9g":                             "https://acme.example/jobs/aB3dEf9g",
		"https://acme.example/jobs/jK8mNpQr":                             "https://acme.example/jobs/jK8mNpQr",
		"https://acme.example/jobs/ab12cd":                               "https://acme.example/jobs/ab12cd",
		"https://acme.example/jobs/JR-12":                                "https://acme.example/jobs/JR-12",
		"https://acme.example/jobs/REQ_42":                               "https://acme.example/jobs/REQ_42",
		"https://acme.example/jobs/a1bcdefa-bcde-fabc-defa-bcdefabcdef2": "https://acme.example/jobs/a1bcdefa-bcde-fabc-defa-bcdefabcdef2",
		// Generic paths that must stay rejected.
		"https://acme.example/v2":                     "",
		"https://acme.example/api/v2/careers":         "",
		"https://acme.example/web3":                   "",
		"https://acme.example/jobs/k8s":               "",
		"https://acme.example/jobs/i18n":              "",
		"https://acme.example/jobs/a11y":              "",
		"https://acme.example/jobs/phase2":            "",
		"https://acme.example/jobs/base64":            "",
		"https://acme.example/jobs/level-2":           "",
		"https://acme.example/jobs/page-12":           "",
		"https://acme.example/jobs/software-engineer": "",
		"https://acme.example/careers/en-US":          "",
		// A short token as the first path segment is a board or team name
		// (a board homepage), never a posting id.
		"https://jobs.ashbyhq.com/Team17":   "",
		"https://apply.workable.com/AB12CD": "",
		"https://acme.example/aB3dEf9g":     "",
	} {
		got, ok := identityURL(raw)
		if got != want || ok != (want != "") {
			t.Errorf("identityURL(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}

// An employer-tier ATS posting beats a non-terminal, unprotected job-board
// record under both rule 1 (shared URL) and rule 2 (shared requisition ID),
// while terminal (Digested, Dead, Duplicate, Dropped) and user-protected
// job-board records are never demoted or flipped.
func TestEmployerATSBeatsNonTerminalUnprotectedJobBoard(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	dcJob := func(t *testing.T, id, title, loc, url string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		if url == "" {
			url = roleLink("www.dice.com", id, title, loc)
		}
		return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
	}

	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("rule1_shared_url_employer_beats_live_job_board", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Platform Lead", "Berlin", sharedURL) // different tuple: only URL ties them
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, dcBoard, t0, jb)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("rule2_shared_req_employer_beats_live_job_board", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", "")
		emp := ghJob(t, "1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, dcBoard, t0, jb)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("rule1_and_rule2_consistent_when_both_match", func(t *testing.T) {
		l := openLedger(t)
		bothURL := sharedURL + "?req_id=" + roleReq("Staff Engineer", "Remote")
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", bothURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", bothURL)
		reconcileOne(t, l, dcBoard, t0, jb)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1 (no double-mark)", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("rule1_unworked_digested_job_board_keeps_employer_live_for_handoff", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Platform Lead", "Berlin", sharedURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		if r := rec(t, l, jb.Key); r.Status != posting.Digested {
			t.Fatalf("digested job-board copy changed to %s before employer was digested", r.Status)
		}
		wantLive(t, l, emp.Key)
	})

	t.Run("rule2_unworked_digested_job_board_keeps_employer_live_for_handoff", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", "")
		emp := ghJob(t, "1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		if r := rec(t, l, jb.Key); r.Status != posting.Digested {
			t.Fatalf("digested job-board copy changed to %s before employer was digested", r.Status)
		}
		wantLive(t, l, emp.Key)
	})

	t.Run("rule1_and_rule2_spare_worked_on_digested_job_board_survivor", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			url  string
		}{
			{"rule1_url", sharedURL},
			{"rule2_req", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jb := dcJob(t, "d1", "Staff Engineer", "Remote", tc.url)
				emp := ghJob(t, "4012345", "Staff Engineer", "Remote", tc.url)
				reconcileOne(t, l, dcBoard, t0, jb)
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
					t.Fatal(err)
				}
				rc := NewReconciler(l)
				rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == jb.Key })
				s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if s.New != 0 || s.Duplicate != 1 {
					t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
				}
				if r := rec(t, l, jb.Key); r.Status != posting.Digested {
					t.Fatalf("worked-on digested job-board survivor changed to %s", r.Status)
				}
				wantDuplicate(t, l, emp.Key, jb.Key)
			})
		}
	})

	t.Run("rule1_and_rule2_spare_protected_job_board_survivor", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			url  string
		}{
			{"rule1_url", sharedURL},
			{"rule2_req", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jb := dcJob(t, "d1", "Staff Engineer", "Remote", tc.url)
				emp := ghJob(t, "4012345", "Staff Engineer", "Remote", tc.url)
				reconcileOne(t, l, dcBoard, t0, jb)
				rc := NewReconciler(l)
				rc.Protect(func(k posting.Key) bool { return k == jb.Key })
				s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if s.New != 0 || s.Duplicate != 1 {
					t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
				}
				wantLive(t, l, jb.Key)
				wantDuplicate(t, l, emp.Key, jb.Key)
			})
		}
	})
	// An employer careers page (pg:*, tierEmployer) claims its exact URL in
	// urlClaim, so a job-board copy arriving afterward folds onto it as a
	// Duplicate during Reconcile without waiting for AnnotateNearDuplicates.
	t.Run("live_job_board_arriving_after_weak_employer_page_folds_onto_it", func(t *testing.T) {
		l := openLedger(t)
		acmePageBoard := sources.Board{ATS: posting.Page, Token: "acme", Company: "Acme"}
		pg := posting.Posting{
			Key: posting.Key("pg:acme:12345"), ATS: posting.Page,
			Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: sharedURL, Description: "d",
		}
		jb := dcJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, acmePageBoard, t0, pg)
		s := reconcileOne(t, l, dcBoard, t0.Add(time.Hour), jb)
		if s.New != 0 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1 ListedDuplicate=1", s)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)
	})

	t.Run("live_job_board_arriving_after_weak_job_board_scrape_still_demotes_it", func(t *testing.T) {
		l := openLedger(t)
		liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
		li := posting.Posting{
			Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page,
			Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: sharedURL, Description: "d",
		}
		jb := dcJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, liBoard, t0, li)
		reconcileOne(t, l, dcBoard, t0.Add(time.Hour), jb)
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, li.Key, jb.Key)
	})

	t.Run("weak_employer_page_still_folds_onto_live_employer_ats", func(t *testing.T) {
		l := openLedger(t)
		acmePageBoard := sources.Board{ATS: posting.Page, Token: "acme", Company: "Acme"}
		emp := ghJob(t, "12345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, board, t0, emp)

		pg := posting.Posting{
			Key: posting.Key("pg:acme:12345"), ATS: posting.Page,
			Company: "Acme", Title: "Platform Lead", Location: "Berlin",
			URL: sharedURL, Description: "d",
		}
		s := reconcileOne(t, l, acmePageBoard, t0.Add(time.Hour), pg)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, pg.Key, emp.Key)
	})

	t.Run("weak_scrape_first_folds_onto_arriving_employer_ats_despite_metadata_diff", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			board  sources.Board
			key    posting.Key
			source string
		}{
			{
				name:   "job_board_scrape",
				board:  sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"},
				key:    posting.Key("pg:www-linkedin-com-scrape:12345"),
				source: "www.linkedin.com",
			},
			{
				name:   "employer_careers_page",
				board:  sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme Corp"},
				key:    posting.Key("pg:careers-acme-com:12345"),
				source: "careers.acme.com",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				pg := posting.Posting{
					Key: tc.key, ATS: posting.Page, SourceHost: tc.source,
					Company: "Acme Inc.", Title: "Platform Lead", Location: "Berlin",
					URL: sharedURL, Description: "d",
				}
				emp := ghJob(t, "999999", "Staff Engineer", "Remote", sharedURL)

				reconcileOne(t, l, tc.board, t0, pg)
				s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
				if s.New != 1 || s.Duplicate != 1 {
					t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
				}
				wantLive(t, l, emp.Key)
				wantDuplicate(t, l, pg.Key, emp.Key)
			})
		}
	})

	t.Run("weak_scrape_first_respects_protected_worked_on_and_digested_guards", func(t *testing.T) {
		liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
		makeWeak := func() posting.Posting {
			return posting.Posting{
				Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page, SourceHost: "www.linkedin.com",
				Company: "Acme Inc.", Title: "Platform Lead", Location: "Berlin",
				URL: sharedURL, Description: "d",
			}
		}

		t.Run("protected_weak_record_stays_live", func(t *testing.T) {
			l := openLedger(t)
			pg := makeWeak()
			emp := ghJob(t, "999999", "Staff Engineer", "Remote", sharedURL)
			reconcileOne(t, l, liBoard, t0, pg)

			rc := NewReconciler(l)
			rc.Protect(func(k posting.Key) bool { return k == pg.Key })
			s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			wantLive(t, l, pg.Key, emp.Key)
		})

		t.Run("worked_on_digested_weak_record_stays_digested", func(t *testing.T) {
			l := openLedger(t)
			pg := makeWeak()
			emp := ghJob(t, "999999", "Staff Engineer", "Remote", sharedURL)
			reconcileOne(t, l, liBoard, t0, pg)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: pg.Key, Status: posting.Digested}); err != nil {
				t.Fatal(err)
			}

			rc := NewReconciler(l)
			rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == pg.Key })
			s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			if r := rec(t, l, pg.Key); r.Status != posting.Digested {
				t.Fatalf("worked-on digested weak record changed to %s", r.Status)
			}
			wantLive(t, l, emp.Key)
		})

		t.Run("unworked_digested_weak_record_stays_digested", func(t *testing.T) {
			l := openLedger(t)
			pg := makeWeak()
			emp := ghJob(t, "999999", "Staff Engineer", "Remote", sharedURL)
			reconcileOne(t, l, liBoard, t0, pg)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: pg.Key, Status: posting.Digested}); err != nil {
				t.Fatal(err)
			}

			s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			if r := rec(t, l, pg.Key); r.Status != posting.Digested {
				t.Fatalf("unworked digested weak record changed to %s", r.Status)
			}
			wantLive(t, l, emp.Key)
		})
	})

	t.Run("weak_scrape_first_blocked_by_disjoint_requisitions_or_rival_employer_ats", func(t *testing.T) {
		t.Run("disjoint_requisitions", func(t *testing.T) {
			l := openLedger(t)
			wdBoard := sources.Board{ATS: posting.Workday, Token: "acme/external", Company: "Acme", Host: "acme.wd5.myworkdayjobs.com"}
			wdShared := "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-TX/Senior-Engineer_JR-1001"
			pgBoard := sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme Corp"}
			pg := posting.Posting{
				Key: posting.Key("pg:careers-acme-com:12345"), ATS: posting.Page, SourceHost: "careers.acme.com",
				Company: "Acme Inc.", Title: "Platform Lead", Location: "London, UK",
				URL: "https://careers.acme.com/jobs/12345?req_id=JR-UK-202", ApplyURL: wdShared, Description: "d",
			}
			emp := posting.Posting{
				Key: posting.Key("wd:acme:external:JR-US-101"), ATS: posting.Workday,
				Company: "Acme", Title: "Senior Engineer", Location: "Austin, TX",
				URL: wdShared, Description: "d",
			}

			reconcileOne(t, l, pgBoard, t0, pg)
			s := reconcileOne(t, l, wdBoard, t0.Add(time.Hour), emp)
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			wantLive(t, l, pg.Key, emp.Key)
		})

		t.Run("rival_live_employer_ats_blocks_demotion", func(t *testing.T) {
			l := openLedger(t)
			pgBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
			pg := posting.Posting{
				Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page, SourceHost: "www.linkedin.com",
				Company: "Acme Inc.", Title: "Platform Lead", Location: "Berlin",
				URL: sharedURL, Description: "d",
			}
			rival1 := ghJob(t, "111", "Staff Engineer", "Remote", sharedURL)
			rival2 := ghJob(t, "222", "Senior Engineer", "Austin", sharedURL)
			reconcileOne(t, l, pgBoard, t0, pg)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: rival1.Key, Status: posting.Live, Posting: &rival1}); err != nil {
				t.Fatal(err)
			}
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: rival2.Key, Status: posting.Live, Posting: &rival2}); err != nil {
				t.Fatal(err)
			}

			lv := lvJob(t, "333", "Principal Engineer", "NYC", sharedURL)
			s := reconcileOne(t, l, lvBoard, t0.Add(time.Hour), lv)
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			wantLive(t, l, pg.Key, rival1.Key, rival2.Key, lv.Key)
		})
	})
}

func TestCrossBoardURLFoldingFoldsExactTwins(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	hmBoard := sources.Board{ATS: posting.Himalayas, Token: "ml", Company: "Himalayas"}
	for _, tc := range []struct {
		name     string
		urlA     string
		urlB     string
		wantFold bool
	}{
		{
			name:     "Workday locale + apply tail against details route with ID",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/details/Staff-Engineer_JR123",
			urlB:     "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Staff-Engineer_JR123/apply/applyManually?utm_source=dice",
			wantFold: true,
		},
		{
			name:     "shared myworkdaysite host across routes with ID",
			urlA:     "https://wd5.myworkdaysite.com/recruiting/acme/careers/job/Staff-Engineer_JR123",
			urlB:     "https://wd5.myworkdaysite.com/en-US/recruiting/acme/careers/details/Austin-TX/Staff-Engineer_JR123/apply",
			wantFold: true,
		},
		{
			name:     "Workday ID-less generic slug across countries never folds",
			urlA:     "https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Senior-Software-Engineer",
			urlB:     "https://acme.wd5.myworkdayjobs.com/en-GB/External/job/London-UK/Senior-Software-Engineer",
			wantFold: false,
		},
		{
			name:     "Workday ID-less generic slug across locations never folds",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/job/Seattle/Software-Engineer",
			wantFold: false,
		},
		{
			name:     "shared myworkdaysite numeric site with ID-less slugs never folds",
			urlA:     "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin/Software-Engineer",
			urlB:     "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Dallas/Software-Engineer",
			wantFold: false,
		},
		{
			name:     "Workday distinct query IDs never fold",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer?req_id=1001",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Software-Engineer?req_id=2002",
			wantFold: false,
		},
		{
			name:     "Workday same query ID folds across routes",
			urlA:     "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Software-Engineer?req_id=1001",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/details/Software-Engineer?req_id=1001",
			wantFold: true,
		},
		{
			name:     "Workday distinct intermediate requisition ID segments never fold",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/job/JR-2002/Senior-Software-Engineer",
			wantFold: false,
		},
		{
			// Ported from PR #380: a slug id shared by two requisitions does not
			// fold them when their intermediate id segments differ.
			name:     "Workday distinct intermediate ID segments with slug ID never fold",
			urlA:     "https://acme.wd5.myworkdayjobs.com/External/job/JR-1001/Senior-Software-Engineer_JR123",
			urlB:     "https://acme.wd5.myworkdayjobs.com/External/job/JR-2002/Senior-Software-Engineer_JR123",
			wantFold: false,
		},
		{
			name:     "Workday same intermediate requisition ID segment folds across routes",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer",
			urlB:     "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Senior-Software-Engineer/apply/applyManually",
			wantFold: true,
		},
		{
			name:     "Workday slug ID with distinct query jid never folds",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Staff-Engineer_JR123?jid=7",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Staff-Engineer_JR123?jid=8",
			wantFold: false,
		},
		{
			name:     "Ashby /application tail against base posting",
			urlA:     "https://jobs.ashbyhq.com/acme/aB3dEf9g",
			urlB:     "https://jobs.ashbyhq.com/acme/aB3dEf9g/application?utm_medium=hm",
			wantFold: true,
		},
		{
			name:     "Workable uppercase shortcode with /apply tail",
			urlA:     "https://apply.workable.com/acme/j/A7BCDEFAFE",
			urlB:     "https://apply.workable.com/acme/j/A7BCDEFAFE/apply",
			wantFold: true,
		},
		{
			name:     "generic /web3 path never folds",
			urlA:     "https://acme.example/jobs/web3",
			urlB:     "https://acme.example/jobs/web3/apply",
			wantFold: false,
		},
		{
			name:     "Workday non-posting login path never folds",
			urlA:     "https://acme.wd5.myworkdayjobs.com/careers/login",
			urlB:     "https://acme.wd5.myworkdayjobs.com/careers/login",
			wantFold: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			kA := boardKey(t, "dc", "1")
			kB := boardKey(t, "hm", "1")
			pA := posting.Posting{Key: kA, ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX", URL: "https://dice.example/1", ApplyURL: tc.urlA, Description: "d"}
			pB := posting.Posting{Key: kB, ATS: posting.Himalayas, Company: "Acme", Title: "Platform Lead", Location: "Remote", URL: "https://himalayas.example/1", ApplyURL: tc.urlB, Description: "d"}
			reconcileOne(t, l, dcBoard, t0, pA)
			s := reconcileOne(t, l, hmBoard, t0.Add(time.Hour), pB)
			if tc.wantFold {
				if s.Duplicate != 1 {
					t.Fatalf("summary %+v, want Duplicate=1", s)
				}
				wantDuplicate(t, l, kB, kA)
				wantLive(t, l, kA)
			} else {
				if s.Duplicate != 0 {
					t.Fatalf("summary %+v, want Duplicate=0", s)
				}
				wantLive(t, l, kA, kB)
			}
		})
	}
}

// When an employer ATS posting beats a job-board record via shared URL
// (markURLTwins), existing Duplicate children of that job-board record are
// reparented directly to the employer survivor in the same batch, leaving zero
// multi-hop duplicate_of chains.
func TestMarkURLTwinsReparentsDuplicateChildren(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	hmBoard := sources.Board{ATS: posting.Himalayas, Token: "ml", Company: "Himalayas"}
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	l := openLedger(t)
	jbKey, err := posting.DiceKey("dice", "d1")
	if err != nil {
		t.Fatal(err)
	}
	jb := posting.Posting{Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: sharedURL, Description: "d"}
	reconcileOne(t, l, dcBoard, t0, jb)

	// Child folded onto jb via shared URL.
	childKey := boardKey(t, "hm", "h1")
	child := posting.Posting{Key: childKey, ATS: posting.Himalayas, Company: "Acme", Title: "Platform Lead", Location: "Berlin", URL: sharedURL, Description: "d"}
	reconcileOne(t, l, hmBoard, t0.Add(time.Minute), child)
	wantDuplicate(t, l, childKey, jbKey)

	// Transitive grandchild pointing at child (e.g. from legacy state).
	grandKey := posting.Key("pg:www-indeed-com-scrape:9")
	grand := posting.Posting{Key: grandKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://indeed.example/9", Description: "d"}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: grandKey, Status: posting.Duplicate, Posting: &grand,
		Annotations: map[string]string{DuplicateOfKey: string(childKey)},
		Reason:      "legacy child",
	}); err != nil {
		t.Fatal(err)
	}

	// Employer ATS posting arrives with the same URL: markURLTwins demotes jb
	// and reparents both child and grandchild directly onto emp in one batch.
	emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
	s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
	if s.New != 1 || s.Duplicate != 1 {
		t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
	}
	wantLive(t, l, emp.Key)
	wantDuplicate(t, l, jbKey, emp.Key)
	wantDuplicate(t, l, childKey, emp.Key)
	wantDuplicate(t, l, grandKey, emp.Key)
}

// Weak-keyed employer postings (pg:...) do not fold onto non-terminal,
// unprotected job-board records in urlTwin or rule 3 (atsTwinSharing), while
// still folding onto employer ATS records and settled (Digested/Protected)
// job-board survivors. Weak-keyed job-board scrapes still fold onto job-board
// records.
func TestWeakKeyEmployerURLTwinRespectsJobBoardPrecedence(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const sharedURL = "https://acme.example/careers/jobs/12345"

	dcJob := func(t *testing.T, id, title, loc string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{
			Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc,
			URL: sharedURL, Description: words("duty", 100),
		}
	}

	pgJob := func(t *testing.T, title, loc, desc string) posting.Posting {
		t.Helper()
		k, err := posting.PageKey(pageBoard.Token, sharedURL)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{
			Key: k, ATS: posting.Page, Company: "Acme", Title: title, Location: loc,
			URL: sharedURL, Description: desc,
		}
	}

	t.Run("pg employer demotes Live unprotected job-board copy (same url and tuple)", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		pg := pgJob(t, "Staff Engineer", "Remote", words("duty", 100))
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)

		// NearDupStage reports zero wrong-way repairs and keeps pg Live with jb Duplicate.
		rep := annotate(t, l, t0.Add(2*time.Hour), NearDupOptions{})
		if rep.WrongWayRepaired != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0", rep)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)
	})

	// Restated under survivorPolicy (#320): an unworked Digested job-board
	// record does not retain survivor status, so the pg employer page stays
	// live beside it (the handoff completes once pg is Digested); a Digested
	// record the owner worked on does retain it, and pg folds onto it.
	t.Run("pg employer stays live beside unworked Digested job-board record", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}

		pg := pgJob(t, "Staff Engineer", "Remote", words("duty", 100))
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg.Key)
		wantStatus(t, l, jb.Key, posting.Digested)

		rep := annotate(t, l, t0.Add(2*time.Hour), NearDupOptions{})
		if rep.WrongWayRepaired != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0", rep)
		}
		wantLive(t, l, pg.Key)
		wantStatus(t, l, jb.Key, posting.Digested)
	})

	t.Run("pg employer folds onto WorkedOn Digested job-board survivor and yields WrongWayRepaired=0", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}

		worked := func(copyKey, _ posting.Key) bool { return copyKey == jb.Key }
		rc := NewReconciler(l)
		rc.WorkedOn(worked)
		pg := pgJob(t, "Staff Engineer", "Remote", words("duty", 100))
		s, err := rc.Reconcile(ctx, pageBoard, []posting.Posting{pg}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantDuplicate(t, l, pg.Key, jb.Key)

		rep := annotate(t, l, t0.Add(2*time.Hour), NearDupOptions{WorkedOn: worked})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, pg.Key, jb.Key)
	})

	t.Run("pg employer folds onto Protected Live job-board survivor and yields WrongWayRepaired=0", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		protect := func(k posting.Key) bool { return k == jb.Key }
		rc := NewReconciler(l)
		rc.Protect(protect)
		pg := pgJob(t, "Staff Engineer", "Remote", words("duty", 100))
		s, err := rc.Reconcile(ctx, pageBoard, []posting.Posting{pg}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantDuplicate(t, l, pg.Key, jb.Key)

		rep := annotate(t, l, t0.Add(2*time.Hour), NearDupOptions{Protected: protect})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, pg.Key, jb.Key)
	})

	t.Run("pg employer still folds onto employer ATS within tierEmployer", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "12345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, board, t0, gh)

		pg := pgJob(t, "Staff Engineer", "Remote", "d")
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, pg.Key, gh.Key)
	})

	t.Run("pg job-board scrape still folds onto Live job-board copy", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
		li := posting.Posting{
			Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page,
			Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: sharedURL, Description: "d",
		}
		s := reconcileOne(t, l, liBoard, t0.Add(time.Hour), li)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, li.Key, jb.Key)
	})

	t.Run("pg employer demotes Live job-board copy and reparents duplicate children", func(t *testing.T) {
		l := openLedger(t)
		hmBoard := sources.Board{ATS: posting.Himalayas, Token: "ml", Company: "Himalayas"}
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		// Child folded onto jb via shared URL.
		childKey := boardKey(t, "hm", "h1")
		child := posting.Posting{
			Key: childKey, ATS: posting.Himalayas, Company: "Acme",
			Title: "Platform Lead", Location: "Berlin", URL: sharedURL, Description: "d",
		}
		reconcileOne(t, l, hmBoard, t0.Add(time.Minute), child)
		wantDuplicate(t, l, childKey, jb.Key)

		// Transitive grandchild pointing at child.
		grandKey := posting.Key("pg:www-indeed-com-scrape:9")
		grand := posting.Posting{
			Key: grandKey, ATS: posting.Page, Company: "Acme",
			Title: "Staff Engineer", Location: "Remote", URL: "https://indeed.example/9", Description: "d",
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: grandKey, Status: posting.Duplicate, Posting: &grand,
			Annotations: map[string]string{DuplicateOfKey: string(childKey)},
			Reason:      "legacy child",
		}); err != nil {
			t.Fatal(err)
		}

		// Employer careers page arrives with the same URL: markURLTwins demotes jb
		// and reparents both child and grandchild directly onto pg.
		pg := pgJob(t, "Staff Engineer", "Remote", "d")
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)
		wantDuplicate(t, l, childKey, pg.Key)
		wantDuplicate(t, l, grandKey, pg.Key)
	})

	t.Run("ReconcilePartial folds exact-URL job-board copy onto arriving pg employer", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		pg := pgJob(t, "Staff Engineer", "Remote", "d")
		rc := NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, pageBoard, []posting.Posting{pg}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)
	})

	t.Run("rival open pg employer blocks markURLTwins on shared URL", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		// Seed a rival open pg: employer page already on the same URL (e.g. from
		// an earlier run or protected state) so two employer pages claim the URL.
		rivalKey := posting.Key("pg:careers-acme-com:rival-1")
		rival := posting.Posting{
			Key: rivalKey, ATS: posting.Page, SourceHost: "careers.acme.com",
			Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: sharedURL, Description: "d",
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: rivalKey,
			Status: posting.Live, Posting: &rival,
		}); err != nil {
			t.Fatal(err)
		}

		// A second pg: employer page arrives on the same URL. Because jb (Live)
		// and rival (Live) are both open on sharedURL, urlClaim sees len(open)==2
		// with a non-Digested job board -> ambiguous -> pg2 is written Live, and
		// markURLTwins sees rival (another open tierEmployer pg:) -> blocked,
		// leaving jb untouched.
		pg2 := pgJob(t, "Staff Engineer", "Remote", "d")
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg2)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg2.Key, rivalKey, jb.Key)
	})

	t.Run("pg employer respects disjoint requisitions and conflicting countries", func(t *testing.T) {
		t.Run("disjoint_requisitions", func(t *testing.T) {
			l := openLedger(t)
			reqURL := "https://acme.example/careers/jobs/12345"
			jbKey, err := posting.DiceKey("dice", "req-1")
			if err != nil {
				t.Fatal(err)
			}
			jb := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Remote",
				URL: reqURL + "?req_id=REQ-1001", Description: "d",
			}
			reconcileOne(t, l, dcBoard, t0, jb)

			pgKey, err := posting.PageKey(pageBoard.Token, reqURL+"?req_id=REQ-2002")
			if err != nil {
				t.Fatal(err)
			}
			pg := posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote",
				URL: reqURL + "?req_id=REQ-2002", Description: "d",
			}
			s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			wantLive(t, l, jb.Key, pg.Key)
		})

		t.Run("conflicting_countries", func(t *testing.T) {
			l := openLedger(t)
			jb := dcJob(t, "100", "Staff Engineer", "Toronto, Canada")
			reconcileOne(t, l, dcBoard, t0, jb)

			pg := pgJob(t, "Staff Engineer", "Austin, TX, USA", "d")
			s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
			if s.New != 1 || s.Duplicate != 0 {
				t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
			}
			wantLive(t, l, jb.Key, pg.Key)
		})
	})

	t.Run("posting.Other fallback key does not claim or demote job-board copy by URL", func(t *testing.T) {
		l := openLedger(t)
		otherBoard := sources.Board{ATS: posting.Other, Token: "acme-other", Company: "Acme"}
		fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
		if err != nil {
			t.Fatal(err)
		}
		other := posting.Posting{
			Key: fk, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: sharedURL, Description: "d",
		}
		reconcileOne(t, l, otherBoard, t0, other)

		// Arriving job-board copy with different tuple does not fold onto posting.Other via URL.
		jb := dcJob(t, "100", "Platform Lead", "Berlin")
		s := reconcileOne(t, l, dcBoard, t0.Add(time.Hour), jb)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, other.Key, jb.Key)
	})
}

// TestMarkWeakTwinsProtectsMarkedRecord verifies that markWeakTwins delegates
// to survivorPolicy.blocksExactDemotion so a user-protected non-terminal
// weak-keyed posting (e.g. a marked scraped careers page) is left untouched
// when the company's ATS posting arrives, while an unprotected weak twin is
// still demoted.
func TestMarkWeakTwinsProtectsMarkedRecord(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	atsBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	pageBoard := sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme"}
	const sharedURL = "https://careers.acme.com/jobs/12345"

	l := openLedger(t)
	markedPG := posting.Posting{
		Key: posting.Key("pg:careers-acme-com:marked"), ATS: posting.Page,
		Company: "Acme", Title: "Platform Engineer", Location: "Remote",
		URL: sharedURL, SourceHost: "careers.acme.com", Description: "d",
	}
	unmarkedPG := posting.Posting{
		Key: posting.Key("pg:careers-acme-com:unmarked"), ATS: posting.Page,
		Company: "Acme", Title: "Platform Engineer", Location: "Remote",
		URL: sharedURL, SourceHost: "careers.acme.com", Description: "d",
	}
	if _, err := NewReconciler(l).Reconcile(ctx, pageBoard, []posting.Posting{markedPG, unmarkedPG}, t0); err != nil {
		t.Fatal(err)
	}

	rc := NewReconciler(l)
	rc.Protect(func(k posting.Key) bool { return k == markedPG.Key })
	gh := posting.Posting{
		Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
		Company: "Acme", Title: "Platform Engineer", Location: "Remote",
		URL: sharedURL, Description: "d",
	}
	s, err := rc.Reconcile(ctx, atsBoard, []posting.Posting{gh}, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 || s.Duplicate != 1 {
		t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
	}
	wantLive(t, l, gh.Key)
	wantLive(t, l, markedPG.Key)
	wantDuplicate(t, l, unmarkedPG.Key, gh.Key)
}

// Ported from #471.
// An arriving employer-tier ATS posting folds all open, non-terminal,
// unprotected job-board records sharing its identityURL (including legacy
// already-split twins), unless a competing open employer-tier or
// survivor-retaining record also claims that URL.
func TestMarkURLTwinsFoldsMultipleJobBoardClaims(t *testing.T) {
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/555"

	seedLive := func(t *testing.T, l ledger.Ledger, p posting.Posting, status posting.Status) {
		t.Helper()
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: p.Key, Status: status, Posting: &p,
			Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "seed",
		}); err != nil {
			t.Fatal(err)
		}
	}

	dcJob := func(t *testing.T, id string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{
			Key: k, ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Remote",
			URL: "https://www.dice.com/job-detail/" + id, ApplyURL: sharedURL, Description: "d",
		}
	}

	t.Run("legacy split job-board twins folded by arriving employer posting", func(t *testing.T) {
		l := openLedger(t)
		d1 := dcJob(t, "101")
		d2 := dcJob(t, "102")
		seedLive(t, l, d1, posting.Live)
		seedLive(t, l, d2, posting.Live)

		// Existing duplicate child of d2 should be reparented directly onto gh:acme:555.
		childKey := boardKey(t, "hm", "h1")
		child := posting.Posting{Key: childKey, ATS: posting.Himalayas, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://himalayas.example/h1", ApplyURL: sharedURL, Description: "d"}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: childKey, Status: posting.Duplicate, Posting: &child,
			Annotations: map[string]string{DescHashKey: child.DescriptionHash(), DuplicateOfKey: string(d2.Key)},
			Reason:      "duplicate of " + string(d2.Key) + " (same url)",
		}); err != nil {
			t.Fatal(err)
		}

		emp := ghJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 2 {
			t.Fatalf("summary %+v, want New=1 Duplicate=2", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, d1.Key, emp.Key)
		wantDuplicate(t, l, d2.Key, emp.Key)
		wantDuplicate(t, l, childKey, emp.Key)
	})

	t.Run("competing open employer-tier record blocks demotion", func(t *testing.T) {
		l := openLedger(t)
		d1 := dcJob(t, "101")
		d2 := dcJob(t, "102")
		lv := lvJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		seedLive(t, l, d1, posting.Live)
		seedLive(t, l, d2, posting.Live)
		seedLive(t, l, lv, posting.Live)

		emp := ghJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, emp.Key, lv.Key, d1.Key, d2.Key)
	})

	t.Run("protected job-board record blocks demotion", func(t *testing.T) {
		l := openLedger(t)
		d1 := dcJob(t, "101")
		d2 := dcJob(t, "102")
		seedLive(t, l, d1, posting.Live)
		seedLive(t, l, d2, posting.Live)

		rc := NewReconciler(l)
		rc.Protect(func(k posting.Key) bool { return k == d1.Key })
		emp := ghJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, emp.Key, d1.Key, d2.Key)
	})

	t.Run("worked-on Digested job-board record blocks demotion", func(t *testing.T) {
		l := openLedger(t)
		d1 := dcJob(t, "101")
		d2 := dcJob(t, "102")
		seedLive(t, l, d1, posting.Digested)
		seedLive(t, l, d2, posting.Live)

		rc := NewReconciler(l)
		rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == d1.Key })
		emp := ghJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		s, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, emp.Key, d2.Key)
		wantStatus(t, l, d1.Key, posting.Digested)
	})

	t.Run("unworked Digested job-board record stays Digested while Live twin is demoted", func(t *testing.T) {
		l := openLedger(t)
		d1 := dcJob(t, "101")
		d2 := dcJob(t, "102")
		seedLive(t, l, d1, posting.Digested)
		seedLive(t, l, d2, posting.Live)

		emp := ghJob(t, "555", "Staff Engineer", "Remote", sharedURL)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, emp.Key)
		wantStatus(t, l, d1.Key, posting.Digested)
		wantDuplicate(t, l, d2.Key, emp.Key)
	})

	t.Run("peer-to-peer urlTwin stays strict when two employer records share URL", func(t *testing.T) {
		l := openLedger(t)
		g1 := ghJob(t, "1", "Staff Engineer", "Remote", sharedURL)
		g2 := ghJob(t, "2", "Staff Engineer", "Remote", sharedURL)
		seedLive(t, l, g1, posting.Live)
		seedLive(t, l, g2, posting.Live)

		lv := lvJob(t, "555", "Platform Lead", "Berlin", sharedURL)
		s := reconcileOne(t, l, lvBoard, t0.Add(time.Hour), lv)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, g1.Key, g2.Key, lv.Key)
	})
}

func TestWorkdayStrictIDsAndRequisitionConflictGuard(t *testing.T) {
	wdBoardExt := sources.Board{ATS: posting.Workday, Token: "acme/external", Company: "Acme", Host: "acme.wd5.myworkdayjobs.com"}
	wdBoardCareers := sources.Board{ATS: posting.Workday, Token: "acme/careers", Company: "Acme", Host: "acme.wd5.myworkdayjobs.com"}

	t.Run("cross-country year-suffixed title slugs stay separate Live records", func(t *testing.T) {
		l := openLedger(t)
		us := posting.Posting{
			Key: posting.Key("wd:acme:external:JR-US-101"), ATS: posting.Workday,
			Company: "Acme", Title: "Software Engineer Intern 2026", Location: "Austin, TX",
			URL: "https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Software-Engineer-Intern-2026", Description: "d",
		}
		uk := posting.Posting{
			Key: posting.Key("wd:acme:external:JR-UK-202"), ATS: posting.Workday,
			Company: "Acme", Title: "Software Engineer Intern 2026", Location: "London, UK",
			URL: "https://acme.wd5.myworkdayjobs.com/en-GB/External/job/London-UK/Software-Engineer-Intern-2026", Description: "d",
		}
		reconcileOne(t, l, wdBoardExt, t0, us)
		s := reconcileOne(t, l, wdBoardExt, t0.Add(time.Hour), us, uk)
		if s.Duplicate != 0 || s.New != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, us.Key, uk.Key)
	})

	t.Run("region-suffixed intermediate requisition IDs stay separate Live records", func(t *testing.T) {
		l := openLedger(t)
		us := posting.Posting{
			Key: posting.Key("wd:acme:careers:JR-1001-US"), ATS: posting.Workday,
			Company: "Acme", Title: "Senior Engineer 2026", Location: "Austin, TX",
			URL: "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-US/Senior-Engineer-2026", Description: "d",
		}
		uk := posting.Posting{
			Key: posting.Key("wd:acme:careers:JR-1001-UK"), ATS: posting.Workday,
			Company: "Acme", Title: "Senior Engineer 2026", Location: "London, UK",
			URL: "https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001-UK/Senior-Engineer-2026", Description: "d",
		}
		reconcileOne(t, l, wdBoardCareers, t0, us)
		s := reconcileOne(t, l, wdBoardCareers, t0.Add(time.Hour), us, uk)
		if s.Duplicate != 0 || s.New != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, us.Key, uk.Key)
	})

	t.Run("disjoint requisition IDs block URL folding in urlTwin and markURLTwins", func(t *testing.T) {
		l := openLedger(t)
		shared := "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-TX/Senior-Engineer_JR-1001"
		us := posting.Posting{
			Key: posting.Key("wd:acme:external:JR-US-101"), ATS: posting.Workday,
			Company: "Acme", Title: "Senior Engineer", Location: "Austin, TX",
			URL: shared, Description: "d",
		}
		uk := posting.Posting{
			Key: posting.Key("wd:acme:external:JR-UK-202"), ATS: posting.Workday,
			Company: "Acme", Title: "Senior Engineer", Location: "London, UK",
			URL: shared, Description: "d",
		}
		reconcileOne(t, l, wdBoardExt, t0, us)
		s := reconcileOne(t, l, wdBoardExt, t0.Add(time.Hour), us, uk)
		if s.Duplicate != 0 || s.New != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, us.Key, uk.Key)

		// Also verify markURLTwins does not demote a job-board record carrying a disjoint req_id.
		l2 := openLedger(t)
		dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
		jb := posting.Posting{
			Key: boardKey(t, "dc", "1"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Engineer", Location: "London, UK",
			URL: "https://dice.example/1?req_id=JR-UK-202", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l2, dcBoard, t0, jb)
		s2 := reconcileOne(t, l2, wdBoardExt, t0.Add(time.Hour), us)
		if s2.Duplicate != 0 || s2.New != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s2)
		}
		wantLive(t, l2, jb.Key, us.Key)
	})

	// markURLTwins demotes every job-board copy of an employer link (#471);
	// one naming another requisition is not a copy and stays Live.
	t.Run("multi-claim markURLTwins skips only the job-board record with a disjoint requisition", func(t *testing.T) {
		l := openLedger(t)
		shared := "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-TX/Senior-Engineer_JR-1001"
		dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
		other := posting.Posting{
			Key: boardKey(t, "dc", "1"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Engineer", Location: "London, UK",
			URL: "https://dice.example/1?req_id=JR-UK-202", ApplyURL: shared, Description: "d",
		}
		cp := posting.Posting{
			Key: boardKey(t, "dc", "2"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Engineer", Location: "Austin, TX",
			URL: "https://dice.example/2", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l, dcBoard, t0, other, cp)
		us := posting.Posting{
			Key: posting.Key("wd:acme:external:JR-US-101"), ATS: posting.Workday,
			Company: "Acme", Title: "Senior Engineer", Location: "Austin, TX",
			URL: shared, Description: "d",
		}
		s := reconcileOne(t, l, wdBoardExt, t0.Add(time.Hour), us)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, us.Key, other.Key)
		wantDuplicate(t, l, cp.Key, us.Key)
	})
}

func TestURLReconciliationCrossCountryGuard(t *testing.T) {
	ghBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	shared := "https://boards.greenhouse.io/acme/jobs/12345"

	t.Run("cross-country shared URL stays Live in both arrival orders", func(t *testing.T) {
		us := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
			URL: shared, Description: "d",
		}
		ca := posting.Posting{
			Key: posting.Key("dc:dice:999"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Toronto, Canada",
			URL: "https://www.dice.com/job-detail/999", ApplyURL: shared, Description: "d",
		}

		// Employer US posting first, then job-board Canada posting (urlClaim/urlTwin).
		l1 := openLedger(t)
		reconcileOne(t, l1, ghBoard, t0, us)
		s1 := reconcileOne(t, l1, dcBoard, t0.Add(time.Hour), ca)
		if s1.New != 1 || s1.Duplicate != 0 {
			t.Fatalf("us-then-ca summary %+v, want New=1 Duplicate=0", s1)
		}
		wantLive(t, l1, us.Key, ca.Key)

		// Job-board Canada posting first, then employer US posting (markURLTwins).
		l2 := openLedger(t)
		reconcileOne(t, l2, dcBoard, t0, ca)
		s2 := reconcileOne(t, l2, ghBoard, t0.Add(time.Hour), us)
		if s2.New != 1 || s2.Duplicate != 0 {
			t.Fatalf("ca-then-us summary %+v, want New=1 Duplicate=0", s2)
		}
		wantLive(t, l2, ca.Key, us.Key)
	})

	t.Run("multi-claim markURLTwins skips only cross-country job-board record", func(t *testing.T) {
		l := openLedger(t)
		ca := posting.Posting{
			Key: posting.Key("dc:dice:999"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Toronto, Canada",
			URL: "https://www.dice.com/job-detail/999", ApplyURL: shared, Description: "d",
		}
		usCopy := posting.Posting{
			Key: posting.Key("dc:dice:1000"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/1000", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l, dcBoard, t0, ca, usCopy)

		us := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
			URL: shared, Description: "d",
		}
		s := reconcileOne(t, l, ghBoard, t0.Add(time.Hour), us)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, us.Key, ca.Key)
		wantDuplicate(t, l, usCopy.Key, us.Key)
	})

	// PR #707 review: a cross-country record left Live at the link must not
	// make the link ambiguous for a later same-country copy (urlClaim).
	t.Run("cross-country board record does not block a later US copy from folding", func(t *testing.T) {
		l := openLedger(t)
		us := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
			URL: shared, Description: "d",
		}
		ca := posting.Posting{
			Key: posting.Key("dc:dice:999"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Toronto, Canada",
			URL: "https://www.dice.com/job-detail/999", ApplyURL: shared, Description: "d",
		}
		usCopy := posting.Posting{
			Key: posting.Key("dc:dice:1002"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/1002", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l, ghBoard, t0, us)
		reconcileOne(t, l, dcBoard, t0.Add(time.Hour), ca)
		wantLive(t, l, us.Key, ca.Key)
		s := reconcileOne(t, l, dcBoard, t0.Add(2*time.Hour), usCopy)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, us.Key, ca.Key)
		wantDuplicate(t, l, usCopy.Key, us.Key)
	})

	// PR #707 review: a cross-country employer record at the link is not a
	// rival employer claim that blocks markURLTwins.
	t.Run("cross-country employer record does not block markURLTwins", func(t *testing.T) {
		l := openLedger(t)
		ghCA := sources.Board{ATS: posting.Greenhouse, Token: "acmeca", Company: "Acme"}
		caEmp := posting.Posting{
			Key: posting.Key("gh:acmeca:777"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Toronto, Canada",
			URL: shared, Description: "d",
		}
		usCopy := posting.Posting{
			Key: posting.Key("dc:dice:1003"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/1003", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l, ghCA, t0, caEmp)
		reconcileOne(t, l, dcBoard, t0.Add(time.Hour), usCopy)
		wantLive(t, l, caEmp.Key, usCopy.Key)
		us := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
			URL: shared, Description: "d",
		}
		s := reconcileOne(t, l, ghBoard, t0.Add(2*time.Hour), us)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, us.Key, caEmp.Key)
		wantDuplicate(t, l, usCopy.Key, us.Key)
	})

	t.Run("same-country and multi-country overlap shared URLs still fold", func(t *testing.T) {
		us := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
			URL: shared, Description: "d",
		}
		usCopy := posting.Posting{
			Key: posting.Key("dc:dice:1001"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "New York, NY",
			URL: "https://www.dice.com/job-detail/1001", ApplyURL: shared, Description: "d",
		}

		// Same country: employer first.
		l1 := openLedger(t)
		reconcileOne(t, l1, ghBoard, t0, us)
		s1 := reconcileOne(t, l1, dcBoard, t0.Add(time.Hour), usCopy)
		if s1.New != 0 || s1.Duplicate != 1 {
			t.Fatalf("same-country us-then-copy summary %+v, want New=0 Duplicate=1", s1)
		}
		wantDuplicate(t, l1, usCopy.Key, us.Key)

		// Same country: job-board first.
		l2 := openLedger(t)
		reconcileOne(t, l2, dcBoard, t0, usCopy)
		s2 := reconcileOne(t, l2, ghBoard, t0.Add(time.Hour), us)
		if s2.New != 1 || s2.Duplicate != 1 {
			t.Fatalf("same-country copy-then-us summary %+v, want New=1 Duplicate=1", s2)
		}
		wantDuplicate(t, l2, usCopy.Key, us.Key)

		// Multi-country posting overlapping with a single-country copy still folds.
		l3 := openLedger(t)
		multi := posting.Posting{
			Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
			Company: "Acme", Title: "Senior Software Engineer", Location: "United States; Canada",
			URL: shared, Description: "d",
		}
		caCopy := posting.Posting{
			Key: posting.Key("dc:dice:1002"), ATS: posting.Dice,
			Company: "Acme", Title: "Senior Software Engineer", Location: "Toronto, Canada",
			URL: "https://www.dice.com/job-detail/1002", ApplyURL: shared, Description: "d",
		}
		reconcileOne(t, l3, ghBoard, t0, multi)
		s3 := reconcileOne(t, l3, dcBoard, t0.Add(time.Hour), caCopy)
		if s3.New != 0 || s3.Duplicate != 1 {
			t.Fatalf("multi-country overlap summary %+v, want New=0 Duplicate=1", s3)
		}
		wantDuplicate(t, l3, caCopy.Key, multi.Key)
	})

	t.Run("unknown or empty country fallback still folds shared URL", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			loc    string
			remote bool
		}{
			{name: "empty location", loc: ""},
			{name: "unscoped remote", loc: "Remote", remote: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				us := posting.Posting{
					Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
					Company: "Acme", Title: "Senior Software Engineer", Location: "San Francisco, CA",
					URL: shared, Description: "d",
				}
				unknown := posting.Posting{
					Key: posting.Key("dc:dice:1003"), ATS: posting.Dice,
					Company: "Acme", Title: "Senior Software Engineer", Location: tc.loc, Remote: tc.remote,
					URL: "https://www.dice.com/job-detail/1003", ApplyURL: shared, Description: "d",
				}

				// Employer first.
				l1 := openLedger(t)
				reconcileOne(t, l1, ghBoard, t0, us)
				s1 := reconcileOne(t, l1, dcBoard, t0.Add(time.Hour), unknown)
				if s1.New != 0 || s1.Duplicate != 1 {
					t.Fatalf("us-then-unknown summary %+v, want New=0 Duplicate=1", s1)
				}
				wantDuplicate(t, l1, unknown.Key, us.Key)

				// Job-board first.
				l2 := openLedger(t)
				reconcileOne(t, l2, dcBoard, t0, unknown)
				s2 := reconcileOne(t, l2, ghBoard, t0.Add(time.Hour), us)
				if s2.New != 1 || s2.Duplicate != 1 {
					t.Fatalf("unknown-then-us summary %+v, want New=1 Duplicate=1", s2)
				}
				wantDuplicate(t, l2, unknown.Key, us.Key)
			})
		}
	})
}
