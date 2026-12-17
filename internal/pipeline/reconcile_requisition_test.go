package pipeline

import (
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// The same company, title and place under two ATSes is not by itself one job:
// a company reuses a title across requisitions, and one role opened twice is two
// jobs. Without a shared link or requisition id the records stay separate, in
// either arrival order.
func TestSameTupleOnTwoATSesWithNoSharedIDStaysTwoRecords(t *testing.T) {
	gh := func(t *testing.T) posting.Posting { return ghBare(t, "1", "Staff Engineer", "Remote") }
	lv := func(t *testing.T) posting.Posting { return lvBare(t, "a1", "Staff Engineer", "Remote") }
	t.Run("gh then lv", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, board, t0, gh(t))
		s := reconcileOne(t, l, lvBoard, t0.Add(time.Hour), lv(t))
		if s.Duplicate != 0 || s.New != 1 {
			t.Fatalf("summary %+v", s)
		}
		wantLive(t, l, gh(t).Key, lv(t).Key)
	})
	t.Run("lv then gh", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, lvBoard, t0, lv(t))
		s := reconcileOne(t, l, board, t0.Add(time.Hour), gh(t))
		if s.Duplicate != 0 || s.New != 1 {
			t.Fatalf("summary %+v", s)
		}
		wantLive(t, l, gh(t).Key, lv(t).Key)
	})
	t.Run("a listing that arrives together", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, board, t0, gh(t))
		reconcileOne(t, l, lvBoard, t0, lv(t))
		reconcileOne(t, l, board, t0.Add(24*time.Hour), gh(t)) // a later run changes nothing
		reconcileOne(t, l, lvBoard, t0.Add(24*time.Hour), lv(t))
		wantLive(t, l, gh(t).Key, lv(t).Key)
	})
}

// A requisition id both records carry is proof, whichever way each carries it,
// and a different one is proof of the opposite.
func TestCrossATSFoldNeedsASharedRequisitionID(t *testing.T) {
	withReq := func(p posting.Posting, link string) posting.Posting {
		p.URL = link
		return p
	}
	for _, tc := range []struct {
		name     string
		ghURL    string
		lvURL    string
		wantFold bool
	}{
		{"the same req_id in both links", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", "https://jobs.lever.co/acmelv/a1?req_id=r10234", true},
		{"the same job_id parameter", "https://boards.greenhouse.io/acme/jobs/1?job_id=77123", "https://jobs.lever.co/acmelv/a1?jobid=77123", true},
		{"another req_id", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", "https://jobs.lever.co/acmelv/a1?req_id=R-10235", false},
		{"an id on one side only", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", "https://jobs.lever.co/acmelv", false},
		{"too short to be an id", "https://boards.greenhouse.io/acme/jobs/1?req_id=12", "https://jobs.lever.co/acmelv/a1?req_id=12", false},
		{"no digit to be an id", "https://boards.greenhouse.io/acme/jobs/1?req_id=abcd", "https://jobs.lever.co/acmelv/a1?req_id=abcd", false},
		// gh_jid is Greenhouse's own id, not a number the company gave the job.
		{"gh_jid is not a requisition", "https://acme.example/careers?gh_jid=4012345", "https://jobs.lever.co/acmelv/a1?gh_jid=4012345", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			gh := withReq(ghBare(t, "1", "Staff Engineer", "Remote"), tc.ghURL)
			lv := withReq(lvBare(t, "a1", "Staff Engineer", "Remote"), tc.lvURL)
			reconcileOne(t, l, board, t0, gh)
			reconcileOne(t, l, lvBoard, t0.Add(time.Hour), lv)
			if tc.wantFold {
				wantDuplicate(t, l, lv.Key, gh.Key)
				wantLive(t, l, gh.Key)
			} else {
				wantLive(t, l, gh.Key, lv.Key)
			}
		})
	}
}

// Workday, Oracle HCM, Jibe and IBM keys end in the requisition number, so two
// records of those ATSes share one when their keys do.
func TestRequisitionIDsFromKeysFoldAcrossATSes(t *testing.T) {
	wdKey, err := posting.WorkdayKey("acme", "ext", "JR-1234")
	if err != nil {
		t.Fatal(err)
	}
	ocKey, err := posting.OracleHCMKey("acme", "cx", "jr1234")
	if err != nil {
		t.Fatal(err)
	}
	other, err := posting.OracleHCMKey("acme", "cx", "jr9999")
	if err != nil {
		t.Fatal(err)
	}
	wd := posting.Posting{Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Data Engineer", Location: "Austin, TX", Description: "d"}
	oc := posting.Posting{Key: ocKey, ATS: posting.OracleHCM, Company: "Acme", Title: "Data Engineer", Location: "Austin, TX", Description: "d"}
	oc2 := posting.Posting{Key: other, ATS: posting.OracleHCM, Company: "Acme", Title: "Data Engineer", Location: "Austin, TX", Description: "d"}
	wdBoard := sources.Board{ATS: posting.Workday, Token: "acme/ext", Company: "Acme"}
	ocBoard := sources.Board{ATS: posting.OracleHCM, Token: "acme/cx", Company: "Acme"}

	l := openLedger(t)
	reconcileOne(t, l, wdBoard, t0, wd)
	reconcileOne(t, l, ocBoard, t0.Add(time.Hour), oc, oc2)
	wantDuplicate(t, l, oc.Key, wd.Key)
	wantLive(t, l, wd.Key, oc2.Key) // another number at the same place is another requisition
}

// The same ATS lists distinct requisitions as distinct ids, so a shared
// requisition id never folds two records of one ATS: that is unchanged.
func TestSameATSNeverFoldsOnARequisitionID(t *testing.T) {
	l := openLedger(t)
	a := ghJob(t, "1", "Staff Engineer", "Remote", "https://acme.example/jobs/a?req_id=R-10234")
	b := ghJob(t, "2", "Staff Engineer", "Remote", "https://acme.example/jobs/b?req_id=R-10234")
	reconcileOne(t, l, board, t0, a, b)
	wantLive(t, l, a.Key, b.Key)
}

// Records an earlier build folded on the tuple alone stay folded: this build
// unfolds nothing. A duplicate whose survivor stands is left alone when its
// board lists it again, and one whose survivor is gone comes back live, not
// folded again on a tuple with no shared id.
func TestTwinsFoldedByTheTupleOnlyStayFoldedAndReviveSafely(t *testing.T) {
	gh := ghBare(t, "1", "Staff Engineer", "Remote")
	lv := lvBare(t, "a1", "Staff Engineer", "Remote")
	seed := func(t *testing.T) ledger.Ledger {
		l := openLedger(t)
		reconcileOne(t, l, board, t0, gh)
		// The record an older build wrote: stored as a duplicate of gh on the
		// tuple alone.
		e := ledger.Event{V: ledger.SchemaVersion, At: t0, Key: lv.Key, Status: posting.Duplicate, Posting: &lv,
			Annotations: map[string]string{DuplicateOfKey: string(gh.Key), DescHashKey: sourceHash(postingATS(lv), lv.Description)},
			Reason:      "duplicate of " + string(gh.Key) + " (same role on another ats)"}
		if err := l.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
		return l
	}
	t.Run("the survivor stands", func(t *testing.T) {
		l := seed(t)
		for run := 1; run <= 3; run++ {
			now := t0.Add(time.Duration(run) * 24 * time.Hour)
			reconcileOne(t, l, board, now, gh)
			s := reconcileOne(t, l, lvBoard, now, lv)
			if s.Revived != 0 || s.Unchanged != 1 {
				t.Fatalf("run %d: summary %+v", run, s)
			}
		}
		wantDuplicate(t, l, lv.Key, gh.Key)
	})
	t.Run("the survivor is gone", func(t *testing.T) {
		l := seed(t)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: gh.Key, Status: posting.Dead}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, t0.Add(48*time.Hour), lv)
		if s.Revived != 1 {
			t.Fatalf("summary %+v", s)
		}
		wantLive(t, l, lv.Key)
		if r := rec(t, l, lv.Key); r.Annotations[DuplicateOfKey] != "" {
			t.Errorf("the revived record still names a survivor: %v", r.Annotations)
		}
	})
	t.Run("a new listing of the survivor does not unfold it", func(t *testing.T) {
		l := seed(t)
		reconcileOne(t, l, board, t0.Add(time.Hour), ghBare(t, "1", "Staff Engineer", "Remote"))
		wantDuplicate(t, l, lv.Key, gh.Key)
	})
}

// A fallback- or page-keyed posting (an inbox or page job) is held to the same
// rule as an ATS one: it folds into an ATS record only when the two share a
// link or a requisition id. The same company, title and place alone leaves both
// records, in either arrival order.
func TestWeakKeyedPostingFoldsOnlyOnASharedLinkOrRequisitionID(t *testing.T) {
	fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	pgKey, err := posting.PageKey("acmepage", "https://careers.acme.test/jobs/777")
	if err != nil {
		t.Fatal(err)
	}
	pageBoard := sources.Board{ATS: posting.Page, Token: "acmepage", Company: "Acme", URL: "https://careers.acme.test/jobs"}
	xBoard := sources.Board{ATS: posting.Other, Token: "x"}
	for _, tc := range []struct {
		name     string
		ghURL    string
		weak     posting.Posting
		bd       sources.Board
		wantFold bool
	}{
		{"x key, tuple only", "https://boards.greenhouse.io/acme", posting.Posting{Key: fk, ATS: posting.Other}, xBoard, false},
		{"pg key, tuple only", "https://boards.greenhouse.io/acme", posting.Posting{Key: pgKey, ATS: posting.Page, URL: "https://careers.acme.test/jobs/777"}, pageBoard, false},
		{"x key, another requisition id", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", posting.Posting{Key: fk, ATS: posting.Other, URL: "https://x.example/a?req_id=R-99999"}, xBoard, false},
		{"x key, the same requisition id", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", posting.Posting{Key: fk, ATS: posting.Other, URL: "https://x.example/a?req_id=r10234"}, xBoard, true},
		{"pg key, the same requisition id", "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234", posting.Posting{Key: pgKey, ATS: posting.Page, URL: "https://careers.acme.test/jobs/777?req_id=R10234"}, pageBoard, true},
		{"pg key, the same link", "https://careers.acme.test/jobs/777", posting.Posting{Key: pgKey, ATS: posting.Page, URL: "https://careers.acme.test/jobs/777"}, pageBoard, true},
	} {
		weak := tc.weak
		weak.Company, weak.Title, weak.Location, weak.Description = "Acme", "Staff Engineer", "Remote", "d"
		gh := ghBare(t, "1", "Staff Engineer", "Remote")
		gh.URL = tc.ghURL
		check := func(t *testing.T, l ledger.Ledger) {
			if tc.wantFold {
				wantDuplicate(t, l, weak.Key, gh.Key)
				wantLive(t, l, gh.Key)
			} else {
				wantLive(t, l, weak.Key, gh.Key)
			}
		}
		t.Run(tc.name+", ats first", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, board, t0, gh)
			reconcileOne(t, l, tc.bd, t0.Add(time.Hour), weak)
			check(t, l)
		})
		t.Run(tc.name+", weak first", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, tc.bd, t0, weak)
			reconcileOne(t, l, board, t0.Add(time.Hour), gh)
			check(t, l)
		})
	}
}

func TestRequisitionIDsReadKeysAndLinksAndFoldThem(t *testing.T) {
	wdKey, _ := posting.WorkdayKey("acme", "ext", "JR-1234")
	ghKey, _ := posting.GreenhouseKey("acme", "4012345")
	for _, tc := range []struct {
		name string
		key  posting.Key
		p    posting.Posting
		want []string
	}{
		{"a workday key", wdKey, posting.Posting{}, []string{"jr1234"}},
		{"a greenhouse key is not a requisition", ghKey, posting.Posting{}, nil},
		{"req_id in the link", ghKey, posting.Posting{URL: "https://x.example/job/5?req_id=R%2D55"}, []string{"r55"}},
		{"both links, once each", ghKey, posting.Posting{URL: "https://x.example/a?req_id=AB123", ApplyURL: "https://x.example/b?req_id=ab-123"}, []string{"ab123"}},
		{"a key and a link", wdKey, posting.Posting{URL: "https://x.example/a?jid=999"}, []string{"999", "jr1234"}},
		{"too short", ghKey, posting.Posting{URL: "https://x.example/a?req_id=12"}, nil},
		{"no digit", ghKey, posting.Posting{URL: "https://x.example/a?req_id=abcdef"}, nil},
		{"gh_jid is not one", ghKey, posting.Posting{URL: "https://x.example/a?gh_jid=4012345"}, nil},
		{"an unusable link", ghKey, posting.Posting{URL: "not a url ?? req_id=999"}, nil},
		{"no key, no link", "", posting.Posting{}, nil},
	} {
		got := requisitionIDs(tc.key, tc.p)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if !sharesRequisition([]string{"a1b", "c22"}, []string{"c22", "d33"}) || sharesRequisition([]string{"a1b"}, []string{"c22"}) || sharesRequisition(nil, []string{"c22"}) {
		t.Error("sharesRequisition")
	}
}

func TestClassifyRequisitionsProvenance(t *testing.T) {
	wdKey, _ := posting.WorkdayKey("acme", "careers", "JR-1001")
	ocKey, _ := posting.OracleHCMKey("acme", "cx", "REQ-420")
	jbKey, _ := posting.JibeKey("acme", "JB-880")
	ibmKey, _ := posting.IBMKey("acme", "IBM-990")
	ghKey, _ := posting.GreenhouseKey("acme", "4012345")
	dcKey := boardKey(t, "dc", "abc")
	hmKey := boardKey(t, "hm", "abc")

	for _, tc := range []struct {
		name      string
		key       posting.Key
		p         posting.Posting
		wantAuth  []string
		wantBoard []string
		wantAll   []string
	}{
		{
			name:     "workday key is authoritative",
			key:      wdKey,
			wantAuth: []string{"jr1001"},
			wantAll:  []string{"jr1001"},
		},
		{
			name:     "oracle hcm key is authoritative",
			key:      ocKey,
			wantAuth: []string{"req420"},
			wantAll:  []string{"req420"},
		},
		{
			name:     "jibe key is authoritative",
			key:      jbKey,
			wantAuth: []string{"jb880"},
			wantAll:  []string{"jb880"},
		},
		{
			name:     "ibm key is authoritative",
			key:      ibmKey,
			wantAuth: []string{"ibm990"},
			wantAll:  []string{"ibm990"},
		},
		{
			name:     "explicit req_id on aggregator host is authoritative",
			key:      dcKey,
			p:        posting.Posting{URL: "https://www.dice.com/job-detail/abc?req_id=JR-2002"},
			wantAuth: []string{"jr2002"},
			wantAll:  []string{"jr2002"},
		},
		{
			name:      "job_id on aggregator host is board-local",
			key:       dcKey,
			p:         posting.Posting{URL: "https://www.dice.com/job-detail/abc?job_id=987654321"},
			wantBoard: []string{"987654321"},
			wantAll:   []string{"987654321"},
		},
		{
			name:      "jobid on aggregator host is board-local",
			key:       hmKey,
			p:         posting.Posting{URL: "https://himalayas.app/jobs/abc?jobid=555123"},
			wantBoard: []string{"555123"},
			wantAll:   []string{"555123"},
		},
		{
			name:      "jid on aggregator host is board-local",
			key:       dcKey,
			p:         posting.Posting{URL: "https://www.indeed.com/viewjob?jid=abc12345"},
			wantBoard: []string{"abc12345"},
			wantAll:   []string{"abc12345"},
		},
		{
			name:     "job_id on employer host is authoritative",
			key:      ghKey,
			p:        posting.Posting{URL: "https://careers.acme.test/jobs/1?job_id=77123"},
			wantAuth: []string{"77123"},
			wantAll:  []string{"77123"},
		},
		{
			name:     "jid on employer ATS host is authoritative",
			key:      ghKey,
			p:        posting.Posting{URL: "https://boards.greenhouse.io/acme/jobs/1?jid=88123"},
			wantAuth: []string{"88123"},
			wantAll:  []string{"88123"},
		},
		{
			name: "aggregator job_id with employer ApplyURL job_id splits provenance",
			key:  dcKey,
			p: posting.Posting{
				URL:      "https://www.dice.com/job-detail/abc?job_id=987654321",
				ApplyURL: "https://careers.acme.test/apply?job_id=JR-2002",
			},
			wantAuth:  []string{"jr2002"},
			wantBoard: []string{"987654321"},
			wantAll:   []string{"987654321", "jr2002"},
		},
		{
			name:      "aggregator url with both req_id and job_id splits provenance",
			key:       dcKey,
			p:         posting.Posting{URL: "https://www.dice.com/job-detail/abc?req_id=JR-2002&job_id=987654321"},
			wantAuth:  []string{"jr2002"},
			wantBoard: []string{"987654321"},
			wantAll:   []string{"987654321", "jr2002"},
		},
		{
			name: "gh_jid and short or non-digit values are ignored",
			key:  dcKey,
			p:    posting.Posting{URL: "https://www.dice.com/job-detail/abc?gh_jid=4012345&job_id=12&req_id=abcdef"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyRequisitions(tc.key, tc.p)
			if !slices.Equal(got.auth, tc.wantAuth) {
				t.Errorf("auth = %v, want %v", got.auth, tc.wantAuth)
			}
			if !slices.Equal(got.boardLocal, tc.wantBoard) {
				t.Errorf("boardLocal = %v, want %v", got.boardLocal, tc.wantBoard)
			}
			if !slices.Equal(got.all, tc.wantAll) {
				t.Errorf("all = %v, want %v", got.all, tc.wantAll)
			}
			if !slices.Equal(requisitionIDs(tc.key, tc.p), tc.wantAll) {
				t.Errorf("requisitionIDs = %v, want %v", requisitionIDs(tc.key, tc.p), tc.wantAll)
			}
		})
	}
}

// A weak-keyed posting only folds onto an open ATS survivor in atsTwinSharing:
// Dropped ATS records and Duplicate ATS records whose resolved root is closed
// (Dropped or Dead) are skipped, while Duplicate ATS records whose resolved
// root is open still fold onto that root.
func TestWeakKeyedPostingSkipsDroppedATSAndClosedDuplicateRoots(t *testing.T) {
	fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	xBoard := sources.Board{ATS: posting.Other, Token: "x"}
	weak := posting.Posting{
		Key: fk, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer",
		Location: "Remote", URL: "https://x.example/a?req_id=R-10234", Description: "d",
	}

	t.Run("new weak copy stays live beside dropped ATS record", func(t *testing.T) {
		l := openLedger(t)
		gh := ghBare(t, "1", "Staff Engineer", "Remote")
		gh.URL = "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234"
		reconcileOne(t, l, board, t0, gh)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: gh.Key, Status: posting.Dropped, Reason: "dropped",
		}); err != nil {
			t.Fatal(err)
		}

		if got, _, ok := bruteTwinOf(weak, t0.Add(time.Hour), l.All()); ok {
			t.Fatalf("bruteTwinOf returned %s, want no twin", got)
		}
		s := reconcileOne(t, l, xBoard, t0.Add(time.Hour), weak)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, weak.Key)
	})

	t.Run("new weak copy skips duplicate ATS record with dropped root and stays live", func(t *testing.T) {
		l := openLedger(t)
		root := ghBare(t, "1", "Staff Engineer", "Remote")
		root.URL = "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234"
		dup := lvBare(t, "a1", "Staff Engineer", "Remote")
		dup.URL = "https://jobs.lever.co/acmelv/a1?req_id=R-10234"
		reconcileOne(t, l, board, t0, root)
		reconcileOne(t, l, lvBoard, t0.Add(time.Minute), dup)
		wantDuplicate(t, l, dup.Key, root.Key)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: root.Key, Status: posting.Dropped, Reason: "dropped",
		}); err != nil {
			t.Fatal(err)
		}

		if got, _, ok := bruteTwinOf(weak, t0.Add(time.Hour), l.All()); ok {
			t.Fatalf("bruteTwinOf returned %s, want no twin", got)
		}
		s := reconcileOne(t, l, xBoard, t0.Add(time.Hour), weak)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, weak.Key)
	})

	t.Run("new weak copy skips duplicate ATS record with dropped root and folds onto later open ATS record", func(t *testing.T) {
		l := openLedger(t)
		// root (gh:acme:1) is Dropped; dup (gh:acme:2) points to root; open (gh:acme:3) is Live.
		root := ghBare(t, "1", "Staff Engineer", "Remote")
		root.URL = "https://boards.greenhouse.io/acme/jobs/1?req_id=R-99999"
		dup := ghBare(t, "2", "Staff Engineer", "Remote")
		dup.URL = "https://boards.greenhouse.io/acme/jobs/2?req_id=R-10234"
		open := ghBare(t, "3", "Staff Engineer", "Remote")
		open.URL = "https://boards.greenhouse.io/acme/jobs/3?req_id=R-10234"
		reconcileOne(t, l, board, t0, root, dup, open)
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: root.Key, Status: posting.Dropped, Reason: "dropped"},
			{V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: dup.Key, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(root.Key)}, Reason: "dup of dropped"},
		} {
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}

		if got, _, ok := bruteTwinOf(weak, t0.Add(time.Hour), l.All()); !ok || got != open.Key {
			t.Fatalf("bruteTwinOf returned (%s, %v), want (%s, true)", got, ok, open.Key)
		}
		s := reconcileOne(t, l, xBoard, t0.Add(time.Hour), weak)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantDuplicate(t, l, weak.Key, open.Key)
	})

	t.Run("new weak copy resolves duplicate ATS record whose root is open", func(t *testing.T) {
		l := openLedger(t)
		// root (lv:acmelv:z1) is Live and sorts after dup (gh:acme:1).
		// dup shares the requisition ID with weak and points to root.
		root := lvBare(t, "z1", "Staff Engineer", "Remote")
		root.URL = "https://jobs.lever.co/acmelv/z1"
		dup := ghBare(t, "1", "Staff Engineer", "Remote")
		dup.URL = "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234"
		reconcileOne(t, l, lvBoard, t0, root)
		reconcileOne(t, l, board, t0.Add(time.Minute), dup)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: dup.Key, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(root.Key)}, Reason: "dup of open root",
		}); err != nil {
			t.Fatal(err)
		}

		if got, _, ok := bruteTwinOf(weak, t0.Add(time.Hour), l.All()); !ok || got != root.Key {
			t.Fatalf("bruteTwinOf returned (%s, %v), want (%s, true)", got, ok, root.Key)
		}
		s := reconcileOne(t, l, xBoard, t0.Add(time.Hour), weak)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantDuplicate(t, l, weak.Key, root.Key)
	})
}

// A Workday posting and a careers page that share a portal URL and role tuple
// must stay separate when they carry non-empty, disjoint requisition IDs, in
// either arrival order (WD -> PG and PG -> WD). Shared-URL folding still works
// when either posting lacks a requisition ID or both share one.
func TestWeakKeyedPostingConflictingRequisitionsDoNotFoldOnSharedURL(t *testing.T) {
	wdKey, err := posting.WorkdayKey("acme", "careers", "JR-1001")
	if err != nil {
		t.Fatal(err)
	}
	pgKey, err := posting.PageKey("acme-careers", "https://careers.acme.test/jobs/abc")
	if err != nil {
		t.Fatal(err)
	}
	wdBoard := sources.Board{ATS: posting.Workday, Token: "acme/careers", Company: "Acme"}
	pageBoard := sources.Board{ATS: posting.Page, Token: "acme-careers", Company: "Acme", URL: "https://careers.acme.test/jobs"}
	const portalURL = "https://careers.acme.test/apply/777"

	for _, tc := range []struct {
		name     string
		ats      posting.Posting
		atsBoard sources.Board
		pg       posting.Posting
		wantFold bool
	}{
		{
			name: "disjoint requisition ids do not fold on shared portal url",
			ats: posting.Posting{
				Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001",
				ApplyURL: portalURL, Description: "d",
			},
			atsBoard: wdBoard,
			pg: posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://careers.acme.test/jobs/abc?req_id=JR-2002",
				ApplyURL: portalURL, Description: "d",
			},
			wantFold: false,
		},
		{
			name: "shared portal url folds when page lacks a requisition id",
			ats: posting.Posting{
				Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001",
				ApplyURL: portalURL, Description: "d",
			},
			atsBoard: wdBoard,
			pg: posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://careers.acme.test/jobs/abc",
				ApplyURL: portalURL, Description: "d",
			},
			wantFold: true,
		},
		{
			name: "shared portal url folds when ATS lacks a requisition id",
			ats: func() posting.Posting {
				p := ghBare(t, "1", "Staff Engineer", "Remote")
				p.ApplyURL = portalURL
				return p
			}(),
			atsBoard: board,
			pg: posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://careers.acme.test/jobs/abc?req_id=JR-2002",
				ApplyURL: portalURL, Description: "d",
			},
			wantFold: true,
		},
		{
			name: "shared portal url folds when both share a requisition id",
			ats: posting.Posting{
				Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001",
				ApplyURL: portalURL, Description: "d",
			},
			atsBoard: wdBoard,
			pg: posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://careers.acme.test/jobs/abc?req_id=JR-1001",
				ApplyURL: portalURL, Description: "d",
			},
			wantFold: true,
		},
		{
			name: "shared portal url folds when multi-id postings overlap on one requisition id",
			ats: posting.Posting{
				Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001?jid=ALT-900",
				ApplyURL: portalURL, Description: "d",
			},
			atsBoard: wdBoard,
			pg: posting.Posting{
				Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", URL: "https://careers.acme.test/jobs/abc?req_id=ALT-900",
				ApplyURL: portalURL, Description: "d",
			},
			wantFold: true,
		},
	} {
		check := func(t *testing.T, l ledger.Ledger) {
			t.Helper()
			if tc.wantFold {
				wantDuplicate(t, l, tc.pg.Key, tc.ats.Key)
				wantLive(t, l, tc.ats.Key)
			} else {
				wantLive(t, l, tc.ats.Key, tc.pg.Key)
			}
		}
		t.Run(tc.name+" (WD->PG)", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, tc.atsBoard, t0, tc.ats)
			got, _, ok := bruteTwinOf(tc.pg, t0.Add(time.Hour), l.All())
			if tc.wantFold && (!ok || got != tc.ats.Key) {
				t.Fatalf("bruteTwinOf returned (%s, %v), want (%s, true)", got, ok, tc.ats.Key)
			}
			if !tc.wantFold && ok {
				t.Fatalf("bruteTwinOf returned (%s, true), want no twin", got)
			}
			reconcileOne(t, l, pageBoard, t0.Add(time.Hour), tc.pg)
			check(t, l)
		})
		t.Run(tc.name+" (PG->WD)", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, pageBoard, t0, tc.pg)
			reconcileOne(t, l, tc.atsBoard, t0.Add(time.Hour), tc.ats)
			check(t, l)
		})
	}
}

func TestClassifyRequisitionsIDParamsAndCasing(t *testing.T) {
	ghKey, _ := posting.GreenhouseKey("acme", "4012345")
	dcKey := boardKey(t, "dc", "abc")

	for _, tc := range []struct {
		name       string
		key        posting.Key
		p          posting.Posting
		wantAuth   []string
		wantStrong []string
		wantLink   []string
		wantBoard  []string
		wantAll    []string
	}{
		{
			name:     "camelCase jobId on employer host populates auth and link",
			key:      ghKey,
			p:        posting.Posting{ApplyURL: "https://careers.ibm.com/careers/JobDetail?jobId=135407"},
			wantAuth: []string{"135407"},
			wantLink: []string{"135407"},
			wantAll:  []string{"135407"},
		},
		{
			name:     "uppercase JOBID on employer host populates auth and link",
			key:      ghKey,
			p:        posting.Posting{ApplyURL: "https://careers.ibm.com/careers/JobDetail?JOBID=135407"},
			wantAuth: []string{"135407"},
			wantLink: []string{"135407"},
			wantAll:  []string{"135407"},
		},
		{
			name:      "camelCase jobId on aggregator host is boardLocal",
			key:       dcKey,
			p:         posting.Posting{URL: "https://www.dice.com/job-detail/abc?jobId=987654321"},
			wantBoard: []string{"987654321"},
			wantAll:   []string{"987654321"},
		},
		{
			name:       "career_job_req_id on employer host populates strong and auth",
			key:        ghKey,
			p:          posting.Posting{ApplyURL: "https://careers.acme.test/apply?career_job_req_id=JR-2002"},
			wantAuth:   []string{"jr2002"},
			wantStrong: []string{"jr2002"},
			wantAll:    []string{"jr2002"},
		},
		{
			name:       "uppercase CAREER_JOB_REQ_ID on aggregator host populates strong and auth",
			key:        dcKey,
			p:          posting.Posting{URL: "https://www.dice.com/job-detail/abc?CAREER_JOB_REQ_ID=JR-2002"},
			wantAuth:   []string{"jr2002"},
			wantStrong: []string{"jr2002"},
			wantAll:    []string{"jr2002"},
		},
		{
			name:       "uppercase REQ_ID on aggregator host populates strong and auth",
			key:        dcKey,
			p:          posting.Posting{URL: "https://www.dice.com/job-detail/abc?REQ_ID=JR-3003"},
			wantAuth:   []string{"jr3003"},
			wantStrong: []string{"jr3003"},
			wantAll:    []string{"jr3003"},
		},
		{
			name: "gh_jid and currentJobId remain excluded",
			key:  ghKey,
			p:    posting.Posting{URL: "https://careers.acme.test/jobs?gh_jid=4012345&currentJobId=999888"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyRequisitions(tc.key, tc.p)
			if !slices.Equal(got.auth, tc.wantAuth) {
				t.Errorf("auth = %v, want %v", got.auth, tc.wantAuth)
			}
			if !slices.Equal(got.strong, tc.wantStrong) {
				t.Errorf("strong = %v, want %v", got.strong, tc.wantStrong)
			}
			if !slices.Equal(got.link, tc.wantLink) {
				t.Errorf("link = %v, want %v", got.link, tc.wantLink)
			}
			if !slices.Equal(got.boardLocal, tc.wantBoard) {
				t.Errorf("boardLocal = %v, want %v", got.boardLocal, tc.wantBoard)
			}
			if !slices.Equal(got.all, tc.wantAll) {
				t.Errorf("all = %v, want %v", got.all, tc.wantAll)
			}
		})
	}
}

func TestExactURLProvenanceConflictChecks(t *testing.T) {
	wdKey, err := posting.WorkdayKey("acme", "careers", "jr-1001")
	if err != nil {
		t.Fatal(err)
	}
	ibmKey, err := posting.IBMKey("ibm", "135407")
	if err != nil {
		t.Fatal(err)
	}
	wdBoard := sources.Board{ATS: posting.Workday, Token: "acme/careers", Company: "Acme"}
	ibmBoard := sources.Board{ATS: posting.IBM, Token: "ibm", Company: "IBM"}
	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}

	t.Run("dice copy with board-local job_id folds onto workday on exact ApplyURL in both orders", func(t *testing.T) {
		const wdURL = "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001"
		wd := posting.Posting{
			Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
			Location: "Remote", URL: wdURL, Description: "d",
		}
		dc := posting.Posting{
			Key: boardKey(t, "dc", "1"), ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer",
			Location: "Remote", URL: "https://www.dice.com/job-detail?job_id=987654321",
			ApplyURL: wdURL, Description: "d",
		}
		t.Run("workday then dice (urlClaim)", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, wdBoard, t0, wd)
			if got, _, ok := bruteTwinOf(dc, t0.Add(time.Hour), l.All()); !ok || got != wd.Key {
				t.Fatalf("bruteTwinOf = (%s, %v), want (%s, true)", got, ok, wd.Key)
			}
			reconcileOne(t, l, diceBoard, t0.Add(time.Hour), dc)
			wantDuplicate(t, l, dc.Key, wd.Key)
			wantLive(t, l, wd.Key)
		})
		t.Run("dice then workday (markURLTwins)", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, diceBoard, t0, dc)
			reconcileOne(t, l, wdBoard, t0.Add(time.Hour), wd)
			wantDuplicate(t, l, dc.Key, wd.Key)
			wantLive(t, l, wd.Key)
		})
		t.Run("weak-keyed dice copy sharesIdentity with workday", func(t *testing.T) {
			pgKey, err := posting.PageKey("dice-scrape", "https://www.dice.com/job-detail?job_id=987654321")
			if err != nil {
				t.Fatal(err)
			}
			weakDice := posting.Posting{
				Key: pgKey, ATS: posting.Page, SourceHost: "www.dice.com",
				Company: "Acme", Title: "Staff Engineer", Location: "Remote",
				URL: "https://www.dice.com/job-detail?job_id=987654321", ApplyURL: wdURL, Description: "d",
			}
			in := infoOf(ledger.Record{Key: wd.Key, Status: posting.Live, Posting: wd})
			if !sharesIdentity(weakDice, in) {
				t.Fatalf("sharesIdentity returned false for weak Dice copy with board-local job_id")
			}
			if !bruteShares(weakDice, wd, wd.Key) {
				t.Fatalf("bruteShares returned false for weak Dice copy with board-local job_id")
			}
		})
	})

	t.Run("dice copy with IBM camelCase jobId ApplyURL folds onto IBM posting in both orders", func(t *testing.T) {
		const ibmURL = "https://careers.ibm.com/careers/JobDetail?jobId=135407"
		ibm := posting.Posting{
			Key: ibmKey, ATS: posting.IBM, Company: "IBM", Title: "Staff Engineer",
			Location: "Remote", URL: ibmURL, Description: "d",
		}
		dc := posting.Posting{
			Key: boardKey(t, "dc", "ibm1"), ATS: posting.Dice, Company: "IBM", Title: "Staff Engineer",
			Location: "Remote", URL: "https://www.dice.com/job-detail?job_id=987654321",
			ApplyURL: ibmURL, Description: "d",
		}
		t.Run("ibm then dice", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, ibmBoard, t0, ibm)
			reconcileOne(t, l, diceBoard, t0.Add(time.Hour), dc)
			wantDuplicate(t, l, dc.Key, ibm.Key)
			wantLive(t, l, ibm.Key)
		})
		t.Run("dice then ibm", func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, diceBoard, t0, dc)
			reconcileOne(t, l, ibmBoard, t0.Add(time.Hour), ibm)
			wantDuplicate(t, l, dc.Key, ibm.Key)
			wantLive(t, l, ibm.Key)
		})
	})

	t.Run("disjoint req_id or career_job_req_id blocks exact-URL fold", func(t *testing.T) {
		const sharedPortal = "https://careers.acme.test/apply/777"
		for _, tc := range []struct {
			name    string
			copyURL string
			copyKey posting.Key
			copyBd  sources.Board
			copyATS posting.ATS
		}{
			{"job-board req_id conflict", "https://www.dice.com/job-detail/1?req_id=JR-2002", boardKey(t, "dc", "c1"), diceBoard, posting.Dice},
			{"job-board career_job_req_id conflict", "https://www.dice.com/job-detail/2?career_job_req_id=JR-2002", boardKey(t, "dc", "c2"), diceBoard, posting.Dice},
			{"employer career_job_req_id conflict", "https://boards.greenhouse.io/acme/jobs/1?career_job_req_id=JR-2002", ghBare(t, "1", "Staff Engineer", "Remote").Key, board, posting.Greenhouse},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wd := posting.Posting{
					Key: wdKey, ATS: posting.Workday, Company: "Acme", Title: "Staff Engineer",
					Location: "Remote", URL: "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001",
					ApplyURL: sharedPortal, Description: "d",
				}
				other := posting.Posting{
					Key: tc.copyKey, ATS: tc.copyATS, Company: "Acme", Title: "Staff Engineer",
					Location: "Remote", URL: tc.copyURL, ApplyURL: sharedPortal, Description: "d",
				}
				l1 := openLedger(t)
				reconcileOne(t, l1, wdBoard, t0, wd)
				reconcileOne(t, l1, tc.copyBd, t0.Add(time.Hour), other)
				wantLive(t, l1, wd.Key, other.Key)

				l2 := openLedger(t)
				reconcileOne(t, l2, tc.copyBd, t0, other)
				reconcileOne(t, l2, wdBoard, t0.Add(time.Hour), wd)
				wantLive(t, l2, wd.Key, other.Key)
			})
		}
	})

	t.Run("same-board disjoint boardLocal query IDs remain separate on exact URL match", func(t *testing.T) {
		const sharedApply = "https://careers.acme.test/apply/777"
		dc1 := posting.Posting{
			Key: boardKey(t, "dc", "same1"), ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer",
			Location: "Remote", URL: "https://www.dice.com/job-detail/1?job_id=11111",
			ApplyURL: sharedApply, Description: "d",
		}
		dc2 := posting.Posting{
			Key: boardKey(t, "dc", "same2"), ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer",
			Location: "Remote", URL: "https://www.dice.com/job-detail/2?job_id=22222",
			ApplyURL: sharedApply, Description: "d",
		}
		l := openLedger(t)
		reconcileOne(t, l, diceBoard, t0, dc1)
		if got, _, ok := bruteTwinOf(dc2, t0.Add(time.Hour), l.All()); ok {
			t.Fatalf("bruteTwinOf returned %s, want no twin for same-board disjoint boardLocal IDs", got)
		}
		reconcileOne(t, l, diceBoard, t0.Add(time.Hour), dc2)
		wantLive(t, l, dc1.Key, dc2.Key)
	})
}
