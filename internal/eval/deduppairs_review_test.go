package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile/synctest"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func newDedupTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "labels"), filepath.Join(base, "text"))
	if err != nil {
		t.Fatal(err)
	}
	return s, base
}

// A Dead or Dropped posting has left production's matching index
// (pipeline closed()), and its status before it closed is not recorded, so a
// pair holding one cannot be replayed faithfully: the draw takes none, and a
// direct replay keeps the status rather than reviving the posting as Live.
func TestDedupDrawSkipsDeadAndDroppedPairs(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	rec := func(key, company, title string, st posting.Status, desc string, ann map[string]string) ledger.Record {
		return ledger.Record{Key: posting.Key(key), Status: st, FirstSeen: t0, Annotations: ann,
			Posting: posting.Posting{Key: posting.Key(key), Company: company, Title: title, Location: "Austin, TX", Description: desc, SeenAt: t0}}
	}
	recs := []ledger.Record{
		// candidate: the copy was dropped by an exclusion after the annotation.
		rec("gh:a:1", "A", "Data Engineer", posting.Live, dedupDesc("a", 80), nil),
		rec("gh:a:2", "A", "Data Engineer", posting.Dropped, dedupDesc("a", 80),
			map[string]string{pipeline.AnnDupCandidateOf: "gh:a:1", pipeline.AnnDupScore: "0.80"}),
		// sibling: the survivor died.
		rec("gh:b:1", "B", "Security Engineer", posting.Dead, dedupDesc("b", 80), nil),
		rec("gh:b:2", "B", "Security Engineer", posting.Live, dedupDesc("b", 80),
			map[string]string{pipeline.AnnDupSiblingOf: "gh:b:1", pipeline.AnnDupScore: "0.95"}),
		// fold onto a survivor that was dropped since.
		rec("gh:c:1", "C", "ML Engineer", posting.Dropped, dedupDesc("c", 80), nil),
		rec("gh:c:2", "C", "ML Engineer", posting.Duplicate, dedupDesc("c", 80),
			map[string]string{pipeline.DuplicateOfKey: "gh:c:1", pipeline.AnnDupMethod: pipeline.DupMethodShingle}),
		// cross-company: one side dropped.
		rec("gh:d:1", "D", "Staff Platform Engineer", posting.Live, dedupDesc("d", 80), nil),
		rec("gh:e:1", "E", "Staff Platform Engineer", posting.Dropped, dedupDesc("e", 80), nil),
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range recs {
		byKey[r.Key] = r
	}
	for st, cands := range buildDedupPools(recs, byKey) {
		for _, c := range cands {
			t.Errorf("%s drew %s (%s) / %s (%s): a closed posting is not replayable", st, c.a.Key, c.a.Status, c.b.Key, c.b.Status)
		}
	}

	dead := DedupSnapshotFromRecord(rec("gh:f:1", "F", "Backend Engineer", posting.Dead, dedupDesc("f", 80), nil))
	if dead.Status != posting.Dead {
		t.Fatalf("dead snapshot status = %q, want dead", dead.Status)
	}
	live := DedupSnapshotFromRecord(rec("gh:f:2", "F", "Backend Engineer", posting.Live, dedupDesc("f", 80), nil))
	got, err := ReplayDedupPair(context.Background(), dead, live)
	if err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatal("a dead survivor was replayed as live and folded a copy production would not")
	}
}

// The scrubber must see a whole email: a byte cap applied first can cut one
// so that its fragment no longer looks like an email and survives.
func TestDedupSnapshotScrubsBeforeTruncating(t *testing.T) {
	email := "someone@example.com"
	pre := strings.Repeat("w", dedupMaxDescBytes-len("someone@exa")-1) + " "
	p := posting.Posting{Key: "gh:a:1", Company: "A", Title: "Eng", Description: pre + email + " tail"}
	snap := DedupSnapshotFromPosting(p)
	if len(snap.Description) > dedupMaxDescBytes {
		t.Fatalf("description is %d bytes, max %d", len(snap.Description), dedupMaxDescBytes)
	}
	if strings.Contains(snap.Description, "someone") {
		t.Fatalf("a contact fragment survived the cut: %q", snap.Description[len(pre)-2:])
	}
}

// The matcher's exact-identity pass keys a link by its job-naming query
// parameter (joburl.IDParams, such as gh_jid); the snapshot keeps that
// parameter, and only it, so the replay sees the identity production saw.
func TestDedupSnapshotKeepsQueryJobID(t *testing.T) {
	snap := DedupSnapshotFromPosting(posting.Posting{Key: "dc:dice:x-1", Company: "X", Title: "Eng",
		ApplyURL: "https://user:pw@www.x-corp.example/careers/open-roles?utm_source=feed&gh_jid=4000001&token=s3cret#apply"})
	if !strings.Contains(snap.ApplyURL, "gh_jid=4000001") {
		t.Fatalf("apply url %q lost its job id", snap.ApplyURL)
	}
	for _, bad := range []string{"utm_source", "token", "s3cret", "user", "pw@", "#"} {
		if strings.Contains(snap.ApplyURL, bad) {
			t.Fatalf("apply url %q kept %q", snap.ApplyURL, bad)
		}
	}

	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	mem := newDedupMemLedger()
	gk, err := posting.GreenhouseKey("c7", "7000001")
	if err != nil {
		t.Fatal(err)
	}
	dk, err := posting.DiceKey("dice", "c7-1")
	if err != nil {
		t.Fatal(err)
	}
	idURL := "https://www.c7-corp.example/careers/open-roles?gh_jid=7000001"
	emp := posting.Posting{Key: gk, ATS: posting.Greenhouse, Company: "C7", Title: "Staff Distributed Systems Engineer", Location: "Austin, TX",
		URL: idURL, Description: dedupDesc("c7", 90), SeenAt: t0}
	cp := posting.Posting{Key: dk, ATS: posting.Dice, Company: "C7", Title: "Senior Backend Developer", Location: "Austin, TX",
		URL: "https://www.dice.com/job-detail/c7-1", ApplyURL: idURL + "&utm_source=dice", Description: dedupDesc("shortsummary", 25), SeenAt: t0.Add(time.Hour)}
	for _, p := range []*posting.Posting{&emp, &cp} {
		if err := mem.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: p.SeenAt, Key: p.Key, Status: posting.Live, Posting: p}); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := pipeline.AnnotateNearDuplicates(ctx, mem, t0.Add(3*time.Hour), pipeline.NearDupOptions{})
	if err != nil || rep.Partial {
		t.Fatalf("production pass: err=%v partial=%v", err, rep.Partial)
	}
	folded, _ := mem.Get(dk)
	if folded.Status != posting.Duplicate || folded.Annotations[pipeline.AnnDupMethod] != pipeline.DupMethodExactIdentity {
		t.Fatalf("fixture: production did not fold the copy by exact identity: %s %v", folded.Status, folded.Annotations)
	}
	survivor, _ := mem.Get(gk)
	got, err := ReplayDedupPair(ctx, DedupSnapshotFromRecord(survivor), DedupSnapshotFromRecord(folded))
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatal("replay lost the gh_jid identity production folded on")
	}
}

// A snapshot file damaged after a draw is repaired by the next draw of the
// same pair instead of being trusted because it exists.
func TestDedupPutTextRepairsCorruptEntry(t *testing.T) {
	s, base := newDedupTestStore(t)
	snap := DedupSnapshotFromPosting(posting.Posting{Key: "gh:a:1", Company: "A", Title: "Eng", Description: dedupDesc("a", 40)})
	h, err := s.PutDedupSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "text", h)
	for _, bad := range []string{"", "{\"v\":1}", strings.Repeat("x", 100)} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.LoadDedupSnapshot(h); !errors.Is(err, ErrDedupHashMismatch) {
			t.Fatalf("fixture: damaged snapshot loaded: %v", err)
		}
		h2, err := s.PutDedupSnapshot(snap)
		if err != nil || h2 != h {
			t.Fatalf("re-put: %s, %v", h2, err)
		}
		if _, err := s.LoadDedupSnapshot(h); err != nil {
			t.Fatalf("damaged entry %q was not repaired: %v", bad, err)
		}
	}
}

func dedupTestLabel(t *testing.T, s *Store, tag string) DedupPairLabel {
	t.Helper()
	hA, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: posting.Key("gh:a:" + tag), Company: "A", Title: "Eng", Description: dedupDesc("a"+tag, 80)}))
	if err != nil {
		t.Fatal(err)
	}
	hB, err := s.PutDedupSnapshot(DedupSnapshotFromPosting(posting.Posting{Key: posting.Key("gh:b:" + tag), Company: "B", Title: "Eng", Description: dedupDesc("b"+tag, 80)}))
	if err != nil {
		t.Fatal(err)
	}
	return DedupPairLabel{HashA: hA, HashB: hB, Stratum: StratumNearMissCrossComp, Verdict: DedupVerdictDistinct}
}

// A verdict cut off mid-append (no final newline) is an incomplete record:
// readers keep every earlier verdict and say the tail was left out, and the
// next append removes it under the lock so the verdict can be given again. A
// malformed row that did end in a newline still fails closed.
func TestDedupTornFinalVerdictRecovers(t *testing.T) {
	s, base := newDedupTestStore(t)
	path := filepath.Join(base, "labels", DedupLabelsFile)
	if err := s.AppendDedupLabel(dedupTestLabel(t, s, "1")); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"v\":1,\"pair_id\":\"ab"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	labels, _, err := s.LoadDedupLabels()
	if err != nil || len(labels) != 1 {
		t.Fatalf("torn tail: %d labels, %v; want the 1 complete verdict", len(labels), err)
	}
	rep, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 10, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.TornTail || !strings.Contains(FormatDedupScoreReport(rep), "incomplete") {
		t.Fatalf("score did not say it left out an incomplete final verdict: %+v", rep)
	}
	if _, err := DrawDedupPairs(nil, s, DedupDrawOptions{N: 1, Seed: 1}); err != nil {
		t.Fatalf("draw blocked by a torn tail: %v", err)
	}
	if err := s.AppendDedupLabel(dedupTestLabel(t, s, "2")); err != nil {
		t.Fatalf("append after a torn tail: %v", err)
	}
	labels, _, err = s.LoadDedupLabels()
	if err != nil || len(labels) != 2 {
		t.Fatalf("after repair: %d labels, %v; want 2", len(labels), err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\"ab\n") || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("torn tail was kept as a row:\n%s", raw)
	}

	// A complete malformed row still refuses the file.
	f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"v\":1,\"pair_id\":\"ab\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := s.LoadDedupLabels(); !errors.Is(err, ErrUnsafeDedupLabels) {
		t.Fatalf("a malformed complete row was accepted: %v", err)
	}
	if err := s.AppendDedupLabel(dedupTestLabel(t, s, "3")); !errors.Is(err, ErrUnsafeDedupLabels) {
		t.Fatalf("append over a malformed complete row: %v", err)
	}
}

// "Identical" needs the same lines in the same order and number; equal line
// sets alone are not identical descriptions.
func TestDedupDescDiffIdenticalNeedsSameLines(t *testing.T) {
	got := boundedDescDiff("on call\non call\nremote", "on call\nremote")
	if slices.Contains(got, "(descriptions identical)") {
		t.Fatalf("repeated line reported identical: %q", got)
	}
	got = boundedDescDiff("remote\non call", "on call\nremote")
	if slices.Contains(got, "(descriptions identical)") {
		t.Fatalf("reordered lines reported identical: %q", got)
	}
	got = boundedDescDiff("on call\nremote", "on call\nremote")
	if !slices.Contains(got, "(descriptions identical)") {
		t.Fatalf("identical descriptions not reported: %q", got)
	}
}

// One resample is no bootstrap: the interval would be the point estimate
// printed as a 95% CI.
func TestDedupScoreRejectsSingleResample(t *testing.T) {
	s, _ := newDedupTestStore(t)
	if err := s.AppendDedupLabel(dedupTestLabel(t, s, "1")); err != nil {
		t.Fatal(err)
	}
	if _, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 1, Seed: 1}); err == nil {
		t.Fatal("resamples=1 accepted: its interval is the point estimate")
	}
	if _, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Resamples: 2, Seed: 1}); err != nil {
		t.Fatal(err)
	}
}

// F1 is 2TP/(2TP+FP+FN): defined (as 0) when the one labelled duplicate was
// missed, though precision has no denominator.
func TestDedupF1UsesItsOwnDenominator(t *testing.T) {
	r := dedupRates(0, 0, 1, 0)
	if !r.ok[2] || r.vals[2] != 0 {
		t.Fatalf("tp=0 fp=0 fn=1: f1 = %v (defined %v), want 0 (defined)", r.vals[2], r.ok[2])
	}
	if r.ok[0] {
		t.Fatal("precision with no predicted duplicate is undefined")
	}
	if r := dedupRates(0, 0, 0, 3); r.ok[2] {
		t.Fatal("f1 with 2tp+fp+fn = 0 must be undefined")
	}
	if r := dedupRates(3, 1, 1, 0); !r.ok[2] || r.vals[2] != 6.0/8.0 {
		t.Fatalf("tp=3 fp=1 fn=1: f1 = %v, want 0.75", r.vals[2])
	}
}

// Creating a label log makes its directory entry durable (SyncNew) under the
// lock; appending to one that exists syncs only the file.
func TestDedupLabelLogCreateSyncsDir(t *testing.T) {
	root := t.TempDir()
	log := synctest.Record(t, root)
	s, err := NewStore(filepath.Join(root, "labels"), filepath.Join(root, "text"))
	if err != nil {
		t.Fatal(err)
	}
	l1, l2 := dedupTestLabel(t, s, "1"), dedupTestLabel(t, s, "2")
	labelsDir := filepath.Join(root, "labels")
	syncedLabelsDir := func() int {
		n := 0
		for _, d := range log.Dirs() {
			if filepath.Base(d) == "labels" {
				n++
			}
		}
		return n
	}
	log.Reset()
	if err := s.AppendDedupLabel(l1); err != nil {
		t.Fatal(err)
	}
	if syncedLabelsDir() != 1 {
		t.Fatalf("new %s: directory syncs %v, want one of %s", DedupLabelsFile, log.Dirs(), labelsDir)
	}
	log.Reset()
	if err := s.AppendDedupLabel(l2); err != nil {
		t.Fatal(err)
	}
	if n := syncedLabelsDir(); n != 0 {
		t.Fatalf("append to an existing log synced the directory %d times", n)
	}
	log.Reset()
	if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
		t.Fatal(err)
	}
	if syncedLabelsDir() != 1 {
		t.Fatalf("new %s: directory syncs %v, want one", LabelsFile, log.Dirs())
	}
}

// Score reads only: OpenStore makes no directory, and a store with no label
// log scores empty.
func TestDedupOpenStoreCreatesNothing(t *testing.T) {
	base := t.TempDir()
	labels, text := filepath.Join(base, "labels"), filepath.Join(base, "text")
	s, err := OpenStore(labels, text)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ScoreDedupPairs(context.Background(), s, DedupScoreOptions{Seed: 1})
	if err != nil || rep.TotalLabels != 0 {
		t.Fatalf("empty score: %+v, %v", rep, err)
	}
	for _, d := range []string{labels, text} {
		if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was created (%v)", d, err)
		}
	}
	if _, err := OpenStore("", text); err == nil {
		t.Fatal("OpenStore accepted an empty label dir")
	}
}
