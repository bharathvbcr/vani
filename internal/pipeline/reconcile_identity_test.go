package pipeline

import (
	"context"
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
		b := ghJob(t, "2", "Staff Designer", "Remote", shared)
		// Seed two pre-existing Live employer records claiming the same URL
		// (e.g. from legacy state) so urlClaim sees an ambiguous multi-claim URL.
		for _, p := range []posting.Posting{a, b} {
			p := p
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
				Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "new",
			}); err != nil {
				t.Fatal(err)
			}
		}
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
	// From PR #362: a job-board posting that arrives after a weakly keyed
	// employer page with the same tuple and link does not demote that page
	// (markWeakTwins); wrong-way repair would only reopen it.
	t.Run("live_job_board_arriving_after_weak_employer_page_does_not_demote_it", func(t *testing.T) {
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
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg.Key, jb.Key)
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

	t.Run("pg employer does not fold onto Live unprotected job-board copy (same url and tuple)", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "100", "Staff Engineer", "Remote")
		reconcileOne(t, l, dcBoard, t0, jb)

		pg := pgJob(t, "Staff Engineer", "Remote", words("duty", 100))
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg.Key, jb.Key)

		// NearDupStage reports zero wrong-way repairs and folds the job-board copy onto pg.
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
}

type reasonLedger struct {
	ledger.Ledger
	reasons map[posting.Key]string
}

func newReasonLedger(t *testing.T) *reasonLedger {
	t.Helper()
	return &reasonLedger{Ledger: openLedger(t), reasons: map[posting.Key]string{}}
}

func (r *reasonLedger) Append(ctx context.Context, e ledger.Event) error {
	if err := r.Ledger.Append(ctx, e); err != nil {
		return err
	}
	r.reasons[e.Key] = e.Reason
	return nil
}

func (r *reasonLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if err := r.Ledger.AppendBatch(ctx, evs); err != nil {
		return err
	}
	for _, e := range evs {
		r.reasons[e.Key] = e.Reason
	}
	return nil
}

func TestIntraBoardURLOverlayFoldsDuplicates(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	dcJob := func(t *testing.T, id, title, loc, url string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
	}

	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("same board listing folds later duplicates by identityURL", func(t *testing.T) {
		l := newReasonLedger(t)
		p1 := dcJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		p2 := dcJob(t, "d2", "Platform Lead", "Berlin", sharedURL+"?utm_source=dice")
		p3 := dcJob(t, "d3", "Backend Engineer", "Austin", sharedURL+"/apply")

		s := reconcileOne(t, l, dcBoard, t0, p1, p2, p3)
		if s.New != 1 || s.Duplicate != 2 || s.ListedDuplicate != 2 {
			t.Fatalf("summary %+v, want New=1 Duplicate=2 ListedDuplicate=2", s)
		}
		wantLive(t, l, p1.Key)
		wantDuplicate(t, l, p2.Key, p1.Key)
		wantDuplicate(t, l, p3.Key, p1.Key)
		for _, k := range []posting.Key{p2.Key, p3.Key} {
			if !strings.Contains(l.reasons[k], "same url") {
				t.Fatalf("%s reason = %q, want substring %q", k, l.reasons[k], "same url")
			}
		}
	})

	t.Run("revived duplicate earlier in same board folds later posting with same URL", func(t *testing.T) {
		l := newReasonLedger(t)
		oldSurv := ghJob(t, "999", "Old Survivor", "Remote", "https://boards.greenhouse.io/acme/jobs/9999999")
		reconcileOne(t, l, board, t0, oldSurv)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: oldSurv.Key, Status: posting.Dead}); err != nil {
			t.Fatal(err)
		}

		reviving := dcJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: reviving.Key, Status: posting.Duplicate, Posting: &reviving,
			Annotations: map[string]string{DescHashKey: reviving.DescriptionHash(), DuplicateOfKey: string(oldSurv.Key)},
			Reason:      "duplicate of " + string(oldSurv.Key),
		}); err != nil {
			t.Fatal(err)
		}

		later := dcJob(t, "d2", "Platform Lead", "Berlin", sharedURL+"?utm_source=dice")
		s := reconcileOne(t, l, dcBoard, t0.Add(time.Hour), reviving, later)
		if s.Revived != 1 || s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want Revived=1 New=0 Duplicate=1", s)
		}
		wantLive(t, l, reviving.Key)
		wantDuplicate(t, l, later.Key, reviving.Key)
		if !strings.Contains(l.reasons[later.Key], "same url") {
			t.Fatalf("%s reason = %q, want substring %q", later.Key, l.reasons[later.Key], "same url")
		}
	})
}

func TestMarkURLTwinsWeakScrapesAndMultiCopyJobBoards(t *testing.T) {
	dcJob := func(t *testing.T, id, title, loc, url string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
	}
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("employer ATS demotes weakKey job-board scrape even when company title location differ", func(t *testing.T) {
		l := newReasonLedger(t)
		liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
		scrape := posting.Posting{
			Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page,
			Company: "Acme Inc.", Title: "Principal Platform Engineer", Location: "US - Remote",
			URL: sharedURL + "?utm_source=linkedin", Description: "d",
		}
		reconcileOne(t, l, liBoard, t0, scrape)
		wantLive(t, l, scrape.Key)

		emp := ghJob(t, "4012345", "Staff Engineer", "San Francisco, CA", sharedURL)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, scrape.Key, emp.Key)
		if !strings.Contains(l.reasons[scrape.Key], "same url") {
			t.Fatalf("%s reason = %q, want substring %q", scrape.Key, l.reasons[scrape.Key], "same url")
		}
	})

	t.Run("employer ATS demotes multiple pre-existing Live job-board copies and reparents children", func(t *testing.T) {
		l := openLedger(t)
		jb1 := dcJob(t, "d1", "Platform Lead", "Berlin", sharedURL)
		jb2 := posting.Posting{
			Key: boardKey(t, "hm", "h1"), ATS: posting.Himalayas,
			Company: "Acme Corp", Title: "Senior Staff Engineer", Location: "Remote",
			URL: sharedURL + "?utm_source=himalayas", Description: "d",
		}
		// Seed two pre-existing Live job-board records sharing the same URL.
		for _, p := range []posting.Posting{jb1, jb2} {
			p := p
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
				Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "new",
			}); err != nil {
				t.Fatal(err)
			}
		}
		child1 := posting.Posting{
			Key: posting.Key("pg:www-indeed-com-scrape:11"), ATS: posting.Page,
			Company: "Acme", Title: "Platform Lead", Location: "Berlin",
			URL: "https://indeed.example/11", Description: "d",
		}
		child2 := posting.Posting{
			Key: posting.Key("pg:www-linkedin-com-scrape:22"), ATS: posting.Page,
			Company: "Acme", Title: "Senior Staff Engineer", Location: "Remote",
			URL: "https://linkedin.example/22", Description: "d",
		}
		for _, pair := range []struct {
			child  posting.Posting
			parent posting.Key
		}{
			{child1, jb1.Key},
			{child2, jb2.Key},
		} {
			p := pair.child
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p.Key, Status: posting.Duplicate, Posting: &p,
				Annotations: map[string]string{DescHashKey: p.DescriptionHash(), DuplicateOfKey: string(pair.parent)},
				Reason:      "legacy child",
			}); err != nil {
				t.Fatal(err)
			}
		}

		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		s := reconcileOne(t, l, board, t0.Add(time.Hour), emp)
		if s.New != 1 || s.Duplicate != 2 {
			t.Fatalf("summary %+v, want New=1 Duplicate=2", s)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb1.Key, emp.Key)
		wantDuplicate(t, l, jb2.Key, emp.Key)
		wantDuplicate(t, l, child1.Key, emp.Key)
		wantDuplicate(t, l, child2.Key, emp.Key)
	})

	t.Run("multi-copy URL skips demotion when protected or worked-on or employer ATS claims URL", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			setup   func(t *testing.T, l ledger.Ledger, rc *Reconciler, jb1, jb2 posting.Posting)
			wantJB2 posting.Status
		}{
			{
				name: "protected_job_board_blocks_url",
				setup: func(t *testing.T, l ledger.Ledger, rc *Reconciler, jb1, _ posting.Posting) {
					rc.Protect(func(k posting.Key) bool { return k == jb1.Key })
				},
				wantJB2: posting.Live,
			},
			{
				name: "worked_on_digested_job_board_blocks_url",
				setup: func(t *testing.T, l ledger.Ledger, rc *Reconciler, jb1, _ posting.Posting) {
					if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jb1.Key, Status: posting.Digested}); err != nil {
						t.Fatal(err)
					}
					rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == jb1.Key })
				},
				wantJB2: posting.Live,
			},
			{
				name: "other_employer_ats_blocks_url",
				setup: func(t *testing.T, l ledger.Ledger, _ *Reconciler, _, _ posting.Posting) {
					otherEmp := lvJob(t, "a1", "Other Employer", "NYC", sharedURL)
					if err := l.Append(ctx, ledger.Event{
						V: ledger.SchemaVersion, At: t0, Key: otherEmp.Key, Status: posting.Live, Posting: &otherEmp,
						Annotations: map[string]string{DescHashKey: otherEmp.DescriptionHash()}, Reason: "new",
					}); err != nil {
						t.Fatal(err)
					}
				},
				wantJB2: posting.Live,
			},
			{
				name: "unworked_digested_job_board_is_untouched_while_live_copy_is_demoted",
				setup: func(t *testing.T, l ledger.Ledger, _ *Reconciler, jb1, _ posting.Posting) {
					if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jb1.Key, Status: posting.Digested}); err != nil {
						t.Fatal(err)
					}
				},
				wantJB2: posting.Duplicate,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jb1 := dcJob(t, "d1", "Platform Lead", "Berlin", sharedURL)
				jb2 := posting.Posting{
					Key: boardKey(t, "hm", "h1"), ATS: posting.Himalayas,
					Company: "Acme", Title: "Staff Engineer", Location: "Remote",
					URL: sharedURL, Description: "d",
				}
				for _, p := range []posting.Posting{jb1, jb2} {
					p := p
					if err := l.Append(ctx, ledger.Event{
						V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
						Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "new",
					}); err != nil {
						t.Fatal(err)
					}
				}
				rc := NewReconciler(l)
				tc.setup(t, l, rc, jb1, jb2)
				emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
				if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				wantLive(t, l, emp.Key)
				wantStatus(t, l, jb2.Key, tc.wantJB2)
				if tc.wantJB2 == posting.Duplicate {
					wantDuplicate(t, l, jb2.Key, emp.Key)
					wantStatus(t, l, jb1.Key, posting.Digested)
				}
			})
		}
	})
}
