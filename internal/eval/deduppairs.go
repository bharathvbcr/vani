package eval

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// DedupSchemaVersion is the schema version for dedup pair labels, queues,
	// and snapshots, decoupled from eval.SchemaVersion so labels.jsonl schema
	// bumps never invalidate dedup_pairs.jsonl.
	DedupSchemaVersion = 1

	// DedupLabelsFile is the append-only hash-keyed dedup verdict log inside Store.labelDir.
	DedupLabelsFile = "dedup_pairs.jsonl"

	// DedupMaxBatch bounds one dedup draw or label session.
	DedupMaxBatch = 200

	dedupMaxDescBytes     = 256 << 10
	dedupMaxSnapshotBytes = 512 << 10
	dedupMaxLabelLine     = 4 << 10
	dedupMaxStratumBytes  = 64
	dedupMaxDiffLines     = 24
	dedupMaxLineRunes     = 140
	dedupMaxCrossPerRole  = 25
	dedupDefaultResamples = 500
	dedupMaxResamples     = 5000
)

// Verdicts accepted for labeled near-duplicate pairs.
const (
	DedupVerdictDuplicate = "duplicate"
	DedupVerdictDistinct  = "distinct"
	DedupVerdictSibling   = "sibling"
	DedupVerdictSkip      = "skip"
)

// Sampling strata produced by DrawDedupPairs.
const (
	StratumDupShingle        = "dup:shingle"
	StratumDupShingleBoard   = "dup:shingle-board"
	StratumDupBoardFit       = "dup:board-fit"
	StratumDupBoardTextFit   = "dup:board-text-fit"
	StratumDupExactIdentity  = "dup:exact-identity"
	StratumDupBoardSnippet   = "dup:board-snippet"
	StratumDupBoardMeta      = "dup:board-meta"
	StratumDupCandidate      = "candidate"
	StratumDupSibling        = "sibling"
	StratumNearMissCrossComp = "near_miss:cross_company"
)

// DedupStrata lists the dedup sampling strata in deterministic order.
var DedupStrata = []string{
	StratumDupShingle,
	StratumDupShingleBoard,
	StratumDupBoardFit,
	StratumDupBoardTextFit,
	StratumDupExactIdentity,
	StratumDupBoardSnippet,
	StratumDupBoardMeta,
	StratumDupCandidate,
	StratumDupSibling,
	StratumNearMissCrossComp,
}

var (
	// ErrTextDirInsideGit is returned when Store.textDir resolves inside a git repository.
	ErrTextDirInsideGit = errors.New("eval: refusing to write local dedup posting text inside a git repository")
	// ErrUnsafeDedupLabels is returned when dedup_pairs.jsonl fails privacy or schema validation.
	ErrUnsafeDedupLabels = errors.New("eval: dedup label file failed privacy check")
	// ErrMissingDedupText is returned when a local dedup posting snapshot is missing.
	ErrMissingDedupText = errors.New("eval: local dedup posting snapshot missing")
	// ErrDedupHashMismatch is returned when a local dedup posting snapshot's SHA-256 differs from its hash.
	ErrDedupHashMismatch = errors.New("eval: local dedup posting snapshot SHA-256 mismatch")
	// ErrReplayIncomplete is returned when AnnotateNearDuplicates cuts short (Partial) during pair replay.
	ErrReplayIncomplete = errors.New("eval: near-duplicate replay was cut short before completing")
)

// ValidDedupVerdict reports whether v is a legal dedup pair verdict.
func ValidDedupVerdict(v string) bool {
	switch v {
	case DedupVerdictDuplicate, DedupVerdictDistinct, DedupVerdictSibling, DedupVerdictSkip:
		return true
	}
	return false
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

func validDedupStratum(s string) bool {
	if s == "" || len(s) > dedupMaxStratumBytes {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == ':' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// DedupPairID returns the deterministic order-independent identifier for two snapshot hashes.
func DedupPairID(hashA, hashB string) string {
	lo, hi := CanonicalDedupHashes(hashA, hashB)
	sum := sha256.Sum256([]byte(lo + ":" + hi))
	return hex.EncodeToString(sum[:8])
}

// CanonicalDedupHashes returns (a, b) sorted lexicographically.
func CanonicalDedupHashes(hashA, hashB string) (string, string) {
	if hashB < hashA {
		return hashB, hashA
	}
	return hashA, hashB
}

// DedupPairLabel is one version-controlled line in labelDir/dedup_pairs.jsonl.
// It stores only content hashes, stratum metadata, and the human verdict —
// never job text, URLs, posting keys, or personal data.
type DedupPairLabel struct {
	V         int       `json:"v"`
	PairID    string    `json:"pair_id"`
	HashA     string    `json:"hash_a"`
	HashB     string    `json:"hash_b"`
	Stratum   string    `json:"stratum"`
	Verdict   string    `json:"verdict"`
	LabeledAt time.Time `json:"labeled_at"`
}

// Validate checks that e is well-formed.
func (e DedupPairLabel) Validate() error {
	if e.V != DedupSchemaVersion {
		return fmt.Errorf("eval: unsupported dedup label schema version %d", e.V)
	}
	if !validHash(e.HashA) || !validHash(e.HashB) {
		return errors.New("eval: malformed dedup snapshot hash")
	}
	if e.HashA == e.HashB {
		return errors.New("eval: dedup pair hashes must differ")
	}
	wantID := DedupPairID(e.HashA, e.HashB)
	if !validPairID(e.PairID) || e.PairID != wantID {
		return fmt.Errorf("eval: dedup pair_id %q does not match hashes (want %s)", e.PairID, wantID)
	}
	if !validDedupStratum(e.Stratum) {
		return fmt.Errorf("eval: invalid dedup stratum %q", e.Stratum)
	}
	if !ValidDedupVerdict(e.Verdict) {
		return fmt.Errorf("eval: invalid dedup verdict %q", e.Verdict)
	}
	if e.LabeledAt.IsZero() {
		return errors.New("eval: dedup labeled_at is required")
	}
	return nil
}

// DrawnDedupPair is one locally queued pair written to textDir.
type DrawnDedupPair struct {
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
func (d DrawnDedupPair) Validate() error {
	if d.V != DedupSchemaVersion {
		return fmt.Errorf("eval: unsupported drawn dedup schema version %d", d.V)
	}
	if !validHash(d.HashA) || !validHash(d.HashB) || d.HashA == d.HashB {
		return errors.New("eval: invalid drawn dedup pair hashes")
	}
	if d.PairID != DedupPairID(d.HashA, d.HashB) {
		return fmt.Errorf("eval: drawn dedup pair_id %q does not match hashes", d.PairID)
	}
	if !validDedupStratum(d.Stratum) {
		return fmt.Errorf("eval: invalid drawn dedup stratum %q", d.Stratum)
	}
	return nil
}

// DedupSnapshot is a sanitized local-only posting snapshot stored via
// Store.PutText under textDir/<sha256>. Owner marks and ledger annotations are
// omitted; URLs drop query/fragment/userinfo tokens; contact shapes are
// scrubbed. Status and FirstSeen are preserved so offline replay reproduces
// production near-duplicate status rules (e.g. a digested copy waiting on an
// undigested survivor) and nearDupRank tie-breaking.
type DedupSnapshot struct {
	V           int            `json:"v"`
	Key         posting.Key    `json:"key"`
	ATS         posting.ATS    `json:"ats"`
	Status      posting.Status `json:"status,omitempty"`
	FirstSeen   time.Time      `json:"first_seen,omitzero"`
	Company     string         `json:"company"`
	Title       string         `json:"title"`
	Location    string         `json:"location,omitempty"`
	Remote      bool           `json:"remote,omitempty"`
	Department  string         `json:"department,omitempty"`
	URL         string         `json:"url,omitempty"`
	ApplyURL    string         `json:"apply_url,omitempty"`
	PostedAt    time.Time      `json:"posted_at,omitzero"`
	UpdatedAt   time.Time      `json:"updated_at,omitzero"`
	SeenAt      time.Time      `json:"seen_at,omitzero"`
	SourceHost  string         `json:"source_host,omitempty"`
	Description string         `json:"description"`
}

// ToPosting converts s back to a posting.Posting for offline replay.
func (s DedupSnapshot) ToPosting() posting.Posting {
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

// replayStatus is the status a snapshot replays with. A Duplicate (a fold
// with no recorded origin) and an unknown status replay as Live. Dead and
// Dropped are kept: production leaves both out of its matching index
// (pipeline closed), so replaying one as Live would make a match production
// cannot make. The draw takes no pair holding one (closedForReplay).
func replayStatus(st posting.Status) posting.Status {
	switch st {
	case "", posting.Duplicate:
		return posting.Live
	default:
		if st.Valid() {
			return st
		}
		return posting.Live
	}
}

// snapshotStatus is the status r is replayed with: a folded copy replays with
// the status it had when the stage folded it (dup.from, written for a digested
// copy), and with Live when the fold recorded none.
func snapshotStatus(r ledger.Record) posting.Status {
	if r.Status == posting.Duplicate {
		from := posting.Status(r.Annotations[pipeline.DuplicateFromKey])
		if closedForReplay(from) {
			return posting.Live // the stage writes dup.from only for an open status
		}
		return replayStatus(from)
	}
	return replayStatus(r.Status)
}

// closedForReplay reports a status whose posting production no longer
// matches and whose status before it closed is not recorded, so a pair
// holding it cannot be replayed as production decided it.
func closedForReplay(st posting.Status) bool {
	return st == posting.Dead || st == posting.Dropped
}

// DedupSnapshotFromRecord builds a sanitized, bounded DedupSnapshot from a
// ledger record, preserving its replay status (a fold replays with its
// pre-fold status, see snapshotStatus) and FirstSeen timestamp.
func DedupSnapshotFromRecord(r ledger.Record) DedupSnapshot {
	p := r.Posting
	if p.Key == "" {
		p.Key = r.Key
	}
	firstSeen := r.FirstSeen.UTC()
	if firstSeen.IsZero() {
		firstSeen = p.SeenAt.UTC()
	}
	// Scrub before the cut: a cap that splits an email leaves a fragment the
	// scrubber no longer recognises.
	desc := fieldtriage.ScrubContacts(p.Description, "[redacted]")
	desc = truncateUTF8Bytes(desc, dedupMaxDescBytes)
	return DedupSnapshot{
		V:           DedupSchemaVersion,
		Key:         p.Key,
		ATS:         p.ATS,
		Status:      snapshotStatus(r),
		FirstSeen:   firstSeen,
		Company:     fieldtriage.ScrubContacts(strings.TrimSpace(p.Company), "[redacted]"),
		Title:       fieldtriage.ScrubContacts(strings.TrimSpace(p.Title), "[redacted]"),
		Location:    fieldtriage.ScrubContacts(strings.TrimSpace(p.Location), "[redacted]"),
		Remote:      p.Remote,
		Department:  fieldtriage.ScrubContacts(strings.TrimSpace(p.Department), "[redacted]"),
		URL:         sanitizeDedupURL(p.URL),
		ApplyURL:    sanitizeDedupURL(p.ApplyURL),
		PostedAt:    p.PostedAt.UTC(),
		UpdatedAt:   p.UpdatedAt.UTC(),
		SeenAt:      p.SeenAt.UTC(),
		SourceHost:  strings.ToLower(strings.TrimSpace(p.SourceHost)),
		Description: desc,
	}
}

// DedupSnapshotFromPosting builds a sanitized, bounded DedupSnapshot from p
// with Status Live.
func DedupSnapshotFromPosting(p posting.Posting) DedupSnapshot {
	return DedupSnapshotFromRecord(ledger.Record{
		Key:       p.Key,
		Status:    posting.Live,
		Posting:   p,
		FirstSeen: p.SeenAt,
	})
}

// sanitizeDedupURL is raw in joburl's normal form: scheme, host and path,
// with userinfo, fragment and every query parameter dropped except the
// job-naming ones (joburl.IDParams, such as gh_jid) the matcher's exact
// identity is keyed on. An unusable link is "".
func sanitizeDedupURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	n, err := joburl.Normalize(raw)
	if err != nil {
		return ""
	}
	return n
}

func dedupURLHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// evalSymlinksExisting resolves symlinks on dir, or on its deepest existing
// ancestor if dir does not yet exist, then re-joins the remaining segments.
func evalSymlinksExisting(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	cur := abs
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// CheckOutsideGitRepo refuses any directory whose resolved physical path sits
// inside a git repository (detected by walking ancestors for a .git entry).
func CheckOutsideGitRepo(dir string) error {
	if dir == "" {
		return errors.New("eval: text directory is required")
	}
	resolved, err := evalSymlinksExisting(dir)
	if err != nil {
		return fmt.Errorf("eval: resolve text dir: %w", err)
	}
	cur := resolved
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return fmt.Errorf("%w: %s (found .git in %s)", ErrTextDirInsideGit, resolved, cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

func (s *Store) dedupLabelsPath() string { return filepath.Join(s.labelDir, DedupLabelsFile) }

func (s *Store) dedupDrawnPath() string {
	key := s.labelDir
	if resolved, err := evalSymlinksExisting(s.labelDir); err == nil {
		key = resolved
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(s.textDir, "dedup_drawn_"+hex.EncodeToString(sum[:8])+".jsonl")
}

// PutDedupSnapshot atomically writes a sanitized DedupSnapshot into s.textDir
// via Store.PutText (mode 0600) after verifying s.textDir resolves outside any
// git repository.
func (s *Store) PutDedupSnapshot(snap DedupSnapshot) (string, error) {
	if s == nil {
		return "", errors.New("eval: no label store")
	}
	if err := CheckOutsideGitRepo(s.textDir); err != nil {
		return "", err
	}
	if snap.V == 0 {
		snap.V = DedupSchemaVersion
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", fmt.Errorf("eval: marshal dedup snapshot: %w", err)
	}
	if len(raw) > dedupMaxSnapshotBytes {
		return "", fmt.Errorf("eval: dedup snapshot is %d bytes, max %d", len(raw), dedupMaxSnapshotBytes)
	}
	return s.PutText(string(raw))
}

// LoadDedupSnapshot reads a DedupSnapshot via Store.Text and verifies its SHA-256.
func (s *Store) LoadDedupSnapshot(hash string) (DedupSnapshot, error) {
	if s == nil {
		return DedupSnapshot{}, errors.New("eval: no label store")
	}
	if !validHash(hash) {
		return DedupSnapshot{}, fmt.Errorf("eval: malformed dedup snapshot hash %q", hash)
	}
	raw, err := s.Text(hash)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DedupSnapshot{}, fmt.Errorf("%w: %s", ErrMissingDedupText, hash)
		}
		return DedupSnapshot{}, fmt.Errorf("eval: read dedup snapshot %s: %w", hash, err)
	}
	if len(raw) > dedupMaxSnapshotBytes {
		return DedupSnapshot{}, fmt.Errorf("eval: dedup snapshot %s is %d bytes, max %d", hash, len(raw), dedupMaxSnapshotBytes)
	}
	if got := HashText(raw); got != hash {
		return DedupSnapshot{}, fmt.Errorf("%w: expected %s, got %s", ErrDedupHashMismatch, hash, got)
	}
	var snap DedupSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return DedupSnapshot{}, fmt.Errorf("eval: decode dedup snapshot %s: %w", hash, err)
	}
	return snap, nil
}

// WriteDrawnDedupPairs atomically writes the drawn queue scoped to s.labelDir inside s.textDir.
func (s *Store) WriteDrawnDedupPairs(pairs []DrawnDedupPair) error {
	if s == nil {
		return errors.New("eval: no label store")
	}
	if err := CheckOutsideGitRepo(s.textDir); err != nil {
		return err
	}
	var buf bytes.Buffer
	for i, p := range pairs {
		if err := p.Validate(); err != nil {
			return err
		}
		line, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("eval: marshal drawn dedup pair: %w", err)
		}
		if len(line) > dedupMaxLabelLine {
			return fmt.Errorf("eval: drawn dedup pair %d exceeds %d bytes", i+1, dedupMaxLabelLine)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := atomicfile.Write(s.dedupDrawnPath(), buf.Bytes()); err != nil {
		return fmt.Errorf("eval: write drawn dedup queue: %w", err)
	}
	return nil
}

// LoadDrawnDedupPairs reads the drawn dedup queue for s.labelDir from s.textDir.
func (s *Store) LoadDrawnDedupPairs() ([]DrawnDedupPair, error) {
	if s == nil {
		return nil, errors.New("eval: no label store")
	}
	f, err := atomicfile.Open(s.dedupDrawnPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eval: open drawn dedup queue: %w", err)
	}
	defer f.Close()
	var out []DrawnDedupPair
	br := bufio.NewReaderSize(f, 64<<10)
	lineNo := 0
	for {
		line, tooLong, err := readLine(br, dedupMaxLabelLine)
		lineNo++
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			if tooLong {
				return nil, fmt.Errorf("eval: drawn queue line %d exceeds %d bytes", lineNo, dedupMaxLabelLine)
			}
			var dp DrawnDedupPair
			if derr := decodeSingleJSON(trimmed, &dp); derr != nil {
				return nil, fmt.Errorf("eval: drawn queue line %d: %w", lineNo, derr)
			}
			if verr := dp.Validate(); verr != nil {
				return nil, fmt.Errorf("eval: drawn queue line %d: %w", lineNo, verr)
			}
			out = append(out, dp)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("eval: read drawn dedup queue: %w", err)
		}
	}
}

var (
	forbiddenDedupKeyRE = regexp.MustCompile(`"(description|title|company|url|apply_url|location|email|phone|text|body|notes|marks|name)"\s*:`)
	dedupRawEmailRE     = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	dedupRawURLRE       = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
)

func decodeSingleJSON(trimmed string, dst any) error {
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("trailing data after JSON object")
	}
	return nil
}

func checkDedupLabelPrivacy(line string, lineNo int) error {
	if !utf8.ValidString(line) {
		return fmt.Errorf("%w: %s:%d invalid UTF-8", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo)
	}
	if forbiddenDedupKeyRE.MatchString(line) {
		return fmt.Errorf("%w: %s:%d contains forbidden raw text field", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo)
	}
	if dedupRawEmailRE.MatchString(line) || dedupRawURLRE.MatchString(line) {
		return fmt.Errorf("%w: %s:%d contains email or URL pattern", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo)
	}
	var fields map[string]any
	if err := decodeSingleJSON(line, &fields); err != nil {
		return fmt.Errorf("%w: %s:%d: %v", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo, err)
	}
	for k, v := range fields {
		if k == "hash_a" || k == "hash_b" || k == "pair_id" || k == "labeled_at" {
			continue
		}
		if s, ok := v.(string); ok && fieldtriage.PersonalShape(s) {
			return fmt.Errorf("%w: %s:%d field %q contains personal data pattern", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo, k)
		}
	}
	return nil
}

// LoadDedupLabels reads and validates every line in s.labelDir/dedup_pairs.jsonl,
// failing closed on unknown/raw-text fields, trailing tokens, or personal data.
// Latest entry per PairID wins. A final line with no newline that does not
// validate is an append a crash cut short: it is left out (see
// loadDedupLabels), and the next append removes it.
func (s *Store) LoadDedupLabels() ([]DedupPairLabel, map[string]DedupPairLabel, error) {
	out, byID, _, err := s.loadDedupLabels()
	return out, byID, err
}

// loadDedupLabels is LoadDedupLabels that also reports torn: the file ended in
// an unterminated line that is not a valid verdict, which was left out. Every
// appended verdict ends in a newline written with it, so only an interrupted
// append leaves such a tail; a malformed line that does end in a newline is a
// committed row and still fails closed.
func (s *Store) loadDedupLabels() (_ []DedupPairLabel, _ map[string]DedupPairLabel, torn bool, _ error) {
	if s == nil {
		return nil, nil, false, errors.New("eval: no label store")
	}
	f, err := atomicfile.Open(s.dedupLabelsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, map[string]DedupPairLabel{}, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("eval: open %s: %w", DedupLabelsFile, err)
	}
	defer f.Close()
	unterminated, err := atomicfile.TornTail(f)
	if err != nil {
		return nil, nil, false, fmt.Errorf("eval: %s: %w", DedupLabelsFile, err)
	}

	byID := map[string]DedupPairLabel{}
	var order []string
	br := bufio.NewReaderSize(f, 64<<10)
	lineNo := 0
	for {
		line, tooLong, err := readLine(br, dedupMaxLabelLine)
		lineNo++
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			e, perr := parseDedupLabelLine(trimmed, lineNo, tooLong)
			if perr != nil {
				if unterminated && err == nil {
					if _, peekErr := br.Peek(1); peekErr == io.EOF {
						torn = true // the unterminated final line: an interrupted append
						continue
					}
				}
				return nil, nil, false, perr
			}
			if _, seen := byID[e.PairID]; !seen {
				order = append(order, e.PairID)
			}
			byID[e.PairID] = e
		}
		if err == io.EOF {
			out := make([]DedupPairLabel, 0, len(order))
			for _, id := range order {
				out = append(out, byID[id])
			}
			return out, byID, torn, nil
		}
		if err != nil {
			return nil, nil, false, fmt.Errorf("eval: read %s: %w", DedupLabelsFile, err)
		}
	}
}

// parseDedupLabelLine checks and decodes one non-empty verdict line.
func parseDedupLabelLine(trimmed string, lineNo int, tooLong bool) (DedupPairLabel, error) {
	if tooLong {
		return DedupPairLabel{}, fmt.Errorf("%w: %s:%d exceeds %d bytes", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo, dedupMaxLabelLine)
	}
	if perr := checkDedupLabelPrivacy(trimmed, lineNo); perr != nil {
		return DedupPairLabel{}, perr
	}
	var e DedupPairLabel
	if derr := decodeSingleJSON(trimmed, &e); derr != nil {
		return DedupPairLabel{}, fmt.Errorf("%w: %s:%d: %v", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo, derr)
	}
	if verr := e.Validate(); verr != nil {
		return DedupPairLabel{}, fmt.Errorf("%w: %s:%d: %v", ErrUnsafeDedupLabels, DedupLabelsFile, lineNo, verr)
	}
	return e, nil
}

// cutTornDedupTail truncates the label log after its last newline, removing
// an interrupted append's partial line. The caller holds the labels lock and
// has just seen the tail fail to validate (loadDedupLabels' torn).
func (s *Store) cutTornDedupTail() error {
	path := s.dedupLabelsPath()
	f, err := atomicfile.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("eval: open %s: %w", DedupLabelsFile, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: %s: %w", DedupLabelsFile, err)
	}
	cut, off := int64(0), st.Size()
	buf := make([]byte, 4096)
	for off > 0 {
		n := min(int64(len(buf)), off)
		off -= n
		if _, err := f.ReadAt(buf[:n], off); err != nil {
			_ = f.Close()
			return fmt.Errorf("eval: read %s: %w", DedupLabelsFile, err)
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			cut = off + int64(i) + 1
			break
		}
	}
	if err := f.Truncate(cut); err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: cut the torn tail of %s: %w", DedupLabelsFile, err)
	}
	if err := atomicfile.Sync(f); err != nil {
		_ = f.Close()
		return fmt.Errorf("eval: sync %s: %w", DedupLabelsFile, err)
	}
	return f.Close()
}

// AppendDedupLabel validates e and durably appends it to s.labelDir/dedup_pairs.jsonl.
func (s *Store) AppendDedupLabel(e DedupPairLabel) error {
	_, err := s.appendDedupLabel(e, false)
	return err
}

// AppendDedupLabelIfUnlabeled appends e only if e.PairID is not already labeled.
// It returns written=false, err=nil when another session already labeled the pair.
func (s *Store) AppendDedupLabelIfUnlabeled(e DedupPairLabel) (bool, error) {
	return s.appendDedupLabel(e, true)
}

func (s *Store) appendDedupLabel(e DedupPairLabel, onlyIfUnlabeled bool) (bool, error) {
	if s == nil {
		return false, errors.New("eval: no label store")
	}
	e.HashA, e.HashB = CanonicalDedupHashes(e.HashA, e.HashB)
	if e.V == 0 {
		e.V = DedupSchemaVersion
	}
	if e.PairID == "" && validHash(e.HashA) && validHash(e.HashB) {
		e.PairID = DedupPairID(e.HashA, e.HashB)
	}
	if e.LabeledAt.IsZero() {
		e.LabeledAt = s.now().UTC()
	}
	if err := e.Validate(); err != nil {
		return false, err
	}
	line, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	if err := checkDedupLabelPrivacy(string(line), 0); err != nil {
		return false, err
	}

	unlock, err := s.lockLabels()
	if err != nil {
		return false, err
	}
	defer unlock()

	_, existing, torn, err := s.loadDedupLabels()
	if err != nil {
		return false, err
	}
	if torn {
		if err := s.cutTornDedupTail(); err != nil {
			return false, err
		}
	}
	if onlyIfUnlabeled {
		if _, ok := existing[e.PairID]; ok {
			return false, nil
		}
	}
	if err := s.appendJSONLLine(s.dedupLabelsPath(), line); err != nil {
		return false, err
	}
	return true, nil
}

// --- Stratified Draw ---

// DedupDrawOptions controls DrawDedupPairs.
type DedupDrawOptions struct {
	N    int
	Seed int64
	Now  time.Time
}

// DedupDrawResult summarizes a DrawDedupPairs run.
type DedupDrawResult struct {
	Seed          int64            `json:"seed"`
	Requested     int              `json:"requested"`
	DrawnCount    int              `json:"drawn"`
	PoolByStratum map[string]int   `json:"pool_by_stratum"`
	ByStratum     map[string]int   `json:"by_stratum"`
	Drawn         []DrawnDedupPair `json:"-"`
}

type dedupCandidate struct {
	a, b    ledger.Record
	stratum string
	method  string
	sortKey string
}

// DrawDedupPairs deterministically draws up to opts.N unlabeled pairs across
// DedupStrata from a read-only ledger snapshot, saves sanitized snapshots and
// the drawn queue into s.textDir, and leaves s.labelDir untouched.
func DrawDedupPairs(recs []ledger.Record, s *Store, opts DedupDrawOptions) (DedupDrawResult, error) {
	if s == nil {
		return DedupDrawResult{}, errors.New("eval: no label store")
	}
	if opts.N < 1 || opts.N > DedupMaxBatch {
		return DedupDrawResult{}, fmt.Errorf("eval: draw n must be in 1..%d", DedupMaxBatch)
	}
	if err := CheckOutsideGitRepo(s.textDir); err != nil {
		return DedupDrawResult{}, err
	}
	_, labeled, err := s.LoadDedupLabels()
	if err != nil {
		return DedupDrawResult{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = s.now().UTC()
	}
	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}

	pools := buildDedupPools(recs, byKey)
	poolCounts := make(map[string]int, len(DedupStrata))
	for _, st := range DedupStrata {
		poolCounts[st] = len(pools[st])
	}

	rng := rand.New(rand.NewSource(opts.Seed))
	for _, st := range DedupStrata {
		cands := pools[st]
		slices.SortFunc(cands, func(x, y dedupCandidate) int { return cmp.Compare(x.sortKey, y.sortKey) })
		rng.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
		pools[st] = cands
	}

	var drawn []DrawnDedupPair
	byStratum := make(map[string]int, len(DedupStrata))
	seenPairs := make(map[string]bool, len(labeled)+opts.N)
	for id := range labeled {
		seenPairs[id] = true
	}
	cursors := make(map[string]int, len(DedupStrata))

	for len(drawn) < opts.N {
		progress := false
		for _, st := range DedupStrata {
			if len(drawn) >= opts.N {
				break
			}
			cands := pools[st]
			for cursors[st] < len(cands) {
				c := cands[cursors[st]]
				cursors[st]++
				snapA := DedupSnapshotFromRecord(c.a)
				snapB := DedupSnapshotFromRecord(c.b)
				hashA, err := dedupSnapshotHash(snapA)
				if err != nil {
					continue
				}
				hashB, err := dedupSnapshotHash(snapB)
				if err != nil || hashA == hashB {
					continue
				}
				hashA, hashB = CanonicalDedupHashes(hashA, hashB)
				pairID := DedupPairID(hashA, hashB)
				if seenPairs[pairID] {
					continue
				}
				if _, err := s.PutDedupSnapshot(snapA); err != nil {
					return DedupDrawResult{}, err
				}
				if _, err := s.PutDedupSnapshot(snapB); err != nil {
					return DedupDrawResult{}, err
				}
				seenPairs[pairID] = true
				drawn = append(drawn, DrawnDedupPair{
					V:       DedupSchemaVersion,
					PairID:  pairID,
					HashA:   hashA,
					HashB:   hashB,
					Stratum: st,
					Method:  c.method,
					Seed:    opts.Seed,
					DrawnAt: now.UTC(),
				})
				byStratum[st]++
				progress = true
				break
			}
		}
		if !progress {
			break
		}
	}

	if err := s.WriteDrawnDedupPairs(drawn); err != nil {
		return DedupDrawResult{}, err
	}
	return DedupDrawResult{
		Seed:          opts.Seed,
		Requested:     opts.N,
		DrawnCount:    len(drawn),
		PoolByStratum: poolCounts,
		ByStratum:     byStratum,
		Drawn:         drawn,
	}, nil
}

func dedupSnapshotHash(snap DedupSnapshot) (string, error) {
	if snap.V == 0 {
		snap.V = DedupSchemaVersion
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	if len(raw) > dedupMaxSnapshotBytes {
		return "", fmt.Errorf("eval: snapshot exceeds %d bytes", dedupMaxSnapshotBytes)
	}
	return HashText(string(raw)), nil
}

func buildDedupPools(recs []ledger.Record, byKey map[posting.Key]ledger.Record) map[string][]dedupCandidate {
	pools := make(map[string][]dedupCandidate, len(DedupStrata))
	seen := map[string]bool{}
	add := func(st, method string, a, b ledger.Record) {
		if a.Key == b.Key || a.BodyEvicted || b.BodyEvicted || closedForReplay(a.Status) || closedForReplay(b.Status) {
			return
		}
		lo, hi := string(a.Key), string(b.Key)
		if hi < lo {
			lo, hi = hi, lo
		}
		sk := st + "|" + lo + "|" + hi
		if seen[sk] {
			return
		}
		seen[sk] = true
		pools[st] = append(pools[st], dedupCandidate{
			a: a, b: b, stratum: st, method: method, sortKey: sk,
		})
	}

	for _, r := range recs {
		if r.Status == posting.Duplicate {
			if target, ok := byKey[posting.Key(r.Annotations[pipeline.DuplicateOfKey])]; ok {
				method := r.Annotations[pipeline.AnnDupMethod]
				if st := dupMethodToStratum(method); st != "" {
					add(st, method, target, r)
				}
			}
			continue
		}
		if candKey := r.Annotations[pipeline.AnnDupCandidateOf]; candKey != "" {
			if target, ok := byKey[posting.Key(candKey)]; ok {
				add(StratumDupCandidate, "candidate", target, r)
			}
		}
		if sibKey := r.Annotations[pipeline.AnnDupSiblingOf]; sibKey != "" {
			if target, ok := byKey[posting.Key(sibKey)]; ok {
				add(StratumDupSibling, "sibling", target, r)
			}
		}
	}

	// Cross-company near-misses: same normalized title across distinct companies.
	roleGroups := map[string][]ledger.Record{}
	for _, r := range recs {
		if closedForReplay(r.Status) || r.Status == posting.Duplicate || r.BodyEvicted {
			continue
		}
		title := normSimple(r.Posting.Title)
		comp := normSimple(r.Posting.Company)
		if title == "" || comp == "" || len(strings.Fields(r.Posting.Description)) < pipeline.NearDupMinWords {
			continue
		}
		roleGroups[title] = append(roleGroups[title], r)
	}
	roles := make([]string, 0, len(roleGroups))
	for role := range roleGroups {
		roles = append(roles, role)
	}
	slices.Sort(roles)
	for _, role := range roles {
		grp := roleGroups[role]
		slices.SortFunc(grp, func(x, y ledger.Record) int { return cmp.Compare(x.Key, y.Key) })
		added := 0
		for i := 0; i < len(grp) && added < dedupMaxCrossPerRole; i++ {
			ci := normSimple(grp[i].Posting.Company)
			for j := i + 1; j < len(grp) && added < dedupMaxCrossPerRole; j++ {
				if ci == normSimple(grp[j].Posting.Company) {
					continue
				}
				add(StratumNearMissCrossComp, "near_miss", grp[i], grp[j])
				added++
			}
		}
	}
	return pools
}

func dupMethodToStratum(method string) string {
	switch method {
	case pipeline.DupMethodShingle:
		return StratumDupShingle
	case pipeline.DupMethodShingleBoard:
		return StratumDupShingleBoard
	case pipeline.DupMethodBoardFit:
		return StratumDupBoardFit
	case pipeline.DupMethodBoardTextFit:
		return StratumDupBoardTextFit
	case pipeline.DupMethodExactIdentity:
		return StratumDupExactIdentity
	case pipeline.DupMethodBoardSnippet:
		return StratumDupBoardSnippet
	case pipeline.DupMethodBoardMeta:
		return StratumDupBoardMeta
	default:
		return ""
	}
}

func normSimple(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

// --- Interactive Labeling ---

// LabelDedupPairs walks the drawn queue for s interactively, displays sanitized
// pair metadata + bounded description diff, and appends hash-keyed verdicts to
// s.labelDir/dedup_pairs.jsonl.
func LabelDedupPairs(in io.Reader, out io.Writer, s *Store, maxN int) (int, error) {
	if s == nil {
		return 0, errors.New("eval: no label store")
	}
	if maxN < 1 || maxN > DedupMaxBatch {
		return 0, fmt.Errorf("eval: label n must be in 1..%d", DedupMaxBatch)
	}
	drawn, err := s.LoadDrawnDedupPairs()
	if err != nil {
		return 0, err
	}
	_, labeled, err := s.LoadDedupLabels()
	if err != nil {
		return 0, err
	}
	var queue []DrawnDedupPair
	for _, dp := range drawn {
		if _, ok := labeled[dp.PairID]; ok {
			continue
		}
		queue = append(queue, dp)
		if len(queue) >= maxN {
			break
		}
	}
	if len(queue) == 0 {
		fmt.Fprintln(out, "nothing to label: no unlabeled drawn dedup pairs")
		return 0, nil
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 1024), maxInputLine)
	written := 0
	for i, dp := range queue {
		snapA, err := s.LoadDedupSnapshot(dp.HashA)
		if err != nil {
			return written, err
		}
		snapB, err := s.LoadDedupSnapshot(dp.HashB)
		if err != nil {
			return written, err
		}
		renderDedupPairCard(out, i+1, len(queue), dp, snapA, snapB)
		verdict, quit, err := askDedupVerdict(sc, out)
		if err != nil {
			return written, err
		}
		if quit {
			fmt.Fprintf(out, "Stopped; %d dedup label(s) written.\n", written)
			return written, nil
		}
		ok, err := s.AppendDedupLabelIfUnlabeled(DedupPairLabel{
			V:         DedupSchemaVersion,
			PairID:    dp.PairID,
			HashA:     dp.HashA,
			HashB:     dp.HashB,
			Stratum:   dp.Stratum,
			Verdict:   verdict,
			LabeledAt: s.now().UTC(),
		})
		if err != nil {
			return written, err
		}
		if !ok {
			fmt.Fprintf(out, "Skipped pair %s (already labeled by another session).\n", dp.PairID)
			continue
		}
		written++
	}
	fmt.Fprintf(out, "Done; %d dedup label(s) written.\n", written)
	return written, nil
}

func renderDedupPairCard(out io.Writer, idx, total int, dp DrawnDedupPair, a, b DedupSnapshot) {
	fmt.Fprintf(out, "\n=== Pair %d/%d  [%s]  id=%s ===\n", idx, total, plain(dp.Stratum), dp.PairID)
	fmt.Fprintf(out, "  A: %s | %s | %s | host=%s\n",
		plain(a.Company), plain(a.Title), plain(a.Location), plain(dedupURLHost(a.URL)))
	fmt.Fprintf(out, "  B: %s | %s | %s | host=%s\n",
		plain(b.Company), plain(b.Title), plain(b.Location), plain(dedupURLHost(b.URL)))
	fmt.Fprintln(out, "Description diff (bounded):")
	for _, line := range boundedDescDiff(a.Description, b.Description) {
		fmt.Fprintln(out, "  "+line)
	}
}

func boundedDescDiff(descA, descB string) []string {
	linesA := splitCleanLines(descA)
	linesB := splitCleanLines(descB)
	setA := make(map[string]bool, len(linesA))
	setB := make(map[string]bool, len(linesB))
	for _, l := range linesA {
		setA[l] = true
	}
	for _, l := range linesB {
		setB[l] = true
	}
	var out []string
	shared := 0
	for _, l := range linesA {
		if setB[l] {
			shared++
		}
	}
	out = append(out, fmt.Sprintf("(%d shared lines; A=%d lines, B=%d lines)", shared, len(linesA), len(linesB)))
	for _, l := range linesA {
		if !setB[l] && len(out) < dedupMaxDiffLines {
			out = append(out, "- "+clipRunes(l, dedupMaxLineRunes))
		}
	}
	for _, l := range linesB {
		if !setA[l] && len(out) < dedupMaxDiffLines {
			out = append(out, "+ "+clipRunes(l, dedupMaxLineRunes))
		}
	}
	if len(out) == 1 {
		if slices.Equal(linesA, linesB) {
			out = append(out, "(descriptions identical)")
		} else {
			out = append(out, "(same lines; their order or repeats differ)")
		}
	}
	return out
}

func splitCleanLines(s string) []string {
	var out []string
	for _, raw := range strings.Split(plain(s), "\n") {
		if line := strings.TrimSpace(raw); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-3]) + "..."
}

func askDedupVerdict(sc *bufio.Scanner, out io.Writer) (verdict string, quit bool, err error) {
	fmt.Fprintln(out, "Verdict: 1/d) duplicate   2/n) distinct   3/b) sibling   s) skip   q) quit")
	for {
		fmt.Fprint(out, "verdict> ")
		if !sc.Scan() {
			if e := sc.Err(); e != nil {
				return "", false, fmt.Errorf("eval: read dedup verdict: %w", e)
			}
			return "", true, nil
		}
		switch strings.ToLower(strings.TrimSpace(sc.Text())) {
		case "1", "d", DedupVerdictDuplicate:
			return DedupVerdictDuplicate, false, nil
		case "2", "n", DedupVerdictDistinct:
			return DedupVerdictDistinct, false, nil
		case "3", "b", DedupVerdictSibling:
			return DedupVerdictSibling, false, nil
		case "s", DedupVerdictSkip:
			return DedupVerdictSkip, false, nil
		case "q", "quit":
			return "", true, nil
		default:
			fmt.Fprintln(out, "Not an option; enter 1/d, 2/n, 3/b, s or q.")
		}
	}
}

// --- Offline Replay Scoring ---

// DedupScoreOptions controls ScoreDedupPairs.
type DedupScoreOptions struct {
	Resamples int
	Seed      int64
}

// MetricCI is a point estimate with a 95% percentile bootstrap confidence
// interval. Undefined marks a rate with no denominator (precision with no
// predicted duplicate, recall with no labelled duplicate): its numbers are 0
// and mean nothing. The interval is taken over the resamples where the rate is
// defined.
type MetricCI struct {
	Value     float64 `json:"value"`
	Low       float64 `json:"low"`
	High      float64 `json:"high"`
	Undefined bool    `json:"undefined,omitempty"`
}

// dedupRateSet is one sample's five rates and whether each has a denominator.
type dedupRateSet struct {
	vals [5]float64
	ok   [5]bool
}

// DedupMetrics summarizes binary duplicate classification metrics.
type DedupMetrics struct {
	N              int      `json:"n"`
	TP             int      `json:"tp"`
	FP             int      `json:"fp"`
	FN             int      `json:"fn"`
	TN             int      `json:"tn"`
	Precision      MetricCI `json:"precision"`
	Recall         MetricCI `json:"recall"`
	F1             MetricCI `json:"f1"`
	FalseMergeRate MetricCI `json:"false_merge_rate"`
	FalseSplitRate MetricCI `json:"false_split_rate"`
}

// DedupScoreReport is the output of ScoreDedupPairs.
type DedupScoreReport struct {
	TotalLabels int `json:"total_labels"`
	ScoredPairs int `json:"scored_pairs"`
	Skipped     int `json:"skipped"`
	Resamples   int `json:"resamples"`
	// TornTail says the label log ended in an incomplete verdict (an
	// interrupted append) that was left out; the next label run removes it.
	TornTail  bool                    `json:"torn_tail,omitempty"`
	Overall   DedupMetrics            `json:"overall"`
	ByStratum map[string]DedupMetrics `json:"by_stratum"`
}

// ReplayDedupPair replays two snapshots in an isolated in-memory ledger through
// pipeline.AnnotateNearDuplicates, preserving each snapshot's ledger Status and
// FirstSeen timestamp so production status rules (such as a digested copy
// waiting for an undigested survivor) and nearDupRank ordering are faithfully
// reproduced. It fails closed if AnnotateNearDuplicates returns Partial=true.
//
// It scores the matcher on the pair alone: postings outside the pair are not
// replayed. One consequence is exact identity: production declines to match a
// job-board copy by a link two open employer postings both claim, but the
// replay sees only the claimant in the pair, so it can fold a copy production
// left alone (such a copy is drawn only as a cross-company near-miss, since
// production writes no annotation for it).
//
// It scores the matcher with owner protection off: production's Protected
// (the owner's marks) and WorkedOn callbacks are not replayed, so a copy the
// owner protected, which production keeps as a candidate, replays as a
// duplicate. That is the matcher's decision; keeping the copy is the owner's.
func ReplayDedupPair(ctx context.Context, a, b DedupSnapshot) (predictedDup bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	mem := newDedupMemLedger()
	baseNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	pa, pb := a.ToPosting(), b.ToPosting()
	if pa.Key == "" {
		pa.Key = "eval:a:1"
	}
	if pb.Key == "" || pb.Key == pa.Key {
		pb.Key = "eval:b:2"
	}
	atA := a.FirstSeen.UTC()
	if atA.IsZero() {
		atA = baseNow
	}
	atB := b.FirstSeen.UTC()
	if atB.IsZero() {
		atB = baseNow.Add(time.Minute)
	}
	runAt := baseNow.Add(2 * time.Minute)
	if atA.After(runAt) {
		runAt = atA.Add(time.Minute)
	}
	if atB.After(runAt) {
		runAt = atB.Add(time.Minute)
	}
	if err := mem.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: atA, Key: pa.Key, Status: replayStatus(a.Status), Posting: &pa,
	}); err != nil {
		return false, fmt.Errorf("eval: replay append a: %w", err)
	}
	if err := mem.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: atB, Key: pb.Key, Status: replayStatus(b.Status), Posting: &pb,
	}); err != nil {
		return false, fmt.Errorf("eval: replay append b: %w", err)
	}
	rep, err := pipeline.AnnotateNearDuplicates(ctx, mem, runAt, pipeline.NearDupOptions{})
	if err != nil {
		return false, fmt.Errorf("eval: replay neardup: %w", err)
	}
	if rep.Partial {
		return false, ErrReplayIncomplete
	}
	return rep.Duplicates > 0, nil
}

// ScoreDedupPairs verifies all local snapshots referenced by s.labelDir/dedup_pairs.jsonl,
// replays each non-skip pair through the real near-duplicate matcher, and computes
// overall and per-stratum metrics with 95% bootstrap confidence intervals.
func ScoreDedupPairs(ctx context.Context, s *Store, opts DedupScoreOptions) (DedupScoreReport, error) {
	if s == nil {
		return DedupScoreReport{}, errors.New("eval: no label store")
	}
	resamples := opts.Resamples
	if resamples <= 0 {
		resamples = dedupDefaultResamples
	}
	if resamples > dedupMaxResamples {
		return DedupScoreReport{}, fmt.Errorf("eval: resamples %d exceeds max %d", resamples, dedupMaxResamples)
	}
	if resamples == 1 {
		return DedupScoreReport{}, errors.New("eval: resamples must be 0 (the default) or at least 2: one resample is no bootstrap interval")
	}
	labels, _, torn, err := s.loadDedupLabels()
	if err != nil {
		return DedupScoreReport{}, err
	}
	type obs struct {
		stratum string
		truth   bool
		pred    bool
	}
	var observations []obs
	skipped := 0
	for _, l := range labels {
		if err := ctx.Err(); err != nil {
			return DedupScoreReport{}, err
		}
		snapA, err := s.LoadDedupSnapshot(l.HashA)
		if err != nil {
			return DedupScoreReport{}, err
		}
		snapB, err := s.LoadDedupSnapshot(l.HashB)
		if err != nil {
			return DedupScoreReport{}, err
		}
		if l.Verdict == DedupVerdictSkip {
			skipped++
			continue
		}
		pred, err := ReplayDedupPair(ctx, snapA, snapB)
		if err != nil {
			return DedupScoreReport{}, err
		}
		observations = append(observations, obs{
			stratum: l.Stratum,
			truth:   l.Verdict == DedupVerdictDuplicate,
			pred:    pred,
		})
	}

	rng := rand.New(rand.NewSource(opts.Seed))
	compute := func(items []obs) DedupMetrics {
		tp, fp, fn, tn := 0, 0, 0, 0
		for _, o := range items {
			switch {
			case o.truth && o.pred:
				tp++
			case !o.truth && o.pred:
				fp++
			case o.truth && !o.pred:
				fn++
			default:
				tn++
			}
		}
		point := dedupRates(tp, fp, fn, tn)
		var cis [5]MetricCI
		for k := range cis {
			v := point.vals[k]
			cis[k] = MetricCI{Value: v, Low: v, High: v, Undefined: !point.ok[k]}
		}
		m := DedupMetrics{N: len(items), TP: tp, FP: fp, FN: fn, TN: tn}
		set := func() {
			m.Precision, m.Recall, m.F1, m.FalseMergeRate, m.FalseSplitRate = cis[0], cis[1], cis[2], cis[3], cis[4]
		}
		if len(items) == 0 || resamples < 2 {
			set()
			return m
		}
		var boot [5][]float64
		for b := 0; b < resamples; b++ {
			btp, bfp, bfn, btn := 0, 0, 0, 0
			for range items {
				o := items[rng.Intn(len(items))]
				switch {
				case o.truth && o.pred:
					btp++
				case !o.truth && o.pred:
					bfp++
				case o.truth && !o.pred:
					bfn++
				default:
					btn++
				}
			}
			rs := dedupRates(btp, bfp, bfn, btn)
			for k := range boot {
				if rs.ok[k] {
					boot[k] = append(boot[k], rs.vals[k])
				}
			}
		}
		for k := range cis {
			if cis[k].Undefined {
				continue
			}
			if lo, hi, ok := percentileInterval(boot[k]); ok {
				cis[k].Low, cis[k].High = lo, hi
			}
		}
		set()
		return m
	}

	byStratumObs := map[string][]obs{}
	for _, o := range observations {
		byStratumObs[o.stratum] = append(byStratumObs[o.stratum], o)
	}
	strata := make([]string, 0, len(byStratumObs))
	for st := range byStratumObs {
		strata = append(strata, st)
	}
	slices.Sort(strata)
	byStratum := make(map[string]DedupMetrics, len(strata))
	for _, st := range strata {
		byStratum[st] = compute(byStratumObs[st])
	}
	return DedupScoreReport{
		TotalLabels: len(labels),
		ScoredPairs: len(observations),
		Skipped:     skipped,
		Resamples:   resamples,
		TornTail:    torn,
		Overall:     compute(observations),
		ByStratum:   byStratum,
	}, nil
}

// dedupRates is precision, recall, F1, false-merge rate and false-split rate,
// in that order, each with whether it has a denominator. F1 is
// 2TP/(2TP+FP+FN), defined whenever that denominator is: a missed duplicate
// with nothing predicted (TP=FP=0, FN=1) is F1 0, though precision is
// undefined.
func dedupRates(tp, fp, fn, tn int) dedupRateSet {
	var r dedupRateSet
	if tp+fp > 0 {
		r.vals[0], r.ok[0] = float64(tp)/float64(tp+fp), true
	}
	if tp+fn > 0 {
		r.vals[1], r.ok[1] = float64(tp)/float64(tp+fn), true
		r.vals[4], r.ok[4] = float64(fn)/float64(tp+fn), true
	}
	if d := 2*tp + fp + fn; d > 0 {
		r.vals[2], r.ok[2] = float64(2*tp)/float64(d), true
	}
	if fp+tn > 0 {
		r.vals[3], r.ok[3] = float64(fp)/float64(fp+tn), true
	}
	return r
}

// FormatDedupScoreReport formats r as a concise plain-text table.
func FormatDedupScoreReport(r DedupScoreReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dedup pair evaluation (%d scored, %d skipped, %d total, %d bootstrap resamples)\n",
		r.ScoredPairs, r.Skipped, r.TotalLabels, r.Resamples)
	fmt.Fprintf(&b, "  %-24s %4s %4s %4s %4s %4s  %-19s  %-19s  %-19s  %-19s  %-19s\n",
		"STRATUM", "N", "TP", "FP", "FN", "TN", "PRECISION (95%CI)", "RECALL (95%CI)", "F1 (95%CI)", "FALSE_MERGE", "FALSE_SPLIT")
	fmtCI := func(c MetricCI) string {
		if c.Undefined {
			return "n/a"
		}
		return fmt.Sprintf("%.3f [%.2f,%.2f]", c.Value, c.Low, c.High)
	}
	writeRow := func(name string, m DedupMetrics) {
		fmt.Fprintf(&b, "  %-24s %4d %4d %4d %4d %4d  %-19s  %-19s  %-19s  %-19s  %-19s\n",
			name, m.N, m.TP, m.FP, m.FN, m.TN,
			fmtCI(m.Precision), fmtCI(m.Recall), fmtCI(m.F1), fmtCI(m.FalseMergeRate), fmtCI(m.FalseSplitRate))
	}
	if r.TornTail {
		fmt.Fprintf(&b, "  note: %s ended in an incomplete verdict (an interrupted write); it was left out, and the next label run removes it\n", DedupLabelsFile)
	}
	writeRow("OVERALL", r.Overall)
	strata := make([]string, 0, len(r.ByStratum))
	for st := range r.ByStratum {
		strata = append(strata, st)
	}
	slices.Sort(strata)
	for _, st := range strata {
		writeRow(st, r.ByStratum[st])
	}
	return b.String()
}

// dedupMemLedger is an in-memory ledger.Ledger for isolated pair replay.
type dedupMemLedger struct {
	recs map[posting.Key]ledger.Record
}

func newDedupMemLedger() *dedupMemLedger {
	return &dedupMemLedger{recs: map[posting.Key]ledger.Record{}}
}

func (m *dedupMemLedger) Append(ctx context.Context, ev ledger.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rec := m.recs[ev.Key]
	if rec.Key == "" {
		rec.Key = ev.Key
		rec.Annotations = map[string]string{}
	}
	if rec.Annotations == nil {
		rec.Annotations = map[string]string{}
	}
	if ev.Posting != nil {
		rec.Posting = *ev.Posting
	}
	if rec.FirstSeen.IsZero() {
		rec.FirstSeen = ev.At
	}
	if ev.Status != "" {
		rec.Status = ev.Status
	}
	for k, v := range ev.Annotations {
		if v == "" {
			delete(rec.Annotations, k)
		} else {
			rec.Annotations[k] = v
		}
	}
	rec.LastEvent = ev.At
	m.recs[ev.Key] = rec
	return nil
}

func (m *dedupMemLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	for _, ev := range evs {
		if err := m.Append(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func (m *dedupMemLedger) Get(key posting.Key) (ledger.Record, bool) {
	r, ok := m.recs[key]
	return r, ok
}

func (m *dedupMemLedger) All() []ledger.Record {
	out := make([]ledger.Record, 0, len(m.recs))
	for _, r := range m.recs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b ledger.Record) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

func (m *dedupMemLedger) Close() error { return nil }
