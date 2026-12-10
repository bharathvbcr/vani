package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func dedupTestJD(prefix string) string {
	var parts []string
	for i := range 80 {
		parts = append(parts, prefix+string(rune('a'+(i%26)))+string(rune('0'+(i%10))))
	}
	return strings.Join(parts, " ")
}

func appendDedupPosting(t *testing.T, l *ledger.File, k posting.Key, co, title, loc, desc string, at time.Time, st posting.Status) {
	t.Helper()
	p := posting.Posting{
		Key:         k,
		ATS:         k.ATS(),
		Company:     co,
		Title:       title,
		Location:    loc,
		Description: desc,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     k,
		Status:  st,
		Posting: &p,
		Reason:  "seed",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestJobsDedupDryRunApplyAndMirrors(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	cfgBefore, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd1 := dedupTestJD("robotics")
	jd2 := dedupTestJD("autonomy")
	jd3 := dedupTestJD("systems")

	ledDir := filepath.Join(stateDir, "ledger")
	l, err := ledger.Open(ledDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dual-token mirror pair: ab:shield and ab:shieldai (2 shared, 1 extra on shield).
	ab1, _ := posting.AshbyKey("shield", "1")
	ab2, _ := posting.AshbyKey("shield", "2")
	ab3, _ := posting.AshbyKey("shield", "3")
	abm1, _ := posting.AshbyKey("shieldai", "101")
	abm2, _ := posting.AshbyKey("shieldai", "102")
	appendDedupPosting(t, l, ab1, "Shield AI", "Robotics Engineer", "San Diego, CA", jd1, t0, posting.Digested)
	appendDedupPosting(t, l, ab2, "Shield AI", "Autonomy Engineer", "San Diego, CA", jd2, t0.Add(time.Minute), posting.Digested)
	appendDedupPosting(t, l, ab3, "Shield AI", "Flight Engineer", "San Diego, CA", jd3, t0.Add(2*time.Minute), posting.Digested)
	appendDedupPosting(t, l, abm1, "Shield AI", "Robotics Engineer", "San Diego, CA", jd1, t1, posting.Digested)
	appendDedupPosting(t, l, abm2, "Shield AI", "Autonomy Engineer", "San Diego, CA", jd2, t1.Add(time.Minute), posting.Digested)

	// 2. Same-board reposts: one foldable, one marked (kept), one worked-on via eval label (kept).
	gh1, _ := posting.GreenhouseKey("acme", "9a")
	gh2, _ := posting.GreenhouseKey("acme", "9b")
	ghMarked, _ := posting.GreenhouseKey("acme", "9c")
	ghLabeled, _ := posting.GreenhouseKey("acme", "9d")
	appendDedupPosting(t, l, gh1, "Acme", "Backend Engineer", "Austin, TX", jd1, t0, posting.Digested)
	appendDedupPosting(t, l, gh2, "Acme", "Backend Engineer", "Austin, TX", jd1, t1, posting.Digested)
	appendDedupPosting(t, l, ghMarked, "Acme", "Backend Engineer", "Austin, TX", jd1, t1.Add(time.Minute), posting.Digested)
	appendDedupPosting(t, l, ghLabeled, "Acme", "Backend Engineer", "Austin, TX", jd1, t1.Add(2*time.Minute), posting.Digested)

	// 3. Waiting pair: earlier non-digested (Live) employer posting + later Digested employer posting.
	ghLive, _ := posting.GreenhouseKey("beta", "1")
	ghWait, _ := posting.GreenhouseKey("beta", "2")
	appendDedupPosting(t, l, ghLive, "Beta", "Platform Engineer", "Remote", jd3, t0, posting.Live)
	appendDedupPosting(t, l, ghWait, "Beta", "Platform Engineer", "Remote", jd3, t1, posting.Digested)

	// Mark ghMarked and label ghLabeled so both are protected.
	if _, err := marks.SetMark(marks.Dir(stateDir), ghMarked, marks.Saved, t1); err != nil {
		t.Fatal(err)
	}
	labelsDir := filepath.Join(stateDir, "eval", "labels")
	if err := os.MkdirAll(labelsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(labelsDir, eval.LabelsFile),
		[]byte(`{"key":"`+string(ghLabeled)+`","verdict":"yes","at":"2026-11-01T12:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default dry-run works even while the ledger lock is still held!
	outText, _ := mustCode(t, 0, "jobs", "dedup")
	for _, want := range []string{
		"digested employer dedup (dry-run): 3 foldable, 2 kept, 1 waiting",
		"ab:shield <-> ab:shieldai",
		"shared 2",
		"vani watchlist remove --ats ab --token shieldai",
	} {
		if !strings.Contains(outText, want) {
			t.Errorf("dry-run text missing %q:\n%s", want, outText)
		}
	}

	// Dry-run --json reports structured counts and mirror pair.
	outJSON, _ := mustCode(t, 0, "jobs", "dedup", "--json")
	var dryReply jobsDedupReply
	decodeOne(t, outJSON, &dryReply)
	if !dryReply.DryRun || dryReply.Foldable != 3 || dryReply.Folded != 0 || dryReply.Kept != 2 || dryReply.Waiting != 1 || dryReply.Written != 0 {
		t.Fatalf("dry-run json = %+v", dryReply)
	}
	if len(dryReply.Mirrors) != 1 ||
		dryReply.Mirrors[0].Keep != (pipeline.BoardRef{ATS: posting.Ashby, Token: "shield"}) ||
		dryReply.Mirrors[0].Drop != (pipeline.BoardRef{ATS: posting.Ashby, Token: "shieldai"}) ||
		dryReply.Mirrors[0].Shared != 2 ||
		dryReply.Mirrors[0].RemoveCommand != "vani watchlist remove --ats ab --token shieldai" {
		t.Fatalf("dry-run mirrors = %+v", dryReply.Mirrors)
	}

	// Release lock before --apply.
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify dry-run wrote zero events.
	snapBefore, err := ledger.ReadSnapshot(ledDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range snapBefore.Records {
		if r.Status == posting.Duplicate {
			t.Fatalf("dry-run modified ledger: %s is Duplicate", r.Key)
		}
	}

	// Apply folds the 3 foldable duplicates.
	applyJSON, _ := mustCode(t, 0, "jobs", "dedup", "--apply", "--json")
	var applyReply jobsDedupReply
	decodeOne(t, applyJSON, &applyReply)
	if applyReply.DryRun || applyReply.Foldable != 3 || applyReply.Folded != 3 || applyReply.Kept != 2 || applyReply.Waiting != 1 || applyReply.Written != 3 {
		t.Fatalf("apply json = %+v", applyReply)
	}
	if len(applyReply.Mirrors) != 1 || applyReply.Mirrors[0].RemoveCommand != "vani watchlist remove --ats ab --token shieldai" {
		t.Fatalf("apply mirrors = %+v", applyReply.Mirrors)
	}

	// Verify ledger state after apply.
	snapAfter, err := ledger.ReadSnapshot(ledDir)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snapAfter.Records {
		byKey[r.Key] = r
	}
	for _, tc := range []struct {
		k, surv posting.Key
	}{
		{abm1, ab1},
		{abm2, ab2},
		{gh2, gh1},
	} {
		r := byKey[tc.k]
		if r.Status != posting.Duplicate ||
			r.Annotations[pipeline.DuplicateOfKey] != string(tc.surv) ||
			r.Annotations[pipeline.AnnDupMethod] != pipeline.DupMethodShingle ||
			r.Annotations[pipeline.DuplicateFromKey] != string(posting.Digested) {
			t.Fatalf("folded %s = status:%s ann:%v", tc.k, r.Status, r.Annotations)
		}
	}
	for _, kept := range []posting.Key{ghMarked, ghLabeled, ghWait} {
		if byKey[kept].Status != posting.Digested {
			t.Fatalf("expected %s to stay Digested, got %s", kept, byKey[kept].Status)
		}
	}

	// Immediate rerun writes zero events.
	rerunJSON, _ := mustCode(t, 0, "jobs", "dedup", "--apply", "--json")
	var rerunReply jobsDedupReply
	decodeOne(t, rerunJSON, &rerunReply)
	if rerunReply.Written != 0 || rerunReply.Folded != 0 || rerunReply.Foldable != 0 {
		t.Fatalf("rerun json = %+v", rerunReply)
	}

	// config.json was never modified.
	cfgAfter, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfgAfter) != string(cfgBefore) {
		t.Fatalf("config.json was modified by jobs dedup")
	}
}

func TestJobsDedupUnreadableOwnerWorkFailsClosed(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := dedupTestJD("kernel")

	ledDir := filepath.Join(stateDir, "ledger")
	l, err := ledger.Open(ledDir)
	if err != nil {
		t.Fatal(err)
	}
	k1, _ := posting.GreenhouseKey("acme", "1")
	k2, _ := posting.GreenhouseKey("acme", "2")
	appendDedupPosting(t, l, k1, "Acme", "Kernel Engineer", "Remote", jd, t0, posting.Digested)
	appendDedupPosting(t, l, k2, "Acme", "Kernel Engineer", "Remote", jd, t1, posting.Digested)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Corrupt marks.jsonl with a line that has no readable posting key.
	marksDir := marks.Dir(stateDir)
	if err := os.MkdirAll(marksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marksDir, "marks.jsonl"), []byte("not-valid-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// --apply in text mode must fail closed, write 0 events, and name "marks".
	_, stderr := mustCode(t, 1, "jobs", "dedup", "--apply")
	if !strings.Contains(stderr, "marks") {
		t.Fatalf("expected unreadable store name 'marks' in stderr, got: %s", stderr)
	}

	// --apply in --json mode must fail closed, write 0 events, and include "marks".
	outJSON, _ := mustCode(t, 1, "jobs", "dedup", "--apply", "--json")
	var rep jobsDedupReply
	decodeOne(t, outJSON, &rep)
	if rep.Written != 0 || rep.Folded != 0 || !strings.Contains(rep.Error, "marks") || len(rep.WorkedOnUnread) == 0 {
		t.Fatalf("apply json on unreadable marks = %+v", rep)
	}

	// Verify ledger still has both postings Digested (zero events written).
	snap, err := ledger.ReadSnapshot(ledDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range snap.Records {
		if r.Status != posting.Digested {
			t.Fatalf("posting %s status changed to %s despite unreadable marks", r.Key, r.Status)
		}
	}
}

func TestJobsDedupFlagValidationAndMissingLedger(t *testing.T) {
	setup(t)
	mustCode(t, 2, "jobs", "dedup", "--apply", "--dry-run")

	// Missing ledger in dry-run succeeds with 0 counts.
	outJSON, _ := mustCode(t, 0, "jobs", "dedup", "--json")
	var rep jobsDedupReply
	decodeOne(t, outJSON, &rep)
	if !rep.DryRun || rep.Records != 0 || rep.Subjects != 0 || rep.Written != 0 || len(rep.Mirrors) != 0 {
		t.Fatalf("missing ledger dry-run = %+v", rep)
	}
}
