package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func dedupDesc(prefix string, n int) string {
	words := make([]string, n)
	for i := 0; i < n; i++ {
		words[i] = fmt.Sprintf("%s_word_%03d", prefix, i)
	}
	return strings.Join(words, " ")
}

func makeDedupFixtureRecords() []ledger.Record {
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

	dShingle := dedupDesc("shingle", 80)
	dBoard := dedupDesc("board", 80)
	dFit := dedupDesc("boardfit", 80)
	dAgency := dedupDesc("agency", 80)
	dCandA := dedupDesc("cand", 50) + " " + dedupDesc("canda", 30)
	dCandB := dedupDesc("cand", 50) + " " + dedupDesc("candb", 30)
	dSib := dedupDesc("sibling", 80)
	dCrossA := dedupDesc("crossa", 80)
	dCrossB := dedupDesc("crossb", 80)

	return []ledger.Record{
		// 1. dup:shingle
		rec("gh:acme:1", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA",
			"https://user:pass@boards.greenhouse.io/acme/jobs/1?token=secret123#apply", dShingle, posting.Live, nil),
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
		// 8. dup:exact-identity (a job-board copy naming the employer's URL)
		rec("gh:iota:1", "gh", "Iota", "Staff Distributed Systems Engineer", "Austin, TX",
			"https://boards.greenhouse.io/iota/jobs/1", dedupDesc("iota", 80), posting.Live, nil),
		rec("dc:dice:iota-1", "dc", "Iota", "Senior Backend Developer", "Austin, TX",
			"https://www.dice.com/job-detail/iota-1", dedupDesc("iotashort", 25), posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:iota:1", pipeline.AnnDupMethod: pipeline.DupMethodExactIdentity}),
		// 9. dup:board-snippet (Adzuna 500-char opening snippet)
		rec("gh:kappa:1", "gh", "Kappa", "Search Engineer", "Seattle, WA",
			"https://boards.greenhouse.io/kappa/jobs/1", dedupDesc("kappa", 120), posting.Live, nil),
		rec("ad:us:kappa-1", "ad", "Kappa", "Search Engineer", "Seattle, WA",
			"https://www.adzuna.com/land/ad/kappa-1", dedupDesc("kappa", 60), posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:kappa:1", pipeline.AnnDupMethod: pipeline.DupMethodBoardSnippet}),
		// 10. dup:board-meta (ZipRecruiter descriptionless metadata fold)
		rec("gh:lambda:1", "gh", "Lambda", "Storage Engineer", "Denver, CO",
			"https://boards.greenhouse.io/lambda/jobs/1", dedupDesc("lambda", 120), posting.Live, nil),
		rec("zr:ziprecruiter:lambda-1", "zr", "Lambda", "Storage Engineer", "Denver, CO",
			"https://www.ziprecruiter.com/jobs//j?lvk=lambda1", "Role: full-time", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:lambda:1", pipeline.AnnDupMethod: pipeline.DupMethodBoardMeta}),
	}
}

func TestDedupDrawStratificationAndDeterminism(t *testing.T) {
	base := t.TempDir()
	s1, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text1"))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text2"))
	if err != nil {
		t.Fatal(err)
	}
	recs := makeDedupFixtureRecords()
	fixedNow := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)

	r1, err := DrawDedupPairs(recs, s1, DedupDrawOptions{N: 20, Seed: 42, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := DrawDedupPairs(recs, s2, DedupDrawOptions{N: 20, Seed: 42, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range DedupStrata {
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
	entries, err := os.ReadDir(filepath.Join(base, "labels"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected labelDir to remain empty after draw, found %d entries", len(entries))
	}
}

func TestDedupRefusesGitRepoTextDir(t *testing.T) {
	t.Run("git_dir", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := CheckOutsideGitRepo(filepath.Join(repo, "state", "text")); !errors.Is(err, ErrTextDirInsideGit) {
			t.Fatalf("got %v, want ErrTextDirInsideGit", err)
		}
	})
	t.Run("git_worktree_file", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /tmp/x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := CheckOutsideGitRepo(filepath.Join(repo, "nested")); !errors.Is(err, ErrTextDirInsideGit) {
			t.Fatalf("got %v, want ErrTextDirInsideGit", err)
		}
	})
	t.Run("symlink_into_git_repo", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		link := filepath.Join(outside, "state-link")
		if err := os.Symlink(repo, link); err != nil {
			t.Fatal(err)
		}
		if err := CheckOutsideGitRepo(filepath.Join(link, "eval", "text")); !errors.Is(err, ErrTextDirInsideGit) {
			t.Fatalf("symlinked textDir got %v, want ErrTextDirInsideGit", err)
		}
	})
}

func TestDedupPrivacyAndTrailingJSONRefusal(t *testing.T) {
	snap := DedupSnapshotFromPosting(posting.Posting{
		Key:         "gh:acme:1",
		Company:     "Acme Corp",
		Title:       "Engineer",
		URL:         "https://user:secret@boards.greenhouse.io/acme/jobs/1?token=abc#frag",
		Description: "Contact alice@example.com or 415-555-0199 for details.",
	})
	if strings.Contains(snap.URL, "token") || strings.Contains(snap.URL, "secret") || strings.Contains(snap.URL, "frag") {
		t.Fatalf("URL not sanitized: %q", snap.URL)
	}
	if strings.Contains(snap.Description, "alice@example.com") || strings.Contains(snap.Description, "415-555-0199") {
		t.Fatalf("contacts not scrubbed: %q", snap.Description)
	}

	hA := strings.Repeat("a", 64)
	hB := strings.Repeat("b", 64)
	pid := DedupPairID(hA, hB)
	validLine := fmt.Sprintf(`{"v":1,"pair_id":%q,"hash_a":%q,"hash_b":%q,"stratum":"dup:shingle","verdict":"duplicate","labeled_at":"2026-06-01T00:00:00Z"}`, pid, hA, hB)

	badLines := []struct {
		name string
		line string
	}{
		{"raw_description", fmt.Sprintf(`{"v":1,"pair_id":%q,"hash_a":%q,"hash_b":%q,"stratum":"dup:shingle","verdict":"duplicate","labeled_at":"2026-06-01T00:00:00Z","description":"secret"}`, pid, hA, hB)},
		{"trailing_json", validLine + ` {"extra":"raw text"}`},
		{"trailing_garbage", validLine + ` raw-trailing-text`},
		{"email_in_line", validLine + ` alice@example.com`},
	}
	for _, tc := range badLines {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "labels", DedupLabelsFile), []byte(tc.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.LoadDedupLabels(); !errors.Is(err, ErrUnsafeDedupLabels) {
				t.Fatalf("LoadDedupLabels(%s) = %v, want ErrUnsafeDedupLabels", tc.name, err)
			}
		})
	}
}

func TestDedupScopedQueuesAndConcurrentLabeling(t *testing.T) {
	base := t.TempDir()
	textDir := filepath.Join(base, "text")
	s1, err := NewStore(filepath.Join(base, "labels1"), textDir)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(filepath.Join(base, "labels2"), textDir)
	if err != nil {
		t.Fatal(err)
	}
	recs := makeDedupFixtureRecords()
	if _, err := DrawDedupPairs(recs[:4], s1, DedupDrawOptions{N: 2, Seed: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := DrawDedupPairs(recs[4:8], s2, DedupDrawOptions{N: 2, Seed: 2}); err != nil {
		t.Fatal(err)
	}
	q1, err := s1.LoadDrawnDedupPairs()
	if err != nil {
		t.Fatal(err)
	}
	q2, err := s2.LoadDrawnDedupPairs()
	if err != nil {
		t.Fatal(err)
	}
	if len(q1) == 0 || len(q2) == 0 || q1[0].PairID == q2[0].PairID {
		t.Fatalf("expected independent scoped queues, got q1=%+v q2=%+v", q1, q2)
	}

	// Concurrent label conflict detection: two goroutines contending for the same
	// pair with conflicting verdicts must result in exactly one write and one row.
	start := make(chan struct{})
	verdicts := []string{DedupVerdictDuplicate, DedupVerdictDistinct}
	type res struct {
		wrote bool
		err   error
	}
	results := make([]res, len(verdicts))
	var wg sync.WaitGroup
	for i, v := range verdicts {
		wg.Add(1)
		go func(idx int, verdict string) {
			defer wg.Done()
			<-start
			w, err := s1.AppendDedupLabelIfUnlabeled(DedupPairLabel{
				V:         DedupSchemaVersion,
				PairID:    q1[0].PairID,
				HashA:     q1[0].HashA,
				HashB:     q1[0].HashB,
				Stratum:   q1[0].Stratum,
				Verdict:   verdict,
				LabeledAt: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
			})
			results[idx] = res{wrote: w, err: err}
		}(i, v)
	}
	close(start)
	wg.Wait()

	writes := 0
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("concurrent AppendDedupLabelIfUnlabeled error: %v", r.err)
		}
		if r.wrote {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("expected exactly 1 writer to succeed under contention, got %d (%+v)", writes, results)
	}
	rawLog, err := os.ReadFile(filepath.Join(base, "labels1", DedupLabelsFile))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 row in %s, got %d:\n%s", DedupLabelsFile, len(lines), string(rawLog))
	}
	// Verify lock reused Store's labels.lock (no separate dedup_pairs.lock).
	if _, err := os.Stat(filepath.Join(base, "labels1", "dedup_pairs.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no separate dedup_pairs.lock, stat err=%v", err)
	}
}

func TestDedupWriteDrawnRejectsOversizeRow(t *testing.T) {
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	hA := strings.Repeat("a", 64)
	hB := strings.Repeat("b", 64)
	good := []DrawnDedupPair{{
		V: DedupSchemaVersion, PairID: DedupPairID(hA, hB),
		HashA: hA, HashB: hB, Stratum: StratumDupShingle, Method: pipeline.DupMethodShingle,
		Seed: 1, DrawnAt: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
	}}
	if err := s.WriteDrawnDedupPairs(good); err != nil {
		t.Fatal(err)
	}
	oversize := []DrawnDedupPair{{
		V: DedupSchemaVersion, PairID: DedupPairID(hA, hB),
		HashA: hA, HashB: hB, Stratum: StratumDupShingle, Method: strings.Repeat("x", dedupMaxLabelLine+100),
		Seed: 1, DrawnAt: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
	}}
	if err := s.WriteDrawnDedupPairs(oversize); err == nil {
		t.Fatal("expected WriteDrawnDedupPairs to reject oversize row")
	}
	// Existing queue must remain intact.
	got, err := s.LoadDrawnDedupPairs()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Method != pipeline.DupMethodShingle {
		t.Fatalf("existing queue was clobbered: %+v", got)
	}
}

func TestDedupMissingTextAndHashMismatch(t *testing.T) {
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	hA, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: "gh:a:1", Company: "A", Title: "Eng", Description: dedupDesc("a", 80)}))
	if err != nil {
		t.Fatal(err)
	}
	hB, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: "gh:b:1", Company: "B", Title: "Eng", Description: dedupDesc("b", 80)}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendDedupLabel(DedupPairLabel{
		HashA: hA, HashB: hB, Stratum: StratumNearMissCrossComp, Verdict: DedupVerdictDistinct,
	}); err != nil {
		t.Fatal(err)
	}

	// Corrupt snapshot A in Store.textDir/<hash> -> ErrDedupHashMismatch.
	snapPath := filepath.Join(s.textDir, hA)
	if err := os.WriteFile(snapPath, []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 10}); !errors.Is(err, ErrDedupHashMismatch) {
		t.Fatalf("corrupted snapshot: got %v, want ErrDedupHashMismatch", err)
	}

	// Delete snapshot A -> ErrMissingDedupText.
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 10}); !errors.Is(err, ErrMissingDedupText) {
		t.Fatalf("missing snapshot: got %v, want ErrMissingDedupText", err)
	}
}

func TestDedupLabelAndScoreReplay(t *testing.T) {
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	recs := makeDedupFixtureRecords()
	// Draw shingle dup pair + cross-company distinct pair.
	res, err := DrawDedupPairs([]ledger.Record{recs[0], recs[1], recs[12], recs[13]}, s, DedupDrawOptions{N: 10, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	if res.DrawnCount != 2 {
		t.Fatalf("drawn=%d, want 2", res.DrawnCount)
	}

	// Script answers matching strata: first is dup:shingle ("d"), second is near_miss ("n").
	var answers []string
	for _, dp := range res.Drawn {
		if dp.Stratum == StratumDupShingle {
			answers = append(answers, "d")
		} else {
			answers = append(answers, "n")
		}
	}
	var out bytes.Buffer
	written, err := LabelDedupPairs(strings.NewReader(strings.Join(answers, "\n")+"\n"), &out, s, 10)
	if err != nil || written != 2 {
		t.Fatalf("LabelDedupPairs: written=%d err=%v\nout=%s", written, err, out.String())
	}

	rep, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 50, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.ScoredPairs != 2 || rep.Overall.TP != 1 || rep.Overall.TN != 1 || rep.Overall.FP != 0 || rep.Overall.FN != 0 {
		t.Fatalf("unexpected score report: %+v", rep)
	}
	if rep.Overall.Precision.Value != 1 || rep.Overall.Recall.Value != 1 || rep.Overall.F1.Value != 1 {
		t.Fatalf("expected perfect precision/recall/F1, got %+v", rep.Overall)
	}
	if txt := FormatDedupScoreReport(rep); !strings.Contains(txt, "OVERALL") || !strings.Contains(txt, StratumDupShingle) {
		t.Fatalf("unexpected formatted report:\n%s", txt)
	}

	// Context cancellation is respected.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScoreDedupPairs(ctx, s, DedupScoreOptions{Resamples: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: got %v, want context.Canceled", err)
	}
}

func TestDedupReplayStatusFaithful(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Hour)
	desc := dedupDesc("status_faithful", 80)

	mkRec := func(key, ats, company, title, loc string, status posting.Status, firstSeen time.Time, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:    posting.Key(key),
			Status: status,
			Posting: posting.Posting{
				Key:         posting.Key(key),
				ATS:         posting.ATS(ats),
				Company:     company,
				Title:       title,
				Location:    loc,
				Description: desc,
				SeenAt:      firstSeen,
			},
			Annotations: ann,
			FirstSeen:   firstSeen,
			LastEvent:   firstSeen,
		}
	}

	// 1. Live employer survivor + Digested job-board copy:
	//    production defers folding (copy waits for undigested survivor).
	liveEmployer := mkRec("gh:acme:1", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Live, t1, nil)
	digestedBoard := mkRec("hm:himalayas:acme-1", "hm", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Digested, t0,
		map[string]string{pipeline.AnnDupCandidateOf: "gh:acme:1", pipeline.AnnDupScore: "1.00"})
	got, err := ReplayDedupPair(context.Background(), DedupSnapshotFromRecord(liveEmployer), DedupSnapshotFromRecord(digestedBoard))
	if err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatalf("live-survivor/digested-board-copy: got predictedDup=true, want false (digested copy must wait)")
	}

	// 2. Live employer survivor (earlier FirstSeen) + Digested employer copy (later FirstSeen):
	//    production also defers folding (DigestedEmployerWaiting).
	liveEmpEarly := mkRec("gh:acme:10", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Live, t0, nil)
	digestedEmpLate := mkRec("gh:acme:11", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Digested, t1, nil)
	got, err = ReplayDedupPair(context.Background(), DedupSnapshotFromRecord(liveEmpEarly), DedupSnapshotFromRecord(digestedEmpLate))
	if err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatalf("live-survivor/digested-employer-copy: got predictedDup=true, want false (digested copy must wait)")
	}

	// 3. Digested employer survivor + Digested job-board copy:
	//    survivor is digested, so the digested copy folds.
	digestedEmployer := mkRec("gh:acme:2", "gh", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Digested, t1, nil)
	got, err = ReplayDedupPair(context.Background(), DedupSnapshotFromRecord(digestedEmployer), DedupSnapshotFromRecord(digestedBoard))
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatalf("digested-survivor/digested-board-copy: got predictedDup=false, want true")
	}

	// 4. Live employer survivor + pre-fold Duplicate job-board copy:
	//    normalizing Duplicate -> Live reproduces the fold.
	dupBoard := mkRec("hm:himalayas:acme-2", "hm", "Acme Corp", "Senior Backend Engineer", "San Francisco, CA", posting.Duplicate, t0,
		map[string]string{pipeline.DuplicateOfKey: "gh:acme:1", pipeline.AnnDupMethod: pipeline.DupMethodShingle})
	got, err = ReplayDedupPair(context.Background(), DedupSnapshotFromRecord(liveEmployer), DedupSnapshotFromRecord(dupBoard))
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatalf("live-survivor/duplicate-board-copy: got predictedDup=false, want true")
	}

	// 5. End-to-end DrawDedupPairs -> ScoreDedupPairs preserves status for candidate pairs.
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	drawRes, err := DrawDedupPairs([]ledger.Record{liveEmployer, digestedBoard}, s, DedupDrawOptions{N: 5, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if drawRes.DrawnCount != 1 || drawRes.Drawn[0].Stratum != StratumDupCandidate {
		t.Fatalf("expected 1 candidate pair, got %+v", drawRes)
	}
	if err := s.AppendDedupLabel(DedupPairLabel{
		HashA:   drawRes.Drawn[0].HashA,
		HashB:   drawRes.Drawn[0].HashB,
		Stratum: drawRes.Drawn[0].Stratum,
		Verdict: DedupVerdictDistinct,
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 10, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Overall.FP != 0 || rep.Overall.TN != 1 {
		t.Fatalf("expected live-survivor/digested-copy candidate not to be scored as FP, got %+v", rep.Overall)
	}
}

// productionDedupLedger is a synthetic ledger after one production
// near-duplicate pass: shingle folds (live and digested), a digested job-board
// copy waiting for an undigested survivor, and #584's exact-identity cases (a
// live copy folded, a digested copy folded onto a digested survivor, and a
// digested copy waiting for a live survivor).
func productionDedupLedger(t *testing.T) []ledger.Record {
	t.Helper()
	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	mem := newDedupMemLedger()
	add := func(key posting.Key, ats posting.ATS, company, title, url, apply, desc string, st posting.Status, at time.Time) {
		t.Helper()
		p := posting.Posting{Key: key, ATS: ats, Company: company, Title: title, Location: "Austin, TX", URL: url, ApplyURL: apply, Description: desc, SeenAt: at}
		if err := mem.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: key, Status: st, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	gk := func(tok, id string) posting.Key {
		k, err := posting.GreenhouseKey(tok, id)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	dk := func(id string) posting.Key {
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	short := dedupDesc("shortsummary", 25)
	ghURL := func(tok, id string) string { return "https://boards.greenhouse.io/" + tok + "/jobs/" + id }
	// Shingle: live copy folds onto a live survivor.
	add(gk("c1", "1000001"), posting.Greenhouse, "C1", "Backend Engineer", ghURL("c1", "1000001"), "", dedupDesc("c1", 90), posting.Live, t0)
	add("hm:himalayas:c1-1", "hm", "C1", "Backend Engineer", "https://himalayas.app/companies/c1/jobs/1", "", dedupDesc("c1", 90), posting.Live, t1)
	// Shingle: a digested job-board copy waits for an undigested survivor.
	add(gk("c2", "2000001"), posting.Greenhouse, "C2", "Data Engineer", ghURL("c2", "2000001"), "", dedupDesc("c2", 90), posting.Live, t1)
	add("hm:himalayas:c2-1", "hm", "C2", "Data Engineer", "https://himalayas.app/companies/c2/jobs/1", "", dedupDesc("c2", 90), posting.Digested, t0)
	// Shingle: a digested job-board copy folds onto a digested survivor.
	add(gk("c3", "3000001"), posting.Greenhouse, "C3", "ML Engineer", ghURL("c3", "3000001"), "", dedupDesc("c3", 90), posting.Digested, t1)
	add("hm:himalayas:c3-1", "hm", "C3", "ML Engineer", "https://himalayas.app/companies/c3/jobs/1", "", dedupDesc("c3", 90), posting.Digested, t0)
	// Exact identity: a live Dice copy naming the employer's URL folds.
	add(gk("c4", "4000001"), posting.Greenhouse, "C4", "Staff Distributed Systems Engineer", ghURL("c4", "4000001"), "", dedupDesc("c4", 90), posting.Live, t0)
	add(dk("c4-1"), posting.Dice, "C4", "Senior Backend Developer", "https://www.dice.com/job-detail/c4-1", ghURL("c4", "4000001"), short, posting.Live, t1)
	// Exact identity: a digested copy folds onto a digested survivor (#584 handoff).
	add(gk("c5", "5000001"), posting.Greenhouse, "C5", "Staff Distributed Systems Engineer", ghURL("c5", "5000001"), "", dedupDesc("c5", 90), posting.Digested, t1)
	add(dk("c5-1"), posting.Dice, "C5", "Senior Backend Developer", "https://www.dice.com/job-detail/c5-1", ghURL("c5", "5000001"), short, posting.Digested, t0)
	// Exact identity: a digested copy waits for a live survivor.
	add(gk("c6", "6000001"), posting.Greenhouse, "C6", "Staff Distributed Systems Engineer", ghURL("c6", "6000001"), "", dedupDesc("c6", 90), posting.Live, t1)
	add(dk("c6-1"), posting.Dice, "C6", "Senior Backend Developer", "https://www.dice.com/job-detail/c6-1", ghURL("c6", "6000001"), short, posting.Digested, t0)

	rep, err := pipeline.AnnotateNearDuplicates(ctx, mem, t0.Add(3*time.Hour), pipeline.NearDupOptions{})
	if err != nil || rep.Partial {
		t.Fatalf("production pass: err=%v partial=%v", err, rep.Partial)
	}
	return mem.All()
}

// The replay must make the decision the production pass made on every pair
// the draw can take, and the draw must reach every production fold, including
// exact-identity folds.
func TestDedupReplayAgreesWithProductionPass(t *testing.T) {
	recs := productionDedupLedger(t)
	byKey := make(map[posting.Key]ledger.Record, len(recs))
	folds := 0
	for _, r := range recs {
		byKey[r.Key] = r
		if r.Status == posting.Duplicate {
			folds++
		}
	}
	if folds != 4 {
		t.Fatalf("fixture: production folded %d postings, want 4 (two shingle, two exact-identity)", folds)
	}
	pools := buildDedupPools(recs, byKey)
	drawn := map[posting.Key]bool{}
	pairs := 0
	for _, st := range DedupStrata {
		for _, c := range pools[st] {
			drawn[c.b.Key] = true
			if st == StratumNearMissCrossComp {
				continue
			}
			pairs++
			prodDup := c.b.Status == posting.Duplicate && c.b.Annotations[pipeline.DuplicateOfKey] == string(c.a.Key)
			got, err := ReplayDedupPair(context.Background(), DedupSnapshotFromRecord(c.a), DedupSnapshotFromRecord(c.b))
			if err != nil {
				t.Fatal(err)
			}
			if got != prodDup {
				t.Errorf("%s pair %s <- %s: replay duplicate=%v, production duplicate=%v", st, c.a.Key, c.b.Key, got, prodDup)
			}
		}
	}
	for _, r := range recs {
		if r.Status == posting.Duplicate && !drawn[r.Key] {
			t.Errorf("production fold %s -> %s (%s) is in no draw stratum", r.Key, r.Annotations[pipeline.DuplicateOfKey], r.Annotations[pipeline.AnnDupMethod])
		}
	}
	if pairs != 6 {
		t.Errorf("drew %d survivor/copy pairs, want 6 (4 folds + 2 waiting candidates)", pairs)
	}
	if n := len(pools[StratumDupExactIdentity]); n != 2 {
		t.Errorf("exact-identity stratum holds %d pairs, want 2", n)
	}
}

// A digested copy the pass folded keeps its pre-fold status (dup.from) in the
// snapshot; only a fold with no recorded origin replays as Live.
func TestDedupSnapshotKeepsPreFoldStatus(t *testing.T) {
	r := ledger.Record{
		Key: "dc:dice:x-1", Status: posting.Duplicate,
		Posting: posting.Posting{Key: "dc:dice:x-1", Company: "X", Title: "Eng", Description: "d"},
		Annotations: map[string]string{
			pipeline.DuplicateOfKey:   "gh:x:1",
			pipeline.DuplicateFromKey: string(posting.Digested),
		},
	}
	if got := DedupSnapshotFromRecord(r).Status; got != posting.Digested {
		t.Fatalf("folded digested copy snapshot status = %q, want %q", got, posting.Digested)
	}
	delete(r.Annotations, pipeline.DuplicateFromKey)
	if got := DedupSnapshotFromRecord(r).Status; got != posting.Live {
		t.Fatalf("folded copy with no dup.from: status = %q, want %q", got, posting.Live)
	}
	for _, bad := range []string{"duplicate", "dead", "not-a-status", strings.Repeat("x", 300)} {
		r.Annotations[pipeline.DuplicateFromKey] = bad
		if got := DedupSnapshotFromRecord(r).Status; got != posting.Live {
			t.Fatalf("dup.from %q: status = %q, want %q", bad, got, posting.Live)
		}
	}
}

// A rate with no denominator (precision with no predicted duplicate, recall
// with no labelled duplicate) is reported as undefined, not as 0.
func TestDedupScoreUndefinedRates(t *testing.T) {
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	hA, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: "gh:a:1", Company: "A", Title: "Eng", Description: dedupDesc("a", 80)}))
	if err != nil {
		t.Fatal(err)
	}
	hB, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: "gh:b:1", Company: "B", Title: "Eng", Description: dedupDesc("b", 80)}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendDedupLabel(DedupPairLabel{HashA: hA, HashB: hB, Stratum: StratumNearMissCrossComp, Verdict: DedupVerdictDistinct}); err != nil {
		t.Fatal(err)
	}
	rep, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 20, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Overall.TN != 1 {
		t.Fatalf("want one true negative, got %+v", rep.Overall)
	}
	raw, err := json.Marshal(rep.Overall)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"precision", "recall", "f1", "false_split_rate"} {
		if m[k]["undefined"] != true {
			t.Errorf("%s = %v, want undefined", k, m[k])
		}
	}
	if m["false_merge_rate"]["undefined"] == true {
		t.Errorf("false_merge_rate has a denominator (one negative) but is undefined: %v", m["false_merge_rate"])
	}
	txt := FormatDedupScoreReport(rep)
	if !strings.Contains(txt, "n/a") {
		t.Fatalf("formatted report shows an undefined rate as a number:\n%s", txt)
	}
}
