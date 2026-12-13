package feedback

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/testutil/ownermode"
)

var at = time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

func imp(key string, pos int) Impression {
	return Impression{At: at, Surface: SurfaceDigest, Section: SectionRanked, Key: posting.Key(key), Position: pos,
		Scores: Scores{Priority: 61.2, Relevance: 70, Factors: map[string]float64{"semantic": 0.8, "fit": 0.9}}}
}

func slated(slate, surface, key string, pos int) Impression {
	i := imp(key, pos)
	i.SlateID, i.Surface = slate, surface
	return i
}

func appendN(t *testing.T, dir string, rows ...Impression) int {
	t.Helper()
	n, err := AppendImpressions(context.Background(), dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestImpressionsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if n := appendN(t, dir, imp("gh:a:1", 1), imp("gh:a:2", 2)); n != 2 {
		t.Fatalf("wrote %d", n)
	}
	appendN(t, dir, imp("gh:a:3", 1))
	got, err := ReadImpressions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 3 || got.Skipped != 0 || got.Capped != 0 {
		t.Fatalf("read %+v", got)
	}
	if got.Rows[0].V != Version || got.Rows[2].Key != "gh:a:3" || got.Rows[1].Factors["semantic"] != 0.8 {
		t.Fatalf("rows %+v", got.Rows)
	}
	fi, err := os.Stat(filepath.Join(Dir(dir), ImpressionsFile))
	if err != nil || (ownermode.Enforced(t) && fi.Mode().Perm() != 0o600) {
		t.Fatalf("log mode %v, %v", fi, err)
	}
}

func TestMissingLogIsEmpty(t *testing.T) {
	got, err := ReadImpressions(t.TempDir())
	if err != nil || len(got.Rows) != 0 || got.Skipped != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// One bad row refuses the whole batch: a half-written batch would record a
// slate the owner never saw in full.
func TestAppendRefusesBadRows(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	bad := []Impression{
		{At: at, Surface: SurfaceDigest, Key: "", Position: 1},
		{At: at, Surface: SurfaceDigest, Key: "k\nx", Position: 1},
		{At: at, Surface: SurfaceDigest, Key: posting.Key(strings.Repeat("k", maxKeyBytes+1)), Position: 1},
		{At: at, Surface: "Digest", Key: "k", Position: 1},
		{At: at, Surface: SurfaceDigest, Section: "top open", Key: "k", Position: 1},
		{At: at, Surface: SurfaceDigest, SlateID: "Not A Slate", Key: "k", Position: 1},
		{At: at, Surface: SurfaceDigest, Source: "a b", Key: "k", Position: 1},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 0},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, PSelect: 1.5},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, PSelect: math.NaN()},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, Scores: Scores{Priority: math.NaN()}},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, Scores: Scores{Relevance: 101}},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, Scores: Scores{Factors: map[string]float64{"fit": math.Inf(1)}}},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, Scores: Scores{Factors: map[string]float64{"fit": -0.1}}},
		{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, DropReason: strings.Repeat("r", maxReasonByte+1)},
	}
	for i, b := range bad {
		if _, err := AppendImpressions(ctx, dir, []Impression{imp("gh:a:1", 1), b}); err == nil {
			t.Errorf("bad row %d accepted", i)
		}
	}
	many := map[string]float64{}
	for i := 0; i <= MaxFactors; i++ {
		many["f"+strings.Repeat("x", i)] = 0.5
	}
	if _, err := AppendImpressions(ctx, dir, []Impression{{At: at, Surface: SurfaceDigest, Key: "k", Position: 1, Scores: Scores{Factors: many}}}); err == nil {
		t.Error("too many factors accepted")
	}
	rows := make([]Impression, MaxAppend+1)
	for i := range rows {
		rows[i] = imp("gh:a:1", i+1)
	}
	if _, err := AppendImpressions(ctx, dir, rows); err == nil {
		t.Error("oversized batch accepted")
	}
	if got, _ := ReadImpressions(dir); len(got.Rows) != 0 {
		t.Fatalf("a refused batch wrote %d rows", len(got.Rows))
	}
	if _, err := AppendImpressions(ctx, "", []Impression{imp("k", 1)}); err == nil {
		t.Error("empty state dir accepted")
	}
	if n, err := AppendImpressions(ctx, dir, nil); err != nil || n != 0 {
		t.Errorf("empty batch: %d %v", n, err)
	}
	if _, err := os.Stat(Dir(dir)); !os.IsNotExist(err) {
		t.Errorf("refused and empty batches created the feedback dir: %v", err)
	}
}

// A key is logged once per (slate, surface): a surface that redraws or
// refreshes the same slate adds nothing; a new slate, or the same key on
// another surface, is a new impression; a row with no slate is never deduped.
func TestSlateDedupe(t *testing.T) {
	dir := t.TempDir()
	if n := appendN(t, dir, slated("2026-10-20", SurfaceJobs, "gh:a:1", 1), slated("2026-10-20", SurfaceJobs, "gh:a:2", 2), slated("2026-10-20", SurfaceJobs, "gh:a:1", 3)); n != 2 {
		t.Fatalf("a repeated key inside one batch wrote %d rows, want 2", n)
	}
	if n := appendN(t, dir, slated("2026-10-20", SurfaceJobs, "gh:a:1", 1), slated("2026-10-20", SurfaceJobs, "gh:a:3", 3)); n != 1 {
		t.Fatalf("a refresh wrote %d rows, want only the new key", n)
	}
	if n := appendN(t, dir, slated("2026-10-21", SurfaceJobs, "gh:a:1", 1), slated("2026-10-20", SurfaceAudit, "gh:a:1", 1)); n != 2 {
		t.Fatalf("a new slate and another surface wrote %d rows, want 2", n)
	}
	if n := appendN(t, dir, imp("gh:a:1", 1)); n != 1 {
		t.Fatalf("a row with no slate wrote %d", n)
	}
	if n := appendN(t, dir, imp("gh:a:1", 1)); n != 1 {
		t.Fatalf("a row with no slate was deduped")
	}
	got, _ := ReadImpressions(dir)
	if len(got.Rows) != 7 {
		t.Fatalf("%d rows, want 7", len(got.Rows))
	}
}

// The log is bounded: past the cap the live file becomes the one rotated file
// (replacing the one before), so the directory holds two generations at most,
// and dedupe still sees the rotated slate.
func TestLogRotatesAndStaysBounded(t *testing.T) {
	old := maxLogBytes
	maxLogBytes = 2000
	defer func() { maxLogBytes = old }()
	dir := t.TempDir()
	for i := 0; i < 60; i++ {
		appendN(t, dir, slated("s"+strings.Repeat("x", i%3), SurfaceJobs, "gh:a:1", 1), imp("gh:a:2", 1))
	}
	entries, err := os.ReadDir(Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	var logs int
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "impressions") {
			logs++
			if fi, _ := e.Info(); fi.Size() > 2*maxLogBytes {
				t.Errorf("%s is %d bytes, over twice the cap", e.Name(), fi.Size())
			}
		}
	}
	if logs != 2 {
		t.Fatalf("%d impression files, want the live and one rotated", logs)
	}
	if n := appendN(t, dir, slated("sxx", SurfaceJobs, "gh:a:1", 1)); n != 0 {
		t.Fatalf("a slate logged before the rotation was logged again (%d)", n)
	}
	got, err := ReadImpressions(dir)
	if err != nil || got.Skipped != 0 || len(got.Rows) == 0 || len(got.Rows) >= 120 {
		t.Fatalf("rows %d skipped %d err %v", len(got.Rows), got.Skipped, err)
	}
}

// A torn, oversized, foreign-version or tampered line is skipped and counted,
// never fatal: the readable history still counts, and the reader says how much
// it could not use.
func TestReadSkipsAndCountsBadLines(t *testing.T) {
	dir := t.TempDir()
	appendN(t, dir, imp("gh:a:1", 1))
	path := filepath.Join(Dir(dir), ImpressionsFile)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := []string{
		"not json",
		`{"v":2,"at":"2026-10-20T09:00:00Z","surface":"digest","key":"k","position":1,"priority":1,"relevance":1}`,
		`{"v":1,"at":"2026-10-20T09:00:00Z","surface":"digest","key":"k","position":1,"priority":500,"relevance":1}`,
		`{"v":1,"surface":"digest","key":"` + strings.Repeat("k", MaxLine) + `","position":1}`,
		"",
	}
	for _, j := range junk {
		if _, err := f.WriteString(j + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.WriteString(`{"v":1,"at":"2026-10-20T09:00:00Z","surface":"dig`); err != nil { // torn last line
		t.Fatal(err)
	}
	f.Close()
	appendN(t, dir, imp("gh:a:2", 1))
	got, err := ReadImpressions(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The append after the torn line starts on a fresh line, so only the torn
	// fragment itself is junk: the new row is kept.
	if len(got.Rows) != 2 || got.Skipped != 5 {
		t.Fatalf("rows %d skipped %d, want 2 and 5", len(got.Rows), got.Skipped)
	}
}

func TestConcurrentAppendsInterleaveWholeLines(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := AppendImpressions(context.Background(), dir, []Impression{imp("gh:a:1", i+1), imp("gh:a:2", i+1)}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got, err := ReadImpressions(dir)
	if err != nil || len(got.Rows) != 320 || got.Skipped != 0 {
		t.Fatalf("rows %d skipped %d err %v", len(got.Rows), got.Skipped, err)
	}
}

// Two processes reporting the same slate at once log each key once.
func TestConcurrentSameSlateLogsOnce(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := AppendImpressions(context.Background(), dir, []Impression{slated("s1", SurfaceJobs, "gh:a:1", 1), slated("s1", SurfaceJobs, "gh:a:2", 2)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, _ := ReadImpressions(dir); len(got.Rows) != 2 {
		t.Fatalf("%d rows, want 2", len(got.Rows))
	}
}

// ScoresOf keeps the known parts and the four multipliers, never a prior
// standing in for an unknown part, and clamps what a hostile Result could hold.
func TestScoresOf(t *testing.T) {
	r := jobinsight.Result{Score: 120, Relevance: math.NaN(), Match: 0.6, Gate: 0.8, Fresh: 0.5, Company: 1.1,
		Factors: []jobinsight.Factor{
			{Name: "fit", Value: 0.9, Known: true},
			{Name: "coverage", Value: 0.4, Known: false},
			{Name: "semantic", Value: 7, Known: true},
			{Name: "fresh", Value: 0.1, Known: true},
		}}
	s := ScoresOf(r)
	if s.Priority != 100 || s.Relevance != 0 {
		t.Fatalf("priority %v relevance %v", s.Priority, s.Relevance)
	}
	if _, ok := s.Factors["coverage"]; ok {
		t.Fatal("an unknown part was kept")
	}
	want := map[string]float64{"fit": 0.9, "semantic": maxFactor, "match": 0.6, "gate": 0.8, "fresh": 0.5, "company": 1.1}
	for k, v := range want {
		if s.Factors[k] != v {
			t.Errorf("%s = %v, want %v", k, s.Factors[k], v)
		}
	}
	if err := s.check(); err != nil {
		t.Fatalf("ScoresOf produced an invalid row: %v", err)
	}
	// Neutralized unknown non-kb_match factor records NeutralSuffix = 1;
	// non-zero weight unknown factor and kb_match do not.
	rNeut := jobinsight.Result{Score: 50, Relevance: 50, Match: 0.5, Gate: 1, Fresh: 1, Company: 1,
		Factors: []jobinsight.Factor{
			{Name: "fit", Value: 0, Weight: 0, Known: false},
			{Name: "coverage", Value: 0.4, Weight: 0.2, Known: false},
			{Name: "kb_match", Value: 0.4, Weight: 0, Known: false},
			{Name: "semantic", Value: 0.7, Weight: 0.35, Known: true, Conf: 1},
		}}
	sn := ScoresOf(rNeut)
	if sn.Factors["fit"+NeutralSuffix] != 1 {
		t.Errorf("fit_neutral = %v, want 1", sn.Factors["fit"+NeutralSuffix])
	}
	if _, ok := sn.Factors["fit"]; ok {
		t.Error("neutralized unknown fit should not record fit value")
	}
	if _, ok := sn.Factors["coverage"+NeutralSuffix]; ok {
		t.Error("weighted unknown coverage should not record neutral marker")
	}
	if _, ok := sn.Factors["kb_match"+NeutralSuffix]; ok {
		t.Error("kb_match should not record neutral marker")
	}
	if err := sn.check(); err != nil {
		t.Fatalf("ScoresOf neutralized row invalid: %v", err)
	}
}

func TestFitModeOfAndRoundTrip(t *testing.T) {
	if got := FitModeOf(jobinsight.DefaultWeights()); got != "" {
		t.Fatalf("default FitModeOf = %q, want empty", got)
	}
	w1 := jobinsight.DefaultWeights()
	w1.SpareSeniorityMismatch = []string{"senior", " mid ", "senior"}
	w1.NeutralizeSparedFit = true
	w1.UseDomainFit = true
	w2 := jobinsight.DefaultWeights()
	w2.SpareSeniorityMismatch = []string{"mid", "senior"}
	w2.NeutralizeSparedFit = true
	w2.UseDomainFit = true
	m1, m2 := FitModeOf(w1), FitModeOf(w2)
	if m1 == "" || m1 != m2 {
		t.Fatalf("FitModeOf canonicalization mismatch: %q vs %q", m1, m2)
	}
	dir := t.TempDir()
	row := imp("gh:a:1", 1)
	row.FitMode = m1
	appendN(t, dir, row)
	got, err := ReadImpressions(dir)
	if err != nil || len(got.Rows) != 1 || got.Rows[0].FitMode != m1 {
		t.Fatalf("FitMode round-trip: %+v %v", got, err)
	}
	bad := imp("gh:a:2", 1)
	bad.FitMode = "Bad Mode!"
	if _, err := AppendImpressions(context.Background(), dir, []Impression{bad}); err == nil {
		t.Error("invalid FitMode accepted")
	}
}

func TestAppendHonoursCancelledContextWhenBusy(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lock(context.Background(), Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AppendImpressions(ctx, dir, []Impression{imp("k", 1)}); err == nil {
		t.Fatal("append went ahead while the lock was held and the context cancelled")
	}
}

// withLogBytes lowers the rotation bound for one test.
func withLogBytes(t *testing.T, n int64) {
	t.Helper()
	old := maxLogBytes
	maxLogBytes = n
	t.Cleanup(func() { maxLogBytes = old })
}

// seedLive writes raw as the live impression log of a fresh state dir.
func seedLive(t *testing.T, raw []byte) (dir, live string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	live = filepath.Join(Dir(dir), ImpressionsFile)
	if err := os.WriteFile(live, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, live
}

// rowBytes is the size of one imp row as logged, newline included.
func rowBytes(t *testing.T) int {
	t.Helper()
	probe := t.TempDir()
	appendN(t, probe, imp("gh:a:1", 1))
	st, err := os.Stat(filepath.Join(Dir(probe), ImpressionsFile))
	if err != nil {
		t.Fatal(err)
	}
	return int(st.Size())
}

// The newline that repairs a torn tail counts toward the rotation bound: a torn
// log one row short of the bound rotates, with the fragment, instead of growing
// past it.
func TestATornTailAtTheSizeBoundStillRotates(t *testing.T) {
	n := rowBytes(t)
	withLogBytes(t, 2000)
	dir, live := seedLive(t, []byte(strings.Repeat("x", int(maxLogBytes)-n)))
	appendN(t, dir, imp("gh:a:1", 1))
	st, err := os.Stat(live)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > maxLogBytes {
		t.Fatalf("the log grew past its bound: %d bytes, max %d", st.Size(), maxLogBytes)
	}
	old, err := os.Stat(filepath.Join(Dir(dir), RotatedFile))
	if err != nil || old.Size() != maxLogBytes-int64(n) {
		t.Fatalf("the torn fragment did not move with the rotated generation: %v, %v", old, err)
	}
	got, err := ReadImpressions(dir)
	if err != nil || len(got.Rows) != 1 || got.Skipped != 1 {
		t.Fatalf("rows %d skipped %d err %v; want the row and the torn fragment", len(got.Rows), got.Skipped, err)
	}
}

// Around the repair byte: an empty or fragment-only log takes the row, a clean
// tail exactly at the bound still takes a row that fits, a torn log that fits
// exactly with its repair byte does not rotate, and a row longer than the bound
// is still written (to a fresh log, which is never rotated before its first row).
func TestAppendAtTheBoundEdges(t *testing.T) {
	n := rowBytes(t)
	withLogBytes(t, 2000)
	rotated := func(dir string) bool {
		_, err := os.Stat(filepath.Join(Dir(dir), RotatedFile))
		return err == nil
	}
	for name, tc := range map[string]struct {
		seed        string
		wantRotated bool
		wantSize    int
		wantSkipped int
	}{
		"empty file":         {"", false, n, 0},
		"only a fragment":    {"{\"v\":1,\"su", false, len("{\"v\":1,\"su") + 1 + n, 1},
		"clean, fits":        {strings.Repeat("x", int(maxLogBytes)-n-1) + "\n", false, int(maxLogBytes), 1},
		"clean, one over":    {strings.Repeat("x", int(maxLogBytes)-n) + "\n", true, n, 0},
		"torn, exactly fits": {strings.Repeat("x", int(maxLogBytes)-n-1), false, int(maxLogBytes), 1},
	} {
		dir, live := seedLive(t, []byte(tc.seed))
		appendN(t, dir, imp("gh:a:1", 1))
		st, _ := os.Stat(live)
		if int(st.Size()) != tc.wantSize || rotated(dir) != tc.wantRotated {
			t.Errorf("%s: live %d bytes (want %d), rotated %v (want %v)", name, st.Size(), tc.wantSize, rotated(dir), tc.wantRotated)
		}
		got, err := ReadImpressions(dir)
		if err != nil || len(got.Rows) < 1 || (!tc.wantRotated && got.Skipped != tc.wantSkipped) {
			t.Errorf("%s: rows %d skipped %d err %v", name, len(got.Rows), got.Skipped, err)
		}
	}

	withLogBytes(t, int64(n)/2)
	dir := t.TempDir()
	appendN(t, dir, imp("gh:a:1", 1))
	if got, err := ReadImpressions(dir); err != nil || len(got.Rows) != 1 {
		t.Fatalf("a row longer than the bound into a fresh log: rows %d err %v", len(got.Rows), err)
	}
}
