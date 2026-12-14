package dedupeval

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func makeDesc(prefix string, n int) string {
	var words []string
	for i := 0; i < n; i++ {
		words = append(words, fmt.Sprintf("%s_token_%03d", prefix, i))
	}
	return strings.Join(words, " ")
}

func makeFixtureRecords() []ledger.Record {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	rec := func(key, ats, company, title, loc, rawURL, desc string, status posting.Status, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:    posting.Key(key),
			Status: status,
			Posting: posting.Posting{
				Key:         posting.Key(key),
				ATS:         posting.ATS(ats),
				Company:     company,
				Title:       title,
				Location:    loc,
				URL:         rawURL,
				Description: desc,
				SeenAt:      t0,
			},
			Annotations: ann,
			FirstSeen:   t0,
			LastEvent:   t0,
		}
	}

	dShingle := makeDesc("shingle", 80)
	dBoard := makeDesc("board", 80)
	dFit := makeDesc("boardfit", 80)
	dAgency := makeDesc("agency", 80)
	dCandA := makeDesc("cand", 50) + " " + makeDesc("canda", 30)
	dCandB := makeDesc("cand", 50) + " " + makeDesc("candb", 30)
	dSib := makeDesc("sibling", 80)
	dCrossA := makeDesc("crossa", 80)
	dCrossB := makeDesc("crossb", 80)

	return []ledger.Record{
		// 1. dup:shingle
		rec("gh:acme:1", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA",
			"https://boards.greenhouse.io/acme/jobs/1?token=secret123#apply", dShingle, posting.Live, nil),
		rec("gh:acme:2", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA",
			"https://boards.greenhouse.io/acme/jobs/2?utm_source=abc", dShingle+" extra", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:acme:1", pipeline.AnnDupMethod: pipeline.DupMethodShingle}),

		// 2. dup:shingle-board
		rec("gh:beta:1", "gh", "Beta Labs", "Platform Engineer", "New York, NY",
			"https://boards.greenhouse.io/beta/jobs/1", dBoard, posting.Live, nil),
		rec("hm:himalayas:beta-1", "hm", "Beta Labs", "Platform Engineer", "United States",
			"https://himalayas.app/companies/beta/jobs/1?ref=track", dBoard+" copy", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:beta:1", pipeline.AnnDupMethod: pipeline.DupMethodShingleBoard}),

		// 3. dup:board-fit
		rec("gh:gamma:1", "gh", "Gamma AI", "Systems Engineer", "Seattle, WA",
			"https://boards.greenhouse.io/gamma/jobs/1", dFit, posting.Live, nil),
		rec("dc:dice:gamma-1", "dc", "Gamma AI Inc", "Systems Engineer", "WA",
			"https://www.dice.com/job-detail/gamma-1?key=xyz", dFit+" wrap", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:gamma:1", pipeline.AnnDupMethod: pipeline.DupMethodBoardFit}),

		// 4. dup:board-text-fit
		rec("gh:delta:1", "gh", "Delta Systems", "Infrastructure Engineer", "Austin, TX",
			"https://boards.greenhouse.io/delta/jobs/1", dAgency, posting.Live, nil),
		rec("dc:dice:agency-1", "dc", "Apex Staffing LLC", "Infrastructure Engineer", "Austin, TX",
			"https://www.dice.com/job-detail/agency-1", dAgency+" via staffing", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:delta:1", pipeline.AnnDupMethod: pipeline.DupMethodBoardTextFit}),

		// 5. candidate
		rec("gh:eps:1", "gh", "Epsilon", "Data Engineer", "Boston, MA",
			"https://boards.greenhouse.io/eps/jobs/1", dCandA, posting.Live, nil),
		rec("gh:eps:2", "gh", "Epsilon", "Data Engineer", "Boston, MA",
			"https://boards.greenhouse.io/eps/jobs/2", dCandB, posting.Live,
			map[string]string{pipeline.AnnDupCandidateOf: "gh:eps:1", pipeline.AnnDupScore: "0.72"}),

		// 6. sibling
		rec("gh:zeta:1", "gh", "Zeta", "Security Engineer", "New York, NY",
			"https://boards.greenhouse.io/zeta/jobs/1", dSib, posting.Live, nil),
		rec("gh:zeta:2", "gh", "Zeta", "Security Engineer", "London, UK",
			"https://boards.greenhouse.io/zeta/jobs/2", dSib+" uk", posting.Live,
			map[string]string{pipeline.AnnDupSiblingOf: "gh:zeta:1", pipeline.AnnDupScore: "0.95"}),

		// 7. near_miss:cross_company
		rec("gh:eta:1", "gh", "Eta Networks", "Staff Distributed Engineer", "Denver, CO",
			"https://boards.greenhouse.io/eta/jobs/1", dCrossA, posting.Live, nil),
		rec("gh:theta:1", "gh", "Theta Cloud", "Staff Distributed Engineer", "Denver, CO",
			"https://boards.greenhouse.io/theta/jobs/1", dCrossB, posting.Live, nil),
	}
}

func TestDrawStratificationAndDeterminism(t *testing.T) {
	base := t.TempDir()
	labelDir := filepath.Join(base, "labels")
	textDir1 := filepath.Join(base, "text1")
	textDir2 := filepath.Join(base, "text2")

	s1, err := NewStore(labelDir, textDir1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(labelDir, textDir2)
	if err != nil {
		t.Fatal(err)
	}
	recs := makeFixtureRecords()
	fixedNow := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)

	r1, err := Draw(recs, s1, DrawOptions{N: 20, Seed: 42, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Draw(recs, s2, DrawOptions{N: 20, Seed: 42, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}

	if len(r1.Drawn) < len(AllStrata) {
		t.Fatalf("drew %d pairs, want at least %d (one per stratum); by_stratum=%v", len(r1.Drawn), len(AllStrata), r1.ByStratum)
	}
	for _, st := range AllStrata {
		if r1.ByStratum[st] == 0 {
			t.Errorf("stratum %q has 0 drawn pairs (pool=%d)", st, r1.PoolByStratum[st])
		}
	}
	if len(r1.Drawn) != len(r2.Drawn) {
		t.Fatalf("non-deterministic draw count: %d vs %d", len(r1.Drawn), len(r2.Drawn))
	}
	for i := range r1.Drawn {
		if r1.Drawn[i] != r2.Drawn[i] {
			t.Fatalf("pair %d differs across identical seeds: %+v vs %+v", i, r1.Drawn[i], r2.Drawn[i])
		}
	}

	// Ensure labelDir contains zero files after draw (raw text lives only in textDir).
	entries, err := os.ReadDir(labelDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected labelDir to be empty after draw, found %d entries", len(entries))
	}
}

func TestStoreRefusesGitRepoTextDir(t *testing.T) {
	t.Run("git_dir", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := NewStore(filepath.Join(t.TempDir(), "labels"), filepath.Join(repo, "state", "dedup_text"))
		if !errors.Is(err, ErrInsideGitRepo) {
			t.Fatalf("expected ErrInsideGitRepo, got %v", err)
		}
	})
	t.Run("git_worktree_file", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /tmp/other\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := NewStore(filepath.Join(t.TempDir(), "labels"), filepath.Join(repo, "dedup_text"))
		if !errors.Is(err, ErrInsideGitRepo) {
			t.Fatalf("expected ErrInsideGitRepo for worktree .git file, got %v", err)
		}
	})
}

func TestPrivacyScrubbingAndUnsafeLabelRefusal(t *testing.T) {
	p := posting.Posting{
		Key:         "gh:acme:99",
		ATS:         posting.Greenhouse,
		Company:     "Acme Corp",
		Title:       "Backend Engineer",
		Location:    "Remote",
		URL:         "https://user:pass@boards.greenhouse.io/acme/jobs/99?gh_src=secret_tok#frag",
		ApplyURL:    "https://apply.acme.invalid/form?email=alice@example.com",
		Description: "Contact alice@example.com or +1 (415) 555-0199 to apply for Backend Engineer.",
	}
	snap := SnapshotFromPosting(p)
	if strings.Contains(snap.URL, "secret_tok") || strings.Contains(snap.URL, "user:pass") || strings.Contains(snap.URL, "#frag") {
		t.Fatalf("URL not sanitized: %q", snap.URL)
	}
	if snap.URL != "https://boards.greenhouse.io/acme/jobs/99" {
		t.Fatalf("unexpected sanitized URL: %q", snap.URL)
	}
	if strings.Contains(snap.ApplyURL, "alice@example.com") {
		t.Fatalf("ApplyURL leaked query param: %q", snap.ApplyURL)
	}
	if strings.Contains(snap.Description, "alice@example.com") || strings.Contains(snap.Description, "555-0199") {
		t.Fatalf("Description leaked contact data: %q", snap.Description)
	}

	// Unsafe target label files must fail closed.
	badLines := []struct {
		name string
		line string
	}{
		{"raw_description_field", `{"v":1,"pair_id":"0123456789abcdef","hash_a":"` + strings.Repeat("a", 64) + `","hash_b":"` + strings.Repeat("b", 64) + `","stratum":"dup:shingle","verdict":"duplicate","labeled_at":"2026-06-01T00:00:00Z","description":"secret job text"}`},
		{"personal_email", `{"v":1,"pair_id":"0123456789abcdef","hash_a":"` + strings.Repeat("a", 64) + `","hash_b":"` + strings.Repeat("b", 64) + `","stratum":"alice@example.com","verdict":"duplicate","labeled_at":"2026-06-01T00:00:00Z"}`},
		{"url_in_label", `{"v":1,"pair_id":"0123456789abcdef","hash_a":"` + strings.Repeat("a", 64) + `","hash_b":"` + strings.Repeat("b", 64) + `","stratum":"https://example.com/job","verdict":"duplicate","labeled_at":"2026-06-01T00:00:00Z"}`},
	}
	for _, tc := range badLines {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.LabelDir(), LabelsFile), []byte(tc.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.LoadLabels(); !errors.Is(err, ErrUnsafeLabelFile) {
				t.Fatalf("LoadLabels(%s): want ErrUnsafeLabelFile, got %v", tc.name, err)
			}
		})
	}
}

func TestLabelSessionAndHashIntegrity(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	recs := makeFixtureRecords()
	if _, err := Draw(recs, s, DrawOptions{N: 5, Seed: 7}); err != nil {
		t.Fatal(err)
	}

	// Script: invalid input, then duplicate, distinct, sibling, skip, quit.
	input := "bad\n1\n2\n3\ns\nq\n"
	var out bytes.Buffer
	res, err := Label(strings.NewReader(input), &out, s, 10)
	if err != nil {
		t.Fatalf("Label failed: %v", err)
	}
	if res.Labeled != 4 || !res.Quit {
		t.Fatalf("unexpected label result: %+v", res)
	}
	if strings.Contains(out.String(), "secret123") || strings.Contains(out.String(), "utm_source") {
		t.Fatalf("terminal output leaked URL query tokens:\n%s", out.String())
	}

	// Verify labels.jsonl contains only hashes and verdicts.
	raw, err := os.ReadFile(filepath.Join(s.LabelDir(), LabelsFile))
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	for _, forbidden := range []string{"Acme", "Engineer", "shingle_token", "greenhouse", "description"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("labels.jsonl leaked %q:\n%s", forbidden, content)
		}
	}
	entries, _, err := s.LoadLabels()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4", len(entries))
	}
}

func TestScoreReplayMetricsBootstrapAndSweep(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	addLabeled := func(pA, pB posting.Posting, stratum, verdict string) (string, string) {
		hA, err := s.PutSnapshot(SnapshotFromPosting(pA))
		if err != nil {
			t.Fatal(err)
		}
		hB, err := s.PutSnapshot(SnapshotFromPosting(pB))
		if err != nil {
			t.Fatal(err)
		}
		hLo, hHi := CanonicalHashOrder(hA, hB)
		if err := s.PutLabel(LabelEntry{
			V:         SchemaVersion,
			PairID:    PairIDFor(hLo, hHi),
			HashA:     hLo,
			HashB:     hHi,
			Stratum:   stratum,
			Verdict:   verdict,
			LabeledAt: t0,
		}); err != nil {
			t.Fatal(err)
		}
		return hLo, hHi
	}

	// 1. True positive: identical description, same company/title/location -> folded at 0.90.
	baseDesc := makeDesc("samejob", 80)
	hDupA, _ := addLabeled(
		posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior Go Engineer", Location: "San Francisco, CA", Description: baseDesc, SeenAt: t0},
		posting.Posting{Key: "gh:acme:2", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior Go Engineer", Location: "San Francisco, CA", Description: baseDesc, SeenAt: t0.Add(time.Minute)},
		StratumDupShingle, VerdictDuplicate,
	)

	// 2. Borderline pair (~0.75 Jaccard): NOT folded at default 0.90 (FN), folded at 0.65 (TP).
	shared := makeDesc("shared", 70)
	tailA := makeDesc("taila", 12)
	tailB := makeDesc("tailb", 12)
	addLabeled(
		posting.Posting{Key: "gh:beta:1", ATS: posting.Greenhouse, Company: "Beta", Title: "Staff Backend Engineer", Location: "New York, NY", Description: shared + " " + tailA, SeenAt: t0},
		posting.Posting{Key: "gh:beta:2", ATS: posting.Greenhouse, Company: "Beta", Title: "Staff Backend Engineer", Location: "New York, NY", Description: shared + " " + tailB, SeenAt: t0.Add(time.Minute)},
		StratumCandidate, VerdictDuplicate,
	)

	// 3. True negative: different companies and descriptions -> distinct.
	addLabeled(
		posting.Posting{Key: "gh:gamma:1", ATS: posting.Greenhouse, Company: "Gamma", Title: "Platform Engineer", Location: "Seattle, WA", Description: makeDesc("gammadesc", 80), SeenAt: t0},
		posting.Posting{Key: "gh:delta:1", ATS: posting.Greenhouse, Company: "Delta", Title: "Platform Engineer", Location: "Seattle, WA", Description: makeDesc("deltadesc", 80), SeenAt: t0.Add(time.Minute)},
		StratumNearMissCrossComp, VerdictDistinct,
	)

	// 4. Sibling (different location, identical description) -> ground truth negative for folding.
	sibDesc := makeDesc("sibjob", 80)
	addLabeled(
		posting.Posting{Key: "gh:eps:1", ATS: posting.Greenhouse, Company: "Epsilon", Title: "Data Engineer", Location: "New York, NY", Description: sibDesc, SeenAt: t0},
		posting.Posting{Key: "gh:eps:2", ATS: posting.Greenhouse, Company: "Epsilon", Title: "Data Engineer", Location: "London, UK", Description: sibDesc, SeenAt: t0.Add(time.Minute)},
		StratumSibling, VerdictSibling,
	)

	// 5. Skipped pair (excluded from accuracy denominators).
	addLabeled(
		posting.Posting{Key: "gh:skip:1", ATS: posting.Greenhouse, Company: "SkipCo", Title: "Engineer", Location: "Remote", Description: makeDesc("skipa", 50), SeenAt: t0},
		posting.Posting{Key: "gh:skip:2", ATS: posting.Greenhouse, Company: "SkipCo", Title: "Engineer", Location: "Remote", Description: makeDesc("skipb", 50), SeenAt: t0.Add(time.Minute)},
		StratumCandidate, VerdictSkip,
	)

	// Default thresholds: TP=1, FP=0, FN=1, TN=2 -> Precision=1.0, Recall=0.5, F1=2/3, FMR=0.0, FSR=0.5.
	rep, err := Score(context.Background(), s, ScoreOptions{Resamples: 200, Seed: 11})
	if err != nil {
		t.Fatalf("Score failed: %v", err)
	}
	if rep.Total != 5 || rep.Evaluated != 4 || rep.Skipped != 1 {
		t.Fatalf("unexpected counts: total=%d eval=%d skip=%d", rep.Total, rep.Evaluated, rep.Skipped)
	}
	if rep.Overall.TP != 1 || rep.Overall.FP != 0 || rep.Overall.FN != 1 || rep.Overall.TN != 2 {
		t.Fatalf("unexpected confusion matrix: %+v", rep.Overall)
	}
	if math.Abs(rep.Overall.Precision-1.0) > 1e-9 || math.Abs(rep.Overall.Recall-0.5) > 1e-9 {
		t.Fatalf("unexpected precision/recall: %.3f / %.3f", rep.Overall.Precision, rep.Overall.Recall)
	}
	if math.Abs(rep.Overall.FalseMergeRate-0.0) > 1e-9 || math.Abs(rep.Overall.FalseSplitRate-0.5) > 1e-9 {
		t.Fatalf("unexpected FMR/FSR: %.3f / %.3f", rep.Overall.FalseMergeRate, rep.Overall.FalseSplitRate)
	}
	if rep.Overall.RecallCI.Low > rep.Overall.RecallCI.High || rep.Overall.RecallCI.Low < 0 || rep.Overall.RecallCI.High > 1 {
		t.Fatalf("invalid bootstrap CI: %+v", rep.Overall.RecallCI)
	}
	if len(rep.ByStratum) != 4 {
		t.Fatalf("expected 4 strata in ByStratum, got %d", len(rep.ByStratum))
	}

	// Sweep duplicate threshold: 0.65 should fold the borderline pair (Recall=1.0), 0.90 keeps Recall=0.5.
	sw, err := Sweep(context.Background(), s, SweepOptions{
		Resamples: 100,
		Seed:      11,
		Duplicate: []float64{0.65, 0.90},
	})
	if err != nil {
		t.Fatalf("Sweep failed: %v", err)
	}
	if len(sw.Points) != 2 {
		t.Fatalf("expected 2 sweep points, got %d", len(sw.Points))
	}
	if sw.Points[0].Overall.Recall <= sw.Points[1].Overall.Recall {
		t.Fatalf("expected lower duplicate threshold (0.65) to raise recall: got %.3f vs %.3f",
			sw.Points[0].Overall.Recall, sw.Points[1].Overall.Recall)
	}

	// Cancelled context must fail cleanly.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Score(cctx, s, ScoreOptions{Resamples: 10, Seed: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Corrupting a snapshot file must trigger ErrHashMismatch.
	snapPath := filepath.Join(s.TextDir(), hDupA+".json")
	if err := os.WriteFile(snapPath, []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Score(context.Background(), s, ScoreOptions{Resamples: 10, Seed: 1}); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("expected ErrHashMismatch on tampered snapshot, got %v", err)
	}

	// Deleting a snapshot file must trigger ErrMissingText.
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Score(context.Background(), s, ScoreOptions{Resamples: 10, Seed: 1}); !errors.Is(err, ErrMissingText) {
		t.Fatalf("expected ErrMissingText on deleted snapshot, got %v", err)
	}
}
