package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/daemon"
	"github.com/bharathvbcr/Vani/internal/filelock"
)

// The daemon holds the ledger's lock for its whole life, so while it runs a
// `vani run-once` is refused at once. A manual run then goes through the daemon
// instead: `vani run-request` writes the run's options to <state dir>/runs/
// request.json, and the daemon, which polls for it, runs it itself between its
// other ledger work (the scheduled run, the inbox poll), never beside it.
//
// The daemon announces itself in <state dir>/runs/daemon.json (pid and start
// time) once it holds the ledger, and removes it when it exits. run-request
// refuses when that file does not name this vani process. A pid can be reused
// after a crash; a request no daemon picks up is then
// stale after runRequestMaxAge, and the next daemon drops it.
//
// The daemon claims a request by renaming it to request.claimed.json under the
// ledger mutex, and removes that file once the run is over. While it exists,
// `vani status --json` reports the request as claimed, so a reader never sees
// a request vanish before its run has been recorded. A claimed request left by
// a daemon that died is removed at the next daemon's start and never re-run.
// The exception is a claim the daemon kept because link and rename could not
// put it back (errClaimKept): it leaves a marker (runKeptFile) naming that
// file and its digest, and the next daemon puts the claim back as the pending
// request, so it runs once, instead of deleting the only copy.

const (
	runRequestVersion = 1
	runRequestFile    = "request.json"
	runClaimedFile    = "request.claimed.json"
	// runKeptFile marks a claim the serving process could not put back and
	// kept on purpose (errClaimKept). It names the claim file and its digest.
	runKeptFile      = "request.claimed.kept.json"
	daemonRecordFile = "daemon.json"
	// maxRunRequest bounds a request file: the options are at most
	// maxRunBoards board refs.
	maxRunRequest = 128 << 10
	maxDaemonFile = 4 << 10
	maxKeptMarker = 4 << 10
	// runRequestMaxAge is how long a request waits for a daemon to pick it up.
	runRequestMaxAge = time.Hour
	// runRequestFutureSlack is how far ahead of the clock a request's time may
	// be (clock adjustments); further ahead it would never go stale.
	runRequestFutureSlack = 5 * time.Minute
)

// requestPollInterval is how often the daemon looks for a run request. A
// variable only so tests need not wait.
var requestPollInterval = 3 * time.Second

// requestWriteGate runs after a read has decided the request file will be
// replaced (missing, stale, or corrupt) and before that write is locked.
// Nil does nothing. Tests hold callers here so both pass the unlocked check.
var requestWriteGate func()

// runRequest is request.json: a manual run the daemon is asked to make.
type runRequest struct {
	V           int        `json:"v"`
	RequestedAt time.Time  `json:"requested_at"`
	Options     runOptions `json:"options"`
}

// daemonRecord is daemon.json: which process is the daemon.
type daemonRecord struct {
	V         int       `json:"v"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	// Exe is the daemon's own executable, as it knew it. A vani of another
	// build matches a live pid against it: the pid, the start time and this
	// path together name the daemon. Absent in a daemon.json an older vani wrote.
	Exe string `json:"exe,omitempty"`
	// Model is the decision model's state in this daemon (daemonmodel.go);
	// absent when the config names none or the daemon predates the field.
	Model *daemonModel `json:"model,omitempty"`
}

var (
	errRequestStale = errors.New("run request is stale")
	errNoDaemon     = errors.New("no running vani daemon")
	// errOtherBinaryDaemon marks a daemon that runs, of another vani binary. It
	// also wraps errNoDaemon (this binary cannot ask it), but run-once is no
	// remedy: a run made here would contend with that daemon for the ledger.
	errOtherBinaryDaemon = errors.New("the daemon is a different vani binary")
)

func runsPath(stateDir, name string) string { return filepath.Join(stateDir, runRecordDir, name) }

// errChangedWhileOpen is a file replaced between the inspection and the read.
var errChangedWhileOpen = errors.New("changed while it was opened")

// readBoundedFile reads a regular file of at most max bytes. A symlink, a
// directory or another special file is refused without being opened, and the
// file opened must be the one inspected. A missing file is os.ErrNotExist.
func readBoundedFile(path string, max int) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) {
		// The leaf was replaced between the inspection and this read. Callers
		// that expect a quiet file treat it as a failure; the live snapshot
		// retries, because its writer renames a new file into place often.
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), errChangedWhileOpen)
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", filepath.Base(path), max)
	}
	return raw, nil
}

// decodeStrict decodes exactly one JSON object with no unknown keys: a request
// a newer vani wrote must not run as a different, bigger run here.
func decodeStrict(raw []byte, v any) error { return decodeObject(raw, v, true) }

// decodeObject decodes exactly one JSON object; strict also refuses unknown keys.
func decodeObject(raw []byte, v any, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// readRunRequest reads a request file and checks it as of at. A request older
// than runRequestMaxAge is returned with errRequestStale; anything unreadable
// or invalid is another error. A missing file is os.ErrNotExist. The daemon and
// status both read through here, so they never disagree on what is pending.
func readRunRequest(path string, at time.Time) (runRequest, error) {
	raw, err := readBoundedFile(path, maxRunRequest)
	if err != nil {
		return runRequest{}, err
	}
	var r runRequest
	if err := decodeStrict(raw, &r); err != nil {
		return runRequest{}, fmt.Errorf("run request is corrupt: %w", err)
	}
	switch {
	case r.V != runRequestVersion:
		return runRequest{}, fmt.Errorf("run request version %d, want %d", r.V, runRequestVersion)
	case r.RequestedAt.IsZero():
		return runRequest{}, errors.New("run request has no time")
	case r.RequestedAt.After(at.Add(runRequestFutureSlack)):
		return runRequest{}, fmt.Errorf("run request is dated %s, in the future", r.RequestedAt.UTC().Format(time.RFC3339))
	case len(r.Options.Boards) > maxRunBoards:
		return runRequest{}, fmt.Errorf("run request names more than %d boards", maxRunBoards)
	case at.Sub(r.RequestedAt) > runRequestMaxAge:
		return r, fmt.Errorf("%w: asked for at %s, more than %s ago", errRequestStale, r.RequestedAt.UTC().Format(time.RFC3339), runRequestMaxAge)
	}
	return r, nil
}

// writeDaemonRecord announces this process as the daemon.
func writeDaemonRecord(stateDir string, pid int, at time.Time) error {
	return writeDaemonAnnouncement(stateDir, daemonRecord{V: runRequestVersion, PID: pid, StartedAt: at})
}

// writeDaemonAnnouncement writes rec as daemon.json.
func writeDaemonAnnouncement(stateDir string, rec daemonRecord) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(runsPath(stateDir, daemonRecordFile), raw)
}

// removeDaemonRecord removes daemon.json if it still names pid: a daemon
// started since (after this one lost the ledger) keeps its own.
func removeDaemonRecord(stateDir string, pid int) error {
	path := runsPath(stateDir, daemonRecordFile)
	d, err := readDaemonRecord(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil && d.PID != pid {
		return nil
	}
	return os.Remove(path)
}

// readDaemonRecord reads daemon.json. A missing file is os.ErrNotExist.
func readDaemonRecord(stateDir string) (daemonRecord, error) {
	raw, err := readBoundedFile(runsPath(stateDir, daemonRecordFile), maxDaemonFile)
	if err != nil {
		return daemonRecord{}, err
	}
	var d daemonRecord
	// Unlike a request, daemon.json runs nothing: a field a newer vani added
	// must not make its daemon read as corrupt (and so as not running).
	if err := decodeObject(raw, &d, false); err != nil {
		return daemonRecord{}, fmt.Errorf("daemon record is corrupt: %w", err)
	}
	if d.V != runRequestVersion || d.PID <= 0 || d.StartedAt.IsZero() {
		return daemonRecord{}, errors.New("daemon record is incomplete")
	}
	return d, nil
}

// liveDaemon returns the daemon record when its pid is this vani process, else
// an error wrapping errNoDaemon that says why none is known. Liveness uses the
// record's own started_at, not the file's mtime.
func liveDaemon(stateDir string) (daemonRecord, error) {
	d, err := readDaemonRecord(stateDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return daemonRecord{}, fmt.Errorf("%w: no daemon has announced itself in %s", errNoDaemon, runsPath(stateDir, daemonRecordFile))
	case err != nil:
		return daemonRecord{}, fmt.Errorf("%w: %w", errNoDaemon, err)
	}
	state, exe := classifyDaemon(d)
	switch state {
	case daemonThisBinary:
		return d, nil
	case daemonOtherBinary:
		return daemonRecord{}, fmt.Errorf("%w: pid %d is running a different vani binary (%s); ask from that one (%w)", errNoDaemon, d.PID, exe, errOtherBinaryDaemon)
	case daemonUnconfirmed:
		return daemonRecord{}, fmt.Errorf("%w: pid %d, recorded as the daemon, is running %s, which is neither this binary nor one daemon.json names", errNoDaemon, d.PID, exe)
	}
	return daemonRecord{}, fmt.Errorf("%w: the daemon recorded as pid %d is gone (it did not exit cleanly)", errNoDaemon, d.PID)
}

// keptMarker is the content of runKeptFile.
type keptMarker struct {
	V      int    `json:"v"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

func claimDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// writeKeptMarker records that claimed was kept on purpose. It reads the claim
// (bounded) for its digest, so a later, different claim of the same name is
// not mistaken for it.
func writeKeptMarker(stateDir string) error {
	claimed := runsPath(stateDir, runClaimedFile)
	raw, err := readBoundedFile(claimed, maxRunRequest)
	if err != nil {
		return fmt.Errorf("reading the kept claim: %w", err)
	}
	m, err := json.Marshal(keptMarker{V: runRequestVersion, File: runClaimedFile, SHA256: claimDigest(raw)})
	if err != nil {
		return err
	}
	return atomicfile.Write(runsPath(stateDir, runKeptFile), m)
}

// keptClaimMarked reports whether runKeptFile is a valid marker naming the
// claim file as it is now. A missing, symlinked, oversized, corrupt or
// mismatched marker is false, so the claim is cleared as a crash leftover.
func keptClaimMarked(stateDir string) bool {
	raw, err := readBoundedFile(runsPath(stateDir, runKeptFile), maxKeptMarker)
	if err != nil {
		return false
	}
	var m keptMarker
	if decodeObject(raw, &m, true) != nil || m.V != runRequestVersion || m.File != runClaimedFile || m.SHA256 == "" {
		return false
	}
	claim, err := readBoundedFile(runsPath(stateDir, runClaimedFile), maxRunRequest)
	return err == nil && claimDigest(claim) == m.SHA256
}

// removeKeptMarker drops the marker (a symlink is removed, never followed).
func (e *env) removeKeptMarker() {
	if err := os.Remove(runsPath(e.stateDir, runKeptFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(e.stderr, "vani: run request: removing the kept-claim marker: %v\n", err)
	}
}

// clearClaimedRequest removes a claimed request an earlier daemon left: its
// run never finished, and a run is never repeated without being asked again.
// A claim the earlier daemon kept on purpose (errClaimKept, marked by
// runKeptFile) is the only copy of a request its caller believes is queued, so
// it is put back as the pending request instead; it runs once unless it has
// expired by then (reportRestoredClaim says which).
func (e *env) clearClaimedRequest() {
	path := runsPath(e.stateDir, runClaimedFile)
	if _, err := os.Lstat(path); err != nil {
		e.removeKeptMarker() // the marker's file is gone: it is stale
		return
	}
	if keptClaimMarked(e.stateDir) {
		e.restoreKeptClaim(path)
		return
	}
	e.removeKeptMarker() // names a different file, or is unusable
	if err := os.Remove(path); err != nil {
		fmt.Fprintf(e.stderr, "vani: run request: removing the one an earlier daemon claimed: %v\n", err)
		return
	}
	fmt.Fprintln(e.stderr, "vani: run request: an earlier daemon claimed a manual run and did not finish it; it is not run again")
}

// restoreKeptClaim puts a kept claim back as the pending request. A newer
// pending request wins and the claim is dropped, as in requeueRequest. When it
// cannot be put back again the claim and its marker stay for the next daemon.
func (e *env) restoreKeptClaim(claimed string) {
	pending := runsPath(e.stateDir, runRequestFile)
	kind, err := putBackRequest(claimed, pending)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: run request: the claim an earlier daemon kept could not be put back, and stays kept: %v\n", err)
		return
	}
	if err := os.Remove(claimed); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(e.stderr, "vani: run request: removing the claim after putting it back: %v\n", err)
		return
	}
	e.removeKeptMarker()
	e.reportRestoredClaim(kind, pending)
}

// reportRestoredClaim says what becomes of a restored claim. Putting it back
// does not promise a run: the serve drops a request older than
// runRequestMaxAge (or one that is invalid) without running it.
func (e *env) reportRestoredClaim(kind putBackKind, pending string) {
	if kind == putBackNewerWins {
		fmt.Fprintln(e.stderr, "vani: run request: the claim an earlier daemon kept was dropped: a newer request is pending and runs instead")
		return
	}
	_, err := readRunRequest(pending, time.Now())
	switch {
	case err == nil:
		fmt.Fprintln(e.stderr, "vani: run request: the claim an earlier daemon kept was put back as the pending request; it runs once at the next poll")
	case errors.Is(err, errRequestStale):
		fmt.Fprintf(e.stderr, "vani: run request: the claim an earlier daemon kept was put back as the pending request, but it is older than %s, so the next poll drops it without running it\n", runRequestMaxAge)
	default:
		fmt.Fprintf(e.stderr, "vani: run request: the claim an earlier daemon kept was put back as the pending request, but it is not valid (%v), so the next poll drops it without running it\n", err)
	}
}

// pollRequestLoop serves run requests every requestPollInterval until ctx
// ends. It returns only a run error wrapping daemon.ErrFatal (the ledger is
// unusable, so the daemon must exit); every other failure is reported and the
// loop goes on.
func (e *env) pollRequestLoop(ctx context.Context, run func(context.Context, runOptions) error, mu *sync.Mutex) error {
	t := time.NewTicker(requestPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := e.serveRunRequest(ctx, run, mu); err != nil {
			if errors.Is(err, daemon.ErrFatal) {
				return err
			}
			if ctx.Err() == nil {
				fmt.Fprintf(e.stderr, "vani: run request: %v\n", err)
			}
		}
	}
}

// serveRunRequest runs the pending request, if any, holding mu for the claim
// and the run. A request that cannot be honoured (unreadable, stale, invalid)
// is removed and reported, and no run is made. One the daemon claimed but must
// restart before running is put back (requeueRequest). The error is the run's,
// or why the request was dropped; nil when there was none.
func (e *env) serveRunRequest(ctx context.Context, run func(context.Context, runOptions) error, mu *sync.Mutex) (err error) {
	path, claimed := runsPath(e.stateDir, runRequestFile), runsPath(e.stateDir, runClaimedFile)
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if ctx.Err() != nil {
		return nil // shutting down: the request waits for the next daemon
	}
	// A note from an earlier job on this env is not this request's restart.
	takeConfigRestart(e)
	// A newer vani may have written options this binary does not know (a
	// scope), which its strict decode would drop as corrupt. A replaced binary
	// restarts first, as a run's reload does, and the request stays unclaimed.
	// A missing binary is not a replacement: replaced returns false for a stat
	// error. It is the same restart, and the request stays unclaimed.
	if e.binary.replaced(e.stderr) {
		e.requestConfigRestart()
		fmt.Fprintln(e.stderr, "vani: run request: not run yet, the daemon is restarting onto the replaced binary; the request waits for the next daemon")
		return nil
	}
	if e.binaryMissing() {
		e.requestConfigRestart()
		fmt.Fprintln(e.stderr, "vani: run request: not run yet, the daemon's binary is missing; the request waits for the next daemon")
		return nil
	}
	// Claimed under the mutex: a request waiting behind the scheduled run
	// stays pending, as status shows it, until its own run starts.
	if err := atomicfile.Rename(path, claimed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("claiming it: %w", err)
	}
	defer func() {
		// Link and rename both failed. The claimed file is the only copy.
		if errors.Is(err, errClaimKept) {
			return
		}
		if rerr := os.Remove(claimed); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("removing the claimed request: %w", rerr))
		}
	}()
	at := now()
	// The binary can disappear between the pre-claim check and the claim.
	// Missing is still not "replaced", so look again before the run.
	if e.binaryMissing() {
		e.requestConfigRestart()
		fmt.Fprintln(e.stderr, "vani: run request: not run yet, the daemon's binary disappeared after the claim; the request waits for the next daemon")
		return e.requeueRequest(claimed, path)
	}
	req, err := readRunRequest(claimed, at)
	if err != nil {
		if requestStillValidDespiteUnknownFields(claimed, at) {
			e.requestConfigRestart()
			fmt.Fprintln(e.stderr, "vani: run request: not run yet, this binary does not know a field in the request; the request waits for the next daemon")
			return e.requeueRequest(claimed, path)
		}
		return fmt.Errorf("dropped, no run made: %w", err)
	}
	// The boards are checked against the watchlist the run itself reloads
	// (dailySteps), so a board removed since the request is a recorded,
	// failed run rather than a request that silently vanished.
	bounds := req.Options
	bounds.Boards = nil
	if err := checkRunOptions(bounds, nil); err != nil {
		return fmt.Errorf("dropped, no run made: %w", err)
	}
	fmt.Fprintf(e.stderr, "vani: run request: running the manual run asked for at %s\n", req.RequestedAt.UTC().Format(time.RFC3339))
	defer func() {
		if p := recover(); p != nil {
			writePanic(e.stderr, "vani: manual run panicked: ", p)
			err = fmt.Errorf("manual run panicked: %s", panicText(p))
		}
	}()
	err = run(ctx, req.Options)
	if errors.Is(err, daemon.ErrFatal) {
		return err
	}
	// A restart is not a run: dailyJob's reload found a replaced binary or a
	// pinned config change and stopped before the pipeline (returning nil when
	// it cancelled the daemon). The cause can only be this run's own reload,
	// because every other reloadConfig caller holds mu. A signal that cancelled
	// first leaves the cause as the signal, and dailyJob returns nil; the note
	// from noteConfigRestart is that restart. The request goes back for the
	// daemon that starts next, instead of vanishing with the claim.
	sawRestart := takeConfigRestart(e)
	if errors.Is(err, errConfigRestart) || errors.Is(context.Cause(ctx), errConfigRestart) || sawRestart {
		return e.requeueRequest(claimed, path)
	}
	return err
}

// linkRequest and renameRequest put a claimed request back. Tests replace
// them. Link keeps a newer pending file (os.ErrExist). Rename is the fallback
// when the volume cannot link.
var (
	linkRequest   = os.Link
	renameRequest = atomicfile.Rename
)

// errClaimKept means the only copy of a claim could not be put back, so the
// caller's deferred remove must leave the claimed file where it is.
var errClaimKept = errors.New("claimed request kept: putting it back failed")

// requeueRequest puts a claimed request back as the pending one; the caller's
// deferred remove then drops the claimed name. A request written while this one
// was claimed is the owner's latest ask and is kept, and the claimed one is
// dropped rather than run as well. The link fails rather than replace it.
func (e *env) requeueRequest(claimed, path string) error {
	how, err := putBackRequest(claimed, path)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: run request: not run, the daemon is restarting; the claimed request was kept because putting it back failed: %v\n", err)
		// The next daemon finds this marker and puts the claim back.
		if merr := writeKeptMarker(e.stateDir); merr != nil {
			fmt.Fprintf(e.stderr, "vani: run request: could not mark the kept claim, so the next daemon will clear it: %v\n", merr)
			return fmt.Errorf("%w: %w; marker: %v", errClaimKept, err, merr)
		}
		return fmt.Errorf("%w: %w", errClaimKept, err)
	}
	switch how {
	case putBackNewerWins:
		fmt.Fprintln(e.stderr, "vani: run request: not run, the daemon is restarting; a newer request waits for the next daemon")
	case putBackRenamed:
		fmt.Fprintln(e.stderr, "vani: run request: not run yet, the daemon is restarting; the request was moved back because linking it failed")
	default:
		fmt.Fprintln(e.stderr, "vani: run request: not run yet, the daemon is restarting; the request waits for the next daemon")
	}
	return nil
}

type putBackKind int

const (
	putBackLinked putBackKind = iota
	putBackRenamed
	putBackNewerWins
)

// putBackRequest puts claimed back as the pending request at path. Link keeps
// a newer pending file (it fails rather than replace it) and Rename is the
// fallback for a volume that cannot link; the claimed name is left for the
// caller to remove. The error is set only when the claim could not be put
// back at all.
func putBackRequest(claimed, path string) (putBackKind, error) {
	err := linkRequest(claimed, path)
	if err == nil {
		return putBackLinked, nil
	}
	if errors.Is(err, os.ErrExist) {
		return putBackNewerWins, nil
	}
	// A newer pending file wins even when Link failed for another reason.
	if _, statErr := os.Lstat(path); statErr == nil {
		return putBackNewerWins, nil
	}
	// Link failed and there is no newer file. Rename moves the only copy back.
	if rerr := renameRequest(claimed, path); rerr != nil {
		return 0, fmt.Errorf("link: %v; rename: %w", err, rerr)
	}
	return putBackRenamed, nil
}

// binaryMissing reports that the daemon's own binary is gone. A nil watch or
// an empty path means the check is off. Any other stat error, including a path
// that is not a regular file, is not missing.
func (e *env) binaryMissing() bool {
	if e == nil || e.binary == nil || e.binary.path == "" {
		return false
	}
	_, err := statExecutable(e.binary.path)
	return errors.Is(err, os.ErrNotExist)
}

// requestStillValidDespiteUnknownFields reports that strict decode failed only
// because of keys this binary does not know, and the fields it can read are
// inside the version, time, board-count and option bounds. A syntax error,
// trailing data, a bad version, a stale or future time, or too many boards is
// not still valid.
func requestStillValidDespiteUnknownFields(path string, at time.Time) bool {
	raw, err := readBoundedFile(path, maxRunRequest)
	if err != nil {
		return false
	}
	var strict runRequest
	if decodeStrict(raw, &strict) == nil {
		return false
	}
	var loose runRequest
	if decodeObject(raw, &loose, false) != nil {
		return false
	}
	if loose.V != runRequestVersion || loose.RequestedAt.IsZero() {
		return false
	}
	if loose.RequestedAt.After(at.Add(runRequestFutureSlack)) {
		return false
	}
	if len(loose.Options.Boards) > maxRunBoards {
		return false
	}
	if at.Sub(loose.RequestedAt) > runRequestMaxAge {
		return false
	}
	bounds := loose.Options
	bounds.Boards = nil
	return checkRunOptions(bounds, nil) == nil
}

// runRequestReply is `vani run-request --json`'s answer.
type runRequestReply struct {
	RequestedAt time.Time  `json:"requested_at"`
	Options     runOptions `json:"options"`
	DaemonPID   int        `json:"daemon_pid"`
}

// cmdRunRequest asks the running daemon for a manual run. It never opens the
// ledger: the daemon makes the run, with its own keys and its own lock.
func (e *env) cmdRunRequest(args []string) error {
	fs := e.newFlags("run-request")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout: {requested_at, options, daemon_pid}, or {error}")
	opts, boards := runOptionFlags(fs)
	if err := parse(fs, args); err != nil {
		return err
	}
	opts.Boards = *boards
	reply, err := e.requestRun(*opts)
	if err != nil && *asJSON && errors.As(err, new(usageError)) {
		// Under --json an option the watchlist cannot satisfy is a reply, not a
		// usage error: exit 2 means "this vani is too old" to the app.
		err = errors.New(err.Error())
	}
	return e.reply(*asJSON, reply, err, func() {
		fmt.Fprintf(e.stdout, "asked the daemon (pid %d) for a manual run; `vani status` shows it once it starts\n", reply.DaemonPID)
	})
}

func (e *env) requestRun(opts runOptions) (reply runRequestReply, err error) {
	cfg, err := e.loadConfig()
	if err != nil {
		return runRequestReply{}, err
	}
	if err = checkRunOptions(opts, cfg.Watchlist); err != nil {
		return runRequestReply{}, err
	}
	d, err := liveDaemon(e.stateDir)
	if err != nil {
		if errors.Is(err, errOtherBinaryDaemon) {
			return runRequestReply{}, err
		}
		return runRequestReply{}, fmt.Errorf("%w; with no daemon running, `vani run-once` makes the run itself", err)
	}
	at := now()
	path := runsPath(e.stateDir, runRequestFile)
	switch old, rerr := readRunRequest(path, at); {
	case rerr == nil:
		return runRequestReply{}, fmt.Errorf("a run request from %s is already waiting for the daemon", old.RequestedAt.UTC().Format(time.RFC3339))
	case errors.Is(rerr, os.ErrNotExist):
	default:
		// Stale or unreadable: replaced below (a rename replaces a symlink
		// itself, never its target), and the daemon would drop it anyway.
		fmt.Fprintf(e.stderr, "vani: replacing the waiting run request: %v\n", rerr)
	}
	if requestWriteGate != nil {
		requestWriteGate()
	}
	// Both callers can pass the read above. The lock and the re-read decide
	// which one writes; the other finds the winner already waiting.
	lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(lockCtx, path+".lock")
	if err != nil {
		return runRequestReply{}, err
	}
	defer func() {
		if rerr := lock.Release(); rerr != nil && err == nil {
			err = rerr
		}
	}()
	if old, rerr := readRunRequest(path, at); rerr == nil {
		return runRequestReply{}, fmt.Errorf("a run request from %s is already waiting for the daemon", old.RequestedAt.UTC().Format(time.RFC3339))
	}
	req := runRequest{V: runRequestVersion, RequestedAt: at, Options: opts}
	raw, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return runRequestReply{}, err
	}
	if len(raw) > maxRunRequest {
		return runRequestReply{}, fmt.Errorf("run request exceeds %d bytes", maxRunRequest)
	}
	if err = atomicfile.Write(path, raw); err != nil {
		return runRequestReply{}, err
	}
	return runRequestReply{RequestedAt: at, Options: opts, DaemonPID: d.PID}, nil
}
