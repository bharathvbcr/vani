// Package eval holds Vani's hand-labelled triage evaluation set and measures
// the decision backends against it. Labels (slot -> option, plus the posting's
// text hash) are small and live in the repository; the job-description text
// never does: it is cached under its sha256 name in a separate state
// directory, so git only ever holds the hash.
package eval

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// SchemaVersion is the labels.jsonl line version.
	SchemaVersion = 1
	// Skip is the label value for "can't tell". It is valid for every slot and
	// is excluded from every precision and coverage denominator.
	Skip = "skip"
	// LabelsFile is the append-only label log inside the label directory.
	LabelsFile = "labels.jsonl"

	// maxLabelLine bounds one labels.jsonl line when reading.
	maxLabelLine = 64 << 10
	// MaxTextBytes bounds a cached description.
	MaxTextBytes = 4 << 20

	// DefaultMaxLabelsBytes bounds labels.jsonl before a write compacts it to
	// its live entries. If the compacted live entries alone still exceed it,
	// the write is refused with ErrFull.
	DefaultMaxLabelsBytes int64 = 4 << 20
	// DefaultMaxDuplicateLines bounds superseded/tombstone lines in labels.jsonl
	// before a write compacts the log to its live entries.
	DefaultMaxDuplicateLines = 256

	opSet   = "set"
	opClear = "clear"
)

var (
	// ErrCorrupt is returned when a write encounters malformed lines in labels.jsonl.
	ErrCorrupt = errors.New("eval: corrupt labels store")
	// ErrFull is returned when the live labels alone exceed MaxLabelsBytes.
	ErrFull = errors.New("eval: labels store is full")
)

// Entry is one labels.jsonl line: the human's reading of one posting, or an
// explicit op="clear" tombstone removing that posting's label.
type Entry struct {
	V              int               `json:"v"`
	Op             string            `json:"op,omitempty"`
	Key            posting.Key       `json:"key"`
	Labels         map[string]string `json:"labels,omitempty"`
	TextSHA256     string            `json:"text_sha256,omitempty"`
	LabeledAt      time.Time         `json:"labeled_at"`
	FirstLabeledAt time.Time         `json:"first_labeled_at,omitzero"`
	// Source and PSelect belong to a would_apply label (see WouldApply): the
	// sampling stratum the posting was drawn from ("decile:10",
	// "dropped:title:role_fit") or SourceManual, and the posting's inclusion
	// probability in that draw. A triage-slot label carries neither.
	Source   string  `json:"source,omitempty"`
	PSelect  float64 `json:"p_select,omitempty"`
	DrawPool int     `json:"draw_pool,omitempty"`
}

const (
	// WouldApply is the label slot for the owner's "would I apply to this" read
	// of a posting. Its options are WouldApplyOptions and Skip. It is not a
	// triage slot: no backend answers it, so the triage report ignores it.
	WouldApply = "would_apply"
	// WouldApplyReason is the one factor that kept a would_apply answer from a
	// yes, given with a maybe or a no and never on its own. Its options are the
	// pointwise auditor's (wouldapply.Reasons), so the owner's reasons and the
	// auditor's can be set side by side. Like WouldApply it is not a triage slot.
	WouldApplyReason = "would_apply_reason"
	// SourceManual marks a would_apply label the owner gave outside any sample.
	// It has no inclusion probability, so the relevance report keeps it out of
	// every stratum.
	SourceManual = "manual"
	// maxSourceBytes bounds a Source.
	maxSourceBytes = 64
	// MinInclusionProbability is the smallest p_select a label may carry. The
	// audit draws a stratum's places over its unlabelled pool, so a pick's
	// probability is at least 1/(strata x pool): with a pool of a million
	// postings and tens of strata that is about 1e-8, and 1e-9 leaves room for a
	// ledger a hundred times larger. Below it a value is not something the
	// sampler produced. A pair is weighted 1/(p_i p_j), so the floor also keeps
	// every weight (at most 1e18) and every sum of them finite; without it a
	// p_select under 1e-154 overflows the weight to +Inf and poisons the fit.
	MinInclusionProbability = 1e-9
)

// WouldApplyOptions are the would_apply values besides Skip.
var WouldApplyOptions = []string{"yes", "maybe", "no"}

// WouldApplyReasons are the WouldApplyReason values. They are the pointwise
// auditor's wouldapply.Reasons, kept here as a copy because that package's
// tests import this one; its TestAnswersMatchTheOwnersAuditVocabulary fails if
// the two lists drift.
var WouldApplyReasons = []string{"level", "domain", "location", "employer_type", "other"}

// auditSlot reports whether slot is one of the owner's audit slots
// (WouldApply and the WouldApplyReason that travels with it) rather than a
// triage slot a backend answers.
func auditSlot(slot string) bool { return slot == WouldApply || slot == WouldApplyReason }

// ReasonAllowed reports whether a would_apply answer may carry a reason: a
// maybe or a no (what kept it from a yes).
func ReasonAllowed(verdict string) bool { return verdict == "maybe" || verdict == "no" }

// Store keeps labels in LabelDir/labels.jsonl and description text in TextDir.
type Store struct {
	labelDir string
	textDir  string
	// Now stamps new labels; nil means time.Now.
	Now func() time.Time
	// AfterWrite, when set, runs after each label is appended, with the
	// labels lock released. It is how a caller re-exports the held-out keys
	// whenever a posting is newly labelled, through every write path (label,
	// audit answer, clear) with one hook. It cannot fail a write that has landed.
	AfterWrite func()
	// MaxLabelsBytes overrides DefaultMaxLabelsBytes when > 0.
	MaxLabelsBytes int64
	// MaxDuplicateLines overrides DefaultMaxDuplicateLines when > 0.
	MaxDuplicateLines int
}

func (s *Store) maxLabelsBytes() int64 {
	if s.MaxLabelsBytes > 0 {
		return s.MaxLabelsBytes
	}
	return DefaultMaxLabelsBytes
}

func (s *Store) maxDuplicateLines() int {
	if s.MaxDuplicateLines > 0 {
		return s.MaxDuplicateLines
	}
	return DefaultMaxDuplicateLines
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NewStore returns a Store, creating both directories if needed.
func NewStore(labelDir, textDir string) (*Store, error) {
	if labelDir == "" || textDir == "" {
		return nil, errors.New("eval: label and text directories are required")
	}
	if err := os.MkdirAll(labelDir, 0o755); err != nil {
		return nil, fmt.Errorf("eval: label dir: %w", err)
	}
	if err := os.MkdirAll(textDir, 0o700); err != nil {
		return nil, fmt.Errorf("eval: text dir: %w", err)
	}
	return &Store{labelDir: labelDir, textDir: textDir}, nil
}

// OpenStore returns a Store over labelDir and textDir without creating either,
// for a caller that only reads (eval dedup score): a missing label log reads
// as no labels, and a missing text directory as missing snapshots.
func OpenStore(labelDir, textDir string) (*Store, error) {
	if labelDir == "" || textDir == "" {
		return nil, errors.New("eval: label and text directories are required")
	}
	return &Store{labelDir: labelDir, textDir: textDir}, nil
}

func (s *Store) labelsPath() string { return filepath.Join(s.labelDir, LabelsFile) }

// slotOptions maps each triage slot to its legal option values.
func slotOptions() map[string]map[string]bool {
	all := jdtriage.AllSlots()
	out := make(map[string]map[string]bool, len(all))
	for _, sl := range all {
		m := make(map[string]bool, len(sl.Options))
		for _, o := range sl.Options {
			m[o.Value] = true
		}
		out[sl.Name] = m
	}
	wa := make(map[string]bool, len(WouldApplyOptions))
	for _, o := range WouldApplyOptions {
		wa[o] = true
	}
	out[WouldApply] = wa
	why := make(map[string]bool, len(WouldApplyReasons))
	for _, o := range WouldApplyReasons {
		why[o] = true
	}
	out[WouldApplyReason] = why
	return out
}

// validSource reports whether s is a short lower-case token: letters, digits
// and _:-. (what a stratum name is made of).
func validSource(s string) bool {
	if s == "" || len(s) > maxSourceBytes {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == ':' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// checkSampling validates Source and PSelect: a would_apply label names its
// stratum and, unless it is manual, an inclusion probability in (0, 1]; any
// other label carries neither.
func (l Entry) checkSampling() error {
	_, wa := l.Labels[WouldApply]
	if !wa {
		if l.Source != "" || l.PSelect != 0 || l.DrawPool != 0 {
			return errors.New("eval: source, p_select, and draw_pool belong to a would_apply label")
		}
		return nil
	}
	if !validSource(l.Source) {
		return fmt.Errorf("eval: would_apply label needs a source of at most %d characters from a-z 0-9 _ : - .", maxSourceBytes)
	}
	if l.Source == SourceManual {
		if l.PSelect != 0 || l.DrawPool != 0 {
			return errors.New("eval: a manual would_apply label has no p_select or draw_pool")
		}
		return nil
	}
	if !(l.PSelect >= MinInclusionProbability && l.PSelect <= 1) { // false for NaN
		return fmt.Errorf("eval: p_select %v must be in [%g, 1]", l.PSelect, MinInclusionProbability)
	}
	if l.DrawPool < 0 {
		return fmt.Errorf("eval: draw_pool %d must be >= 0", l.DrawPool)
	}
	return nil
}

// Validate refuses a label with no key, an unknown op, no slots (for set), an
// unknown slot, a value that is neither one of the slot's options nor Skip, or
// a clear tombstone that carries label payload. An empty Op is treated as "set"
// for backward compatibility with existing SchemaVersion = 1 lines.
func (l Entry) Validate() error {
	if l.Key == "" {
		return errors.New("eval: label has no key")
	}
	switch l.Op {
	case "", opSet:
		// Validate set payload below.
	case opClear:
		if len(l.Labels) > 0 || l.TextSHA256 != "" || l.Source != "" || l.PSelect != 0 {
			return errors.New("eval: clear entry must not carry labels, text_sha256, source, or p_select")
		}
		return nil
	default:
		return fmt.Errorf("eval: unknown op %q", l.Op)
	}
	if len(l.Labels) == 0 {
		return errors.New("eval: label has no slots")
	}
	opts := slotOptions()
	for slot, v := range l.Labels {
		o, ok := opts[slot]
		if !ok {
			return fmt.Errorf("eval: unknown slot %q", slot)
		}
		if v != Skip && !o[v] {
			return fmt.Errorf("eval: %q is not an option of slot %q", v, slot)
		}
	}
	if why, ok := l.Labels[WouldApplyReason]; ok {
		if why == Skip {
			return errors.New("eval: a would_apply reason is one of its options, never skip")
		}
		if v, wa := l.Labels[WouldApply]; !wa || !ReasonAllowed(v) {
			return errors.New("eval: a would_apply reason goes with a maybe or a no answer")
		}
	}
	if l.TextSHA256 != "" && !validHash(l.TextSHA256) {
		return fmt.Errorf("eval: malformed text_sha256 %q", l.TextSHA256)
	}
	return l.checkSampling()
}

func validHash(h string) bool {
	if len(h) != sha256.Size*2 {
		return false
	}
	for _, c := range h {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Put validates l and appends it as one line, then fsyncs. A zero V and
// LabeledAt are filled in. Put only writes "set" entries; use Clear to remove
// a key.
func (s *Store) Put(l Entry) error {
	if l.Op == opClear {
		return errors.New("eval: use Clear to remove a label")
	}
	if err := l.Validate(); err != nil { // what the caller gave must stand alone
		return err
	}
	return s.Update(l.Key, func(prev Entry, _ bool) (Entry, error) { return Merge(prev, l), nil })
}

// Merge is the rule every label write follows, because the store keeps the
// latest line per key whole. The entry holds two kinds of label and next
// replaces only the kinds it carries: triage slots (a next with any slot
// replaces the whole set, so a re-label does not leave stale slots) and
// would_apply, whose reason, Source and PSelect travel with it (a new answer
// without a reason drops the old one's). A next with no triage slot keeps
// prev's; a next with no would_apply keeps prev's, with its reason and
// sampling fields. TextSHA256 is next's when it has one, except that a next
// with no triage slot (the audit's would_apply answer) never replaces the hash
// of triage labels it leaves in place: the hash says which text those labels
// were given on, and an audit on today's text must not vouch for them. next's
// V and LabeledAt are kept as given, so Update stamps them.
func Merge(prev, next Entry) Entry {
	out := next
	out.Labels = make(map[string]string, len(prev.Labels)+len(next.Labels))
	_, nextWA := next.Labels[WouldApply]
	nextSlots := false
	for slot := range next.Labels {
		if !auditSlot(slot) {
			nextSlots = true
		}
	}
	for slot, v := range prev.Labels {
		if (auditSlot(slot) && !nextWA) || (!auditSlot(slot) && !nextSlots) {
			out.Labels[slot] = v
		}
	}
	for slot, v := range next.Labels {
		out.Labels[slot] = v
	}
	if !nextWA {
		if _, ok := prev.Labels[WouldApply]; ok {
			out.Source, out.PSelect, out.DrawPool = prev.Source, prev.PSelect, prev.DrawPool
		}
	}
	keptSlots := false
	for slot := range prev.Labels {
		if !auditSlot(slot) && !nextSlots {
			keptSlots = true
		}
	}
	if out.TextSHA256 == "" || keptSlots {
		out.TextSHA256 = prev.TextSHA256
	}
	first := prev.FirstLabeledAt
	if first.IsZero() {
		first = prev.LabeledAt
	}
	if !first.IsZero() {
		out.FirstLabeledAt = first
	}
	return out
}

const (
	// labelsLockFile is the flock that serialises label writes across
	// processes; it sits beside labels.jsonl and is never read.
	labelsLockFile = "labels.lock"
	lockRetry      = 5 * time.Millisecond
)

// lockWait bounds how long a write waits for the labels lock; a variable only
// so a test need not wait it out.
var lockWait = 10 * time.Second

// ErrBusy is returned when the labels lock could not be taken in time. Update
// holds it for the length of fn, so an fn that itself writes to the store
// meets this rather than deadlocking.
var ErrBusy = errors.New("eval: labels are locked by another writer")

// lockLabels takes the exclusive labels flock, polling until lockWait passes.
// Each call opens its own file, so writers in one process exclude each other
// as well as writers in other processes.
func (s *Store) lockLabels() (unlock func(), err error) {
	f, err := atomicfile.OpenFile(filepath.Join(s.labelDir, labelsLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("eval: open labels lock: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := filelock.TryLock(f, true)
		if err == nil {
			return func() { _ = filelock.Unlock(f); _ = f.Close() }, nil
		}
		if !errors.Is(err, filelock.ErrWouldBlock) {
			_ = f.Close()
			return nil, fmt.Errorf("eval: lock labels: %w", err)
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, ErrBusy
		}
		time.Sleep(lockRetry)
	}
}

// Update is the store's one read-modify-write: under the labels lock it reads
// the latest entry for key (exists is false when there is none), calls fn, and
// appends what fn returns, validated and stamped as Put does. The read and the
// append share the lock, so no writer can land between them and a stale prev
// cannot overwrite a newer entry. An error from fn is returned as is and
// nothing is written. fn runs with the lock held: keep it pure (no I/O, no
// store calls, nothing slow); one that writes to the store gets ErrBusy after
// lockWait. fn must return an entry for key.
func (s *Store) Update(key posting.Key, fn func(prev Entry, exists bool) (Entry, error)) error {
	if s == nil {
		return errors.New("eval: no label store")
	}
	if err := s.update(key, fn); err != nil {
		return err
	}
	if s.AfterWrite != nil {
		s.AfterWrite()
	}
	return nil
}

func (s *Store) update(key posting.Key, fn func(prev Entry, exists bool) (Entry, error)) error {
	unlock, err := s.lockLabels()
	if err != nil {
		return err
	}
	defer unlock()
	all, totalLines, fileSize, bad, err := s.readLabels()
	if err != nil {
		return err
	}
	if bad > 0 {
		return fmt.Errorf("%w: %d malformed line(s) in %s", ErrCorrupt, bad, LabelsFile)
	}
	prev, exists := all[key]
	l, err := fn(prev, exists)
	if err != nil {
		return err
	}
	if l.Key != key {
		return fmt.Errorf("eval: update of %q returned an entry for %q", key, l.Key)
	}
	if l.V == 0 {
		l.V = SchemaVersion
	}
	// A set line carries no op, as in the labels.jsonl contract with
	// Lappi-decision (testdata/owner_labels_contract_labels.jsonl).
	if l.Op == opSet {
		l.Op = ""
	}
	if l.LabeledAt.IsZero() {
		l.LabeledAt = s.now().UTC()
	}
	if exists {
		first := prev.FirstLabeledAt
		if first.IsZero() {
			first = prev.LabeledAt
		}
		if !first.IsZero() {
			l.FirstLabeledAt = first
		}
	}
	if l.FirstLabeledAt.IsZero() {
		l.FirstLabeledAt = l.LabeledAt
	}
	if err := l.Validate(); err != nil {
		return err
	}
	return s.writeEntryLocked(all, totalLines, fileSize, l)
}

// Clear appends an op="clear" tombstone for key when key currently has a live
// label, and reports whether there was one. Clearing a key with no live label
// writes nothing and returns (false, nil). Like Update, Clear refuses to write
// if labels.jsonl contains any malformed line.
func (s *Store) Clear(key posting.Key) (bool, error) {
	if s == nil {
		return false, errors.New("eval: no label store")
	}
	if key == "" {
		return false, errors.New("eval: label has no key")
	}
	had, err := s.clear(key)
	if err != nil {
		return false, err
	}
	if had && s.AfterWrite != nil {
		s.AfterWrite()
	}
	return had, nil
}

func (s *Store) clear(key posting.Key) (bool, error) {
	unlock, err := s.lockLabels()
	if err != nil {
		return false, err
	}
	defer unlock()
	all, totalLines, fileSize, bad, err := s.readLabels()
	if err != nil {
		return false, err
	}
	if bad > 0 {
		return false, fmt.Errorf("%w: %d malformed line(s) in %s", ErrCorrupt, bad, LabelsFile)
	}
	if _, had := all[key]; !had {
		return false, nil
	}
	l := Entry{
		V:         SchemaVersion,
		Op:        opClear,
		Key:       key,
		LabeledAt: s.now().UTC(),
	}
	if err := l.Validate(); err != nil {
		return false, err
	}
	if err := s.writeEntryLocked(all, totalLines, fileSize, l); err != nil {
		return false, err
	}
	return true, nil
}

// writeEntryLocked appends l to labels.jsonl or atomically compacts the file
// to its post-write live entries when size or duplicate-line bounds would be
// exceeded. Caller must hold s.lockLabels().
func (s *Store) writeEntryLocked(all map[posting.Key]Entry, totalLines int, fileSize int64, l Entry) error {
	line, err := json.Marshal(l)
	if err != nil {
		return err
	}
	nextSize := fileSize + int64(len(line)) + 1
	nextLines := totalLines + 1
	if l.Op == opClear {
		delete(all, l.Key)
	} else {
		all[l.Key] = l
	}
	maxBytes := s.maxLabelsBytes()
	maxDup := s.maxDuplicateLines()
	duplicates := nextLines - len(all)
	if (maxBytes > 0 && nextSize > maxBytes) || (maxDup > 0 && duplicates > maxDup) {
		return s.compactLocked(s.labelsPath(), all, maxBytes)
	}
	return s.appendJSONLLine(s.labelsPath(), line)
}

// compactLocked atomically replaces path with one line per live entry, sorted
// by key. If maxBytes > 0 and the compacted payload still exceeds maxBytes,
// ErrFull is returned and path is left unchanged.
func (s *Store) compactLocked(path string, m map[posting.Key]Entry, maxBytes int64) error {
	keys := make([]posting.Key, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var buf bytes.Buffer
	for _, k := range keys {
		e := m[k]
		e.Key = k
		if e.V == 0 {
			e.V = SchemaVersion
		}
		if e.Op == opSet {
			e.Op = ""
		}
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("eval: compact %s: %w", filepath.Base(path), err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if maxBytes > 0 && int64(buf.Len()) > maxBytes {
		return fmt.Errorf("%w: compacted %s is %d bytes, max %d", ErrFull, filepath.Base(path), buf.Len(), maxBytes)
	}
	if err := atomicfile.Write(path, buf.Bytes()); err != nil {
		return fmt.Errorf("eval: compact %s: %w", filepath.Base(path), err)
	}
	return nil
}

// appendJSONLLine appends one JSONL line to path under the caller's lock,
// repairing a torn tail with a leading newline before syncing. A file this
// call creates has its directory entry synced too (atomicfile.SyncNew), so a
// crash cannot lose a log whose first line was reported written.
func (s *Store) appendJSONLLine(path string, line []byte) error {
	f, created, err := atomicfile.OpenAppend(path, os.O_APPEND)
	if err != nil {
		return fmt.Errorf("eval: open %s: %w", filepath.Base(path), err)
	}
	if created {
		if err := atomicfile.SyncNew(path); err != nil {
			_ = f.Close()
			return fmt.Errorf("eval: %w", err)
		}
	}
	torn, err := atomicfile.TornTail(f)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: %s: %w", filepath.Base(path), err)
	}
	if torn {
		line = append([]byte{'\n'}, line...)
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: write %s: %w", filepath.Base(path), err)
	}
	if err := atomicfile.Sync(f); err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: sync %s: %w", filepath.Base(path), err)
	}
	return f.Close()
}

// LabelHistory is the folded view of one posting key across every valid line
// in labels.jsonl: the latest Entry, the earliest effective first-labeled
// timestamp (FirstLabeledAt when set, else LabeledAt), and every distinct
// non-empty TextSHA256 seen for the key in sorted order.
type LabelHistory struct {
	Latest         Entry
	FirstLabeledAt time.Time
	TextSHA256s    []string
}

// Labels reads labels.jsonl in file order; the latest set line per key wins,
// an op="clear" tombstone removes the key from the live map, and FirstLabeledAt
// carries the earliest effective label timestamp across the key's history.
// Lines that are not valid entries (a torn tail, a hand edit, an unknown op)
// are skipped and counted, never silently merged. A missing file is an empty
// set; a missing store is an error, so a report built without one says its
// labels could not be read rather than showing an empty, valid-looking table.
func (s *Store) Labels() (map[posting.Key]Entry, int, error) {
	out, _, _, bad, err := s.readLabels()
	return out, bad, err
}

func (s *Store) readLabels() (map[posting.Key]Entry, int, int64, int, error) {
	hist, totalLines, fileSize, bad, err := s.readLabelHistories()
	if err != nil {
		return nil, totalLines, fileSize, bad, err
	}
	out := make(map[posting.Key]Entry, len(hist))
	for k, h := range hist {
		e := h.Latest
		if !h.FirstLabeledAt.IsZero() && (e.FirstLabeledAt.IsZero() || h.FirstLabeledAt.Before(e.FirstLabeledAt)) {
			e.FirstLabeledAt = h.FirstLabeledAt
		}
		out[k] = e
	}
	return out, totalLines, fileSize, bad, nil
}

// LabelHistories reads labels.jsonl and folds each key across all valid lines,
// returning its latest Entry, earliest first-labeled timestamp, and distinct
// labelled text_sha256 values. Malformed lines are skipped and counted, as in
// Labels.
func (s *Store) LabelHistories() (map[posting.Key]LabelHistory, int, error) {
	out, _, _, bad, err := s.readLabelHistories()
	return out, bad, err
}

func (s *Store) readLabelHistories() (map[posting.Key]LabelHistory, int, int64, int, error) {
	if s == nil {
		return nil, 0, 0, 0, errors.New("eval: no label store")
	}
	f, err := atomicfile.Open(s.labelsPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[posting.Key]LabelHistory{}, 0, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, 0, fmt.Errorf("eval: open labels: %w", err)
	}
	defer f.Close()
	var fileSize int64
	if st, err := f.Stat(); err == nil {
		fileSize = st.Size()
	}
	out := map[posting.Key]LabelHistory{}
	hashes := map[posting.Key]map[string]struct{}{}
	totalLines := 0
	bad := 0
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		line, tooLong, err := readLine(br, maxLabelLine)
		if len(strings.TrimSpace(line)) > 0 {
			totalLines++
			var l Entry
			if tooLong || json.Unmarshal([]byte(line), &l) != nil || l.V != SchemaVersion || l.Validate() != nil {
				bad++
			} else if l.Op == opClear {
				delete(out, l.Key)
				delete(hashes, l.Key)
			} else {
				h := out[l.Key]
				h.Latest = l
				cand := l.FirstLabeledAt
				if cand.IsZero() {
					cand = l.LabeledAt
				}
				if !cand.IsZero() {
					cand = cand.UTC()
					if h.FirstLabeledAt.IsZero() || cand.Before(h.FirstLabeledAt) {
						h.FirstLabeledAt = cand
					}
				}
				out[l.Key] = h
				if l.TextSHA256 != "" {
					set := hashes[l.Key]
					if set == nil {
						set = map[string]struct{}{}
						hashes[l.Key] = set
					}
					set[l.TextSHA256] = struct{}{}
				}
			}
		}
		if err == io.EOF {
			for k, set := range hashes {
				h := out[k]
				list := make([]string, 0, len(set))
				for sha := range set {
					list = append(list, sha)
				}
				slices.Sort(list)
				h.TextSHA256s = list
				out[k] = h
			}
			return out, totalLines, fileSize, bad, nil
		}
		if err != nil {
			return nil, totalLines, fileSize, bad, fmt.Errorf("eval: read labels: %w", err)
		}
	}
}

// LabelsAt reads the labels in labelDir as Labels does, for a caller that must
// not create anything (a dry run): it opens no store, so no directory is made.
func LabelsAt(labelDir string) (map[posting.Key]Entry, int, error) {
	return (&Store{labelDir: labelDir}).Labels()
}

// readLine returns one line without its newline, discarding bytes beyond max
// (tooLong then reports the cut). err is io.EOF with the final partial line.
func readLine(br *bufio.Reader, max int) (line string, tooLong bool, err error) {
	var b []byte
	for {
		chunk, isPrefix, e := br.ReadLine()
		if e != nil {
			return string(b), tooLong, e
		}
		if len(b)+len(chunk) > max {
			tooLong = true
		} else {
			b = append(b, chunk...)
		}
		if !isPrefix {
			return string(b), tooLong, nil
		}
	}
}

// HashText is the cache name for a description: posting.RawSHA256, the raw
// hash every reading's text binding uses.
func HashText(text string) string { return posting.RawSHA256(text) }

// PutText caches text under its sha256 (mode 0600) and returns the hash. An
// existing entry is left alone only when it holds exactly text; a damaged one
// (truncated, overwritten) is replaced. The write is atomic (temp file, then
// rename).
func (s *Store) PutText(text string) (string, error) {
	if len(text) > MaxTextBytes {
		return "", fmt.Errorf("eval: text is %d bytes, max %d", len(text), MaxTextBytes)
	}
	h := HashText(text)
	dst := filepath.Join(s.textDir, h)
	if st, err := os.Stat(dst); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(text)) {
		if b, err := atomicfile.ReadFile(dst); err == nil && string(b) == text {
			return h, nil
		}
	}
	if err := atomicfile.Write(dst, []byte(text)); err != nil {
		return "", fmt.Errorf("eval: cache text: %w", err)
	}
	return h, nil
}

// Text reads a cached description by hash. The hash is checked as 64 lowercase
// hex characters, so it cannot name a path outside the text directory.
func (s *Store) Text(hash string) (string, error) {
	if !validHash(hash) {
		return "", fmt.Errorf("eval: malformed text hash %q", hash)
	}
	b, err := atomicfile.ReadFile(filepath.Join(s.textDir, hash))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
