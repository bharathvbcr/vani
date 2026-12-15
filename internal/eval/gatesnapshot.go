package eval

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// GateSnapshotVersion is the schema version of a local owner replay snapshot.
const GateSnapshotVersion = 1

// ErrInsideGitRepo is returned when a snapshot or baseline write targets a path
// inside a Git repository tree. Owner snapshots must stay in the local Vani
// state directory and never enter a repository checkout.
var ErrInsideGitRepo = errors.New("eval: refusing to write owner snapshot or baseline inside a Git repository tree")

// HashPostingKey returns the lower-case hex SHA-256 of a posting key. Hashing
// the key strips board tokens and company slugs so only an opaque identifier
// enters the local replay snapshot.
func HashPostingKey(k posting.Key) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

// RefuseInsideGitRepo returns ErrInsideGitRepo if path (or any symlinked
// ancestor of path) lies inside a directory tree containing a .git entry.
func RefuseInsideGitRepo(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("eval: empty target path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("eval: resolve path: %w", err)
	}
	// Resolve symlinks on the deepest existing ancestor so a symlink pointing
	// into a Git repo cannot bypass the check.
	resolved := resolveExistingAncestor(abs)
	if hasGitAncestor(abs) || hasGitAncestor(resolved) {
		return fmt.Errorf("%w: %s", ErrInsideGitRepo, path)
	}
	return nil
}

func resolveExistingAncestor(abs string) string {
	cur := abs
	var tail []string
	for {
		if realPath, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realPath = filepath.Join(realPath, tail[i])
			}
			return realPath
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func hasGitAncestor(abs string) bool {
	dir := abs
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// ScrubbedSlot is a privacy-scrubbed mirror of jobinsight.Slot containing only
// allowlisted enum values, numeric probabilities, and sanitized backend IDs.
type ScrubbedSlot struct {
	Value         string  `json:"value,omitempty"`
	Answered      bool    `json:"answered,omitempty"`
	P             float64 `json:"p,omitempty"`
	HasP          bool    `json:"has_p,omitempty"`
	Disagree      bool    `json:"disagree,omitempty"`
	ShadowBackend string  `json:"shadow_backend,omitempty"`
	Backend       string  `json:"backend,omitempty"`
}

// ScrubbedPenalty is a privacy-scrubbed mirror of jobinsight.Penalty. It keeps
// only the slot name and confidence metadata, never rule values.
type ScrubbedPenalty struct {
	Name string       `json:"name"`
	Slot ScrubbedSlot `json:"slot"`
}

// ScrubbedCompanyMarks mirrors jobinsight.CompanyMarks as counts only.
type ScrubbedCompanyMarks struct {
	Liked  int `json:"liked,omitempty"`
	Hidden int `json:"hidden,omitempty"`
}

// ScrubbedInputs is a strictly numeric and enum-only mirror of
// jobinsight.Inputs. It never carries job titles, descriptions, company names,
// URLs, resume text, or personal notes.
type ScrubbedInputs struct {
	RoleFit           ScrubbedSlot         `json:"role_fit,omitempty"`
	DomainFit         ScrubbedSlot         `json:"domain_fit,omitempty"`
	Seniority         ScrubbedSlot         `json:"seniority,omitempty"`
	KBMatch           ScrubbedSlot         `json:"kb_match,omitempty"`
	Coverage          float64              `json:"coverage,omitempty"`
	HasCoverage       bool                 `json:"has_coverage,omitempty"`
	PreferredEmployer bool                 `json:"preferred_employer,omitempty"`
	TitleSignals      bool                 `json:"title_signals,omitempty"`
	TitleRank         int                  `json:"title_rank,omitempty"`
	Target            bool                 `json:"target,omitempty"`
	TitleHits         int                  `json:"title_hits,omitempty"`
	BodyHits          int                  `json:"body_hits,omitempty"`
	Semantic          float64              `json:"semantic,omitempty"`
	HasSemantic       bool                 `json:"has_semantic,omitempty"`
	AgeKnown          bool                 `json:"age_known,omitempty"`
	AgeDays           int                  `json:"age_days,omitempty"`
	SeenKnown         bool                 `json:"seen_known,omitempty"`
	SeenDays          int                  `json:"seen_days,omitempty"`
	AgeNeutral        bool                 `json:"age_neutral,omitempty"`
	UndatedBoard      bool                 `json:"undated_board,omitempty"`
	Unsure            bool                 `json:"unsure,omitempty"`
	PartialOutage     bool                 `json:"partial_outage,omitempty"`
	Penalties         []ScrubbedPenalty    `json:"penalties,omitempty"`
	Company           ScrubbedCompanyMarks `json:"company,omitempty"`
	HalfLifeDays      float64              `json:"half_life_days,omitempty"`
}

// ToJobInsightInputs converts s back into jobinsight.Inputs for deterministic
// offline replay.
func (s ScrubbedInputs) ToJobInsightInputs() jobinsight.Inputs {
	toSlot := func(sl ScrubbedSlot) jobinsight.Slot {
		return jobinsight.Slot{
			Value:         sl.Value,
			Answered:      sl.Answered,
			P:             sl.P,
			HasP:          sl.HasP,
			Disagree:      sl.Disagree,
			ShadowBackend: sl.ShadowBackend,
			Backend:       sl.Backend,
		}
	}
	var penalties []jobinsight.Penalty
	if len(s.Penalties) > 0 {
		penalties = make([]jobinsight.Penalty, len(s.Penalties))
		for i, p := range s.Penalties {
			penalties[i] = jobinsight.Penalty{Name: p.Name, Slot: toSlot(p.Slot)}
		}
	}
	return jobinsight.Inputs{
		RoleFit:           toSlot(s.RoleFit),
		DomainFit:         toSlot(s.DomainFit),
		Seniority:         toSlot(s.Seniority),
		KBMatch:           toSlot(s.KBMatch),
		Coverage:          s.Coverage,
		HasCoverage:       s.HasCoverage,
		PreferredEmployer: s.PreferredEmployer,
		TitleSignals:      s.TitleSignals,
		TitleRank:         s.TitleRank,
		Target:            s.Target,
		TitleHits:         s.TitleHits,
		BodyHits:          s.BodyHits,
		Semantic:          s.Semantic,
		HasSemantic:       s.HasSemantic,
		AgeKnown:          s.AgeKnown,
		AgeDays:           s.AgeDays,
		SeenKnown:         s.SeenKnown,
		SeenDays:          s.SeenDays,
		AgeNeutral:        s.AgeNeutral,
		UndatedBoard:      s.UndatedBoard,
		Unsure:            s.Unsure,
		PartialOutage:     s.PartialOutage,
		Penalties:         penalties,
		Company:           jobinsight.CompanyMarks{Liked: s.Company.Liked, Hidden: s.Company.Hidden},
		HalfLifeDays:      s.HalfLifeDays,
	}
}

var kbMatchAllowedValues = []string{"strong", "partial", "weak", "none"}

func scrubSlot(sl jobinsight.Slot, allowedValues []string, stripValue bool) ScrubbedSlot {
	out := ScrubbedSlot{
		Answered:      sl.Answered,
		HasP:          sl.HasP && !math.IsNaN(sl.P) && !math.IsInf(sl.P, 0) && sl.P >= 0 && sl.P <= 1,
		Disagree:      sl.Disagree,
		Backend:       sanitizeToken(sl.Backend, 64),
		ShadowBackend: sanitizeToken(sl.ShadowBackend, 64),
	}
	if out.HasP {
		out.P = sl.P
	}
	if !stripValue && sl.Value != "" {
		if slices.Contains(allowedValues, sl.Value) {
			out.Value = sl.Value
		} else {
			out.Answered = false
		}
	}
	return out
}

func sanitizeToken(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':' || c == '/'
		if !ok {
			return ""
		}
	}
	return s
}

func sanitizeStratum(src string) string {
	src = strings.TrimSpace(src)
	if src == "" {
		return ""
	}
	if src == SourceManual {
		return SourceManual
	}
	if strings.HasPrefix(src, "decile:") {
		nStr := strings.TrimPrefix(src, "decile:")
		if n, err := strconv.Atoi(nStr); err == nil && n >= 1 && n <= 10 {
			return fmt.Sprintf("decile:%d", n)
		}
		return ""
	}
	if strings.HasPrefix(src, DroppedPrefix) || strings.HasPrefix(src, ClosedPrefix) || EngineeringStratum(src) || SelectedOnReading(src) {
		return sanitizeToken(src, maxSourceBytes)
	}
	return ""
}

func sanitizeWouldApply(v string) string {
	switch v {
	case "yes", "maybe", "no", Skip:
		return v
	}
	return ""
}

func sanitizeMark(v string) string {
	switch v {
	case "saved", "applied", "hidden":
		return v
	}
	return ""
}

// ScrubInputs strips any non-allowlisted strings from in and returns a
// strictly numeric/enum ScrubbedInputs suitable for a local replay snapshot.
func ScrubInputs(in jobinsight.Inputs) ScrubbedInputs {
	slotVals := jdtriage.SlotValues()
	out := ScrubbedInputs{
		RoleFit:           scrubSlot(in.RoleFit, slotVals["role_fit"], false),
		DomainFit:         scrubSlot(in.DomainFit, slotVals[jdtriage.SlotDomainFit], false),
		Seniority:         scrubSlot(in.Seniority, slotVals["seniority"], false),
		KBMatch:           scrubSlot(in.KBMatch, kbMatchAllowedValues, false),
		Coverage:          clampFinite(in.Coverage, 0, 100),
		HasCoverage:       in.HasCoverage && !math.IsNaN(in.Coverage) && !math.IsInf(in.Coverage, 0),
		PreferredEmployer: in.PreferredEmployer,
		TitleSignals:      in.TitleSignals,
		TitleRank:         in.TitleRank,
		Target:            in.Target,
		TitleHits:         max(in.TitleHits, 0),
		BodyHits:          max(in.BodyHits, 0),
		Semantic:          clampFinite(in.Semantic, 0, 1),
		HasSemantic:       in.HasSemantic && !math.IsNaN(in.Semantic) && !math.IsInf(in.Semantic, 0),
		AgeKnown:          in.AgeKnown,
		AgeDays:           in.AgeDays,
		SeenKnown:         in.SeenKnown,
		SeenDays:          in.SeenDays,
		AgeNeutral:        in.AgeNeutral,
		UndatedBoard:      in.UndatedBoard,
		Unsure:            in.Unsure,
		PartialOutage:     in.PartialOutage,
		Company:           ScrubbedCompanyMarks{Liked: max(in.Company.Liked, 0), Hidden: max(in.Company.Hidden, 0)},
		HalfLifeDays:      clampFinite(in.HalfLifeDays, 0, jobinsight.MaxHalfLifeDays),
	}
	if len(in.Penalties) > 0 {
		for _, p := range in.Penalties {
			if _, ok := slotVals[p.Name]; !ok {
				continue
			}
			// Always strip Penalty.Slot.Value so drop rule values never enter the snapshot.
			out.Penalties = append(out.Penalties, ScrubbedPenalty{
				Name: p.Name,
				Slot: scrubSlot(p.Slot, nil, true),
			})
		}
	}
	return out
}

func clampFinite(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// GateSnapshotRow is one scrubbed posting in a local owner replay snapshot.
type GateSnapshotRow struct {
	KeySHA256  string         `json:"key_sha256"`
	WouldApply string         `json:"would_apply,omitempty"`
	Source     string         `json:"source,omitempty"`
	PSelect    float64        `json:"p_select,omitempty"`
	Mark       string         `json:"mark,omitempty"`
	Passed     bool           `json:"passed,omitempty"`
	Inputs     ScrubbedInputs `json:"inputs"`
}

// GateSnapshot is an untracked, privacy-scrubbed local feature snapshot of
// owner judgments for offline `vani eval gate` replay.
type GateSnapshot struct {
	V          int               `json:"v"`
	Kind       string            `json:"kind"`
	ExportedAt time.Time         `json:"exported_at"`
	Rows       []GateSnapshotRow `json:"rows"`
}

// GateSnapshotKind identifies a GateSnapshot document on disk.
const GateSnapshotKind = "vani.eval.gate_snapshot.v1"

// GateSnapshotSource is one un-scrubbed posting record fed into
// BuildGateSnapshot. Only its hashed key, validated label/stratum/mark/passed
// metadata, and scrubbed numeric/enum jobinsight.Inputs are retained.
type GateSnapshotSource struct {
	Key        posting.Key
	WouldApply string
	Source     string
	PSelect    float64
	Mark       string
	Passed     bool
	Inputs     jobinsight.Inputs
}

// BuildGateSnapshot constructs a deterministic, privacy-scrubbed GateSnapshot
// from sources. Rows are sorted by KeySHA256.
func BuildGateSnapshot(sources []GateSnapshotSource, exportedAt time.Time) (GateSnapshot, error) {
	if exportedAt.IsZero() {
		exportedAt = time.Now().UTC()
	}
	rows := make([]GateSnapshotRow, 0, len(sources))
	seen := make(map[string]bool, len(sources))
	for _, src := range sources {
		if src.Key == "" {
			return GateSnapshot{}, errors.New("eval: snapshot source has empty posting key")
		}
		kh := HashPostingKey(src.Key)
		if seen[kh] {
			continue
		}
		seen[kh] = true
		pSel := 0.0
		stratum := sanitizeStratum(src.Source)
		if stratum != "" && stratum != SourceManual && !math.IsNaN(src.PSelect) && !math.IsInf(src.PSelect, 0) && src.PSelect >= MinInclusionProbability && src.PSelect <= 1 {
			pSel = src.PSelect
		}
		rows = append(rows, GateSnapshotRow{
			KeySHA256:  kh,
			WouldApply: sanitizeWouldApply(src.WouldApply),
			Source:     stratum,
			PSelect:    pSel,
			Mark:       sanitizeMark(src.Mark),
			Passed:     src.Passed,
			Inputs:     ScrubInputs(src.Inputs),
		})
	}
	slices.SortFunc(rows, func(a, b GateSnapshotRow) int {
		return cmp.Compare(a.KeySHA256, b.KeySHA256)
	})
	return GateSnapshot{
		V:          GateSnapshotVersion,
		Kind:       GateSnapshotKind,
		ExportedAt: exportedAt.UTC(),
		Rows:       rows,
	}, nil
}

// WriteGateSnapshot atomically writes snap to path after verifying path is
// outside any Git repository tree.
func WriteGateSnapshot(path string, snap GateSnapshot) error {
	if err := RefuseInsideGitRepo(path); err != nil {
		return err
	}
	if snap.V == 0 {
		snap.V = GateSnapshotVersion
	}
	if snap.Kind == "" {
		snap.Kind = GateSnapshotKind
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("eval: marshal gate snapshot: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("eval: create snapshot dir: %w", err)
	}
	return atomicfile.Write(path, data)
}

// ReadGateSnapshot reads and validates a GateSnapshot from path.
func ReadGateSnapshot(path string) (GateSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return GateSnapshot{}, err
	}
	var snap GateSnapshot
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		return GateSnapshot{}, fmt.Errorf("eval: decode gate snapshot %s: %w", path, err)
	}
	if snap.V != GateSnapshotVersion {
		return GateSnapshot{}, fmt.Errorf("eval: unsupported gate snapshot version %d (want %d)", snap.V, GateSnapshotVersion)
	}
	if snap.Kind != GateSnapshotKind {
		return GateSnapshot{}, fmt.Errorf("eval: unexpected gate snapshot kind %q", snap.Kind)
	}
	for i, r := range snap.Rows {
		if len(r.KeySHA256) != 64 {
			return GateSnapshot{}, fmt.Errorf("eval: gate snapshot row %d has invalid key_sha256", i)
		}
	}
	return snap, nil
}
