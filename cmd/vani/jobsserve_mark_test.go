package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestJobsServeMarkAndNoteAnswersAsTheCommand verifies that jobs serve
// advertises mark and note (without adding them to Supersedes), answers them
// identically to the CLI commands, persists marks/notes to disk, and rejects
// bad inputs as values without ending the session.
func TestJobsServeMarkAndNoteAnswersAsTheCommand(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	fixed := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	oldNow := now
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	k0, k1 := seeds[0].key, seeds[0].key

	got, _ := jobsServeOnce(t, e,
		req("h", "hello"),
		req("m1", "mark", k0, "saved"),
		req("m2", "mark", k0, "applied"),
		req("m3", "mark", k0, "interview"),
		req("m4", "mark", k0, "unstage"),
		req("m5", "mark", k0, "hidden"),
		req("m6", "mark", k0, "clear"),
		req("n1", "note", k1, "strong team and mission"),
		req("n2", "note", k1, ""),
		req("nf", "mark", "gh:nope:0", "saved"),
		req("bad", "mark", k0, "not-a-mark"),
		`{"id":"in","op":"note","params":{"args":["`+k0+`","hi"],"input":"x"}}`,
	)

	var h serveHello
	if !got["h"].OK || json.Unmarshal(got["h"].Result, &h) != nil {
		t.Fatalf("hello: %+v", got["h"])
	}
	if h.Protocol != jobsServeProtocol {
		t.Errorf("protocol = %d, want %d", h.Protocol, jobsServeProtocol)
	}
	for _, op := range []string{"mark", "note"} {
		if !slices.Contains(h.Ops, op) {
			t.Errorf("hello.Ops %v missing %q", h.Ops, op)
		}
		if h.OpLimits[op].DeadlineMS != serveDeadline.Milliseconds() {
			t.Errorf("hello.OpLimits[%q] = %+v", op, h.OpLimits[op])
		}
		if slices.Contains(h.Supersedes, op) {
			t.Errorf("hello.Supersedes %v must not include write op %q", h.Supersedes, op)
		}
	}

	checkJob := func(id string, wantMark marks.Mark, wantStage marks.Stage, wantNote string) {
		t.Helper()
		r := got[id]
		if !r.OK {
			t.Fatalf("%s failed: %+v", id, r.Error)
		}
		var j jobview.Job
		if err := json.Unmarshal(r.Result, &j); err != nil {
			t.Fatalf("%s decode: %v (%s)", id, err, r.Result)
		}
		if j.Mark != wantMark || j.Stage != wantStage || j.Note != wantNote {
			t.Errorf("%s: got mark=%q stage=%q note=%q, want mark=%q stage=%q note=%q",
				id, j.Mark, j.Stage, j.Note, wantMark, wantStage, wantNote)
		}
	}
	checkJob("m1", marks.Saved, marks.StageNone, "")
	checkJob("m2", marks.Applied, marks.StageNone, "")
	checkJob("m3", marks.Applied, marks.StageInterview, "")
	checkJob("m4", marks.Applied, marks.StageNone, "")
	checkJob("m5", marks.Hidden, marks.StageNone, "")
	checkJob("m6", marks.None, marks.StageNone, "")
	checkJob("n1", marks.None, marks.StageNone, "strong team and mission")
	checkJob("n2", marks.None, marks.StageNone, "")

	// Exact reply parity against one-shot CLI on the same state and clock.
	serveMark, _ := jobsServeOnce(t, e, req("ms", "mark", k0, "saved"))
	cliMark := cliReply(t, e, (*env).jobsMark, k0, "saved")
	if string(serveMark["ms"].Result) != cliMark {
		t.Errorf("mark reply differs from CLI: %s", firstDiff(string(serveMark["ms"].Result), cliMark))
	}
	serveNote, _ := jobsServeOnce(t, e, req("ns", "note", k0, "check equity"))
	cliNote := cliReply(t, e, (*env).jobsNote, k0, "check equity")
	if string(serveNote["ns"].Result) != cliNote {
		t.Errorf("note reply differs from CLI: %s", firstDiff(string(serveNote["ns"].Result), cliNote))
	}

	if r := got["nf"]; r.OK || r.Error == nil || r.Error.Code != serveErrCommand || len(r.Error.Reply) == 0 {
		t.Errorf("unknown key: %+v", r)
	}
	if r := got["bad"]; r.OK || r.Error == nil || r.Error.Code != serveErrBadRequest {
		t.Errorf("bad mark value: %+v", r.Error)
	}
	if r := got["in"]; r.OK || r.Error == nil || r.Error.Code != serveErrBadRequest {
		t.Errorf("params.input on note: %+v", r)
	}
}

// TestJobsServeMarkAndNoteReuseResidentAndAdvance verifies that mark and note
// inside jobs serve reuse e.resident.rd and advance only newly appended bytes
// when a new posting arrives in events.jsonl.
func TestJobsServeMarkAndNoteReuseResidentAndAdvance(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)

	// Warm mark on an existing key: resident has already folded the ledger.
	resp := s.runOp("m0", serveOps["mark"], []string{seeds[0].key, "saved"})
	if !resp.OK {
		t.Fatalf("m0: %+v", resp.Error)
	}
	if info := res.rd.Info(); info.Folded != 0 || info.Refolds != 0 {
		t.Fatalf("warm mark folded=%d refolds=%d, want 0/0", info.Folded, info.Refolds)
	}

	// Append one new posting while serve is live.
	ledgerDir := filepath.Join(e.stateDir, "ledger")
	f, err := ledger.Open(ledgerDir)
	if err != nil {
		t.Fatal(err)
	}
	newKey := posting.Key("gh:freshco:999")
	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	if err := f.Append(context.Background(), ledger.Event{
		V:      1,
		At:     at,
		Key:    newKey,
		Status: posting.Triaged,
		Reason: "new",
		Posting: &posting.Posting{
			Key:         newKey,
			ATS:         posting.ATS("gh"),
			Company:     "FreshCo",
			Title:       "Staff Go Engineer",
			URL:         "https://boards.greenhouse.io/freshco/jobs/999",
			Description: "Build distributed systems in Go.",
			SeenAt:      at,
		},
		Annotations: map[string]string{"triage.role_fit": "strong_fit"},
	}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	resp = s.runOp("mnew", serveOps["mark"], []string{string(newKey), "saved"})
	if !resp.OK {
		t.Fatalf("mark new posting: %+v", resp.Error)
	}
	if info := res.rd.Info(); info.Folded <= 0 || info.Refolds != 0 {
		t.Fatalf("incremental advance after append: folded=%d refolds=%d, want >0 / 0", info.Folded, info.Refolds)
	}
	resp = s.runOp("nnew", serveOps["note"], []string{string(newKey), "saw just now"})
	if !resp.OK {
		t.Fatalf("note new posting: %+v", resp.Error)
	}
	if info := res.rd.Info(); info.Folded != 0 || info.Refolds != 0 {
		t.Fatalf("second op after advance: folded=%d refolds=%d, want 0/0", info.Folded, info.Refolds)
	}
	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if got := m[newKey]; got.Mark != marks.Saved || got.Note != "saw just now" {
		t.Fatalf("persisted mark for %s = %+v, want saved + note", newKey, got)
	}
}

// TestJobsServeMarkAndNotePastDeadlineWritesNothing verifies that a mark or
// note still computing at serve's deadline is answered E_TIMEOUT and writes
// nothing to marks (env.commit guard).
func TestJobsServeMarkAndNotePastDeadlineWritesNothing(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	gate := make(chan struct{})
	jobsWriteBeforeCommit = func() { <-gate }
	t.Cleanup(func() { jobsWriteBeforeCommit = nil })

	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	pr, pw := io.Pipe()
	out := newLineReader(t)
	s := newJobsServer(e, res, out.w)
	s.deadline = 80 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- s.serve(pr) }()

	fmt.Fprintln(pw, req("late-mark", "mark", seeds[0].key, "saved"))
	fmt.Fprintln(pw, req("late-note", "note", seeds[1].key, "must not persist"))
	got := map[string]serveResponse{}
	for range 2 {
		r := out.next(t)
		got[r.ID] = r
	}
	for _, id := range []string{"late-mark", "late-note"} {
		if r := got[id]; r.OK || r.Error == nil || r.Error.Code != serveErrTimeout {
			t.Fatalf("%s: got %+v, want E_TIMEOUT", id, r)
		}
	}
	close(gate)
	waitIdle(t, s)

	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if m[posting.Key(seeds[0].key)].Mark != marks.None {
		t.Fatalf("timed-out mark wrote to disk: %+v", m[posting.Key(seeds[0].key)])
	}
	if m[posting.Key(seeds[1].key)].Note != "" {
		t.Fatalf("timed-out note wrote to disk: %+v", m[posting.Key(seeds[1].key)])
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestJobsServeConcurrentMarkAndNote verifies that concurrent mark and note
// requests never supersede each other and all persist cleanly under -race.
func TestJobsServeConcurrentMarkAndNote(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)

	type work struct {
		op   string
		args []string
	}
	jobs := []work{
		{"mark", []string{seeds[0].key, "saved"}},
		{"note", []string{seeds[0].key, "note 0"}},
		{"mark", []string{seeds[1].key, "applied"}},
		{"note", []string{seeds[2].key, "note 2"}},
	}
	var wg sync.WaitGroup
	errs := make(chan string, len(jobs))
	for i, w := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call := &serveCall{id: fmt.Sprint(i), done: make(chan struct{})}
			r := s.runRequest(call.id, serveOps[w.op], serveArgs{Args: w.args}, call.commit)
			if !r.OK {
				errs <- fmt.Sprintf("%s %v: %+v", w.op, w.args, r.Error)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}

	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if m[posting.Key(seeds[0].key)].Mark != marks.Saved || m[posting.Key(seeds[0].key)].Note != "note 0" {
		t.Errorf("seeds[0]: %+v", m[posting.Key(seeds[0].key)])
	}
	if m[posting.Key(seeds[1].key)].Mark != marks.Applied {
		t.Errorf("seeds[1]: %+v", m[posting.Key(seeds[1].key)])
	}
	if m[posting.Key(seeds[2].key)].Note != "note 2" {
		t.Errorf("seeds[2]: %+v", m[posting.Key(seeds[2].key)])
	}
}

// TestOneShotScopedCallersReuseCheckpointReadOnly verifies that all five
// formerly-bypassing callers (statusLedgerRead / zeroBoardsOf, jobsWrite,
// resumeJobFor, coverPosting, and auditorCandidates) load readmodel/ledger.ckpt
// and that the four read-only callers never create or modify it.
func TestOneShotScopedCallersReuseCheckpointReadOnly(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	ledgerDir := filepath.Join(e.stateDir, "ledger")
	wantCkpt := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")

	// Before any checkpoint exists, the four read-only callers must not create one.
	if _, err := statusLedgerRead(ledgerDir); err != nil {
		t.Fatalf("statusLedgerRead without ckpt: %v", err)
	}
	if _, rerr := e.resumeJobFor(seeds[0].key, true); rerr != nil {
		t.Fatalf("resumeJobFor without ckpt: %v", rerr)
	}
	if _, err := e.coverPosting(seeds[0].key); err != nil {
		t.Fatalf("coverPosting without ckpt: %v", err)
	}
	if _, _, _, err := e.auditorCandidates([]posting.Key{posting.Key(seeds[0].key)}); err != nil {
		t.Fatalf("auditorCandidates without ckpt: %v", err)
	}
	if _, err := os.Stat(wantCkpt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only callers created a checkpoint: %v", err)
	}

	// Build and save readmodel/ledger.ckpt.
	rd, err := ledger.OpenReader(ledgerDir, readOnlyLedgerOptions(e.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := rd.SaveCheckpoint(); err != nil {
		rd.Close()
		t.Fatal(err)
	}
	rd.Close()
	ckptBytes, err := os.ReadFile(wantCkpt)
	if err != nil {
		t.Fatal(err)
	}

	// Spy on readLedgerScopedWithOptions to assert every read-only caller passes
	// readmodel/ledger.ckpt with SaveAfter == 0, and verify OpenReader loads it.
	var seen []ledger.ReaderOptions
	oldRead := readLedgerScopedWithOptions
	readLedgerScopedWithOptions = func(dir string, opts ledger.ReaderOptions, scope func(ledger.Snapshot) func(ledger.Record) bool) (ledger.Snapshot, error) {
		seen = append(seen, opts)
		r, err := ledger.OpenReader(dir, opts)
		if err != nil {
			return ledger.Snapshot{}, err
		}
		info := r.Info()
		r.Close()
		if info.Checkpoint != "loaded" || info.Folded != 0 {
			t.Errorf("caller with opts %+v did not load checkpoint: info=%+v", opts, info)
		}
		return oldRead(dir, opts, scope)
	}
	t.Cleanup(func() { readLedgerScopedWithOptions = oldRead })

	// 1. statusLedgerRead & zeroBoardsOf
	if snap, err := statusLedgerRead(ledgerDir); err != nil || len(snap.Records) == 0 {
		t.Fatalf("statusLedgerRead: %d records, err=%v", len(snap.Records), err)
	}
	if _, _, note := e.zeroBoardsOf([]zeroBoard{{ATS: "gh", Token: "nobody"}}, nil); note != "" {
		t.Fatalf("zeroBoardsOf: %s", note)
	}
	// 2. resumeJobFor
	if job, rerr := e.resumeJobFor(seeds[0].key, true); rerr != nil || job.req.Description == "" {
		t.Fatalf("resumeJobFor: %+v, err=%v", job, rerr)
	}
	// 3. coverPosting
	if p, err := e.coverPosting(seeds[0].key); err != nil || p.Description == "" {
		t.Fatalf("coverPosting: %+v, err=%v", p, err)
	}
	// 4. auditorCandidates
	if cands, _, _, err := e.auditorCandidates([]posting.Key{posting.Key(seeds[0].key)}); err != nil || len(cands) != 1 || cands[0].Posting.Description == "" {
		t.Fatalf("auditorCandidates: %d cands, err=%v", len(cands), err)
	}

	if len(seen) != 5 {
		t.Fatalf("observed %d scoped reads, want 5 (status, zeroBoards, resume, cover, auditor)", len(seen))
	}
	for i, o := range seen {
		if o.Checkpoint != wantCkpt || o.SaveAfter != 0 {
			t.Errorf("caller %d passed opts=%+v, want Checkpoint=%q SaveAfter=0", i, o, wantCkpt)
		}
	}
	afterBytes, err := os.ReadFile(wantCkpt)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(ckptBytes) {
		t.Fatalf("read-only callers modified readmodel/ledger.ckpt")
	}

	// 5. One-shot jobsWrite (e.resident == nil) uses e.jobsReaderOptions() which
	// points at readmodel/ledger.ckpt.
	if opts := e.jobsReaderOptions(); opts.Checkpoint != wantCkpt {
		t.Fatalf("jobsReaderOptions().Checkpoint = %q, want %q", opts.Checkpoint, wantCkpt)
	}
	var out jobview.Job
	if err := e.jobsWrite(seeds[0].key, &out, func(dir string, k posting.Key) (marks.Entry, error) {
		return marks.SetMark(dir, k, marks.Saved, now())
	}); err != nil {
		t.Fatalf("one-shot jobsWrite: %v", err)
	}
	if out.Mark != marks.Saved {
		t.Fatalf("one-shot jobsWrite mark = %q, want saved", out.Mark)
	}
}

// BenchmarkInteractiveActions compares one-shot uncheckpointed refold,
// one-shot checkpointed read/mark, and resident jobs serve mark/note latency
// on a fixed synthetic ledger.
func BenchmarkInteractiveActions(b *testing.B) {
	state := b.TempDir()
	ledgerDir := filepath.Join(state, "ledger")
	f, err := ledger.Open(ledgerDir)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	pad := make([]byte, 1500)
	for i := range pad {
		pad[i] = 'a' + byte(i%26)
	}
	desc := "Senior Go backend engineer building distributed systems. " + string(pad)
	const nPostings = 2000
	for i := range nPostings {
		k := posting.Key(fmt.Sprintf("gh:co%02d:%d", i%25, i))
		at := t0.Add(time.Duration(i) * time.Minute)
		if err := f.Append(ctx, ledger.Event{
			V:      1,
			At:     at,
			Key:    k,
			Status: posting.Triaged,
			Reason: "new",
			Posting: &posting.Posting{
				Key:         k,
				ATS:         posting.ATS("gh"),
				Company:     fmt.Sprintf("Company %02d", i%25),
				Title:       fmt.Sprintf("Software Engineer %d", i),
				URL:         fmt.Sprintf("https://boards.greenhouse.io/co%02d/jobs/%d", i%25, i),
				Description: desc,
				SeenAt:      at,
			},
			Annotations: map[string]string{"triage.role_fit": "strong_fit"},
		}); err != nil {
			f.Close()
			b.Fatal(err)
		}
	}
	f.Close()

	e := &env{stateDir: state, stdout: io.Discard, stderr: io.Discard}
	rd, err := ledger.OpenReader(ledgerDir, readOnlyLedgerOptions(state))
	if err != nil {
		b.Fatal(err)
	}
	if err := rd.SaveCheckpoint(); err != nil {
		rd.Close()
		b.Fatal(err)
	}
	rd.Close()

	target := "gh:co00:0"
	scope := rowScope(func(ledger.Snapshot) (posting.Key, bool) { return posting.Key(target), true })

	b.Run("oneshot_uncheckpointed_refold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScoped(ledgerDir, scope); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("oneshot_checkpointed_read", func(b *testing.B) {
		opts := readOnlyLedgerOptions(state)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScopedWithOptions(ledgerDir, opts, scope); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("oneshot_checkpointed_mark", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := e.jobsMark([]string{"--json", target, "saved"}); err != nil {
				b.Fatal(err)
			}
		}
	})

	res, err := e.openJobsResident()
	if err != nil {
		b.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)

	b.Run("resident_serve_mark", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			call := &serveCall{id: "m", done: make(chan struct{})}
			resp := s.runRequest(call.id, serveOps["mark"], serveArgs{Args: []string{target, "saved"}}, call.commit)
			if !resp.OK {
				b.Fatalf("mark: %+v", resp.Error)
			}
		}
	})

	b.Run("resident_serve_note", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			call := &serveCall{id: "n", done: make(chan struct{})}
			resp := s.runRequest(call.id, serveOps["note"], serveArgs{Args: []string{target, "follow up next week"}}, call.commit)
			if !resp.OK {
				b.Fatalf("note: %+v", resp.Error)
			}
		}
	})
}
