package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/exportlog"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func exportReq(id, input string, args ...string) string {
	p := serveArgs{Args: args}
	if input != "" {
		p.Input = &input
	}
	b, _ := json.Marshal(serveRequest{ID: id, Op: "export", Params: serveJSON(p)})
	return string(b)
}

// An export through serve is the command's: a dry run replies the command's
// bytes, the keys come from params.input (never from stdin), the workbook
// holds the command's rows, and an export of jobs exported before is refused
// with the command's own reply.
func TestJobsServeExportAnswersAsTheCommand(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{Titles: []string{"intern"}})
	dir := t.TempDir()
	keys := seeds[0].key + "\n" + seeds[5].key + "\n" + seeds[10].key + "\ngh:gone:9\n"
	// The command's stdin holds other keys: serve must not read them.
	withKeys(t, seeds[15].key+"\n")

	top := filepath.Join(dir, "top.xlsx")
	dryTop := []string{"--dry-run", "--top", "4", "--out", top}
	dryKeys := []string{"--dry-run", "--keys-stdin", "--out", filepath.Join(dir, "keys.xlsx")}
	viaServe, viaKeys := filepath.Join(dir, "serve.xlsx"), filepath.Join(dir, "serve-keys.xlsx")
	// The command's dry runs, before anything is exported.
	wantTop := cliReply(t, e, (*env).jobsExport, dryTop...)
	withKeys(t, keys)
	wantKeys := cliReply(t, e, (*env).jobsExport, dryKeys...)
	withKeys(t, seeds[15].key+"\n")
	if wantTop == "" || wantKeys == "" {
		t.Fatalf("the command's dry runs replied nothing: %q %q", wantTop, wantKeys)
	}
	got, _ := jobsServeOnce(t, e,
		req("h", "hello"),
		exportReq("dry", "", dryTop...),
		exportReq("drykeys", keys, dryKeys...),
		exportReq("top", "", "--top", "4", "--out", viaServe),
		exportReq("keys", keys, "--keys-stdin", "--out", viaKeys, "--already-exported", "include"),
		exportReq("again", "", "--top", "4", "--out", filepath.Join(dir, "again.xlsx")),
		exportReq("nokeys", "", "--keys-stdin", "--out", filepath.Join(dir, "nokeys.xlsx")),
		`{"id":"in","op":"list","params":{"args":["--view","new"],"input":"x"}}`,
	)

	var h serveHello
	if !got["h"].OK || json.Unmarshal(got["h"].Result, &h) != nil || !strings.Contains(strings.Join(h.Ops, ","), "export") ||
		h.OpLimits["export"].DeadlineMS != serveDeadline.Milliseconds() {
		t.Errorf("hello does not offer export: %s", got["h"].Result)
	}
	if r := got["dry"]; !r.OK || string(r.Result) != wantTop {
		t.Errorf("dry run: serve %s %+v, command %s", r.Result, r.Error, wantTop)
	}
	if r := got["drykeys"]; !r.OK || string(r.Result) != wantKeys {
		t.Errorf("dry run of keys: serve %s %+v, command %s", r.Result, r.Error, wantKeys)
	}
	var kr jobsExportJSON
	if r := got["keys"]; !r.OK || json.Unmarshal(r.Result, &kr) != nil || kr.Total != 4 || kr.Rows != 2 ||
		fmt.Sprint(kr.Missing) != fmt.Sprint([]posting.Key{posting.Key(seeds[10].key), "gh:gone:9"}) { // seeds[10] is an excluded intern
		t.Fatalf("keys: %s %+v", got["keys"].Result, got["keys"].Error)
	}
	if !got["top"].OK {
		t.Fatalf("top: %+v", got["top"].Error)
	}
	// The command writes the same rows (include: serve's export is recorded now).
	for _, c := range []struct {
		serve, keys string
		args        []string
	}{
		{viaServe, "", []string{"--top", "4"}},
		{viaKeys, keys, []string{"--keys-stdin"}},
	} {
		withKeys(t, c.keys)
		cmd := filepath.Join(dir, "cmd-"+filepath.Base(c.serve))
		cliReply(t, e, (*env).jobsExport, append(c.args, "--out", cmd, "--already-exported", "include")...)
		a, b := exportRows(t, c.serve), exportRows(t, cmd)
		if len(a) < 2 || fmt.Sprint(a) != fmt.Sprint(b) {
			t.Errorf("%v: serve's workbook %v, the command's %v", c.args, a, b)
		}
	}
	// Exported before and no --already-exported: refused as the command refuses, nothing written.
	if r := got["again"]; r.OK || r.Error == nil || r.Error.Code != serveErrCommand || !strings.Contains(string(r.Error.Reply), `"code":"already_exported"`) {
		t.Errorf("again: %+v", r.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "again.xlsx")); !os.IsNotExist(err) {
		t.Errorf("a refused export wrote its workbook: %v", err)
	}
	if r := got["nokeys"]; r.OK || r.Error == nil || r.Error.Code != serveErrBadRequest || !strings.Contains(r.Error.Message, "read no keys") {
		t.Errorf("--keys-stdin with no params.input read something: %+v %s", r.Error, r.Result)
	}
	if r := got["in"]; r.OK || r.Error == nil || r.Error.Code != serveErrBadRequest {
		t.Errorf("params.input on list: %+v", r.Error)
	}
}

// An export still computing at serve's deadline is answered E_TIMEOUT and then
// writes neither its workbook nor the export record.
func TestJobsServeExportPastItsDeadlineWritesNothing(t *testing.T) {
	e, _ := factsFixture(t, config.Exclude{})
	gate := make(chan struct{})
	jobsExportList = func(snap ledger.Snapshot, m map[posting.Key]marks.Entry, o *jobview.Opts, rk jobview.Ranker, info jobview.InsightInfo, kw, limit int) jobview.List {
		<-gate
		return jobview.BuildList(snap, m, o, rk, info, kw, limit)
	}
	t.Cleanup(func() { jobsExportList = nil })
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	pr, pw := io.Pipe()
	out := newLineReader(t)
	s := newJobsServer(e, res, out.w)
	s.deadline = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- s.serve(pr) }()

	path := filepath.Join(t.TempDir(), "late.xlsx")
	fmt.Fprintln(pw, exportReq("late", "", "--top", "3", "--out", path))
	if r := out.next(t); r.ID != "late" || r.Error == nil || r.Error.Code != serveErrTimeout {
		t.Fatalf("late: %+v", r)
	}
	close(gate)
	waitIdle(t, s)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an export answered timed out wrote its workbook: %v", err)
	}
	if rec, err := exportlog.Read(exportlog.Path(e.stateDir)); err != nil || len(rec.Jobs) != 0 {
		t.Fatalf("an export answered timed out recorded jobs: %d, %v", len(rec.Jobs), err)
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// waitIdle waits until s computes nothing, at most 10 s.
func waitIdle(t *testing.T, s *jobsServer) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		s.mu.Lock()
		n := s.running
		s.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d requests still running", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A call whose command committed to writing is answered by the command only:
// not by the deadline, not by a newer request. One already answered cannot
// commit.
func TestServeCallCommit(t *testing.T) {
	e := &env{stderr: io.Discard}
	out := newLineReader(t)
	s := newJobsServer(e, nil, out.w)
	timeout := func(id string) serveResponse {
		return serveResponse{ID: id, Error: &serveError{Code: serveErrTimeout}}
	}

	c := &serveCall{id: "w", done: make(chan struct{})}
	s.pending.Add(1)
	if !c.commit() {
		t.Fatal("a fresh call did not commit")
	}
	s.answerUncommitted(c, timeout("w"))
	select {
	case <-c.done:
		t.Fatal("the deadline answered a committed call")
	default:
	}
	s.answer(c, serveResponse{ID: "w", OK: true, Result: json.RawMessage(`{}`)})
	if r := out.next(t); r.ID != "w" || !r.OK {
		t.Fatalf("committed: %+v", r)
	}

	late := &serveCall{id: "t", done: make(chan struct{})}
	s.pending.Add(1)
	s.answerUncommitted(late, timeout("t"))
	if r := out.next(t); r.ID != "t" || r.Error == nil || r.Error.Code != serveErrTimeout {
		t.Fatalf("timed out: %+v", r)
	}
	if late.commit() {
		t.Fatal("a call answered timed out committed")
	}
	s.answer(late, serveResponse{ID: "t", OK: true}) // dropped: answered once
	s.pending.Wait()
}

// Exports computing at once each write their workbook, and the record holds
// every one of them (the record's lock serialises them). Run with -race.
func TestJobsServeConcurrentExports(t *testing.T) {
	e, seeds := factsFixture(t, config.Exclude{})
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	dir := t.TempDir()
	picks := [][]string{{seeds[0].key, seeds[5].key}, {seeds[10].key}, {seeds[15].key, seeds[20].key}}
	replies := make([]jobsExportJSON, len(picks))
	var wg sync.WaitGroup
	errs := make(chan string, len(picks))
	for i, keys := range picks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := serveArgs{Args: []string{"--keys-stdin", "--out", filepath.Join(dir, fmt.Sprintf("%d.xlsx", i))}}
			in := strings.Join(keys, "\n")
			p.Input = &in
			call := &serveCall{id: fmt.Sprint(i), done: make(chan struct{})}
			r := s.runRequest(call.id, serveOps["export"], p, call.commit)
			if !r.OK || json.Unmarshal(r.Result, &replies[i]) != nil {
				errs <- fmt.Sprintf("%d: %+v %s", i, r.Error, r.Result)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	rec, err := exportlog.Read(exportlog.Path(e.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	for i, keys := range picks {
		if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("%d.xlsx", i))); err != nil {
			t.Errorf("export %d: %v", i, err)
		}
		missing := map[posting.Key]bool{}
		for _, k := range replies[i].Missing {
			missing[k] = true
		}
		if replies[i].Rows == 0 || replies[i].Rows+len(missing) != len(keys) {
			t.Errorf("export %d: %+v", i, replies[i])
		}
		for _, k := range keys {
			if got := rec.Exported(posting.Key(k)); got == missing[posting.Key(k)] {
				t.Errorf("export %d: %s recorded %v, but missing from the selection %v", i, k, got, missing[posting.Key(k)])
			}
		}
	}
}

// The longest export the app may send, maxJobsLimit keys of marks.MaxKeyBytes
// each, fits one request line.
func TestServeMaxLineHoldsAnExportsKeys(t *testing.T) {
	key := "gh:" + strings.Repeat("k", marks.MaxKeyBytes-3)
	keys := strings.Repeat(key+"\n", maxJobsLimit)
	line := exportReq("4294967295", keys, "--keys-stdin", "--out", "/"+strings.Repeat("d", maxOutPathBytes-6)+".xlsx",
		"--already-exported", "include", "--view", "new", "--sort", "default")
	if len(line)+1 > serveMaxLine {
		t.Fatalf("a %d-key export is a %d-byte line, over serveMaxLine (%d)", maxJobsLimit, len(line)+1, serveMaxLine)
	}
}
