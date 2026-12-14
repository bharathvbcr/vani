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
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/textsim"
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
	textMemo manualtriage.TextMemo

	keys     map[posting.Key]bool                 // marks and labels: protect the copy whatever the survivor
	triage   map[posting.Key]bool                 // re-triage readings: protect the copy unless the survivor has its own
	readings map[posting.Key]manualtriage.Reading // current re-triage readings eligible for carryover
	// survMarks and survTriage are the marks and current readings read whole,
	// which release a copy whose only work is a reading. survTriage is also
	// updated under mu after a successful carryover.
	survMarks, survTriage map[posting.Key]bool
	resumes               *resumestore.Store
	letters               string // the letters directory

	unread []string    // stores that could not be read: every posting is protected
	stores []storeRead // what each line store gave

	// setReading writes a carried-over reading; defaults to manualtriage.SetIfNoCurrent.
	setReading func(dir string, rd manualtriage.Reading) (bool, error)

	mu         sync.Mutex
	probed     map[posting.Key]bool
	probeFails map[string]int // store -> postings it could not be asked about
	carryFails int            // copies whose reading carryover write failed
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
	for _, r := range recs {
		if r.Status == posting.Dead || r.Status == posting.Duplicate || r.Status == posting.Dropped {
			continue
		}
		openRecs[r.Key] = r
	}
	w := &workedOn{
		stateDir:   stateDir,
		openRecs:   openRecs,
		keys:       map[posting.Key]bool{},
		triage:     map[posting.Key]bool{},
		readings:   map[posting.Key]manualtriage.Reading{},
		survMarks:  map[posting.Key]bool{},
		survTriage: map[posting.Key]bool{},
		probed:     map[posting.Key]bool{},
		probeFails: map[string]int{},
		letters:    letterstore.Dir(stateDir),
		setReading: manualtriage.SetIfNoCurrent,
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
	if !w.triage[copy] || w.survMarks[survivor] {
		return false
	}
	w.mu.Lock()
	hasSurv := w.survTriage[survivor]
	w.mu.Unlock()
	return !hasSurv
}

// carryOver transfers a current re-triage reading from a digested job-board
// copy to its digested survivor when the copy has no mark, note, eval label,
// resume, or cover letter, and the survivor has no current reading and no mark.
// It returns true only after manualtriage.SetIfNoCurrent writes the reading; if
// a concurrent Current reading already exists on the survivor it records
// w.survTriage[survivor] and returns false without counting a failure. Any
// write error fails closed, keeps the copy unfolded, and is recorded in note().
func (w *workedOn) carryOver(copy, survivor posting.Key) bool {
	if len(w.unread) > 0 || w.keys[copy] || w.probedWork(copy) {
		return false
	}
	rd, ok := w.readings[copy]
	if !ok || w.survMarks[survivor] {
		return false
	}
	w.mu.Lock()
	hasSurv := w.survTriage[survivor]
	w.mu.Unlock()
	if hasSurv {
		return false
	}
	copyRec, okCopy := w.openRecs[copy]
	survRec, okSurv := w.openRecs[survivor]
	if !okCopy || !okSurv || copyRec.BodyEvicted || survRec.BodyEvicted {
		return false
	}
	// Only a job-board copy hands its reading on, classified the way the
	// near-dup stage tiers it (key plus SourceHost), not by key alone.
	if posting.SourceOfPosting(copy, copyRec.Posting.SourceHost).Name == "" {
		return false
	}
	copyHash := w.textMemo.TextSHA256(copyRec.Posting)
	survHash := w.textMemo.TextSHA256(survRec.Posting)
	if copyHash != rd.Text {
		return false
	}
	exactHash := survHash == copyHash
	if !exactHash && !carryOverTextEquivalent(copyRec.Posting, survRec.Posting) {
		return false
	}
	transferred := manualtriage.Reading{
		Key:    survivor,
		Slots:  maps.Clone(rd.Slots),
		Model:  rd.Model,
		At:     rd.At,
		Text:   survHash,
		Prompt: rd.Prompt,
	}
	// The rendered hash covers only the first jdtriage.MaxContextBytes of the
	// description, while TextSHA256 is the raw description's hash: teacher
	// provenance names the survivor's text only when both the rendered hash and
	// raw descriptions match.
	if exactHash && copyRec.Posting.Description == survRec.Posting.Description {
		transferred.TextSHA256 = rd.TextSHA256
		transferred.FixtureSHA = rd.FixtureSHA
		transferred.PromptHash = rd.PromptHash
	}
	setFn := w.setReading
	if setFn == nil {
		setFn = manualtriage.SetIfNoCurrent
	}
	wrote, err := setFn(manualtriage.Dir(w.stateDir), transferred)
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

const (
	carryOverMaxTitleBytes = 512
	carryOverMaxLocBytes   = 4 * location.MaxInputRunes
	carryOverMinShingles   = pipeline.NearDupMinWords - pipeline.NearDupShingleWords + 1
)

const (
	carryOverModeRemote uint8 = 1 << iota
	carryOverModeHybrid
	carryOverModeOnsite
)

var (
	carryOverH1BForms   = regexp.MustCompile(`\bh-?1-?b\b`)
	carryOverOnsiteForm = regexp.MustCompile(`\bon-site\b`)
	carryOverInOffice   = regexp.MustCompile(`\bin[-\s]office\b`)
	carryOverInPerson   = regexp.MustCompile(`\bin[-\s]person\b`)
	carryOverNotRemote  = regexp.MustCompile(`\b(?:not|non|no)[-\s]remote\b`)
)

// carryOverSensitiveStems mirrors pipeline's triage-sensitive vocabulary
// (sponsorship, work mode, seniority): any added, removed, or altered 5-word
// shingle containing one of these stems causes normalized carryover to fail
// closed.
var carryOverSensitiveStems = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		visa sponsor sponsorship sponsoring h1b opt cpt clearance cleared citizen
		citizenship resident residency green card authorized authorization itar
		export polygraph ts sci
		remote hybrid onsite office relocate relocation relocating
		years yrs year senior sr staff principal intern internship graduate grad
		entry junior jr lead manager director head`) {
		m[w] = true
	}
	return m
}()

// carryOverTextEquivalent reports whether copyP and survP are deterministically
// equivalent across normalized Title, canonical Location (including work-mode
// signals), and the rendered prefix of Description so a manual triage reading
// on copyP safely applies to survP without truncation or triage-slot drift.
func carryOverTextEquivalent(copyP, survP posting.Posting) bool {
	ct, st := carryOverNormTitle(copyP.Title), carryOverNormTitle(survP.Title)
	if ct == "" || ct != st {
		return false
	}
	if !carryOverLocationsEquivalent(copyP, survP) {
		return false
	}
	return carryOverRenderedDescEquivalent(copyP, survP)
}

func carryOverNormTitle(s string) string {
	ws := textsim.Words(textsim.Fold(carryOverTruncateBytes(s, carryOverMaxTitleBytes)), carryOverMaxTitleBytes)
	return strings.Join(ws, " ")
}

func carryOverLocationsEquivalent(a, b posting.Posting) bool {
	la := location.Parse(a.Location, a.Remote)
	lb := location.Parse(b.Location, b.Remote)
	if carryOverCanonicalLocation(la, a.Location) != carryOverCanonicalLocation(lb, b.Location) {
		return false
	}
	return carryOverLocationModes(a, la) == carryOverLocationModes(b, lb)
}

func carryOverCanonicalLocation(loc location.Location, raw string) string {
	parts := make([]string, 0, len(loc.Places))
	for _, pl := range loc.Places {
		parts = append(parts, location.NormArea(pl.Area)+"|"+pl.State+"|"+location.NormArea(pl.Region))
	}
	slices.Sort(parts)
	parts = slices.Compact(parts)

	scope := carryOverRemoteScopeKey(loc.RemoteScope)
	var out string
	if len(parts) == 0 {
		if !loc.Remote || scope == "" {
			out = "text:" + location.NormArea(raw)
		}
	} else {
		out = strings.Join(parts, ";")
	}
	if loc.Remote {
		if scope != "" {
			out = "remote(" + scope + "):" + out
		} else {
			out = "remote:" + out
		}
	}
	return out
}

func carryOverRemoteScopeKey(scope string) string {
	if scope == "" {
		return ""
	}
	var parts []string
	for _, s := range strings.Split(scope, ",") {
		if norm := location.NormArea(s); norm != "" {
			parts = append(parts, norm)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Sort(parts)
	return strings.Join(slices.Compact(parts), ",")
}

func carryOverLocationModes(p posting.Posting, parsed location.Location) uint8 {
	var modes uint8
	if parsed.Remote {
		modes |= carryOverModeRemote
	}
	s := textsim.Fold(carryOverTruncateBytes(p.Location, carryOverMaxLocBytes))
	if s == "" {
		return modes
	}
	if carryOverInOffice.MatchString(s) || carryOverInPerson.MatchString(s) || carryOverNotRemote.MatchString(s) {
		modes |= carryOverModeOnsite
	}
	s = carryOverOnsiteForm.ReplaceAllString(s, "onsite")
	for _, w := range textsim.Words(s, carryOverMaxLocBytes) {
		switch w {
		case "hybrid":
			modes |= carryOverModeHybrid
		case "onsite":
			modes |= carryOverModeOnsite
		}
	}
	return modes
}

func carryOverRenderedDescEquivalent(copyP, survP posting.Posting) bool {
	cw := carryOverDescWords(carryOverRenderedDescPrefix(copyP))
	sw := carryOverDescWords(carryOverRenderedDescPrefix(survP))
	if len(cw) == 0 || len(sw) == 0 {
		return false
	}
	if slices.Equal(cw, sw) {
		return true
	}
	if len(cw) < pipeline.NearDupMinWords || len(sw) < pipeline.NearDupMinWords {
		return false
	}
	cs := textsim.Shingles(cw, pipeline.NearDupShingleWords)
	ss := textsim.Shingles(sw, pipeline.NearDupShingleWords)
	if len(cs) < carryOverMinShingles || len(ss) < carryOverMinShingles {
		return false
	}
	if textsim.Jaccard(cs, ss) < pipeline.EditKeepJaccard {
		return false
	}
	return carryOverSameSet(carryOverSensitiveShingles(cw), carryOverSensitiveShingles(sw))
}

func carryOverRenderedDescPrefix(p posting.Posting) string {
	rendered, _ := jdtriage.Render(p.Title, p.Location, p.Description, "")
	header := "Title: " + p.Title + "\nLocation: " + p.Location + "\n\n"
	desc, ok := strings.CutPrefix(string(rendered), header)
	if !ok {
		return ""
	}
	return desc
}

func carryOverDescWords(s string) []string {
	s = textsim.Fold(s)
	s = carryOverH1BForms.ReplaceAllString(s, "h1b")
	s = carryOverOnsiteForm.ReplaceAllString(s, "onsite")
	return textsim.Words(s, jdtriage.MaxContextBytes)
}

func carryOverSensitiveShingles(ws []string) map[string]struct{} {
	out := map[string]struct{}{}
	for i := 0; i+pipeline.NearDupShingleWords <= len(ws); i++ {
		win := ws[i : i+pipeline.NearDupShingleWords]
		for _, w := range win {
			if carryOverSensitiveStems[w] {
				out[strings.Join(win, " ")] = struct{}{}
				break
			}
		}
	}
	return out
}

func carryOverSameSet(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func carryOverTruncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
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
// (every digested job-board posting was protected) or a posting whose stores
// could not be asked (that posting was protected). Empty when every check
// ran. Read it after the stage.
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
	if w.carryFails > 0 {
		parts = append(parts, fmt.Sprintf("manual triage carryover failed for %d posting(s), kept", w.carryFails))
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
