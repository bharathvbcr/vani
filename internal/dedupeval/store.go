// Package dedupeval implements Vani's split-storage pair-labeling and offline
// near-duplicate evaluation harness.
//
// Human verdicts, pair content hashes, and stratum tags live in version-
// controlled JSONL (e.g. eval/dedup_pairs/labels.jsonl), while raw posting
// snapshots and the drawn queue stay exclusively in local VANI_STATE_DIR/eval/dedup_text/.
// Label files never hold job descriptions, URLs, posting keys, owner marks, or
// personal data, and Store refuses to write local posting text inside a git
// repository root.
package dedupeval

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// SchemaVersion is the labels.jsonl and drawn.jsonl line schema version.
	SchemaVersion = 1

	// LabelsFile is the append-only hash-keyed verdict log inside labelDir.
	LabelsFile = "labels.jsonl"
	// DrawnFile is the local queue of drawn pairs inside textDir.
	DrawnFile = "drawn.jsonl"

	// MaxBatch bounds one draw or label session, matching cmd/vani maxLabelBatch.
	MaxBatch = 200

	// MaxDescriptionBytes bounds the description read and stored per posting
	// snapshot (matching pipeline.NearDupFullTextMaxBytes).
	MaxDescriptionBytes = 256 << 10
	// MaxSnapshotBytes bounds a single local posting snapshot JSON file.
	MaxSnapshotBytes = 512 << 10
	// maxLabelLine bounds one JSONL line in labels.jsonl or drawn.jsonl.
	maxLabelLine = 4 << 10
	// maxStratumBytes bounds a stratum name.
	maxStratumBytes = 64

	labelsLockFile = "labels.lock"
	lockRetry      = 5 * time.Millisecond
)

var lockWait = 10 * time.Second

// Verdicts accepted for labeled posting pairs.
const (
	VerdictDuplicate = "duplicate"
	VerdictDistinct  = "distinct"
	VerdictSibling   = "sibling"
	VerdictSkip      = "skip"
)

// Sampling strata produced by Draw.
const (
	StratumDupShingle         = "dup:shingle"
	StratumDupShingleBoard    = "dup:shingle-board"
	StratumDupBoardFit        = "dup:board-fit"
	StratumDupBoardTextFit    = "dup:board-text-fit"
	StratumCandidate          = "candidate"
	StratumSibling            = "sibling"
	StratumNearMissCrossComp  = "near_miss:cross_company"
)

// AllStrata lists the strata in fixed deterministic order.
var AllStrata = []string{
	StratumDupShingle,
	StratumDupShingleBoard,
	StratumDupBoardFit,
	StratumDupBoardTextFit,
	StratumCandidate,
	StratumSibling,
	StratumNearMissCrossComp,
}

var (
	// ErrBusy is returned when the labels flock cannot be acquired in time.
	ErrBusy = errors.New("dedupeval: labels are locked by another writer")
	// ErrInsideGitRepo is returned when textDir sits inside a git repository.
	ErrInsideGitRepo = errors.New("dedupeval: refusing to write local posting text inside a git repository")
	// ErrUnsafeLabelFile is returned when a target label file contains raw text
	// fields, unknown fields, or personal data patterns.
	ErrUnsafeLabelFile = errors.New("dedupeval: label file failed privacy check")
	// ErrMissingText is returned when a local posting snapshot is missing.
	ErrMissingText = errors.New("dedupeval: local posting snapshot missing")
	// ErrHashMismatch is returned when a local posting snapshot's SHA-256 does
	// not match the committed label hash.
	ErrHashMismatch = errors.New("dedupeval: local posting snapshot SHA-256 mismatch")
)

// ValidVerdict reports whether v is a legal pair verdict.
func ValidVerdict(v string) bool {
	switch v {
	case VerdictDuplicate, VerdictDistinct, VerdictSibling, VerdictSkip:
		return true
	}
	return false
}

// ValidHash reports whether h is a 64-character lowercase hex SHA-256 digest.
func ValidHash(h string) bool {
	if len(h) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validPairID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validStratum(s string) bool {
	if s == "" || len(s) > maxStratumBytes {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == ':' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// PairIDFor returns the deterministic canonical pair identifier for two content
// hashes (order-independent).
func PairIDFor(hashA, hashB string) string {
	lo, hi := hashA, hashB
	if hi < lo {
		lo, hi = hi, lo
	}
	sum := sha256.Sum256([]byte(lo + ":" + hi))
	return hex.EncodeToString(sum[:8])
}

// CanonicalHashOrder returns (a, b) sorted lexicographically so pair hashes are
// independent of draw direction.
func CanonicalHashOrder(hashA, hashB string) (string, string) {
	if hashB < hashA {
		return hashB, hashA
	}
	return hashA, hashB
}

// LabelEntry is one version-controlled line in labels.jsonl. It stores only
// content hashes, stratum metadata, and the human verdict — never job text,
// URLs, keys, or personal data.
type LabelEntry struct {
	V         int       `json:"v"`
	PairID    string    `json:"pair_id"`
	HashA     string    `json:"hash_a"`
	HashB     string    `json:"hash_b"`
	Stratum   string    `json:"stratum"`
	Verdict   string    `json:"verdict"`
	LabeledAt time.Time `json:"labeled_at"`
}

// Validate checks that e is well-formed and contains no unexpected fields or
// personal data shapes.
func (e LabelEntry) Validate() error {
	if e.V != SchemaVersion {
		return fmt.Errorf("dedupeval: unsupported schema version %d", e.V)
	}
	if !ValidHash(e.HashA) {
		return fmt.Errorf("dedupeval: malformed hash_a %q", e.HashA)
	}
	if !ValidHash(e.HashB) {
		return fmt.Errorf("dedupeval: malformed hash_b %q", e.HashB)
	}
	if e.HashA == e.HashB {
		return errors.New("dedupeval: hash_a and hash_b must differ")
	}
	wantID := PairIDFor(e.HashA, e.HashB)
	if !validPairID(e.PairID) || e.PairID != wantID {
		return fmt.Errorf("dedupeval: pair_id %q does not match hashes (want %s)", e.PairID, wantID)
	}
	if !validStratum(e.Stratum) {
		return fmt.Errorf("dedupeval: invalid stratum %q", e.Stratum)
	}
	if !ValidVerdict(e.Verdict) {
		return fmt.Errorf("dedupeval: invalid verdict %q", e.Verdict)
	}
	if e.LabeledAt.IsZero() {
		return errors.New("dedupeval: labeled_at is required")
	}
	return nil
}

// DrawnPair is one locally queued pair written to textDir/drawn.jsonl.
type DrawnPair struct {
	V       int       `json:"v"`
	PairID  string    `json:"pair_id"`
	HashA   string    `json:"hash_a"`
	HashB   string    `json:"hash_b"`
	Stratum string    `json:"stratum"`
	Method  string    `json:"method,omitempty"`
	Seed    int64     `json:"seed"`
	DrawnAt time.Time `json:"drawn_at"`
}

// Validate checks that d is well-formed.
func (d DrawnPair) Validate() error {
	if d.V != SchemaVersion {
		return fmt.Errorf("dedupeval: unsupported drawn schema version %d", d.V)
	}
	if !ValidHash(d.HashA) || !ValidHash(d.HashB) {
		return errors.New("dedupeval: malformed drawn pair hash")
	}
	if d.HashA == d.HashB {
		return errors.New("dedupeval: drawn pair hashes must differ")
	}
	if d.PairID != PairIDFor(d.HashA, d.HashB) {
		return fmt.Errorf("dedupeval: drawn pair_id %q does not match hashes", d.PairID)
	}
	if !validStratum(d.Stratum) {
		return fmt.Errorf("dedupeval: invalid drawn stratum %q", d.Stratum)
	}
	return nil
}

// PostingSnapshot is the local-only snapshot stored under textDir/<sha256>.json.
// Owner marks and ledger annotations are stripped; URLs have query parameters
// and fragments removed; descriptions are bounded and contact-scrubbed.
type PostingSnapshot struct {
	V           int           `json:"v"`
	Key         posting.Key   `json:"key"`
	ATS         posting.ATS   `json:"ats"`
	Company     string        `json:"company"`
	Title       string        `json:"title"`
	Location    string        `json:"location,omitempty"`
	Remote      bool          `json:"remote,omitempty"`
	Department  string        `json:"department,omitempty"`
	URL         string        `json:"url,omitempty"`
	ApplyURL    string        `json:"apply_url,omitempty"`
	PostedAt    time.Time     `json:"posted_at,omitzero"`
	UpdatedAt   time.Time     `json:"updated_at,omitzero"`
	SeenAt      time.Time     `json:"seen_at,omitzero"`
	SourceHost  string        `json:"source_host,omitempty"`
	Description string        `json:"description"`
}

// ToPosting converts the snapshot back into a posting.Posting for replay.
func (s PostingSnapshot) ToPosting() posting.Posting {
	return posting.Posting{
		Key:         s.Key,
		ATS:         s.ATS,
		Company:     s.Company,
		Title:       s.Title,
		Location:    s.Location,
		Remote:      s.Remote,
		Department:  s.Department,
		URL:         s.URL,
		ApplyURL:    s.ApplyURL,
		PostedAt:    s.PostedAt,
		UpdatedAt:   s.UpdatedAt,
		SeenAt:      s.SeenAt,
		SourceHost:  s.SourceHost,
		Description: s.Description,
	}
}

// SnapshotFromPosting builds a sanitized, bounded PostingSnapshot from p.
// Owner marks/annotations are never included; URLs drop query/fragment tokens;
// contact shapes (emails, phone numbers) are scrubbed from descriptions.
func SnapshotFromPosting(p posting.Posting) PostingSnapshot {
	desc := truncateUTF8(p.Description, MaxDescriptionBytes)
	desc = fieldtriage.ScrubContacts(desc, "[redacted]")
	return PostingSnapshot{
		V:           SchemaVersion,
		Key:         p.Key,
		ATS:         p.ATS,
		Company:     fieldtriage.ScrubContacts(strings.TrimSpace(p.Company), "[redacted]"),
		Title:       fieldtriage.ScrubContacts(strings.TrimSpace(p.Title), "[redacted]"),
		Location:    fieldtriage.ScrubContacts(strings.TrimSpace(p.Location), "[redacted]"),
		Remote:      p.Remote,
		Department:  fieldtriage.ScrubContacts(strings.TrimSpace(p.Department), "[redacted]"),
		URL:         SanitizeURL(p.URL),
		ApplyURL:    SanitizeURL(p.ApplyURL),
		PostedAt:    p.PostedAt.UTC(),
		UpdatedAt:   p.UpdatedAt.UTC(),
		SeenAt:      p.SeenAt.UTC(),
		SourceHost:  strings.ToLower(strings.TrimSpace(p.SourceHost)),
		Description: desc,
	}
}

// SanitizeURL strips query strings, fragments, and userinfo from an http(s) URL
// so query tokens or tracking secrets are never persisted. Non-http(s) or
// unparseable URLs return "".
func SanitizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if u.Host == "" {
		return ""
	}
	clean := url.URL{
		Scheme: scheme,
		Host:   strings.ToLower(u.Host),
		Path:   u.Path,
	}
	return clean.String()
}

// URLHost returns only the lowercase host of a URL, or "" if unavailable.
func URLHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// Store manages split storage: hash-keyed verdicts in labelDir and local
// posting text snapshots in textDir.
type Store struct {
	labelDir string
	textDir  string
	Now      func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// CheckOutsideGitRepo refuses any directory located inside a git repository
// (detected by walking up ancestors for a .git directory or file).
func CheckOutsideGitRepo(dir string) error {
	if dir == "" {
		return errors.New("dedupeval: text directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("dedupeval: resolve text dir: %w", err)
	}
	cur := abs
	for {
		gitPath := filepath.Join(cur, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return fmt.Errorf("%w: %s (found .git in %s)", ErrInsideGitRepo, abs, cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// NewStore opens a split store. It refuses if textDir is inside a git
// repository root. Directories are created on demand (labelDir 0755, textDir
// 0700).
func NewStore(labelDir, textDir string) (*Store, error) {
	if labelDir == "" || textDir == "" {
		return nil, errors.New("dedupeval: label and text directories are required")
	}
	if err := CheckOutsideGitRepo(textDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(labelDir, 0o755); err != nil {
		return nil, fmt.Errorf("dedupeval: label dir: %w", err)
	}
	if err := os.MkdirAll(textDir, 0o700); err != nil {
		return nil, fmt.Errorf("dedupeval: text dir: %w", err)
	}
	return &Store{labelDir: labelDir, textDir: textDir}, nil
}

// OpenReadOnly returns a Store for reading without creating directories.
func OpenReadOnly(labelDir, textDir string) (*Store, error) {
	if labelDir == "" || textDir == "" {
		return nil, errors.New("dedupeval: label and text directories are required")
	}
	return &Store{labelDir: labelDir, textDir: textDir}, nil
}

// LabelDir returns the label directory path.
func (s *Store) LabelDir() string { return s.labelDir }

// TextDir returns the local text directory path.
func (s *Store) TextDir() string { return s.textDir }

func (s *Store) labelsPath() string { return filepath.Join(s.labelDir, LabelsFile) }
func (s *Store) drawnPath() string  { return filepath.Join(s.textDir, DrawnFile) }

func marshalSnapshot(snap PostingSnapshot) ([]byte, error) {
	if snap.V == 0 {
		snap.V = SchemaVersion
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: marshal snapshot: %w", err)
	}
	if len(raw) > MaxSnapshotBytes {
		return nil, fmt.Errorf("dedupeval: snapshot is %d bytes, max %d", len(raw), MaxSnapshotBytes)
	}
	return raw, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// PutSnapshot atomically writes a sanitized PostingSnapshot to
// textDir/<sha256>.json (mode 0600) and returns its SHA-256 hex digest.
func (s *Store) PutSnapshot(snap PostingSnapshot) (string, error) {
	if err := CheckOutsideGitRepo(s.textDir); err != nil {
		return "", err
	}
	raw, err := marshalSnapshot(snap)
	if err != nil {
		return "", err
	}
	hash := sha256Hex(raw)
	dst := filepath.Join(s.textDir, hash+".json")
	if _, err := os.Stat(dst); err == nil {
		return hash, nil
	}
	if err := atomicfile.Write(dst, raw); err != nil {
		return "", fmt.Errorf("dedupeval: write snapshot: %w", err)
	}
	return hash, nil
}

// LoadSnapshot reads textDir/<hash>.json and verifies its SHA-256 against hash.
// It fails with ErrMissingText if absent and ErrHashMismatch if corrupted.
func (s *Store) LoadSnapshot(hash string) (PostingSnapshot, error) {
	if !ValidHash(hash) {
		return PostingSnapshot{}, fmt.Errorf("dedupeval: malformed snapshot hash %q", hash)
	}
	path := filepath.Join(s.textDir, hash+".json")
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PostingSnapshot{}, fmt.Errorf("%w: %s (expected %s)", ErrMissingText, hash, path)
		}
		return PostingSnapshot{}, fmt.Errorf("dedupeval: stat snapshot %s: %w", hash, err)
	}
	if info.Size() > MaxSnapshotBytes {
		return PostingSnapshot{}, fmt.Errorf("dedupeval: snapshot %s is %d bytes, max %d", hash, info.Size(), MaxSnapshotBytes)
	}
	raw, err := atomicfile.ReadFile(path)
	if err != nil {
		return PostingSnapshot{}, fmt.Errorf("dedupeval: read snapshot %s: %w", hash, err)
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	if got != hash {
		return PostingSnapshot{}, fmt.Errorf("%w: expected %s, got %s (%s)", ErrHashMismatch, hash, got, path)
	}
	var snap PostingSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return PostingSnapshot{}, fmt.Errorf("dedupeval: decode snapshot %s: %w", hash, err)
	}
	return snap, nil
}

// WriteDrawn atomically writes the drawn pair queue to textDir/drawn.jsonl.
func (s *Store) WriteDrawn(pairs []DrawnPair) error {
	if err := CheckOutsideGitRepo(s.textDir); err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, p := range pairs {
		if err := p.Validate(); err != nil {
			return err
		}
		line, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("dedupeval: marshal drawn pair: %w", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := atomicfile.Write(s.drawnPath(), buf.Bytes()); err != nil {
		return fmt.Errorf("dedupeval: write drawn queue: %w", err)
	}
	return nil
}

// LoadDrawn reads textDir/drawn.jsonl. Returns nil, nil if the file does not exist.
func (s *Store) LoadDrawn() ([]DrawnPair, error) {
	f, err := atomicfile.Open(s.drawnPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("dedupeval: open drawn queue: %w", err)
	}
	defer f.Close()
	var out []DrawnPair
	br := bufio.NewReaderSize(f, 64<<10)
	lineNo := 0
	for {
		line, tooLong, err := readBoundedLine(br, maxLabelLine)
		lineNo++
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			if tooLong {
				return nil, fmt.Errorf("dedupeval: drawn.jsonl:%d exceeds %d bytes", lineNo, maxLabelLine)
			}
			var dp DrawnPair
			dec := json.NewDecoder(strings.NewReader(trimmed))
			dec.DisallowUnknownFields()
			if derr := dec.Decode(&dp); derr != nil {
				return nil, fmt.Errorf("dedupeval: drawn.jsonl:%d: %w", lineNo, derr)
			}
			if verr := dp.Validate(); verr != nil {
				return nil, fmt.Errorf("dedupeval: drawn.jsonl:%d: %w", lineNo, verr)
			}
			out = append(out, dp)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("dedupeval: read drawn queue: %w", err)
		}
	}
}

// forbiddenLabelKeyRE matches JSON field names that must never appear in a
// committed label file (raw descriptions, titles, URLs, personal data).
var forbiddenLabelKeyRE = regexp.MustCompile(`"(description|title|company|url|apply_url|location|email|phone|text|body|notes|marks|name)"\s*:`)

var (
	rawEmailRE = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	rawURLRE   = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
)

// checkLabelLinePrivacy enforces fail-closed privacy on a raw JSONL line from
// labels.jsonl without false-positiving on valid 64-hex SHA-256 digests or
// RFC3339 timestamps.
func checkLabelLinePrivacy(line string, lineNo int) error {
	if !utf8.ValidString(line) {
		return fmt.Errorf("%w: labels.jsonl:%d contains invalid UTF-8", ErrUnsafeLabelFile, lineNo)
	}
	if forbiddenLabelKeyRE.MatchString(line) {
		return fmt.Errorf("%w: labels.jsonl:%d contains forbidden raw text field", ErrUnsafeLabelFile, lineNo)
	}
	if rawEmailRE.MatchString(line) || rawURLRE.MatchString(line) {
		return fmt.Errorf("%w: labels.jsonl:%d contains email or URL pattern", ErrUnsafeLabelFile, lineNo)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err == nil {
		for k, v := range fields {
			if k == "hash_a" || k == "hash_b" || k == "pair_id" || k == "labeled_at" {
				continue
			}
			if s, ok := v.(string); ok && fieldtriage.PersonalShape(s) {
				return fmt.Errorf("%w: labels.jsonl:%d field %q contains personal data pattern", ErrUnsafeLabelFile, lineNo, k)
			}
		}
	}
	return nil
}

// LoadLabels reads and validates every line in labelDir/labels.jsonl, failing
// closed on any unknown field, raw description field, personal data pattern, or
// malformed line. Latest entry per PairID wins. Returns nil map (empty) if the
// file does not exist yet.
func (s *Store) LoadLabels() ([]LabelEntry, map[string]LabelEntry, error) {
	if s == nil {
		return nil, nil, errors.New("dedupeval: no label store")
	}
	f, err := atomicfile.Open(s.labelsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, map[string]LabelEntry{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("dedupeval: open labels: %w", err)
	}
	defer f.Close()

	byID := map[string]LabelEntry{}
	var order []string
	br := bufio.NewReaderSize(f, 64<<10)
	lineNo := 0
	for {
		line, tooLong, err := readBoundedLine(br, maxLabelLine)
		lineNo++
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			if tooLong {
				return nil, nil, fmt.Errorf("%w: labels.jsonl:%d exceeds %d bytes", ErrUnsafeLabelFile, lineNo, maxLabelLine)
			}
			if perr := checkLabelLinePrivacy(trimmed, lineNo); perr != nil {
				return nil, nil, perr
			}
			var e LabelEntry
			dec := json.NewDecoder(strings.NewReader(trimmed))
			dec.DisallowUnknownFields()
			if derr := dec.Decode(&e); derr != nil {
				return nil, nil, fmt.Errorf("%w: labels.jsonl:%d: %v", ErrUnsafeLabelFile, lineNo, derr)
			}
			if verr := e.Validate(); verr != nil {
				return nil, nil, fmt.Errorf("dedupeval: labels.jsonl:%d: %w", lineNo, verr)
			}
			if _, seen := byID[e.PairID]; !seen {
				order = append(order, e.PairID)
			}
			byID[e.PairID] = e
		}
		if err == io.EOF {
			entries := make([]LabelEntry, 0, len(order))
			for _, id := range order {
				entries = append(entries, byID[id])
			}
			return entries, byID, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("dedupeval: read labels: %w", err)
		}
	}
}

func (s *Store) lockLabels() (func(), error) {
	f, err := atomicfile.OpenFile(filepath.Join(s.labelDir, labelsLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: open labels lock: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := filelock.TryLock(f, true)
		if err == nil {
			return func() { _ = filelock.Unlock(f); _ = f.Close() }, nil
		}
		if !errors.Is(err, filelock.ErrWouldBlock) {
			_ = f.Close()
			return nil, fmt.Errorf("dedupeval: lock labels: %w", err)
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, ErrBusy
		}
		time.Sleep(lockRetry)
	}
}

// PutLabel validates e, verifies the existing labels.jsonl passes privacy
// checks (failing closed if corrupted or unsafe), and appends e atomically
// under flock with fsync.
func (s *Store) PutLabel(e LabelEntry) error {
	if s == nil {
		return errors.New("dedupeval: no label store")
	}
	if e.V == 0 {
		e.V = SchemaVersion
	}
	e.HashA, e.HashB = CanonicalHashOrder(e.HashA, e.HashB)
	if e.PairID == "" {
		e.PairID = PairIDFor(e.HashA, e.HashB)
	}
	if e.LabeledAt.IsZero() {
		e.LabeledAt = s.now().UTC()
	}
	if err := e.Validate(); err != nil {
		return err
	}
	unlock, err := s.lockLabels()
	if err != nil {
		return err
	}
	defer unlock()

	// Fail closed if the existing target label file is unsafe or malformed.
	if _, _, err := s.LoadLabels(); err != nil {
		return err
	}

	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("dedupeval: marshal label: %w", err)
	}
	if err := checkLabelLinePrivacy(string(line), 0); err != nil {
		return err
	}
	f, err := atomicfile.OpenFile(s.labelsPath(), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("dedupeval: open labels: %w", err)
	}
	torn, err := atomicfile.TornTail(f)
	if err != nil {
		f.Close()
		return fmt.Errorf("dedupeval: labels: %w", err)
	}
	if torn {
		line = append([]byte{'\n'}, line...)
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		f.Close()
		return fmt.Errorf("dedupeval: write label: %w", err)
	}
	if err := atomicfile.Sync(f); err != nil {
		f.Close()
		return fmt.Errorf("dedupeval: sync labels: %w", err)
	}
	return f.Close()
}

func readBoundedLine(br *bufio.Reader, max int) (line string, tooLong bool, err error) {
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

// sanitizeTerminal strips control characters (keeping newlines and tabs when
// multiline is true) so untrusted posting text cannot inject terminal escapes.
func sanitizeTerminal(s string, multiline bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			b.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
