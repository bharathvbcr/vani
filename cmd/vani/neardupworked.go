package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/worktransfer"
)

// workedOn says which postings the owner has done something with, for the
// near-duplicate stage's digested job-board postings
// (pipeline.NearDupOptions.WorkedOn): a posting already shown that the owner
// worked on is never demoted. It reads the stores under the state directory
// that record the owner's own work by posting key:
//
//   - marks: any entry, a mark, a note or an application stage;
//   - eval labels (eval/labels): a would_apply or triage label the owner gave,
//     the audit's answers included;
//   - manual triage readings (retriage): a re-triage reading of the posting;
//   - resumes: a resume built for the posting (any version);
//   - cover letters: a letter built for the posting.
//
// It is asked about a copy and the survivor it would fold onto. A mark, a
// label, a resume or a letter on the copy protects it whatever the survivor.
// A re-triage reading on the copy protects it unless the survivor has its own
// reading or a mark: then the job's reading, or the owner's decision, already
// lives on the survivor and folding loses nothing. The survivor's side is
// read only from a store its own reader read whole (marks.Read,
// manualtriage.Read): a store read by key protects its copies as before, and
// releases none.
//
// Marks, labels and manual triage are read once; resumes and letters are
// probed per key, and the answers kept. The stage asks only about a would-be
// duplicate, so a run probes at most once per digested job-board posting it
// would fold.
//
// It fails closed only where the owner's work on some posting could really be
// hidden. A line of marks, labels or manual triage that its store does not
// read (malformed, or another schema version) but that names a readable
// posting key protects that key and is counted (tolerated); a store whose own
// reader refuses it is read by key (keyOnly), every line's key protecting its
// posting. A line whose key cannot be read, a file over its bound, or a store
// that cannot be opened protects every posting; a probe that fails protects
// its posting. Either way note says the check could not run, so it never
// reads as a pass. The note names the store, never its error: a store's error
// can quote a posting key or a line of the file, and a stage summary carries
// no posting key.
type workedOn struct {
	keys       map[posting.Key]bool     // marks and labels: protect the copy whatever the survivor
	marksKeys  map[posting.Key]bool     // keys present in marks
	labelsKeys map[posting.Key]bool     // keys present in default <stateDir>/eval/labels
	extLabels  map[posting.Key][]string // keys present in configured external eval_labels_dirs
	triage     map[posting.Key]bool     // current re-triage readings: protect the copy unless the survivor has its own
	// survMarks and survTriage are the marks and current readings read whole, which
	// release a copy whose only work is a reading.
	survMarks, survTriage map[posting.Key]bool
	marksKeyOnly          bool
	triageKeyOnly         bool
	resumes               *resumestore.Store
	letters               string // the letters directory

	unread []string    // stores that could not be read: every posting is protected
	stores []storeRead // what each line store gave

	mu            sync.Mutex
	probed        map[posting.Key]probeResult
	probeFails    map[string]int // store -> postings it could not be asked about
	transferFails map[string]int // store -> postings whose transfer failed
}

type probeResult struct {
	resume bool
	letter bool
	ok     bool
}

// storeRead is what reading one line store gave: Keys protected, Tolerated
// lines that did not read but named a key, KeyOnly when the store's own
// reader refused it and its lines were read by key, Unread when it protects
// everything.
type storeRead struct {
	Name      string
	Keys      int
	Tolerated int
	KeyOnly   bool
	Unread    bool

	seen map[posting.Key]bool // the postings counted in Keys, for a read by key
}

// The line stores' files, as the stores name them, and the bounds a read by
// key keeps. marks and manualtriage bound their files themselves; eval does
// not, so its labels get one here.
const (
	marksFile          = "marks.jsonl"  // marks' fileName
	marksStagesFile    = "stages.jsonl" // marks' stagesName
	maxLabelsFileBytes = 64 << 20
	maxKeyedLineBytes  = 1 << 20
	maxKeyedLines      = 1_000_000
)

// errOverBound is a store over the bound a read by key keeps: it could not be
// read.
var errOverBound = errors.New("over its bound")

// readWorkedOn reads the owner's work in stateDir without ledger currency
// filtering or external label directories.
func readWorkedOn(stateDir string) *workedOn {
	return readWorkedOnWith(stateDir, nil, nil)
}

// readWorkedOnWith reads the owner's work in stateDir plus any configured
// evalLabelsDirs. When recs is non-nil, manual triage readings are checked for
// currency against open ledger records via manualtriage.Reading.StateWith so
// stale survivor readings never release copies and stale copy readings never
// block folding.
func readWorkedOnWith(stateDir string, recs []ledger.Record, evalLabelsDirs []string) *workedOn {
	w := &workedOn{
		keys:          map[posting.Key]bool{},
		marksKeys:     map[posting.Key]bool{},
		labelsKeys:    map[posting.Key]bool{},
		extLabels:     map[posting.Key][]string{},
		triage:        map[posting.Key]bool{},
		survMarks:     map[posting.Key]bool{},
		survTriage:    map[posting.Key]bool{},
		probed:        map[posting.Key]probeResult{},
		probeFails:    map[string]int{},
		transferFails: map[string]int{},
		letters:       letterstore.Dir(stateDir),
	}
	var openRecs map[posting.Key]ledger.Record
	if recs != nil {
		openRecs = make(map[posting.Key]ledger.Record, len(recs))
		for _, r := range recs {
			if r.Status != posting.Dead && r.Status != posting.Dropped && r.Status != posting.Duplicate {
				openRecs[r.Key] = r
			}
		}
	}
	w.readMarks(stateDir, true)
	w.readLabels(stateDir, evalLabelsDirs)
	w.readManualTriage(stateDir, openRecs)
	if s, err := resumestore.Open(stateDir); err != nil {
		w.unread = append(w.unread, "resumes")
	} else {
		w.resumes = s
	}
	return w
}

// readMarks reads the marks store: through marks.Read when strict (it takes
// the store's shared lock), and by key when that read fails or strict is false.
func (w *workedOn) readMarks(stateDir string, strict bool) {
	sr := storeRead{Name: "marks"}
	dir := marks.Dir(stateDir)
	if strict {
		if m, err := marks.Read(dir); err == nil {
			for k, e := range m {
				w.keys[k] = true // a note on the copy protects it too
				w.marksKeys[k] = true
				if e.Mark != marks.None {
					// Only a mark is the owner's decision on the survivor; a
					// note alone releases no copy.
					w.survMarks[k] = true
				}
			}
			sr.Keys = len(m)
			w.stores = append(w.stores, sr)
			return
		}
	}
	sr.KeyOnly = true
	w.marksKeyOnly = true
	w.readByKey(&sr, filepath.Join(dir, marksFile), marks.MaxFileBytes, w.keys)
	if !sr.Unread {
		w.readByKey(&sr, filepath.Join(dir, marksStagesFile), marks.MaxStageFileBytes, w.keys)
	}
	if !sr.Unread {
		for k := range sr.seen {
			w.marksKeys[k] = true
		}
	}
	w.stores = append(w.stores, sr)
}

// readLabels reads the default label store plus any configured external
// eval_labels_dirs: lines eval reads give their keys, and lines it does not
// are read again by key.
func (w *workedOn) readLabels(stateDir string, evalLabelsDirs []string) {
	defaultDir := filepath.Clean(filepath.Join(stateDir, "eval", "labels"))
	w.readLabelsDir(defaultDir, "labels", false)
	seen := map[string]bool{defaultDir: true}
	for _, rawDir := range evalLabelsDirs {
		if rawDir == "" {
			continue
		}
		dir := filepath.Clean(rawDir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		w.readLabelsDir(dir, "external labels", true)
	}
}

func (w *workedOn) readLabelsDir(dir, storeName string, external bool) {
	sr := storeRead{Name: storeName}
	path := filepath.Join(dir, eval.LabelsFile)
	// A path that is not a regular file is not opened: a FIFO would block the
	// stage, and a symlink is not the store. A missing file is no labels.
	if st, err := os.Lstat(path); err == nil && (!st.Mode().IsRegular() || st.Size() > maxLabelsFileBytes) {
		w.fail(&sr, storeName)
		w.stores = append(w.stores, sr)
		return
	}
	labels, bad, err := eval.LabelsAt(dir)
	if err != nil {
		w.fail(&sr, storeName)
		w.stores = append(w.stores, sr)
		return
	}
	recordKey := func(k posting.Key) {
		w.keys[k] = true
		if external {
			w.extLabels[k] = append(w.extLabels[k], dir)
		} else {
			w.labelsKeys[k] = true
		}
	}
	for k := range labels {
		recordKey(k)
	}
	sr.Keys = len(labels)
	if bad > 0 {
		sr.seen = map[posting.Key]bool{}
		for k := range labels {
			sr.seen[k] = true
		}
		extra := map[posting.Key]bool{}
		w.readByKey(&sr, path, maxLabelsFileBytes, extra)
		if !sr.Unread {
			for k := range extra {
				if _, already := labels[k]; !already {
					recordKey(k)
				}
			}
			sr.Tolerated = bad
		}
	}
	w.stores = append(w.stores, sr)
}

// readManualTriage reads the manual triage readings, by key when its reader
// refuses the file. When openRecs is non-nil, readings are verified against
// open ledger records with Reading.StateWith so stale readings neither block
// copies nor release them via stale survivor readings.
func (w *workedOn) readManualTriage(stateDir string, openRecs map[posting.Key]ledger.Record) {
	sr := storeRead{Name: "manual triage"}
	dir := manualtriage.Dir(stateDir)
	if r, err := manualtriage.Read(dir); err == nil {
		var memo manualtriage.TextMemo
		for k, rd := range r {
			if openRecs != nil {
				rec, ok := openRecs[k]
				if !ok || rd.StateWith(rec.Posting, rec.BodyEvicted, &memo) != manualtriage.Current {
					continue
				}
			}
			w.triage[k] = true
			w.survTriage[k] = true
		}
		sr.Keys = len(w.triage)
	} else {
		sr.KeyOnly = true
		w.triageKeyOnly = true
		w.readByKey(&sr, manualtriage.File(dir), manualtriage.MaxFileBytes, w.triage)
	}
	w.stores = append(w.stores, sr)
}

// readByKey protects the posting key of every line of path (into into), and
// adds them to sr.Keys. A missing file has none. A line whose key cannot be read, or a file
// that cannot be read or is over maxBytes or maxKeyedLines, protects every
// posting (sr.Unread).
func (w *workedOn) readByKey(sr *storeRead, path string, maxBytes int64, into map[posting.Key]bool) {
	keys, unreadable, err := keysByLine(path, maxBytes, maxKeyedLines)
	switch {
	case err != nil:
		w.fail(sr, sr.Name)
	case unreadable > 0:
		w.fail(sr, fmt.Sprintf("%s: %d line(s) without a readable posting key", sr.Name, unreadable))
	default:
		if sr.seen == nil {
			sr.seen = map[posting.Key]bool{}
		}
		for _, k := range keys {
			into[k] = true
			sr.seen[k] = true
		}
		sr.Keys = len(sr.seen)
	}
}

func (w *workedOn) fail(sr *storeRead, why string) {
	sr.Unread = true
	w.unread = append(w.unread, why)
}

// keysByLine reads the "key" of each line of a JSON-lines file, whatever else
// the line holds, so a line of another schema version still names its
// posting. A missing file has none. unreadable counts the non-blank lines
// whose key does not read (not JSON, no key, not a posting key, over
// maxKeyedLineBytes). A file that is not regular, is over maxBytes or holds
// more than maxLines lines is an error.
func keysByLine(path string, maxBytes int64, maxLines int) (keys []posting.Key, unreadable int, err error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if st.Size() > maxBytes {
		return nil, 0, errOverBound
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, maxBytes+1), 64<<10)
	var read int64
	for lines := 0; ; {
		line, tooLong, err := readBoundedLine(r, maxKeyedLineBytes)
		if err == nil {
			// A line was read (ReadLine returns a line or an error, never
			// both): one more than maxLines is over the bound.
			if lines++; lines > maxLines {
				return nil, 0, errOverBound
			}
		}
		read += int64(len(line))
		if read > maxBytes {
			return nil, 0, errOverBound
		}
		// A line over the bound is unreadable even when the part kept is
		// blank: a key past the cut is not read, so it fails closed.
		if tooLong || strings.TrimSpace(line) != "" {
			var v struct {
				Key string `json:"key"`
			}
			if tooLong || json.Unmarshal([]byte(line), &v) != nil || marks.CheckKey(posting.Key(v.Key)) != nil {
				unreadable++
			} else {
				keys = append(keys, posting.Key(v.Key))
			}
		}
		if errors.Is(err, io.EOF) {
			return keys, unreadable, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
}

// readBoundedLine is one line without its newline; bytes past max are
// dropped and tooLong says so. err is io.EOF with the last line.
func readBoundedLine(r *bufio.Reader, max int) (line string, tooLong bool, err error) {
	var b []byte
	for {
		chunk, isPrefix, e := r.ReadLine()
		if e != nil {
			return string(b), tooLong, e
		}
		if tooLong || len(b)+len(chunk) > max {
			tooLong = true
		} else {
			b = append(b, chunk...)
		}
		if !isPrefix {
			return string(b), tooLong, nil
		}
	}
}

// protects reports whether copy must stay rather than fold onto survivor:
// the owner worked on copy in a way survivor does not already carry, or that
// could not be told. The survivor's side is two map lookups; the copy's
// resume and letter probes are made once per copy and kept. It is safe for
// concurrent use.
func (w *workedOn) protects(copy, survivor posting.Key) bool {
	if len(w.unread) > 0 || w.keys[copy] || w.probedWork(copy) {
		return true
	}
	return w.triage[copy] && !w.survTriage[survivor] && !w.survMarks[survivor]
}

// probedWork reports whether a resume or letter was built for k, or whether
// that could not be told, probing once per key.
func (w *workedOn) probedWork(k posting.Key) bool {
	res, let, ok := w.probeStores(k)
	return !ok || res || let
}

// probeStores probes resumes and letters for k once and caches the per-store
// presence. ok is false if either store could not be probed.
func (w *workedOn) probeStores(k posting.Key) (hasResume, hasLetter, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v, found := w.probed[k]; found {
		return v.resume, v.letter, v.ok
	}
	v := w.probe(k)
	w.probed[k] = v
	return v.resume, v.letter, v.ok
}

// probe asks the resume and letter stores about k. The caller holds mu.
func (w *workedOn) probe(k posting.Key) probeResult {
	res := probeResult{ok: true}
	if w.resumes == nil {
		w.probeFailed("resumes")
		return probeResult{ok: false}
	}
	sum, err := w.resumes.Summary(string(k))
	if err != nil {
		w.probeFailed("resumes")
		return probeResult{ok: false}
	}
	if sum.Versions > 0 {
		res.resume = true
	} else if exists, err := w.resumes.Exists(string(k)); err != nil {
		w.probeFailed("resumes")
		return probeResult{ok: false}
	} else if exists {
		res.resume = true
	}
	folder, err := letterstore.Folder(string(k))
	if err != nil {
		w.probeFailed("letters")
		return probeResult{ok: false}
	}
	switch _, err := os.Lstat(filepath.Join(w.letters, folder)); {
	case err == nil:
		res.letter = true // a letter was built for it
	case errors.Is(err, os.ErrNotExist):
	default:
		w.probeFailed("letters")
		return probeResult{ok: false}
	}
	return res
}

// probeFailed records that store could not be asked about a posting. The
// caller holds mu.
func (w *workedOn) probeFailed(store string) {
	w.probeFails[store]++
}

// failGlobal marks a global unreadable/corrupt condition (such as a corrupt
// transfer journal), causing every digested job-board posting to stay open.
func (w *workedOn) failGlobal(why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unread = append(w.unread, why)
}

func (w *workedOn) recordTransferFail(store string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.transferFails[store]++
}

// beforeFold returns a pipeline.NearDupOptions.BeforeFold hook that migrates
// non-conflicting owner work from copy to survivor via coord before the ledger
// Duplicate event is appended. It fails closed on unreadable stores, journal
// corruption, lock timeouts, collisions, and read-only external label dirs.
func (w *workedOn) beforeFold(coord *worktransfer.Coordinator) func(ctx context.Context, copy, survivor ledger.Record) (bool, error) {
	return func(ctx context.Context, copy, survivor ledger.Record) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		w.mu.Lock()
		unread := len(w.unread) > 0
		w.mu.Unlock()
		if unread {
			return false, nil
		}

		cKey, sKey := copy.Key, survivor.Key
		hasMarks := w.marksKeys[cKey]
		hasLabels := w.labelsKeys[cKey]
		extDirs := w.extLabels[cKey]
		needTriage := w.triage[cKey] && !w.survTriage[sKey] && !w.survMarks[sKey]

		hasResume, hasLetter, probeOK := w.probeStores(cKey)
		if !probeOK {
			return false, nil
		}

		if !hasMarks && !hasLabels && len(extDirs) == 0 && !needTriage && !hasResume && !hasLetter {
			return true, nil
		}

		// Refuse to transfer entries from a store that had to be read key-only.
		if (hasMarks && w.marksKeyOnly) || (needTriage && w.triageKeyOnly) {
			return false, nil
		}

		req := worktransfer.Request{
			Copy:         cKey,
			Survivor:     sKey,
			Marks:        hasMarks,
			ManualTriage: needTriage,
			Labels:       hasLabels,
			ExternalDirs: extDirs,
			Resumes:      hasResume,
			Letters:      hasLetter,
		}
		if needTriage {
			req.SurvivorTextHash = manualtriage.TextSHA256(survivor.Posting)
		}

		res, err := coord.Transfer(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if errors.Is(err, eval.ErrTolerated) {
				return false, nil
			}
			store := worktransfer.StoreOf(err)
			if store == "" {
				store = "transfer"
			}
			w.recordTransferFail(store)
			return false, nil
		}
		if res.Blocked || res.Collision {
			return false, nil
		}
		if res.Transferred {
			w.mu.Lock()
			if hasMarks {
				w.marksKeys[sKey] = true
				delete(w.marksKeys, cKey)
				if w.survMarks[cKey] {
					w.survMarks[sKey] = true
				}
			}
			if needTriage {
				w.survTriage[sKey] = true
				delete(w.triage, cKey)
			}
			w.mu.Unlock()
		}
		return true, nil
	}
}

// note is one line naming the checks that could not run: a store not read
// (every digested job-board posting was protected), a posting whose stores
// could not be asked, or a transfer that failed (that posting was protected).
// Empty when every check ran. Read it after the stage.
func (w *workedOn) note() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var parts []string
	if len(w.unread) > 0 {
		parts = append(parts, "owner's work unreadable, no digested job-board posting demoted: "+strings.Join(w.unread, "; "))
	}
	if len(w.probeFails) > 0 {
		var fails []string
		for _, store := range []string{"resumes", "letters"} {
			if n := w.probeFails[store]; n > 0 {
				fails = append(fails, fmt.Sprintf("%s (%d)", store, n))
			}
		}
		parts = append(parts, "owner's work unreadable for some postings, kept: "+strings.Join(fails, ", "))
	}
	if len(w.transferFails) > 0 {
		var fails []string
		for _, store := range []string{
			"transfer journal",
			worktransfer.StoreMarks,
			worktransfer.StoreManualTriage,
			worktransfer.StoreLabels,
			worktransfer.StoreExternalLabels,
			worktransfer.StoreResumes,
			worktransfer.StoreLetters,
			"transfer",
		} {
			if n := w.transferFails[store]; n > 0 {
				fails = append(fails, fmt.Sprintf("%s (%d)", store, n))
			}
		}
		parts = append(parts, "owner's work transfer failed for some postings, kept: "+strings.Join(fails, ", "))
	}
	return oneLine(strings.Join(parts, "; "), maxStageNote)
}

// tolerated is one line naming the stores read in part by key: label lines
// that did not read but named a posting, and stores whose own reader refused
// them. It is not a failure (every posting they name is protected), and is
// empty when every store read cleanly.
func (w *workedOn) tolerated() string {
	var parts []string
	for _, s := range w.stores {
		switch {
		case s.Unread:
		case s.KeyOnly:
			parts = append(parts, s.Name+": read by key")
		case s.Tolerated > 0:
			parts = append(parts, fmt.Sprintf("%s: %d line(s) read by key", s.Name, s.Tolerated))
		}
	}
	return oneLine(strings.Join(parts, "; "), maxStageNote)
}
