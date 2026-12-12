package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

// Advancing jobsResident past jobsCheckpointAfter via read() or refreshView()
// must not invoke SaveCheckpoint inline on the request path.
func TestResidentAdvanceDefersCheckpoint(t *testing.T) {
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })

	e, l := findFixture(t)
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")

	// Start with an existing checkpoint so startup loads it cleanly.
	runJSON(t, e, e.jobsShow, "gh:acme:1")
	past := jobsT0.Add(-48 * time.Hour)
	if err := os.Chtimes(ck, past, past); err != nil {
		t.Fatalf("seed checkpoint: %v", err)
	}
	before, err := os.Stat(ck)
	if err != nil {
		t.Fatal(err)
	}

	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	res.mu.Lock()
	res.ckptIdle = time.Hour // keep idle timer from firing during the test
	res.mu.Unlock()
	t.Cleanup(func() { res.Close() })

	// 1. Append past jobsCheckpointAfter and trigger read().
	add1 := findCase{key: "gh:acme:def1", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/def1", desc: "Deferred checkpoint read test."}
	if err := l.Append(context.Background(), findFixtureEvent(add1, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.read(); err != nil {
		t.Fatal(err)
	}
	if saved := res.rd.Info().Saved; saved != "" {
		t.Fatalf("res.read() saved checkpoint inline: ReaderInfo.Saved = %q, want empty", saved)
	}
	st, err := os.Stat(ck)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(before.ModTime()) || st.Size() != before.Size() {
		t.Fatalf("res.read() rewrote checkpoint inline: %v %d -> %v %d", before.ModTime(), before.Size(), st.ModTime(), st.Size())
	}

	// 2. Append again and trigger refreshView() via find --fresh.
	add2 := findCase{key: "gh:acme:def2", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/def2", desc: "Deferred checkpoint refreshView test."}
	if err := l.Append(context.Background(), findFixtureEvent(add2, jobsT0)); err != nil {
		t.Fatal(err)
	}
	s := newJobsServer(e, res, io.Discard)
	if resp := s.runOp("f", serveOps["find"], []string{"--url", add2.url, "--fresh"}); !resp.OK {
		t.Fatalf("find --fresh: %+v", resp.Error)
	}
	if saved := res.rd.Info().Saved; saved != "" {
		t.Fatalf("refreshView() saved checkpoint inline: ReaderInfo.Saved = %q, want empty", saved)
	}
	st, err = os.Stat(ck)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(before.ModTime()) || st.Size() != before.Size() {
		t.Fatalf("refreshView() rewrote checkpoint inline: %v %d -> %v %d", before.ModTime(), before.Size(), st.ModTime(), st.Size())
	}
}

// Once the resident has folded at least jobsCheckpointAfter bytes and sits idle
// for ckptIdle, a deferred checkpoint is written in the background and can be
// loaded by a fresh Reader.
func TestResidentDeferredCheckpointOnIdle(t *testing.T) {
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })

	e, l := findFixture(t)
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")

	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	res.mu.Lock()
	res.ckptIdle = 40 * time.Millisecond
	res.mu.Unlock()

	add := findCase{key: "gh:acme:idle1", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/idle1", desc: "Deferred checkpoint idle test."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.read(); err != nil {
		t.Fatal(err)
	}
	if saved := res.rd.Info().Saved; saved != "" {
		t.Fatalf("read() saved checkpoint inline: %q", saved)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		res.mu.Lock()
		saves := res.ckptSaves
		res.mu.Unlock()
		if saves >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deferred checkpoint did not run after idle window elapsed")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := res.rd.Info().Saved; got != "saved" {
		t.Fatalf("ReaderInfo.Saved = %q, want %q", got, "saved")
	}
	if _, err := os.Stat(ck); err != nil {
		t.Fatalf("checkpoint file not written: %v", err)
	}

	// Verify a fresh Reader loads the deferred checkpoint cleanly.
	fresh, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), e.jobsReaderOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if info := fresh.Info(); info.Checkpoint != "loaded" || info.Folded != 0 {
		t.Fatalf("fresh Reader did not load deferred checkpoint cleanly: %+v", info)
	}
}

// When the resident has folded at least jobsCheckpointAfter bytes and Close()
// is called before the idle window elapses, Close() flushes the checkpoint
// before closing the Reader.
func TestResidentDeferredCheckpointOnClose(t *testing.T) {
	e, l := findFixture(t)
	// Lower the threshold only after the fixture: its mark goes through the
	// one-shot reader, which saves a checkpoint at the lowered threshold.
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")

	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	res.mu.Lock()
	res.ckptIdle = time.Hour // never fires during test
	res.mu.Unlock()

	add := findCase{key: "gh:acme:close1", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/close1", desc: "Deferred checkpoint close test."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.read(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ck); !os.IsNotExist(err) {
		t.Fatalf("checkpoint existed before Close(): %v", err)
	}

	if err := res.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if got := res.rd.Info().Saved; got != "saved" {
		t.Fatalf("ReaderInfo.Saved after Close() = %q, want %q", got, "saved")
	}
	if _, err := os.Stat(ck); err != nil {
		t.Fatalf("checkpoint file not written on Close(): %v", err)
	}

	fresh, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), e.jobsReaderOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if info := fresh.Info(); info.Checkpoint != "loaded" || info.Folded != 0 {
		t.Fatalf("fresh Reader did not load Close() checkpoint cleanly: %+v", info)
	}
}

// Stale-while-revalidate find calls pick r.finds under the short state lock
// (jobsResident.mu) without blocking while another goroutine holds advanceMu
// inside Advance. Reverting the mu/advanceMu split causes this test to fail.
func TestResidentFindDoesNotBlockOnAdvance(t *testing.T) {
	e, l := findFixture(t)
	s, res, _ := keptFindServer(t, e)
	const unmatched = "https://nothing.example/nonblocking"
	// Build the initial find view.
	askServed(t, s, e, unmatched, false)

	add := findCase{key: "gh:acme:adv1", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/adv1", desc: "Blocked advance test."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once, freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	defer free()
	res.advanceHook = func() {
		once.Do(func() { close(entered) })
		<-release
	}

	readDone := make(chan error, 1)
	go func() {
		_, _, err := res.read()
		readDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("res.read() did not enter advanceHook")
	}

	// While res.read() is blocked inside advance() holding advanceMu,
	// a stale-while-revalidate find must acquire r.mu, pick r.finds, and return promptly.
	findDone := make(chan serveResponse, 1)
	go func() {
		findDone <- s.runOp("f", serveOps["find"], []string{"--url", unmatched})
	}()

	select {
	case resp := <-findDone:
		if !resp.OK {
			t.Fatalf("find during active Advance failed: %+v", resp.Error)
		}
	case <-time.After(2 * time.Second):
		free()
		<-readDone
		t.Fatal("stale-while-revalidate find blocked on active Advance (jobsResident.mu held across Advance)")
	}

	free()
	if err := <-readDone; err != nil {
		t.Fatalf("res.read(): %v", err)
	}
}

// When env.noCheckpoint is set, jobsResident neither schedules nor writes a
// deferred checkpoint on idle or Close().
func TestResidentNoCheckpointSkipsDeferredSave(t *testing.T) {
	e, l := findFixture(t)
	// Lower the threshold only after the fixture: its mark goes through the
	// one-shot reader, which saves a checkpoint at the lowered threshold.
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })
	e.noCheckpoint = true
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")

	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	res.mu.Lock()
	res.ckptIdle = 20 * time.Millisecond
	res.mu.Unlock()

	add := findCase{key: "gh:acme:nockpt", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/nockpt", desc: "No checkpoint test."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.read(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if err := res.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ck); !os.IsNotExist(err) {
		t.Fatalf("noCheckpoint resident created a checkpoint file: %v", err)
	}
}

// One-shot CLI commands keep jobsReaderOptions().SaveAfter == jobsCheckpointAfter
// and continue to save checkpoints synchronously.
func TestOneShotStillSavesCheckpointSynchronously(t *testing.T) {
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })

	e, _ := findFixture(t)
	if opts := e.jobsReaderOptions(); opts.SaveAfter != jobsCheckpointAfter {
		t.Fatalf("jobsReaderOptions().SaveAfter = %d, want %d", opts.SaveAfter, jobsCheckpointAfter)
	}
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")
	runJSON(t, e, e.jobsShow, "gh:acme:1")
	if _, err := os.Stat(ck); err != nil {
		t.Fatalf("one-shot jobsShow did not save checkpoint synchronously: %v", err)
	}
}
