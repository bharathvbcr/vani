package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func putReqConflictPosting(t *testing.T, l ledger.Ledger, p posting.Posting, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	if p.ATS == "" {
		p.ATS = p.Key.ATS()
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: p.Key, Status: st, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	return p.Key
}

// Disjoint authoritative requisition IDs (reqKeyATS keys and explicit ?req_id=
// parameters) must block terminal Duplicate folds across every lexical fold
// path in AnnotateNearDuplicates: same-company window Jaccard, containment,
// excerpt containment, related-company, related-recovery, staffing-agency, and
// cut-title (cutPass). Each subtest verifies a positive control (no conflict)
// folds through the intended path before verifying the conflicting pair stays
// Live.
func TestNearDupConflictingRequisitionsBlockedAcrossAllLexicalPaths(t *testing.T) {
	wdKey := func(t *testing.T, tenant, site, req string) posting.Key {
		t.Helper()
		k, err := posting.WorkdayKey(tenant, site, req)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	t.Run("same-company window jaccard", func(t *testing.T) {
		jd := words("samecompanytemplate", 120)

		// Positive control: matching requisition IDs fold.
		lPos := openLedger(t)
		ownPos := putReqConflictPosting(t, lPos, posting.Posting{
			Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd,
		}, t0, posting.Live)
		copyPos := putReqConflictPosting(t, lPos, posting.Posting{
			Key: boardKey(t, "gh", "pos-1"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd, URL: "https://boards.greenhouse.io/acme/jobs/1?req_id=JR-1001",
		}, t1, posting.Live)
		if rep := annotate(t, lPos, t1, NearDupOptions{}); rep.Duplicates != 1 {
			t.Fatalf("positive control report = %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, lPos, copyPos, ownPos)

		// Conflicting Workday keys stay Live.
		l := openLedger(t)
		k1 := putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd,
		}, t0, posting.Live)
		k2 := putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey(t, "acme", "careers", "jr-2002"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd,
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("disjoint Workday keys folded: %+v", rep)
		}
		wantStatus(t, l, k1, posting.Live)
		wantStatus(t, l, k2, posting.Live)
		if r := rec(t, l, k2); r.Annotations[AnnDupSiblingOf] != "" {
			t.Fatalf("same-place conflicting requisition annotated as sibling: %v", r.Annotations)
		}
	})

	t.Run("board-onto-employer containment", func(t *testing.T) {
		jd := words("containmentcore", 120)
		wrapped := words("boardwrapper", 100) + jd

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via containment", "https://www.dice.com/job-detail/1", true},
			{"conflicting req_id stays live", "https://www.dice.com/job-detail/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd,
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: wrapped, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.TextWidened != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 TextWidened=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 {
					t.Fatalf("conflicting req_id folded via containment: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("board-onto-employer excerpt containment", func(t *testing.T) {
		intro := words("intro", 220)
		body := words("rolebody", 140)
		tail := words("tail", 540)
		fullEmp := intro + body + tail

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via excerpt", "https://www.dice.com/job-detail/1", true},
			{"conflicting req_id stays live", "https://www.dice.com/job-detail/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Engineer",
					Location: "Austin, TX", Description: fullEmp,
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Acme", Title: "Engineer",
					Location: "Austin, TX", Description: body, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.ExcerptFolds != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 ExcerptFolds=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 || rep.ExcerptFolds != 0 {
					t.Fatalf("conflicting req_id folded via excerpt containment: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("related-company", func(t *testing.T) {
		jd := words("relatedcompanyjd", 120)

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via related company", "https://www.dice.com/job-detail/1", true},
			{"conflicting req_id stays live", "https://www.dice.com/job-detail/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd,
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Acme Labs", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.CompanyWidened != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 CompanyWidened=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 {
					t.Fatalf("conflicting req_id folded via related-company: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("related-company recovery", func(t *testing.T) {
		jd := words("amazonrecoveryjd", 150)

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via related recovery", "https://www.dice.com/job-detail/1", true},
			{"conflicting req_id stays live", "https://www.dice.com/job-detail/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "amazon", "careers", "jr-1001"), Company: "Amazon", Title: "Software Engineer",
					Location: "Seattle, WA", Description: jd,
				}, t0, posting.Digested)
				putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "gh", "2"), Company: "Amazon Robotics", Title: "Software Engineer",
					Location: "Seattle, WA", Description: words("amazonrobotics", 150),
				}, t0.Add(time.Minute), posting.Digested)
				putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "gh", "3"), Company: "Amazon Kuiper", Title: "Software Engineer",
					Location: "Seattle, WA", Description: words("amazonkuiper", 150),
				}, t0.Add(2*time.Minute), posting.Digested)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Amazon Web Services", Title: "Software Engineer",
					Location: "Seattle, WA", Description: jd, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.RelatedSkipped != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 CompanyWidened=1 RelatedSkipped=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 {
					t.Fatalf("conflicting req_id folded via related-recovery: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("staffing-agency", func(t *testing.T) {
		jd := words("agencytemplatejd", 150)

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via staffing agency", "https://www.dice.com/job-detail/1", true},
			{"conflicting req_id stays live", "https://www.dice.com/job-detail/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd,
					URL: "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-TX/Engineer_JR-1001",
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Apex Staffing Partners", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd,
					URL:      tc.boardURL,
					ApplyURL: "https://acme.wd5.myworkdayjobs.com/careers/job/Austin-TX/Engineer_apply",
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 AgencyFolds=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("conflicting req_id folded via staffing-agency: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("cut-title cutPass", func(t *testing.T) {
		jd := words("cuttitlejd", 120)
		full := "Distributed Systems Software Engineer, Inference and Runtime Platform - San Francisco"
		cut := cutTitle(t, full, 80)

		for _, tc := range []struct {
			name     string
			boardURL string
			wantFold bool
		}{
			{"without req_id folds via cutPass", "https://himalayas.app/jobs/1", true},
			{"conflicting req_id stays live", "https://himalayas.app/jobs/1?req_id=JR-2002", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey(t, "acme", "careers", "jr-1001"), Company: "Acme", Title: full,
					Location: "San Francisco, CA", Description: jd,
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "hm", "1"), Company: "Acme", Title: cut,
					Location: "San Francisco, CA", Description: jd, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 || rep.TitleWidened != 1 {
						t.Fatalf("report = %+v, want Duplicates=1 TitleWidened=1", rep)
					}
					wantDuplicate(t, l, copyK, own)
					return
				}
				if rep.Duplicates != 0 {
					t.Fatalf("conflicting req_id folded via cutPass: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})
}

// Provenance rules for board-local query parameters (job_id, jobid, jid) on
// aggregator hosts:
//   - Cross-tier (job board onto employer) allows lexical folding when the
//     board carries only a board-local ID and no conflicting authoritative ID.
//   - Same-source (two postings from the same job board) blocks folding when
//     their board-local IDs are disjoint, unless they share an authoritative ID.
//   - Cross-board (two different job boards) allows lexical folding when only
//     board-local IDs differ.
func TestNearDupProvenanceBoardLocalIDs(t *testing.T) {
	jd := words("provenanceboardjd", 120)
	wdKey, err := posting.WorkdayKey("acme", "careers", "jr-1001")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("cross-tier board-local job_id, jobid, and jid still fold onto employer", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			boardKey posting.Key
			boardURL string
		}{
			{"dice job_id", boardKey(t, "dc", "1"), "https://www.dice.com/job-detail/abc?job_id=987654321"},
			{"himalayas jobid", boardKey(t, "hm", "1"), "https://himalayas.app/jobs/abc?jobid=555123"},
			{"indeed jid", boardKey(t, "dc", "2"), "https://www.indeed.com/viewjob?jid=abc12345"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := putReqConflictPosting(t, l, posting.Posting{
					Key: wdKey, Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd,
				}, t0, posting.Live)
				copyK := putReqConflictPosting(t, l, posting.Posting{
					Key: tc.boardKey, Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd, URL: tc.boardURL,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 {
					t.Fatalf("board-local parameter blocked cross-tier fold: %+v", rep)
				}
				wantDuplicate(t, l, copyK, own)
			})
		}
	})

	t.Run("cross-tier board-local job_id still folds via two-sided body containment", func(t *testing.T) {
		intro := words("empintro", 60)
		body := words("sharedcore", 260)
		footer := words("boardfooter", 45)
		l := openLedger(t)
		own := putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey, Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: intro + body,
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "hm", "1"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: body + footer,
			URL: "https://himalayas.app/jobs/abc?job_id=987654321",
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TwoSidedBodyFolds != 1 {
			t.Fatalf("report = %+v, want Duplicates=1 TwoSidedBodyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
	})

	// The apply link's conflicting id is an explicit req_id, the employer's
	// requisition. A careers site's ?job_id= is that site's own job number and
	// is not weighed against a key's requisition
	// (TestNearDupCareersLinkJobIDDoesNotOutweighKeyRequisition).
	t.Run("cross-tier board-local plus conflicting employer-host ApplyURL req_id stays live", func(t *testing.T) {
		l := openLedger(t)
		putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey, Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd,
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "1"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd,
			URL:      "https://www.dice.com/job-detail/abc?job_id=987654321",
			ApplyURL: "https://careers.acme.test/apply?req_id=JR-2002",
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("conflicting employer-host ApplyURL req_id folded: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("same-source job board pairs", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			urlA     string
			urlB     string
			wantFold bool
		}{
			{
				name:     "disjoint board-local job_id stay live",
				urlA:     "https://www.dice.com/job-detail/a?job_id=11111",
				urlB:     "https://www.dice.com/job-detail/b?job_id=22222",
				wantFold: false,
			},
			{
				name:     "matching board-local job_id folds",
				urlA:     "https://www.dice.com/job-detail/a?job_id=11111",
				urlB:     "https://www.dice.com/job-detail/b?job_id=11111",
				wantFold: true,
			},
			{
				name:     "one side without id folds",
				urlA:     "https://www.dice.com/job-detail/a?job_id=11111",
				urlB:     "https://www.dice.com/job-detail/b",
				wantFold: true,
			},
			{
				name:     "shared authoritative req_id overrides differing board-local job_id",
				urlA:     "https://www.dice.com/job-detail/a?req_id=JR-1001&job_id=11111",
				urlB:     "https://www.dice.com/job-detail/b?req_id=JR-1001&job_id=22222",
				wantFold: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				k1 := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "1"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd, URL: tc.urlA,
				}, t0, posting.Live)
				k2 := putReqConflictPosting(t, l, posting.Posting{
					Key: boardKey(t, "dc", "2"), Company: "Acme", Title: "Senior Software Engineer",
					Location: "Austin, TX", Description: jd, URL: tc.urlB,
				}, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if tc.wantFold {
					if rep.Duplicates != 1 {
						t.Fatalf("report = %+v, want Duplicates=1", rep)
					}
					wantDuplicate(t, l, k2, k1)
					return
				}
				if rep.Duplicates != 0 {
					t.Fatalf("disjoint same-source board-local IDs folded: %+v", rep)
				}
				wantStatus(t, l, k1, posting.Live)
				wantStatus(t, l, k2, posting.Live)
			})
		}
	})

	t.Run("cross-board disjoint board-local IDs still fold", func(t *testing.T) {
		l := openLedger(t)
		k1 := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "1"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd, URL: "https://www.dice.com/job-detail/a?job_id=11111",
		}, t0, posting.Live)
		k2 := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "hm", "1"), Company: "Acme", Title: "Senior Software Engineer",
			Location: "Austin, TX", Description: jd, URL: "https://himalayas.app/jobs/b?jid=22222",
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("cross-board board-local IDs blocked fold: %+v", rep)
		}
		wantDuplicate(t, l, k2, k1)
	})
}

// exactIdentityCandidates checks authoritative requisition IDs (reqsAuth) on
// exact-URL matches so board-local query IDs do not veto folding onto an
// employer posting, while disjoint authoritative requisition IDs stay separate.
func TestNearDupExactIdentityCandidatesAuthoritativeReqs(t *testing.T) {
	wdKey, err := posting.WorkdayKey("acme", "careers", "jr-1001")
	if err != nil {
		t.Fatal(err)
	}
	ibmKey, err := posting.IBMKey("ibm", "135407")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("Dice copy with board-local job_id and exact Workday ApplyURL folds via exactIdentityCandidates", func(t *testing.T) {
		const wdURL = "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer_JR-1001"
		l := openLedger(t)
		own := putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey, Company: "Acme", Title: "Staff Engineer",
			Location: "Austin, TX", URL: wdURL, Description: words("workdaydesc", 20),
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "987654321"), Company: "Acme", Title: "Staff Engineer",
			Location:    "Austin, TX",
			URL:         "https://www.dice.com/job-detail?job_id=987654321",
			ApplyURL:    wdURL,
			Description: words("completelydifferentshorttext", 20),
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("board-local job_id blocked exactIdentityCandidates fold: %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
	})

	t.Run("Dice copy with board-local job_id and IBM camelCase jobId ApplyURL folds via exactIdentityCandidates", func(t *testing.T) {
		const ibmURL = "https://careers.ibm.com/careers/JobDetail?jobId=135407"
		l := openLedger(t)
		own := putReqConflictPosting(t, l, posting.Posting{
			Key: ibmKey, Company: "IBM", Title: "Staff Engineer",
			Location: "Austin, TX", URL: ibmURL, Description: words("ibmdesc", 20),
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "ibm-1"), Company: "IBM", Title: "Staff Engineer",
			Location:    "Austin, TX",
			URL:         "https://www.dice.com/job-detail?job_id=987654321",
			ApplyURL:    ibmURL,
			Description: words("completelydifferentibmshorttext", 20),
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("IBM camelCase jobId copy did not fold via exactIdentityCandidates: %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
	})

	t.Run("disjoint authoritative req_ids on shared link stay separate in exactIdentityCandidates", func(t *testing.T) {
		const sharedPortal = "https://careers.acme.test/apply/777"
		l := openLedger(t)
		own := putReqConflictPosting(t, l, posting.Posting{
			Key: wdKey, Company: "Acme", Title: "Staff Engineer",
			Location:    "Austin, TX",
			URL:         "https://acme.wd5.myworkdayjobs.com/careers/job/staff-engineer?req_id=JR-1001",
			ApplyURL:    sharedPortal,
			Description: words("empdesc", 20),
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "2002"), Company: "Acme", Title: "Staff Engineer",
			Location:    "Austin, TX",
			URL:         "https://www.dice.com/job-detail?req_id=JR-2002",
			ApplyURL:    sharedPortal,
			Description: words("boarddesc", 20),
		}, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("disjoint authoritative req_ids folded via exactIdentityCandidates: %+v", rep)
		}
		wantStatus(t, l, own, posting.Live)
		wantStatus(t, l, copyK, posting.Live)
	})
}
