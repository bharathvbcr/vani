package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	stateDir string
	openRecs map[posting.Key]ledger.Record
	// folded are the Duplicate records, so canCarryOver can check a survivor
	// that wrong-way repair is about to reopen against the copy's text.
	folded map[posting.Key]ledger.Record
	// bodyOf reads a folded survivor's evicted body back (ledger.Get): the
	// snapshot readWorkedOn is given (ledger.All) never carries a Duplicate
	// record's description. Nil, or a body it cannot read, fails closed.
	bodyOf   func(posting.Key) (ledger.Record, bool)
	textMemo manualtriage.TextMemo

	keys     map[posting.Key]bool                 // marks and labels: protect the copy whatever the survivor
	triage   map[posting.Key]bool                 // re-triage readings: protect the copy unless the survivor has its own
	readings map[posting.Key]manualtriage.Reading // current re-triage readings on open records eligible for carryover
	// foldedReadings holds raw re-triage readings for keys in folded, whose
	// currency cannot be checked until bodyOf lazily hydrates their bodies.
	// Folded keys never enter survTriage.
	foldedReadings map[posting.Key]manualtriage.Reading
	// survMarks and survTriage are the marks and current readings read whole,
	// which release a copy whose only work is a reading. survTriage is also
	// updated under mu after a successful carryover.
	survMarks, survTriage map[posting.Key]bool
	resumes               *resumestore.Store
	letters               string // the letters directory

	unread []string    // stores that could not be read: every posting is protected
	stores []storeRead // what each line store gave

	// setReading, when set (tests), writes a carried-over reading in place of
	// manualtriage.TransferIfSourceUnchanged.
	setReading func(dir string, rd manualtriage.Reading) (bool, error)
	// reanchorReading, when set (tests), re-anchors a reading in place of
	// manualtriage.ReanchorIfMatching.
	reanchorReading func(dir string, key posting.Key, oldText, newText string, rawDescChanged bool) (manualtriage.Reading, bool, error)

	mu            sync.Mutex
	probed        map[posting.Key]bool
	probeFails    map[string]int // store -> postings it could not be asked about
	hydrated      map[posting.Key]ledger.Record
	carryFails    int // copies whose reading carryover write failed
	reanchorFails int // postings whose manual reading re-anchor write failed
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

// readWorkedOn reads the owner's work in stateDir, checking manual triage
// reading currency against open records in recs and reading eval labels from
// <stateDir>/eval/labels as well as any extra labelDirs configured.
func readWorkedOn(stateDir string, recs []ledger.Record, labelDirs []string) *workedOn {
	openRecs := make(map[posting.Key]ledger.Record, len(recs))
	folded := map[posting.Key]ledger.Record{}
	for _, r := range recs {
		if r.Status == posting.Duplicate {
			folded[r.Key] = r
		}
		if r.Status == posting.Dead || r.Status == posting.Duplicate || r.Status == posting.Dropped {
			continue
		}
		openRecs[r.Key] = r
	}
	w := &workedOn{
		stateDir:       stateDir,
		openRecs:       openRecs,
		folded:         folded,
		keys:           map[posting.Key]bool{},
		triage:         map[posting.Key]bool{},
		readings:       map[posting.Key]manualtriage.Reading{},
		foldedReadings: map[posting.Key]manualtriage.Reading{},
		survMarks:      map[posting.Key]bool{},
		survTriage:     map[posting.Key]bool{},
		probed:         map[posting.Key]bool{},
		probeFails:     map[string]int{},
		letters:        letterstore.Dir(stateDir),
	}
	w.readMarks(stateDir, true)
	w.readLabels(stateDir, labelDirs)
	w.readManualTriage(stateDir)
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
	w.readByKey(&sr, filepath.Join(dir, marksFile), marks.MaxFileBytes, w.keys)
	if !sr.Unread {
		w.readByKey(&sr, filepath.Join(dir, marksStagesFile), marks.MaxStageFileBytes, w.keys)
	}
	w.stores = append(w.stores, sr)
}

// readLabels reads the labels from <stateDir>/eval/labels and any configured
// extra label directories: lines eval reads give their keys, and lines it does
// not are read again by key.
func (w *workedOn) readLabels(stateDir string, extraDirs []string) {
	defaultDir := filepath.Join(stateDir, "eval", "labels")
	seen := map[string]bool{filepath.Clean(defaultDir): true}
	w.readLabelsDir("labels", defaultDir)
	for i, dir := range extraDirs {
		clean := filepath.Clean(dir)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		w.readLabelsDir(fmt.Sprintf("eval_labels_dirs[%d]", i), dir)
	}
}

func (w *workedOn) readLabelsDir(name, dir string) {
	sr := storeRead{Name: name}
	path := filepath.Join(dir, eval.LabelsFile)
	// A path that is not a regular file is not opened: a FIFO would block the
	// stage, and a symlink is not the store. A missing file is no labels; any
	// other Lstat error (such as an unreadable directory) fails closed.
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() || st.Size() > maxLabelsFileBytes {
			w.fail(&sr, name)
			w.stores = append(w.stores, sr)
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		w.fail(&sr, name)
		w.stores = append(w.stores, sr)
		return
	}
	labels, bad, err := eval.LabelsAt(dir)
	if err != nil {
		w.fail(&sr, name)
		w.stores = append(w.stores, sr)
		return
	}
	for k := range labels {
		w.keys[k] = true
	}
	sr.Keys = len(labels)
	if bad > 0 {
		sr.seen = map[posting.Key]bool{}
		for k := range labels {
			sr.seen[k] = true
		}
		w.readByKey(&sr, path, maxLabelsFileBytes, w.keys)
		if !sr.Unread {
			sr.Tolerated = bad
		}
	}
	w.stores = append(w.stores, sr)
}

// readManualTriage reads the manual triage readings, checking currency against
// open ledger records via StateWith, and falls back to reading by key when its
// reader refuses the file.
func (w *workedOn) readManualTriage(stateDir string) {
	sr := storeRead{Name: "manual triage"}
	dir := manualtriage.Dir(stateDir)
	if r, err := manualtriage.Read(dir); err == nil {
		for k, rd := range r {
			rec, ok := w.openRecs[k]
			if !ok {
				if _, isFolded := w.folded[k]; isFolded {
					w.foldedReadings[k] = rd
				}
				continue
			}
			if rd.StateWith(rec.Posting, rec.BodyEvicted, &w.textMemo) != manualtriage.Current {
				continue
			}
			w.triage[k] = true
			w.survTriage[k] = true
			w.readings[k] = rd
		}
		sr.Keys = len(w.triage)
	} else {
		sr.KeyOnly = true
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
	w.mu.Lock()
	hasTriage := w.triage[copy]
	w.mu.Unlock()
	if !hasTriage {
		if rd, ok := w.foldedReadings[copy]; ok {
			rec := w.folded[copy]
			if rec.BodyEvicted {
				rec = w.foldedBody(rec)
			}
			// Fail closed when the folded copy's body cannot be read back to
			// verify reading currency; otherwise protect only if current.
			hasTriage = rec.BodyEvicted || rd.StateWith(rec.Posting, rec.BodyEvicted, &w.textMemo) == manualtriage.Current
		}
	}
	if !hasTriage || w.survMarks[survivor] {
		return false
	}
	w.mu.Lock()
	hasSurv := w.survTriage[survivor]
	w.mu.Unlock()
	return !hasSurv
}

// copyRecordAndReading returns copy's hydrated ledger record and verified
// current manual triage reading, or ok=false when copy has no current reading,
// is absent from both openRecs and folded, or its body remains evicted.
func (w *workedOn) copyRecordAndReading(copy posting.Key) (ledger.Record, manualtriage.Reading, bool) {
	w.mu.Lock()
	rec, ok := w.openRecs[copy]
	rd, has := w.readings[copy]
	w.mu.Unlock()
	if ok {
		if !has || rec.BodyEvicted {
			return ledger.Record{}, manualtriage.Reading{}, false
		}
		return rec, rd, true
	}
	if rec, ok := w.folded[copy]; ok {
		rd, has := w.foldedReadings[copy]
		if !has {
			return ledger.Record{}, manualtriage.Reading{}, false
		}
		if rec.BodyEvicted {
			rec = w.foldedBody(rec)
		}
		if rec.BodyEvicted || rd.StateWith(rec.Posting, rec.BodyEvicted, &w.textMemo) != manualtriage.Current {
			return ledger.Record{}, manualtriage.Reading{}, false
		}
		return rec, rd, true
	}
	return ledger.Record{}, manualtriage.Reading{}, false
}

// canCarryOver reports whether copy is a job-board record whose only owner work
// is a current manual triage reading eligible for carryover. It performs no
// disk writes and is safe for concurrent use; any unreadable store, key-only
// manual triage fallback, non-carryover owner work, evicted body, or
// non-job-board classification returns false fail-closed.
//
// When survivor is already in the ledger (open, or folded as a Duplicate that
// wrong-way repair would reopen), it must also pass carryOver's survivor-side
// checks: no mark, no current reading of its own, a body, and the copy's text.
// Otherwise the stages would disagree: repair would reopen the survivor that
// carryOver then refuses, leaving both postings shown (or refolded every run).
// A survivor not yet recorded (one Reconcile is admitting) is judged on the
// copy alone; AnnotateNearDuplicates checks it once it is recorded.
func (w *workedOn) canCarryOver(copy, survivor posting.Key) bool {
	if len(w.unread) > 0 || w.keys[copy] || w.probedWork(copy) {
		return false
	}
	if w.survMarks[survivor] {
		return false
	}
	w.mu.Lock()
	hasSurv := w.survTriage[survivor]
	w.mu.Unlock()
	if hasSurv {
		return false
	}
	copyRec, _, ok := w.copyRecordAndReading(copy)
	if !ok {
		return false
	}
	if posting.SourceOfPosting(copy, copyRec.Posting.SourceHost).Name == "" {
		return false
	}
	w.mu.Lock()
	survRec, known := w.openRecs[survivor]
	w.mu.Unlock()
	if !known {
		survRec, known = w.folded[survivor]
		if known && survRec.BodyEvicted {
			survRec = w.foldedBody(survRec)
		}
	}
	if !known {
		return true
	}
	return !survRec.BodyEvicted && w.textMemo.TextSHA256(survRec.Posting) == w.textMemo.TextSHA256(copyRec.Posting)
}

// withBodies lets canCarryOver read a folded survivor's evicted body back
// through get (the ledger's Get). It returns w.
func (w *workedOn) withBodies(get func(posting.Key) (ledger.Record, bool)) *workedOn {
	w.bodyOf = get
	return w
}

// foldedBody returns r with its body read back through bodyOf, remembered per
// key; r unchanged (still BodyEvicted) when there is no reader or the body
// cannot be read.
func (w *workedOn) foldedBody(r ledger.Record) ledger.Record {
	if w.bodyOf == nil {
		return r
	}
	w.mu.Lock()
	got, ok := w.hydrated[r.Key]
	w.mu.Unlock()
	if ok {
		return got
	}
	got, ok = w.bodyOf(r.Key)
	if !ok || got.Status != posting.Duplicate {
		got = r
	}
	w.mu.Lock()
	if w.hydrated == nil {
		w.hydrated = map[posting.Key]ledger.Record{}
	}
	w.hydrated[r.Key] = got
	w.mu.Unlock()
	return got
}

// carryOver transfers a current re-triage reading from a digested job-board
// copy to its digested survivor when the copy has no mark, note, eval label,
// resume, or cover letter, and the survivor has no current reading and no mark.
// It returns true only after manualtriage.TransferIfSourceUnchanged writes the
// reading (a copy reading cleared since it was read writes nothing); if
// a concurrent Current reading already exists on the survivor it records
// w.survTriage[survivor] and returns false without counting a failure. Any
// write error fails closed, keeps the copy unfolded, and is recorded in note().
func (w *workedOn) carryOver(copy, survivor posting.Key) bool {
	if len(w.unread) > 0 || w.keys[copy] || w.probedWork(copy) {
		return false
	}
	if w.survMarks[survivor] {
		return false
	}
	w.mu.Lock()
	hasSurv := w.survTriage[survivor]
	w.mu.Unlock()
	if hasSurv {
		return false
	}
	copyRec, rd, okCopy := w.copyRecordAndReading(copy)
	w.mu.Lock()
	survRec, okSurv := w.openRecs[survivor]
	w.mu.Unlock()
	if okSurv && w.bodyOf != nil {
		// openRecs is the snapshot taken before reconciliation; an earlier
		// listing item may have changed the survivor since (a kept edit). The
		// reading is judged against the survivor the ledger holds now.
		cur, ok := w.bodyOf(survivor)
		switch {
		case !ok:
			return false
		case cur.Status == posting.Dead || cur.Status == posting.Duplicate || cur.Status == posting.Dropped:
			return false
		}
		survRec = cur
	}
	if !okCopy || !okSurv || survRec.BodyEvicted {
		return false
	}
	// Only a job-board copy hands its reading on, classified the way the
	// near-dup stage tiers it (key plus SourceHost), not by key alone.
	if posting.SourceOfPosting(copy, copyRec.Posting.SourceHost).Name == "" {
		return false
	}
	copyHash := w.textMemo.TextSHA256(copyRec.Posting)
	survHash := w.textMemo.TextSHA256(survRec.Posting)
	if copyHash != rd.Text || survHash != copyHash {
		return false
	}
	transferred := manualtriage.Reading{
		Key:    survivor,
		Slots:  maps.Clone(rd.Slots),
		Model:  rd.Model,
		At:     rd.At,
		Text:   rd.Text,
		Prompt: rd.Prompt,
	}
	// The rendered hash covers only the first jdtriage.MaxContextBytes of the
	// description, while TextSHA256 is the raw description's hash: teacher
	// provenance names the survivor's text only when the raw descriptions match.
	if copyRec.Posting.Description == survRec.Posting.Description {
		transferred.TextSHA256 = rd.TextSHA256
		transferred.FixtureSHA = rd.FixtureSHA
		transferred.PromptHash = rd.PromptHash
	}
	// The transfer re-checks, under the store's lock, that the copy's reading
	// is still the one read above: one the owner cleared since is not
	// published on the survivor (and is not a store failure).
	var wrote bool
	var err error
	if w.setReading != nil {
		wrote, err = w.setReading(manualtriage.Dir(w.stateDir), transferred)
	} else {
		wrote, err = manualtriage.TransferIfSourceUnchanged(manualtriage.Dir(w.stateDir), rd, transferred)
	}
	if errors.Is(err, manualtriage.ErrSourceChanged) {
		return false
	}
	if err != nil {
		w.mu.Lock()
		w.carryFails++
		w.mu.Unlock()
		return false
	}
	w.mu.Lock()
	w.survTriage[survivor] = true
	w.mu.Unlock()
	return wrote
}

// reanchor updates key's manual triage reading after a triage-preserving
// reconcile commit (keepAcrossEdit, rendered, refreshFields, re-dated, or
// triage-preserving reappeared) and refreshes w's in-memory maps so same-run
// duplicate protection and carryover checks stay consistent. Store failures
// fail closed and are recorded in note() without aborting reconciliation.
func (w *workedOn) reanchor(key posting.Key, old, cur posting.Posting) {
	if old.Key == "" {
		old.Key = key
	}
	if cur.Key == "" {
		cur.Key = key
	}
	isOpen := false
	if w.bodyOf != nil {
		if rec, ok := w.bodyOf(key); ok && rec.Status != posting.Dead && rec.Status != posting.Duplicate && rec.Status != posting.Dropped {
			w.mu.Lock()
			w.openRecs[key] = rec
			w.mu.Unlock()
			isOpen = true
		}
	}
	if !isOpen {
		w.mu.Lock()
		if rec, ok := w.openRecs[key]; ok {
			rec.Posting = cur
			rec.BodyEvicted = false
			w.openRecs[key] = rec
			isOpen = true
		}
		w.mu.Unlock()
	}

	oldHash := w.textMemo.TextSHA256(old)
	newHash := w.textMemo.TextSHA256(cur)
	rawDescChanged := old.Description != cur.Description
	if oldHash == newHash && !rawDescChanged {
		return
	}

	var (
		updated manualtriage.Reading
		wrote   bool
		err     error
	)
	if w.reanchorReading != nil {
		updated, wrote, err = w.reanchorReading(manualtriage.Dir(w.stateDir), key, oldHash, newHash, rawDescChanged)
	} else if w.stateDir != "" {
		updated, wrote, err = manualtriage.ReanchorIfMatching(manualtriage.Dir(w.stateDir), key, oldHash, newHash, rawDescChanged)
	}
	if err != nil {
		w.mu.Lock()
		w.reanchorFails++
		if oldHash != newHash {
			delete(w.survTriage, key)
		}
		w.mu.Unlock()
		return
	}
	if wrote {
		if isOpen {
			w.mu.Lock()
			w.readings[key] = updated
			w.triage[key] = true
			w.survTriage[key] = true
			w.mu.Unlock()
		}
		return
	}
	if oldHash != newHash {
		w.mu.Lock()
		if prev, ok := w.readings[key]; ok && prev.Text == oldHash {
			delete(w.readings, key)
			delete(w.survTriage, key)
		}
		w.mu.Unlock()
	}
}

// probedWork reports whether a resume or letter was built for k, or whether
// that could not be told, probing once per key.
func (w *workedOn) probedWork(k posting.Key) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v, ok := w.probed[k]; ok {
		return v
	}
	v := w.probe(k)
	w.probed[k] = v
	return v
}

// probe asks the resume and letter stores about k. The caller holds mu.
func (w *workedOn) probe(k posting.Key) bool {
	sum, err := w.resumes.Summary(string(k))
	if err != nil {
		w.probeFailed("resumes")
		return true
	}
	if sum.Versions > 0 {
		return true
	}
	folder, err := letterstore.Folder(string(k))
	if err != nil {
		w.probeFailed("letters")
		return true
	}
	switch _, err := os.Lstat(filepath.Join(w.letters, folder)); {
	case err == nil:
		return true // a letter was built for it
	case errors.Is(err, os.ErrNotExist):
		return false
	default:
		w.probeFailed("letters")
		return true
	}
}

// probeFailed records that store could not be asked about a posting. The
// caller holds mu.
func (w *workedOn) probeFailed(store string) {
	w.probeFails[store]++
}

// note is one line naming the checks that could not run: a store not read
// (every browsable posting was protected) or a posting whose stores
// could not be asked (that posting was protected). Empty when every check
// ran. Read it after the stage.
func (w *workedOn) note() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var parts []string
	if len(w.unread) > 0 {
		parts = append(parts, "owner's work unreadable, no browsable posting demoted: "+strings.Join(w.unread, "; "))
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
	if w.carryFails > 0 {
		parts = append(parts, fmt.Sprintf("manual triage carryover failed for %d posting(s), kept", w.carryFails))
	}
	if w.reanchorFails > 0 {
		parts = append(parts, fmt.Sprintf("manual triage re-anchor failed for %d posting(s)", w.reanchorFails))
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
