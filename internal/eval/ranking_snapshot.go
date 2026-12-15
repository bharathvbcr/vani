package eval

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// RankingSnapshotVersion is the schema_version of an anonymized ranking
// feature snapshot written by `vani eval export-ranking-snapshot`.
const RankingSnapshotVersion = 1

// RankingSnapshot is a privacy-scrubbed, allowlist-validated feature snapshot
// of judged postings for offline CI relevance gating. It carries only numeric,
// boolean, and enum jobinsight.Inputs fields, opaque SHA-256 posting key
// hashes, and a day-quantized UTC date — never titles, companies, URLs,
// descriptions, locations, notes, or raw timestamps.
type RankingSnapshot struct {
	SchemaVersion int                  `json:"schema_version"`
	QuantizedDate string               `json:"quantized_date"`
	Entries       []RankingSnapshotRow `json:"entries"`
}

// RankingSnapshotRow is one judged posting's anonymized ranking features and
// owner would_apply label.
type RankingSnapshotRow struct {
	KeyHash    string         `json:"key_hash"`
	WouldApply string         `json:"would_apply"`
	Source     string         `json:"source,omitempty"`
	Inputs     SnapshotInputs `json:"inputs"`
}

// SnapshotSlot is the anonymized JSON form of jobinsight.Slot. Backend and
// ShadowBackend are collapsed to closed enums so no arbitrary backend names or
// hostnames can leak into a committed snapshot.
type SnapshotSlot struct {
	Value         string  `json:"value,omitempty"`
	Answered      bool    `json:"answered,omitempty"`
	P             float64 `json:"p,omitempty"`
	HasP          bool    `json:"has_p,omitempty"`
	Disagree      bool    `json:"disagree,omitempty"`
	ShadowBackend string  `json:"shadow_backend,omitempty"`
	Backend       string  `json:"backend,omitempty"`
}

// SnapshotPenalty is the anonymized JSON form of jobinsight.Penalty. Name is
// restricted to allowlisted triage slot names; drop-rule configuration values
// are never emitted.
type SnapshotPenalty struct {
	Name string       `json:"name"`
	Slot SnapshotSlot `json:"slot"`
}

// SnapshotCompanyMarks is the anonymized JSON form of jobinsight.CompanyMarks.
type SnapshotCompanyMarks struct {
	Liked  int `json:"liked,omitempty"`
	Hidden int `json:"hidden,omitempty"`
}

// SnapshotInputs is the anonymized JSON form of jobinsight.Inputs. Every field
// is numeric, boolean, or an allowlisted enum.
type SnapshotInputs struct {
	RoleFit           SnapshotSlot         `json:"role_fit,omitempty"`
	DomainFit         SnapshotSlot         `json:"domain_fit,omitempty"`
	Seniority         SnapshotSlot         `json:"seniority,omitempty"`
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
	KBMatch           SnapshotSlot         `json:"kb_match,omitempty"`
	Unsure            bool                 `json:"unsure,omitempty"`
	PartialOutage     bool                 `json:"partial_outage,omitempty"`
	Penalties         []SnapshotPenalty    `json:"penalties,omitempty"`
	Company           SnapshotCompanyMarks `json:"company,omitempty"`
	HalfLifeDays      float64              `json:"half_life_days,omitempty"`
}

// SnapshotBuildStats summarizes what BuildRankingSnapshot included and skipped.
type SnapshotBuildStats struct {
	Exported         int
	SkippedUnjudged  int
	SkippedUnmatched int
}

// SnapshotEvalResult holds precision@10, precision@20 (via BuildRelevance),
// NDCG@10, and NDCG@20 for a RankingSnapshot scored with a given Weights.
type SnapshotEvalResult struct {
	Entries     int
	Relevance   Relevance
	Precision10 float64
	Precision20 float64
	NDCG10      float64
	NDCG20      float64
	OrderedKeys []posting.Key
}

const (
	snapshotBackendPrimary = "primary"
	snapshotShadowOther    = "shadow"
)

var (
	keyHashRe       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	quantizedDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

	allowedWouldApply = map[string]bool{
		"yes":   true,
		"maybe": true,
		"no":    true,
	}

	allowedSnapshotSources = map[string]bool{
		"":              true,
		SourceManual:    true,
		"decile:1":      true,
		"decile:2":      true,
		"decile:3":      true,
		"decile:4":      true,
		"decile:5":      true,
		"decile:6":      true,
		"decile:7":      true,
		"decile:8":      true,
		"decile:9":      true,
		"decile:10":     true,
		"dropped:other": true,
		"closed:other":  true,
		"engineering":   true,
	}

	allowedSnapshotBackends = map[string]bool{
		"":                        true,
		snapshotBackendPrimary:    true,
		jobinsight.BackendManual:  true,
		jobinsight.ShadowEscalate: true,
	}

	allowedSnapshotShadowBackends = map[string]bool{
		"":                        true,
		jobinsight.ShadowEscalate: true,
		snapshotShadowOther:       true,
	}

	allowedKBMatchValues = func() map[string]bool {
		m := map[string]bool{"": true}
		for _, v := range jobinsight.KBMatchOrder {
			m[v] = true
		}
		return m
	}()

	allowedTriageSlotValues = func() map[string]map[string]bool {
		all := jdtriage.AllSlots()
		out := make(map[string]map[string]bool, len(all))
		for _, sl := range all {
			m := map[string]bool{"": true}
			for _, o := range sl.Options {
				m[o.Value] = true
			}
			out[sl.Name] = m
		}
		return out
	}()

	allowedRootKeys = map[string]bool{
		"schema_version": true,
		"quantized_date": true,
		"entries":        true,
	}

	allowedRowKeys = map[string]bool{
		"key_hash":    true,
		"would_apply": true,
		"source":      true,
		"inputs":      true,
	}

	allowedInputsKeys = map[string]bool{
		"role_fit":           true,
		"domain_fit":         true,
		"seniority":          true,
		"coverage":           true,
		"has_coverage":       true,
		"preferred_employer": true,
		"title_signals":      true,
		"title_rank":         true,
		"target":             true,
		"title_hits":         true,
		"body_hits":          true,
		"semantic":           true,
		"has_semantic":       true,
		"age_known":          true,
		"age_days":           true,
		"seen_known":         true,
		"seen_days":          true,
		"age_neutral":        true,
		"undated_board":      true,
		"kb_match":           true,
		"unsure":             true,
		"partial_outage":     true,
		"penalties":          true,
		"company":            true,
		"half_life_days":     true,
	}

	allowedSlotKeys = map[string]bool{
		"value":          true,
		"answered":       true,
		"p":              true,
		"has_p":          true,
		"disagree":       true,
		"shadow_backend": true,
		"backend":        true,
	}

	allowedPenaltyKeys = map[string]bool{
		"name": true,
		"slot": true,
	}

	allowedCompanyKeys = map[string]bool{
		"liked":  true,
		"hidden": true,
	}
)

// HashPostingKey returns an opaque, deterministic SHA-256 hash of key formatted
// as "sha256:<64-lowercase-hex>".
func HashPostingKey(key posting.Key) string {
	sum := sha256.Sum256([]byte(string(key)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// QuantizeSnapshotDate truncates t to midnight UTC (YYYY-MM-DD) so exported
// snapshots never carry sub-day timestamps or local timezones.
func QuantizeSnapshotDate(t time.Time) time.Time {
	return t.UTC().Truncate(24 * time.Hour)
}

func sanitizeBackend(b string) string {
	switch b {
	case "":
		return ""
	case jobinsight.BackendManual, jobinsight.ShadowEscalate:
		return b
	default:
		return snapshotBackendPrimary
	}
}

func sanitizeShadowBackend(b string) string {
	switch b {
	case "":
		return ""
	case jobinsight.ShadowEscalate:
		return b
	default:
		return snapshotShadowOther
	}
}

func sanitizeSlot(s jobinsight.Slot, allowedValues map[string]bool) SnapshotSlot {
	val := s.Value
	if !allowedValues[val] {
		val = ""
	}
	p := 0.0
	hasP := s.HasP && !math.IsNaN(s.P) && !math.IsInf(s.P, 0)
	if hasP {
		p = math.Max(0, math.Min(1, s.P))
	}
	return SnapshotSlot{
		Value:         val,
		Answered:      s.Answered && val != "",
		P:             p,
		HasP:          hasP,
		Disagree:      s.Disagree,
		ShadowBackend: sanitizeShadowBackend(s.ShadowBackend),
		Backend:       sanitizeBackend(s.Backend),
	}
}

func sanitizeSource(src string) string {
	switch {
	case src == "":
		return ""
	case src == SourceManual:
		return SourceManual
	case allowedSnapshotSources[src]:
		return src
	case EngineeringStratum(src):
		return "engineering"
	case strings.HasPrefix(src, DroppedPrefix):
		return "dropped:other"
	case strings.HasPrefix(src, ClosedPrefix):
		return "closed:other"
	default:
		return ""
	}
}

// SnapshotInputsFrom converts jobinsight.Inputs into an anonymized
// SnapshotInputs containing only numeric, boolean, and allowlisted enum fields.
func SnapshotInputsFrom(in jobinsight.Inputs) SnapshotInputs {
	cov := 0.0
	hasCov := in.HasCoverage && !math.IsNaN(in.Coverage) && !math.IsInf(in.Coverage, 0)
	if hasCov {
		cov = math.Max(0, math.Min(100, in.Coverage))
	}
	sem := 0.0
	hasSem := in.HasSemantic && !math.IsNaN(in.Semantic) && !math.IsInf(in.Semantic, 0)
	if hasSem {
		sem = math.Max(0, math.Min(1, in.Semantic))
	}
	hl := 0.0
	if !math.IsNaN(in.HalfLifeDays) && !math.IsInf(in.HalfLifeDays, 0) && in.HalfLifeDays > 0 {
		hl = in.HalfLifeDays
	}
	titleRank := in.TitleRank
	if titleRank < -1 {
		titleRank = -1
	}
	var penalties []SnapshotPenalty
	for _, p := range in.Penalties {
		allowed, ok := allowedTriageSlotValues[p.Name]
		if !ok {
			continue
		}
		penalties = append(penalties, SnapshotPenalty{
			Name: p.Name,
			Slot: sanitizeSlot(p.Slot, allowed),
		})
	}
	slices.SortFunc(penalties, func(a, b SnapshotPenalty) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Slot.Value, b.Slot.Value)
	})

	ageDays := 0
	if in.AgeKnown {
		ageDays = in.AgeDays
	}
	seenDays := 0
	if in.SeenKnown {
		seenDays = in.SeenDays
	}

	return SnapshotInputs{
		RoleFit:           sanitizeSlot(in.RoleFit, allowedTriageSlotValues["role_fit"]),
		DomainFit:         sanitizeSlot(in.DomainFit, allowedTriageSlotValues[jdtriage.SlotDomainFit]),
		Seniority:         sanitizeSlot(in.Seniority, allowedTriageSlotValues["seniority"]),
		Coverage:          cov,
		HasCoverage:       hasCov,
		PreferredEmployer: in.PreferredEmployer,
		TitleSignals:      in.TitleSignals,
		TitleRank:         titleRank,
		Target:            in.Target,
		TitleHits:         max(in.TitleHits, 0),
		BodyHits:          max(in.BodyHits, 0),
		Semantic:          sem,
		HasSemantic:       hasSem,
		AgeKnown:          in.AgeKnown,
		AgeDays:           ageDays,
		SeenKnown:         in.SeenKnown,
		SeenDays:          seenDays,
		AgeNeutral:        in.AgeNeutral,
		UndatedBoard:      in.UndatedBoard,
		KBMatch:           sanitizeSlot(in.KBMatch, allowedKBMatchValues),
		Unsure:            in.Unsure,
		PartialOutage:     in.PartialOutage,
		Penalties:         penalties,
		Company: SnapshotCompanyMarks{
			Liked:  max(in.Company.Liked, 0),
			Hidden: max(in.Company.Hidden, 0),
		},
		HalfLifeDays: hl,
	}
}

func (s SnapshotSlot) toJobInsight() jobinsight.Slot {
	return jobinsight.Slot{
		Value:         s.Value,
		Answered:      s.Answered,
		P:             s.P,
		HasP:          s.HasP,
		Disagree:      s.Disagree,
		ShadowBackend: s.ShadowBackend,
		Backend:       s.Backend,
	}
}

// ToJobInsight converts SnapshotInputs back to jobinsight.Inputs for scoring
// with jobinsight.ScoreWith.
func (s SnapshotInputs) ToJobInsight() jobinsight.Inputs {
	var penalties []jobinsight.Penalty
	if len(s.Penalties) > 0 {
		penalties = make([]jobinsight.Penalty, len(s.Penalties))
		for i, p := range s.Penalties {
			penalties[i] = jobinsight.Penalty{
				Name: p.Name,
				Slot: p.Slot.toJobInsight(),
			}
		}
	}
	return jobinsight.Inputs{
		RoleFit:           s.RoleFit.toJobInsight(),
		DomainFit:         s.DomainFit.toJobInsight(),
		Seniority:         s.Seniority.toJobInsight(),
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
		KBMatch:           s.KBMatch.toJobInsight(),
		Unsure:            s.Unsure,
		PartialOutage:     s.PartialOutage,
		Penalties:         penalties,
		Company: jobinsight.CompanyMarks{
			Liked:  s.Company.Liked,
			Hidden: s.Company.Hidden,
		},
		HalfLifeDays: s.HalfLifeDays,
	}
}

// BuildRankingSnapshot extracts a deterministic, PII-free RankingSnapshot from
// ledger records and owner would_apply labels. Only judged would_apply labels
// (yes, maybe, no) outside disagreement-selected cells (SelectedOnReading) are
// exported, matching BuildRelevance.
func BuildRankingSnapshot(recs []ledger.Record, labels map[posting.Key]Entry, rc jobinsight.RankContext, now time.Time) (RankingSnapshot, SnapshotBuildStats, error) {
	qNow := QuantizeSnapshotDate(now)
	rc.Now = qNow

	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}

	var stats SnapshotBuildStats
	entries := make([]RankingSnapshotRow, 0, len(labels))
	for k, e := range labels {
		v, ok := e.Labels[WouldApply]
		if !ok {
			continue
		}
		_, judged := wanted(v)
		if !judged || SelectedOnReading(e.Source) {
			stats.SkippedUnjudged++
			continue
		}
		rec, found := byKey[k]
		if !found {
			stats.SkippedUnmatched++
			continue
		}
		ins := jobinsight.InputsFor(rec, rc)
		entries = append(entries, RankingSnapshotRow{
			KeyHash:    HashPostingKey(k),
			WouldApply: v,
			Source:     sanitizeSource(e.Source),
			Inputs:     SnapshotInputsFrom(ins),
		})
	}
	slices.SortFunc(entries, func(a, b RankingSnapshotRow) int {
		return cmp.Compare(a.KeyHash, b.KeyHash)
	})
	stats.Exported = len(entries)

	snap := RankingSnapshot{
		SchemaVersion: RankingSnapshotVersion,
		QuantizedDate: qNow.Format(time.DateOnly),
		Entries:       entries,
	}
	return snap, stats, nil
}

// MarshalRankingSnapshot serializes snap deterministically and runs
// ValidateRankingSnapshot on the resulting JSON bytes before returning them.
func MarshalRankingSnapshot(snap RankingSnapshot) ([]byte, error) {
	if snap.Entries == nil {
		snap.Entries = []RankingSnapshotRow{}
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("eval: marshal ranking snapshot: %w", err)
	}
	raw = append(raw, '\n')
	if _, err := ValidateRankingSnapshot(raw); err != nil {
		return nil, fmt.Errorf("eval: exported snapshot failed allowlist validation: %w", err)
	}
	return raw, nil
}

// WriteRankingSnapshot marshals, validates, and atomically writes snap to path.
func WriteRankingSnapshot(path string, snap RankingSnapshot) ([]byte, error) {
	raw, err := MarshalRankingSnapshot(snap)
	if err != nil {
		return nil, err
	}
	if err := atomicfile.Write(path, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ValidateRankingSnapshot enforces a strict allowlist schema and PII hygiene
// check on raw snapshot JSON. It rejects unknown fields, trailing data,
// out-of-range numbers, unsorted or duplicate keys, and any string outside the
// allowed enum values, YYYY-MM-DD date, and sha256:<hex> hashes.
func ValidateRankingSnapshot(raw []byte) (RankingSnapshot, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return RankingSnapshot{}, errors.New("eval: ranking snapshot is empty")
	}

	// Pass 1: raw AST walk to enforce strict key and string allowlists before
	// anything is ignored or coerced.
	var tree any
	astDec := json.NewDecoder(bytes.NewReader(raw))
	astDec.UseNumber()
	if err := astDec.Decode(&tree); err != nil {
		return RankingSnapshot{}, fmt.Errorf("eval: ranking snapshot invalid JSON: %w", err)
	}
	if err := astDec.Decode(&struct{}{}); err != io.EOF {
		return RankingSnapshot{}, errors.New("eval: ranking snapshot has trailing JSON content")
	}
	if err := validateSnapshotAST(tree); err != nil {
		return RankingSnapshot{}, err
	}

	// Pass 2: strict typed decode.
	var snap RankingSnapshot
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		return RankingSnapshot{}, fmt.Errorf("eval: ranking snapshot decode: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return RankingSnapshot{}, errors.New("eval: ranking snapshot has trailing JSON content")
	}

	// Pass 3: semantic & numeric invariants.
	if snap.SchemaVersion != RankingSnapshotVersion {
		return RankingSnapshot{}, fmt.Errorf("eval: ranking snapshot schema_version = %d, want %d", snap.SchemaVersion, RankingSnapshotVersion)
	}
	if !quantizedDateRe.MatchString(snap.QuantizedDate) {
		return RankingSnapshot{}, fmt.Errorf("eval: ranking snapshot quantized_date %q must be YYYY-MM-DD", snap.QuantizedDate)
	}
	if _, err := time.Parse(time.DateOnly, snap.QuantizedDate); err != nil {
		return RankingSnapshot{}, fmt.Errorf("eval: ranking snapshot quantized_date %q invalid calendar date: %w", snap.QuantizedDate, err)
	}
	if snap.Entries == nil {
		return RankingSnapshot{}, errors.New("eval: ranking snapshot entries must be a JSON array")
	}
	prevHash := ""
	for i, row := range snap.Entries {
		if !keyHashRe.MatchString(row.KeyHash) {
			return RankingSnapshot{}, fmt.Errorf("eval: entries[%d].key_hash %q is not a sha256:<64-hex> hash", i, row.KeyHash)
		}
		if i > 0 {
			if row.KeyHash == prevHash {
				return RankingSnapshot{}, fmt.Errorf("eval: entries[%d].key_hash duplicates %s", i, row.KeyHash)
			}
			if row.KeyHash < prevHash {
				return RankingSnapshot{}, fmt.Errorf("eval: entries[%d].key_hash %s is not sorted ascending", i, row.KeyHash)
			}
		}
		prevHash = row.KeyHash

		if !allowedWouldApply[row.WouldApply] {
			return RankingSnapshot{}, fmt.Errorf("eval: entries[%d].would_apply %q not in allowlist", i, row.WouldApply)
		}
		if !allowedSnapshotSources[row.Source] {
			return RankingSnapshot{}, fmt.Errorf("eval: entries[%d].source %q not in allowlist", i, row.Source)
		}
		if err := validateSnapshotInputs(i, row.Inputs); err != nil {
			return RankingSnapshot{}, err
		}
	}
	return snap, nil
}

func validateSnapshotInputs(idx int, in SnapshotInputs) error {
	if err := validateSnapshotSlot(fmt.Sprintf("entries[%d].inputs.role_fit", idx), in.RoleFit, allowedTriageSlotValues["role_fit"]); err != nil {
		return err
	}
	if err := validateSnapshotSlot(fmt.Sprintf("entries[%d].inputs.domain_fit", idx), in.DomainFit, allowedTriageSlotValues[jdtriage.SlotDomainFit]); err != nil {
		return err
	}
	if err := validateSnapshotSlot(fmt.Sprintf("entries[%d].inputs.seniority", idx), in.Seniority, allowedTriageSlotValues["seniority"]); err != nil {
		return err
	}
	if err := validateSnapshotSlot(fmt.Sprintf("entries[%d].inputs.kb_match", idx), in.KBMatch, allowedKBMatchValues); err != nil {
		return err
	}
	if math.IsNaN(in.Coverage) || math.IsInf(in.Coverage, 0) || in.Coverage < 0 || in.Coverage > 100 {
		return fmt.Errorf("eval: entries[%d].inputs.coverage %v out of [0,100]", idx, in.Coverage)
	}
	if !in.HasCoverage && in.Coverage != 0 {
		return fmt.Errorf("eval: entries[%d].inputs.coverage set without has_coverage", idx)
	}
	if math.IsNaN(in.Semantic) || math.IsInf(in.Semantic, 0) || in.Semantic < 0 || in.Semantic > 1 {
		return fmt.Errorf("eval: entries[%d].inputs.semantic %v out of [0,1]", idx, in.Semantic)
	}
	if !in.HasSemantic && in.Semantic != 0 {
		return fmt.Errorf("eval: entries[%d].inputs.semantic set without has_semantic", idx)
	}
	if math.IsNaN(in.HalfLifeDays) || math.IsInf(in.HalfLifeDays, 0) || in.HalfLifeDays < 0 {
		return fmt.Errorf("eval: entries[%d].inputs.half_life_days %v must be finite and >= 0", idx, in.HalfLifeDays)
	}
	if in.TitleRank < -1 {
		return fmt.Errorf("eval: entries[%d].inputs.title_rank %d must be >= -1", idx, in.TitleRank)
	}
	if in.TitleHits < 0 || in.BodyHits < 0 {
		return fmt.Errorf("eval: entries[%d].inputs hits must be >= 0", idx)
	}
	if in.Company.Liked < 0 || in.Company.Hidden < 0 {
		return fmt.Errorf("eval: entries[%d].inputs.company counts must be >= 0", idx)
	}
	for pi, p := range in.Penalties {
		allowed, ok := allowedTriageSlotValues[p.Name]
		if !ok {
			return fmt.Errorf("eval: entries[%d].inputs.penalties[%d].name %q not an allowlisted triage slot", idx, pi, p.Name)
		}
		if err := validateSnapshotSlot(fmt.Sprintf("entries[%d].inputs.penalties[%d].slot", idx, pi), p.Slot, allowed); err != nil {
			return err
		}
	}
	return nil
}

func validateSnapshotSlot(path string, sl SnapshotSlot, allowedValues map[string]bool) error {
	if !allowedValues[sl.Value] {
		return fmt.Errorf("eval: %s.value %q not in allowlist", path, sl.Value)
	}
	if !allowedSnapshotBackends[sl.Backend] {
		return fmt.Errorf("eval: %s.backend %q not in allowlist", path, sl.Backend)
	}
	if !allowedSnapshotShadowBackends[sl.ShadowBackend] {
		return fmt.Errorf("eval: %s.shadow_backend %q not in allowlist", path, sl.ShadowBackend)
	}
	if math.IsNaN(sl.P) || math.IsInf(sl.P, 0) || sl.P < 0 || sl.P > 1 {
		return fmt.Errorf("eval: %s.p %v out of [0,1]", path, sl.P)
	}
	if !sl.HasP && sl.P != 0 {
		return fmt.Errorf("eval: %s.p set without has_p", path)
	}
	return nil
}

func validateSnapshotAST(root any) error {
	obj, ok := root.(map[string]any)
	if !ok {
		return errors.New("eval: ranking snapshot root must be a JSON object")
	}
	for k, v := range obj {
		if !allowedRootKeys[k] {
			return fmt.Errorf("eval: disallowed root field %q", k)
		}
		switch k {
		case "schema_version":
			if _, ok := v.(json.Number); !ok {
				return errors.New("eval: schema_version must be a number")
			}
		case "quantized_date":
			s, ok := v.(string)
			if !ok || !quantizedDateRe.MatchString(s) {
				return fmt.Errorf("eval: disallowed quantized_date %v", v)
			}
		case "entries":
			arr, ok := v.([]any)
			if !ok {
				return errors.New("eval: entries must be a JSON array")
			}
			for i, item := range arr {
				if err := validateRowAST(i, item); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateRowAST(idx int, v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("eval: entries[%d] must be a JSON object", idx)
	}
	for k, val := range obj {
		if !allowedRowKeys[k] {
			return fmt.Errorf("eval: entries[%d] has disallowed field %q", idx, k)
		}
		switch k {
		case "key_hash":
			s, ok := val.(string)
			if !ok || !keyHashRe.MatchString(s) {
				return fmt.Errorf("eval: entries[%d].key_hash %v not an allowed sha256 hash", idx, val)
			}
		case "would_apply":
			s, ok := val.(string)
			if !ok || !allowedWouldApply[s] {
				return fmt.Errorf("eval: entries[%d].would_apply %v not in allowlist", idx, val)
			}
		case "source":
			s, ok := val.(string)
			if !ok || !allowedSnapshotSources[s] {
				return fmt.Errorf("eval: entries[%d].source %v not in allowlist", idx, val)
			}
		case "inputs":
			if err := validateInputsAST(idx, val); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateInputsAST(idx int, v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("eval: entries[%d].inputs must be a JSON object", idx)
	}
	for k, val := range obj {
		if !allowedInputsKeys[k] {
			return fmt.Errorf("eval: entries[%d].inputs has disallowed field %q", idx, k)
		}
		switch k {
		case "role_fit":
			if err := validateSlotAST(fmt.Sprintf("entries[%d].inputs.role_fit", idx), val, allowedTriageSlotValues["role_fit"]); err != nil {
				return err
			}
		case "domain_fit":
			if err := validateSlotAST(fmt.Sprintf("entries[%d].inputs.domain_fit", idx), val, allowedTriageSlotValues[jdtriage.SlotDomainFit]); err != nil {
				return err
			}
		case "seniority":
			if err := validateSlotAST(fmt.Sprintf("entries[%d].inputs.seniority", idx), val, allowedTriageSlotValues["seniority"]); err != nil {
				return err
			}
		case "kb_match":
			if err := validateSlotAST(fmt.Sprintf("entries[%d].inputs.kb_match", idx), val, allowedKBMatchValues); err != nil {
				return err
			}
		case "penalties":
			if val == nil {
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				return fmt.Errorf("eval: entries[%d].inputs.penalties must be an array", idx)
			}
			for pi, item := range arr {
				pobj, ok := item.(map[string]any)
				if !ok {
					return fmt.Errorf("eval: entries[%d].inputs.penalties[%d] must be an object", idx, pi)
				}
				for pk := range pobj {
					if !allowedPenaltyKeys[pk] {
						return fmt.Errorf("eval: entries[%d].inputs.penalties[%d] has disallowed field %q", idx, pi, pk)
					}
				}
				nameStr, ok := pobj["name"].(string)
				if !ok {
					return fmt.Errorf("eval: entries[%d].inputs.penalties[%d].name must be a string", idx, pi)
				}
				allowed, ok := allowedTriageSlotValues[nameStr]
				if !ok {
					return fmt.Errorf("eval: entries[%d].inputs.penalties[%d].name %q not in allowlist", idx, pi, nameStr)
				}
				if slVal, exists := pobj["slot"]; exists {
					if err := validateSlotAST(fmt.Sprintf("entries[%d].inputs.penalties[%d].slot", idx, pi), slVal, allowed); err != nil {
						return err
					}
				}
			}
		case "company":
			cobj, ok := val.(map[string]any)
			if !ok {
				return fmt.Errorf("eval: entries[%d].inputs.company must be an object", idx)
			}
			for ck, cv := range cobj {
				if !allowedCompanyKeys[ck] {
					return fmt.Errorf("eval: entries[%d].inputs.company has disallowed field %q", idx, ck)
				}
				if _, ok := cv.(json.Number); !ok {
					return fmt.Errorf("eval: entries[%d].inputs.company.%s must be a number", idx, ck)
				}
			}
		case "coverage", "semantic", "title_rank", "title_hits", "body_hits", "age_days", "seen_days", "half_life_days":
			if _, ok := val.(json.Number); !ok {
				return fmt.Errorf("eval: entries[%d].inputs.%s must be a number", idx, k)
			}
		case "has_coverage", "preferred_employer", "title_signals", "target", "has_semantic",
			"age_known", "seen_known", "age_neutral", "undated_board", "unsure", "partial_outage":
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("eval: entries[%d].inputs.%s must be a boolean", idx, k)
			}
		}
	}
	return nil
}

func validateSlotAST(path string, v any, allowedValues map[string]bool) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("eval: %s must be a JSON object", path)
	}
	for k, val := range obj {
		if !allowedSlotKeys[k] {
			return fmt.Errorf("eval: %s has disallowed field %q", path, k)
		}
		switch k {
		case "value":
			s, ok := val.(string)
			if !ok || !allowedValues[s] {
				return fmt.Errorf("eval: %s.value %v not in allowlist", path, val)
			}
		case "backend":
			s, ok := val.(string)
			if !ok || !allowedSnapshotBackends[s] {
				return fmt.Errorf("eval: %s.backend %v not in allowlist", path, val)
			}
		case "shadow_backend":
			s, ok := val.(string)
			if !ok || !allowedSnapshotShadowBackends[s] {
				return fmt.Errorf("eval: %s.shadow_backend %v not in allowlist", path, val)
			}
		case "p":
			if _, ok := val.(json.Number); !ok {
				return fmt.Errorf("eval: %s.p must be a number", path)
			}
		case "answered", "has_p", "disagree":
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("eval: %s.%s must be a boolean", path, k)
			}
		}
	}
	return nil
}

// wouldApplyGain maps owner would_apply verdicts to graded DCG gains
// (yes = 2^2 - 1 = 3, maybe = 2^1 - 1 = 1, no = 0).
func wouldApplyGain(v string) float64 {
	switch v {
	case "yes":
		return 3
	case "maybe":
		return 1
	default:
		return 0
	}
}

// SnapshotNDCGAt computes NDCG@k over ordered keys against would_apply labels
// using exponential graded gains (yes=3, maybe=1, no=0) and log2 position
// discounting.
func SnapshotNDCGAt(order []posting.Key, labels map[posting.Key]Entry, k int) float64 {
	if k < 1 || len(order) == 0 {
		return 0
	}
	dcg := func(gains []float64) float64 {
		var s float64
		for i := 0; i < k && i < len(gains); i++ {
			s += gains[i] / math.Log2(float64(i)+2)
		}
		return s
	}
	got := make([]float64, len(order))
	for i, key := range order {
		got[i] = wouldApplyGain(labels[key].Labels[WouldApply])
	}
	ideal := append([]float64(nil), got...)
	slices.SortFunc(ideal, func(a, b float64) int { return cmp.Compare(b, a) })
	idcg := dcg(ideal)
	if idcg <= 0 {
		return 0
	}
	return dcg(got) / idcg
}

// EvaluateRankingSnapshot scores snap with jobinsight.ScoreWith(in, w),
// evaluates precision@10 and precision@20 via BuildRelevance, and computes
// graded NDCG@10 and NDCG@20.
func EvaluateRankingSnapshot(snap RankingSnapshot, w jobinsight.Weights) SnapshotEvalResult {
	type scoredRow struct {
		key   posting.Key
		score float64
	}
	scored := make([]scoredRow, len(snap.Entries))
	labels := make(map[posting.Key]Entry, len(snap.Entries))
	for i, row := range snap.Entries {
		k := posting.Key(row.KeyHash)
		res := jobinsight.ScoreWith(row.Inputs.ToJobInsight(), w)
		scored[i] = scoredRow{key: k, score: res.Score}
		labels[k] = Entry{
			Key:    k,
			Labels: map[string]string{WouldApply: row.WouldApply},
			Source: row.Source,
		}
	}
	slices.SortStableFunc(scored, func(a, b scoredRow) int {
		if a.score != b.score {
			return cmp.Compare(b.score, a.score)
		}
		return cmp.Compare(a.key, b.key)
	})
	ordered := make([]posting.Key, len(scored))
	for i, s := range scored {
		ordered[i] = s.key
	}

	rel := BuildRelevance(labels, nil, []Ordering{{Name: "snapshot", Keys: ordered}}, []int{10, 20}, Names{})
	var p10, p20 float64
	for _, r := range rel.Precision {
		if r.N == 0 {
			continue
		}
		p := float64(r.Wanted) / float64(r.N)
		switch r.K {
		case 10:
			p10 = p
		case 20:
			p20 = p
		}
	}
	return SnapshotEvalResult{
		Entries:     len(snap.Entries),
		Relevance:   rel,
		Precision10: p10,
		Precision20: p20,
		NDCG10:      SnapshotNDCGAt(ordered, labels, 10),
		NDCG20:      SnapshotNDCGAt(ordered, labels, 20),
		OrderedKeys: ordered,
	}
}
