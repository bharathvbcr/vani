package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

type calPosting struct {
	Company     string `json:"company"`
	Title       string `json:"title"`
	Location    string `json:"location"`
	Description string `json:"description"`
}

type calJobPair struct {
	ID       string     `json:"id"`
	Split    string     `json:"split"`
	Same     bool       `json:"same"`
	Category string     `json:"category"`
	RefCos   float64    `json:"ref_cos"`
	Employer calPosting `json:"employer"`
	Board    calPosting `json:"board"`
}

func loadCalibrationPairs(t *testing.T) []calJobPair {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "job_pairs_calibration.json"))
	if err != nil {
		t.Fatalf("read calibration fixture: %v", err)
	}
	var pairs []calJobPair
	if err := json.Unmarshal(raw, &pairs); err != nil {
		t.Fatalf("parse calibration fixture: %v", err)
	}
	if len(pairs) == 0 {
		t.Fatal("empty calibration fixture")
	}
	return pairs
}

// TestJobPairCalibration verifies over the labelled job-posting calibration
// fixture (both dev and held-out splits) that ZERO negative pairs cross the
// calibrated folding cutoff and that paraphrased positive Dice copies fold
// onto their digested employer twins under board-semantic-fit.
func TestJobPairCalibration(t *testing.T) {
	pairs := loadCalibrationPairs(t)
	var devTP, devPos, devFP, holdTP, holdPos, holdFP int

	for _, p := range pairs {
		empPost := posting.Posting{Company: p.Employer.Company, Title: p.Employer.Title, Location: p.Employer.Location, Description: p.Employer.Description}
		brdPost := posting.Posting{Company: p.Board.Company, Title: p.Board.Title, Location: p.Board.Location, Description: p.Board.Description}
		placeOK := boardPlaceFit(brdPost, empPost) != placeConflict
		corr := LexicalCorroboration(p.Board.Title, p.Employer.Title, p.Board.Description, p.Employer.Description)
		ruleFold := CanSemanticFold(placeOK, true, p.RefCos, corr)

		// Also run the full AnnotateNearDuplicates stage end-to-end on the pair.
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", p.ID), p.Employer.Company, p.Employer.Title, p.Employer.Location, p.Employer.Description, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", p.ID), p.Board.Company, p.Board.Title, p.Board.Location, p.Board.Description, t1, posting.Digested)
		sim := func(_ context.Context, _, _ string) (float64, bool, error) {
			return p.RefCos, true, nil
		}
		rep := annotate(t, l, t1, NearDupOptions{Similarity: sim})
		stageFolded := rec(t, l, copyK).Status == posting.Duplicate

		if p.Same {
			if p.Split == "holdout" {
				holdPos++
				if stageFolded {
					holdTP++
				}
			} else {
				devPos++
				if stageFolded {
					devTP++
				}
			}
			if !ruleFold || !stageFolded {
				t.Errorf("%s (%s): positive pair did not fold (rule=%v stage=%v placeOK=%v cos=%.3f corr=%+v rep=%+v)",
					p.ID, p.Category, ruleFold, stageFolded, placeOK, p.RefCos, corr, rep)
				continue
			}
			r := rec(t, l, copyK)
			if r.Annotations[DuplicateOfKey] != string(own) || r.Annotations[AnnDupMethod] != DupMethodBoardSemanticFit || !strings.Contains(r.Annotations[AnnDupWidened], "semantic") {
				t.Errorf("%s: unexpected fold annotations: %v", p.ID, r.Annotations)
			}
		} else {
			if ruleFold || stageFolded {
				if p.Split == "holdout" {
					holdFP++
				} else {
					devFP++
				}
				t.Errorf("%s (%s/%s): FALSE FOLD on negative pair (rule=%v stage=%v placeOK=%v cos=%.3f corr=%+v)",
					p.ID, p.Split, p.Category, ruleFold, stageFolded, placeOK, p.RefCos, corr)
			}
		}
	}
	t.Logf("calibration dev: %d/%d TP, %d FP; holdout: %d/%d TP, %d FP", devTP, devPos, devFP, holdTP, holdPos, holdFP)
	if devFP != 0 || holdFP != 0 {
		t.Fatalf("calibration failed: devFP=%d holdFP=%d (must be 0)", devFP, holdFP)
	}
}

const (
	testEmpDesc = "Design and operate distributed PyTorch training pipelines on Kubernetes and CUDA GPU clusters. Optimize NCCL collective communication kernels, tune model serving latency SLOs, maintain checkpoint storage pipelines, and partner closely with research engineers to scale transformer pretraining across multi-node clusters."
	testBrdDesc = "Build and scale distributed PyTorch training pipelines across Kubernetes and CUDA GPU clusters. Tune NCCL collective communication performance, uphold model serving latency SLOs, operate checkpoint storage systems, and collaborate with research teams on transformer pretraining reliability and cluster observability."
)

// Contrast-veto words (seniority, season, track, clearance) and cross-country
// locations always block board-semantic-fit folds even at cosine 0.99, and
// cross-country pairs never even invoke Similarity.
func TestNearDupSemanticContrastVetoAndCrossCountry(t *testing.T) {
	empDesc, brdDesc := testEmpDesc, testBrdDesc

	highCos := func(calls *int) func(context.Context, string, string) (float64, bool, error) {
		return func(_ context.Context, _, _ string) (float64, bool, error) {
			*calls++
			return 0.99, true, nil
		}
	}

	for _, tc := range []struct {
		name         string
		empTitle     string
		brdTitle     string
		empLoc       string
		brdLoc       string
		empExtraDesc string
		wantVeto     string
		wantNoCalls  bool
	}{
		{"senior vs staff", "Senior ML Infrastructure Engineer", "Staff ML Infrastructure Engineer", "Seattle, WA, USA", "Seattle, WA, USA", "", "seniority", false},
		{"summer vs winter", "ML Infrastructure Intern (Summer 2027)", "ML Infrastructure Intern (Winter 2027)", "Seattle, WA, USA", "Seattle, WA, USA", "", "season", false},
		{"federal vs sled", "ML Infrastructure Engineer (Federal)", "ML Infrastructure Engineer (SLED)", "Seattle, WA, USA", "Seattle, WA, USA", "", "track", false},
		{"frontend vs backend", "Senior Frontend Engineer", "Senior Backend Engineer", "Seattle, WA, USA", "Seattle, WA, USA", "", "track", false},
		{"ts/sci clearance", "Senior ML Infrastructure Engineer", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", "Seattle, WA, USA", " Active TS/SCI clearance required.", "clearance", false},
		{"cross-country US vs Canada", "Senior ML Infrastructure Engineer", "Sr. Machine Learning Infrastructure Engineer", "Seattle, WA, USA", "Vancouver, BC, Canada", "", "", true},
		{"cross-country UK vs Canada", "Senior ML Infrastructure Engineer", "Sr. Machine Learning Infrastructure Engineer", "London, United Kingdom", "London, Ontario, Canada", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantVeto != "" {
				if got := JobContrastVeto(tc.brdTitle, tc.empTitle, brdDesc, empDesc+tc.empExtraDesc); got != tc.wantVeto {
					t.Fatalf("JobContrastVeto = %q, want %q", got, tc.wantVeto)
				}
			}
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Northstar Compute", tc.empTitle, tc.empLoc, empDesc+tc.empExtraDesc, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Northstar Compute", tc.brdTitle, tc.brdLoc, brdDesc, t1, posting.Digested)
			calls := 0
			rep := annotate(t, l, t1, NearDupOptions{Similarity: highCos(&calls)})
			if rep.Duplicates != 0 || rep.SemanticWidened != 0 {
				t.Fatalf("must not fold: report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
			if tc.wantNoCalls && calls != 0 {
				t.Fatalf("cross-country pair called Similarity %d time(s), want 0", calls)
			}
		})
	}
}

// Protected, WorkedOn, and digested-survivor guards block folding on all
// lexical and semantic paths.
func TestNearDupSemanticGuards(t *testing.T) {
	empDesc, brdDesc := testEmpDesc, testBrdDesc
	highCos := func(context.Context, string, string) (float64, bool, error) { return 0.96, true, nil }

	t.Run("Protected blocks semantic fold", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", empDesc, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", brdDesc, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{
			Similarity: highCos,
			Protected:  func(k posting.Key) bool { return k == copyK },
		})
		if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})

	t.Run("WorkedOn blocks semantic fold", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", empDesc, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", brdDesc, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{
			Similarity: highCos,
			WorkedOn:   func(c, _ posting.Key) bool { return c == copyK },
		})
		if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})

	t.Run("undigested employer survivor never folds semantically", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", empDesc, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", brdDesc, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{Similarity: highCos})
		if rep.Duplicates != 0 || rep.SemanticWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
}

// Clean fallback to lexical-only folding when opt.Similarity is nil, timed out,
// or breaker-open.
func TestNearDupSemanticFallback(t *testing.T) {
	empDesc, brdDesc := testEmpDesc, testBrdDesc
	exactJD := words("duty", 100)

	for _, tc := range []struct {
		name string
		opt  NearDupOptions
	}{
		{"nil similarity", NearDupOptions{}},
		{"timed out similarity", NearDupOptions{
			Deadline: 200 * time.Millisecond,
			Similarity: func(ctx context.Context, _, _ string) (float64, bool, error) {
				<-ctx.Done()
				return 0, false, ctx.Err()
			},
		}},
		{"breaker-open similarity", NearDupOptions{
			Similarity: func(context.Context, string, string) (float64, bool, error) {
				return 0, false, errors.New("embedder unavailable")
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			// Lexical duplicate that MUST still fold.
			lexOwn := ndPut(t, l, boardKey(t, "gh", "lex"), "Acme", "Engineer", "Austin, TX", exactJD, t0, posting.Digested)
			lexCopy := ndPut(t, l, boardKey(t, "dc", "lex"), "Acme", "Engineer", "United States", exactJD, t1, posting.Digested)
			// Paraphrased pair that stays unfolded cleanly without error.
			ndPut(t, l, boardKey(t, "gh", "sem"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", empDesc, t0, posting.Digested)
			semCopy := ndPut(t, l, boardKey(t, "dc", "sem"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", brdDesc, t1, posting.Digested)

			rep := annotate(t, l, t1, tc.opt)
			if rep.Partial {
				t.Fatalf("unexpected partial: %+v", rep)
			}
			wantDuplicate(t, l, lexCopy, lexOwn)
			wantStatus(t, l, semCopy, posting.Digested)
			if rep.SemanticWidened != 0 {
				t.Fatalf("semantic widened should be 0 on fallback: %+v", rep)
			}
		})
	}
}

// Exact-role candidate priority: an employer with >NearDupMaxCandidates open
// postings does not push the exact-role twin past the 50-candidate cap, and an
// exact-role match whose loose title overlaps by <NearDupTitleMin still folds.
func TestNearDupExactRoleCandidatePriority(t *testing.T) {
	t.Run("exact role beats 60 other bracketed roles", func(t *testing.T) {
		jd := words("duty", 100)
		l := openLedger(t)
		for i := range NearDupMaxCandidates + 10 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("decoy-%d", i)), "BigCorp",
				fmt.Sprintf("Software Engineer (Team %d)", i), "Austin, TX",
				words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		twin := ndPut(t, l, boardKey(t, "gh", "twin"), "BigCorp",
			"Software Engineer (Core Runtime)", "Austin, TX", jd, t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"Software Engineer (Core Runtime)", "United States", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, twin)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("exact role with loose title overlap under 0.80", func(t *testing.T) {
		jd := words("duty", 100)
		l := openLedger(t)
		twin := ndPut(t, l, boardKey(t, "gh", "1"), "BigCorp", "Software Engineer (Core Runtime Platform)", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp", "Software Engineer Core Runtime Platform", "Austin, TX", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, twin)
	})
}

// Non-opening excerpt containment: a 130-word board excerpt from the middle/body
// of a 900-word employer posting folds with widenText, while a 130-word opening
// excerpt stays blocked.
func TestNearDupNonOpeningExcerptContainment(t *testing.T) {
	intro := words("intro", 150)
	body := words("duty", 130)
	tail := words("benefit", 620)
	emp := intro + body + tail

	t.Run("non-opening 130-word excerpt folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", emp, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", body, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("opening 130-word excerpt stays blocked", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", emp, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", words("intro", 130), t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TextWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
}

// Bounded text-first staffing lookup: verified staffing agency copies and
// descriptions explicitly naming the employer fold onto the employer posting,
// while unrelated non-agency companies stay unfolded.
func TestNearDupBoundedStaffingLookup(t *testing.T) {
	jd := words("uniquejobduty", 100)

	t.Run("staffing agency copy folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Northstar", "Systems Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing", "Systems Engineer", "United States", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "company")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("copy mentioning employer name in description folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Northstar", "Systems Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BridgeCo", "Systems Engineer", "Austin, TX",
			"Our client Northstar is hiring immediately. "+jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("boilerplate shared across >2 employers is skipped", func(t *testing.T) {
		l := openLedger(t)
		for i := range NearDupStaffingMaxBucket + 1 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Emp%d", i), "Systems Engineer", "Austin, TX",
				jd, t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing", "Systems Engineer", "Austin, TX", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("shared boilerplate across %d employers must not fold: %+v", NearDupStaffingMaxBucket+1, rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
}

// Semantic-assisted fold rerun over an unchanged ledger writes zero events.
func TestNearDupSemanticRerunIdempotent(t *testing.T) {
	empDesc, brdDesc := testEmpDesc, testBrdDesc
	sim := func(context.Context, string, string) (float64, bool, error) { return 0.955, true, nil }

	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", empDesc, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", brdDesc, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{Similarity: sim})
	if rep.Duplicates != 1 || rep.SemanticWidened != 1 {
		t.Fatalf("first run: %+v", rep)
	}
	wantDuplicate(t, l, copyK, own)
	r := rec(t, l, copyK)
	if r.Annotations[AnnDupMethod] != DupMethodBoardSemanticFit || r.Annotations[AnnDupCosine] != "0.955" {
		t.Fatalf("annotations %v", r.Annotations)
	}

	before := l.All()
	if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{Similarity: sim}); again.Written != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("rerun wrote: %+v", again)
	}
}

// Open untriaged postings spend the similarity budget first; when they exhaust
// it, digested job-board postings get no spillover reading and stay open
// cleanly without making the stage Partial.
func TestNearDupSemanticSpilloverBudget(t *testing.T) {
	const deadline = 400 * time.Millisecond
	l := openLedger(t)
	// An open untriaged candidate pair that consumes the entire similarity budget.
	ndPut(t, l, boardKey(t, "gh", "open1"), "OpenCo", "Engineer", "Remote", words("duty", 100), t0, posting.Live)
	openCand := ndPut(t, l, boardKey(t, "gh", "open2"), "OpenCo", "Engineer", "Remote", shares(80, 100), t1, posting.Live)
	// A digested job-board paraphrased pair that would fold if spillover budget remained.
	ndPut(t, l, boardKey(t, "gh", "sem1"), "Northstar Compute", "Senior ML Infrastructure Engineer", "Seattle, WA, USA", testEmpDesc, t0, posting.Digested)
	digCopy := ndPut(t, l, boardKey(t, "dc", "sem2"), "Northstar Compute", "Sr. Machine Learning Infrastructure Engineer", "United States", testBrdDesc, t1, posting.Digested)

	calls := 0
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline: deadline,
		Similarity: func(ctx context.Context, _, _ string) (float64, bool, error) {
			calls++
			<-ctx.Done()
			return 0, false, ctx.Err()
		},
	})
	if rep.Partial || !rep.SimilarityBudgetSpent || calls != 1 {
		t.Fatalf("expected 1 open call spending budget without Partial: calls=%d rep=%+v", calls, rep)
	}
	wantLive(t, l, openCand)
	wantStatus(t, l, digCopy, posting.Digested)
}
