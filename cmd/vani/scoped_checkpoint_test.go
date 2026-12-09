package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type observedScopedRead struct {
	opts ledger.ReaderOptions
	info ledger.ReaderInfo
}

// observeScopedReads wraps readLedgerScopedWithOptions so a test can verify
// the exact ReaderOptions passed and the ReaderInfo (checkpoint reuse and
// folded byte count) for each scoped ledger read.
func observeScopedReads(t *testing.T) *[]observedScopedRead {
	t.Helper()
	var reads []observedScopedRead
	old := readLedgerScopedWithOptions
	readLedgerScopedWithOptions = func(dir string, opts ledger.ReaderOptions, scope func(ledger.Snapshot) func(ledger.Record) bool) (ledger.Snapshot, error) {
		r, err := ledger.OpenReader(dir, opts)
		if err != nil {
			return ledger.Snapshot{}, err
		}
		defer r.Close()
		reads = append(reads, observedScopedRead{opts: opts, info: r.Info()})
		snap := r.Snapshot()
		if scope != nil {
			if keep := scope(snap); keep != nil {
				if err := r.Hydrate(snap.Records, keep); err != nil {
					return ledger.Snapshot{}, err
				}
			}
		}
		return snap, nil
	}
	t.Cleanup(func() { readLedgerScopedWithOptions = old })
	return &reads
}

// seedCheckpointFixture creates a state dir with a ledger containing baseN
// postings, saves a warm readmodel/ledger.ckpt, then appends tailN postings.
// It returns the env, checkpoint path, tail key, total events.jsonl size, and
// exact tail byte count appended after the checkpoint.
func seedCheckpointFixture(t *testing.T, baseN, tailN int) (e *env, ckpt string, tailKey posting.Key, totalBytes, tailBytes int64) {
	t.Helper()
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	state := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.Save(cfgPath, config.Default()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "ledger")
	l, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	appendPostings := func(start, count int) posting.Key {
		var last posting.Key
		for i := start; i < start+count; i++ {
			k := posting.Key(fmt.Sprintf("gh:acme:%04d", i))
			p := posting.Posting{
				Key:         k,
				ATS:         posting.Greenhouse,
				Company:     "Acme",
				Title:       fmt.Sprintf("Engineer %d", i),
				URL:         fmt.Sprintf("https://boards.greenhouse.io/acme/jobs/%d", i),
				Location:    "Remote - US",
				Description: strings.Repeat(fmt.Sprintf("Go systems role %d. ", i), 64),
			}
			if err := l.Append(context.Background(), ledger.Event{
				V: 1, At: jobsT0.Add(time.Duration(i) * time.Minute), Key: k, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
			last = k
		}
		return last
	}
	appendPostings(1, baseN)
	evPath := filepath.Join(dir, "events.jsonl")
	baseStat, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	ckpt = filepath.Join(state, "readmodel", "ledger.ckpt")
	r, err := ledger.OpenReader(dir, ledger.ReaderOptions{Checkpoint: ckpt, SaveAfter: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ckpt); err != nil {
		t.Fatalf("failed to seed checkpoint: %v", err)
	}
	past := jobsT0.Add(-24 * time.Hour)
	if err := os.Chtimes(ckpt, past, past); err != nil {
		t.Fatal(err)
	}

	tailKey = appendPostings(baseN+1, tailN)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	endStat, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	totalBytes = endStat.Size()
	tailBytes = totalBytes - baseStat.Size()
	if tailBytes <= 0 || tailBytes >= totalBytes {
		t.Fatalf("unexpected sizes: base=%d total=%d tail=%d", baseStat.Size(), totalBytes, tailBytes)
	}
	e = &env{stateDir: state, configPath: cfgPath, stdout: io.Discard, stderr: io.Discard}
	return e, ckpt, tailKey, totalBytes, tailBytes
}

// All five previously uncheckpointed scoped CLI readers load a warm
// readmodel/ledger.ckpt and fold only newly appended tail bytes.
func TestScopedReadersReuseWarmCheckpointAndFoldTailOnly(t *testing.T) {
	e, ckpt, tailKey, totalBytes, tailBytes := seedCheckpointFixture(t, 25, 2)
	reads := observeScopedReads(t)

	assertLastRead := func(name string, wantSaveAfter int64) {
		t.Helper()
		if len(*reads) == 0 {
			t.Fatalf("%s: no scoped read observed", name)
		}
		got := (*reads)[len(*reads)-1]
		if got.opts.Checkpoint != ckpt {
			t.Errorf("%s: checkpoint = %q, want %q", name, got.opts.Checkpoint, ckpt)
		}
		if got.opts.SaveAfter != wantSaveAfter {
			t.Errorf("%s: SaveAfter = %d, want %d", name, got.opts.SaveAfter, wantSaveAfter)
		}
		if got.info.Checkpoint != "loaded" {
			t.Errorf("%s: info.Checkpoint = %q, want %q", name, got.info.Checkpoint, "loaded")
		}
		if got.info.Folded != tailBytes {
			t.Errorf("%s: info.Folded = %d, want tailBytes %d (totalBytes=%d)", name, got.info.Folded, tailBytes, totalBytes)
		}
	}

	// 1. statusLedgerRead (used by status --json and zeroBoardsOf)
	snap, err := statusLedgerRead(filepath.Join(e.stateDir, "ledger"))
	if err != nil {
		t.Fatalf("statusLedgerRead: %v", err)
	}
	if len(snap.Records) != 27 {
		t.Fatalf("statusLedgerRead: got %d records, want 27", len(snap.Records))
	}
	assertLastRead("statusLedgerRead", 0)

	// 1b. zeroBoardsOf (without pre-folded ledger)
	zeroOut, zeroN, zeroNote := e.zeroBoardsOf([]zeroBoard{{ATS: string(posting.Greenhouse), Token: "acme"}}, nil)
	if zeroNote != "" || zeroN != 0 || len(zeroOut) != 0 {
		t.Fatalf("zeroBoardsOf: out=%+v n=%d note=%q", zeroOut, zeroN, zeroNote)
	}
	assertLastRead("zeroBoardsOf", 0)

	// 2. resumeJobFor (jobs resume)
	rj, rerr := e.resumeJobFor(string(tailKey), true)
	if rerr != nil {
		t.Fatalf("resumeJobFor: %v", rerr)
	}
	if rj.key != tailKey || strings.TrimSpace(rj.req.Description) == "" {
		t.Fatalf("resumeJobFor: unexpected result %+v", rj)
	}
	assertLastRead("resumeJobFor", 0)

	// 3. coverPosting (jobs cover)
	cp, err := e.coverPosting(string(tailKey))
	if err != nil {
		t.Fatalf("coverPosting: %v", err)
	}
	if cp.Key != tailKey || strings.TrimSpace(cp.Description) == "" {
		t.Fatalf("coverPosting: unexpected result %+v", cp)
	}
	assertLastRead("coverPosting", 0)

	// 4. auditorCandidates (auditor calibrate)
	cands, notInLedger, noText, err := e.auditorCandidates([]posting.Key{tailKey})
	if err != nil {
		t.Fatalf("auditorCandidates: %v", err)
	}
	if len(cands) != 1 || notInLedger != 0 || noText != 0 || cands[0].Posting.Key != tailKey {
		t.Fatalf("auditorCandidates: cands=%d notInLedger=%d noText=%d", len(cands), notInLedger, noText)
	}
	assertLastRead("auditorCandidates", 0)

	// 5. jobsWrite (jobs mark & jobs note)
	var marked jobview.Job
	if err := json.Unmarshal(runJSON(t, e, e.jobsMark, string(tailKey), "saved"), &marked); err != nil {
		t.Fatalf("jobsMark: %v", err)
	}
	if marked.Key != tailKey || marked.Mark != "saved" {
		t.Fatalf("jobsMark: got %+v", marked)
	}
	assertLastRead("jobsMark", jobsCheckpointAfter)

	var noted jobview.Job
	if err := json.Unmarshal(runJSON(t, e, e.jobsNote, string(tailKey), "great role"), &noted); err != nil {
		t.Fatalf("jobsNote: %v", err)
	}
	if noted.Key != tailKey || noted.Note != "great role" {
		t.Fatalf("jobsNote: got %+v", noted)
	}
	assertLastRead("jobsNote", jobsCheckpointAfter)
}

// Read-only commands (status, zeroBoardsOf, jobs resume, jobs cover, auditor
// candidates) never create or modify readmodel/ledger.ckpt even when
// jobsCheckpointAfter is lowered to 1 byte. Conversely, jobs mark and jobs note
// save the checkpoint when folded bytes reach jobsCheckpointAfter and
// e.noCheckpoint is false, and skip saving when e.noCheckpoint is true.
func TestScopedReadersCheckpointWritePolicy(t *testing.T) {
	oldAfter := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = oldAfter })

	// Part A: With a warm checkpoint and appended tail, read-only callers do
	// not modify the checkpoint file.
	e, ckpt, tailKey, _, _ := seedCheckpointFixture(t, 12, 2)
	before, err := os.Stat(ckpt)
	if err != nil {
		t.Fatal(err)
	}
	assertUnchanged := func(name string) {
		t.Helper()
		after, err := os.Stat(ckpt)
		if err != nil {
			t.Fatalf("%s: stat ckpt: %v", name, err)
		}
		if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
			t.Fatalf("%s modified checkpoint: %v %d -> %v %d", name, before.ModTime(), before.Size(), after.ModTime(), after.Size())
		}
	}

	if _, err := statusLedgerRead(filepath.Join(e.stateDir, "ledger")); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("statusLedgerRead")

	e.zeroBoardsOf([]zeroBoard{{ATS: string(posting.Greenhouse), Token: "acme"}}, nil)
	assertUnchanged("zeroBoardsOf")

	if _, rerr := e.resumeJobFor(string(tailKey), true); rerr != nil {
		t.Fatal(rerr)
	}
	assertUnchanged("resumeJobFor")

	if _, err := e.coverPosting(string(tailKey)); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("coverPosting")

	if _, _, _, err := e.auditorCandidates([]posting.Key{tailKey}); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("auditorCandidates")

	// With noCheckpoint = true, jobs mark and jobs note also leave ckpt untouched.
	e.noCheckpoint = true
	runJSON(t, e, e.jobsMark, string(tailKey), "saved")
	assertUnchanged("jobsMark(noCheckpoint)")
	runJSON(t, e, e.jobsNote, string(tailKey), "note")
	assertUnchanged("jobsNote(noCheckpoint)")

	// With noCheckpoint = false, jobs mark saves the checkpoint (since folded >= 1).
	e.noCheckpoint = false
	runJSON(t, e, e.jobsMark, string(tailKey), "applied")
	afterMark, err := os.Stat(ckpt)
	if err != nil {
		t.Fatal(err)
	}
	if afterMark.ModTime().Equal(before.ModTime()) {
		t.Fatalf("jobsMark did not update checkpoint when folded >= jobsCheckpointAfter")
	}

	// Part B: When no checkpoint exists at all, read-only callers never create one,
	// while jobs note creates one when noCheckpoint is false.
	if err := os.Remove(ckpt); err != nil {
		t.Fatal(err)
	}
	assertAbsent := func(name string) {
		t.Helper()
		if _, err := os.Stat(ckpt); !os.IsNotExist(err) {
			t.Fatalf("%s created checkpoint when none existed: %v", name, err)
		}
	}

	if _, err := statusLedgerRead(filepath.Join(e.stateDir, "ledger")); err != nil {
		t.Fatal(err)
	}
	assertAbsent("statusLedgerRead(cold)")

	e.zeroBoardsOf([]zeroBoard{{ATS: string(posting.Greenhouse), Token: "acme"}}, nil)
	assertAbsent("zeroBoardsOf(cold)")

	if _, rerr := e.resumeJobFor(string(tailKey), true); rerr != nil {
		t.Fatal(rerr)
	}
	assertAbsent("resumeJobFor(cold)")

	if _, err := e.coverPosting(string(tailKey)); err != nil {
		t.Fatal(err)
	}
	assertAbsent("coverPosting(cold)")

	if _, _, _, err := e.auditorCandidates([]posting.Key{tailKey}); err != nil {
		t.Fatal(err)
	}
	assertAbsent("auditorCandidates(cold)")

	// jobs note creates the checkpoint when noCheckpoint is false.
	runJSON(t, e, e.jobsNote, string(tailKey), "created ckpt")
	if _, err := os.Stat(ckpt); err != nil {
		t.Fatalf("jobsNote did not create checkpoint: %v", err)
	}
}

// When readmodel/ledger.ckpt is missing or corrupted, every scoped reader falls
// back safely to a full fold and returns identical results.
func TestScopedReadersFallbackOnCorruptCheckpoint(t *testing.T) {
	e, ckpt, tailKey, _, _ := seedCheckpointFixture(t, 10, 2)
	if err := os.WriteFile(ckpt, []byte("corrupt-checkpoint-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	snap, err := statusLedgerRead(filepath.Join(e.stateDir, "ledger"))
	if err != nil || len(snap.Records) != 12 {
		t.Fatalf("statusLedgerRead fallback: len=%d err=%v", len(snap.Records), err)
	}
	if rj, rerr := e.resumeJobFor(string(tailKey), true); rerr != nil || rj.key != tailKey {
		t.Fatalf("resumeJobFor fallback: rj=%+v err=%v", rj, rerr)
	}
	if cp, err := e.coverPosting(string(tailKey)); err != nil || cp.Key != tailKey {
		t.Fatalf("coverPosting fallback: cp=%+v err=%v", cp, err)
	}
	if cands, _, _, err := e.auditorCandidates([]posting.Key{tailKey}); err != nil || len(cands) != 1 {
		t.Fatalf("auditorCandidates fallback: len=%d err=%v", len(cands), err)
	}
	var marked jobview.Job
	if err := json.Unmarshal(runJSON(t, e, e.jobsMark, string(tailKey), "saved"), &marked); err != nil || marked.Key != tailKey {
		t.Fatalf("jobsMark fallback: marked=%+v err=%v", marked, err)
	}
}
