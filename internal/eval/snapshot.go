package eval

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// SnapshotSchemaVersion is the "v" of every anonymized feature snapshot line.
	SnapshotSchemaVersion = 1
	// DefaultSnapshotPath is the default repository-relative path for committed
	// anonymized digest feature snapshots.
	DefaultSnapshotPath = "eval/digest_snapshots/owner_features.jsonl"

	maxSnapshotLineBytes = 16 << 10
	maxSnapshotStringLen = 64
)

var (
	companyIDPattern = regexp.MustCompile(`^co_[0-9a-f]{16}$`)
	rawATSKeyPattern = regexp.MustCompile(`(?i)^(gh|lv|ab|wd|pg|bh|sr|dc|ic|tl|uk|cs|jk):`)
	urlLikePattern   = regexp.MustCompile(`(?i)(https?://|www\.|mailto:)`)
)

// SnapshotSlot is a text-free, bucketed triage or kb_match slot reading.
// It carries only a closed-vocabulary option value and quantized confidence.
type SnapshotSlot struct {
	Value    string  `json:"value,omitempty"`
	Answered bool    `json:"answered,omitempty"`
	PBucket  float64 `json:"p_bucket,omitempty"`
	HasP     bool    `json:"has_p,omitempty"`
	Disagree bool    `json:"disagree,omitempty"`
}

// SnapshotPenalty is a text-free drop-rule penalty signal. It records only the
// triage slot name and quantized confidence — never the drop rule's values,
// which can reveal the owner's work authorization.
type SnapshotPenalty struct {
	Slot     string  `json:"slot"`
	Answered bool    `json:"answered,omitempty"`
	PBucket  float64 `json:"p_bucket,omitempty"`
	HasP     bool    `json:"has_p,omitempty"`
	Disagree bool    `json:"disagree,omitempty"`
}

// FeatureSnapshotRow is one line of an anonymized digest feature snapshot
// (eval/digest_snapshots/*.jsonl). It contains zero job titles, descriptions,
// company names, URLs, owner marks, personal notes, or drop-rule values.
type FeatureSnapshotRow struct {
	V               int               `json:"v"`
	KeySHA256       string            `json:"key_sha256"`
	CompanyID       string            `json:"company_id"`
	Status          string            `json:"status"`
	HasRank         bool              `json:"has_rank"`
	CoverageUnknown bool              `json:"coverage_unknown,omitempty"`
	AgeKnown        bool              `json:"age_known,omitempty"`
	AgeDays         int               `json:"age_days"`
	SeenKnown       bool              `json:"seen_known,omitempty"`
	SeenDays        int               `json:"seen_days,omitempty"`
	AgeNeutral      bool              `json:"age_neutral,omitempty"`
	UndatedBoard    bool              `json:"undated_board,omitempty"`
	RoleFit         SnapshotSlot      `json:"role_fit,omitempty"`
	DomainFit       SnapshotSlot      `json:"domain_fit,omitempty"`
	Seniority       SnapshotSlot      `json:"seniority,omitempty"`
	CoverageBucket  int               `json:"coverage_bucket,omitempty"`
	HasCoverage     bool              `json:"has_coverage,omitempty"`
	PreferredEmp    bool              `json:"preferred_employer,omitempty"`
	TitleSignals    bool              `json:"title_signals,omitempty"`
	TitleRankBucket int               `json:"title_rank_bucket,omitempty"`
	Target          bool              `json:"target,omitempty"`
	TitleHitsBucket int               `json:"title_hits_bucket,omitempty"`
	BodyHitsBucket  int               `json:"body_hits_bucket,omitempty"`
	SemanticBucket  float64           `json:"semantic_bucket,omitempty"`
	HasSemantic     bool              `json:"has_semantic,omitempty"`
	KBMatch         SnapshotSlot      `json:"kb_match,omitempty"`
	Unsure          bool              `json:"unsure,omitempty"`
	PartialOutage   bool              `json:"partial_outage,omitempty"`
	PenaltySlots    []SnapshotPenalty `json:"penalty_slots,omitempty"`
	WouldApply      string            `json:"would_apply"`
	Source          string            `json:"source"`
	PSelect         float64           `json:"p_select,omitempty"`
}

// RedactionSummary reports what was anonymized or excluded when building a
// feature snapshot, so the owner can audit the export before committing it.
type RedactionSummary struct {
	KeysHashed             int `json:"keys_hashed"`
	CompaniesClustered     int `json:"companies_clustered"`
	PenaltiesValuesStripped int `json:"penalties_values_stripped"`
	SkippedVerdictsExcluded int `json:"skipped_verdicts_excluded"`
	TextFieldsExcluded     int `json:"text_fields_excluded"`
}

// FeatureSnapshotExport is the result of BuildFeatureSnapshot.
type FeatureSnapshotExport struct {
	Data      []byte
	Rows      int
	Missing   []posting.Key
	Redaction RedactionSummary
}

// HashPostingKey returns the lowercase hex SHA-256 of a posting key.
func HashPostingKey(k posting.Key) string {
	sum := sha256.Sum256([]byte(string(k)))
	return hex.EncodeToString(sum[:])
}

// HashCompanyID returns an opaque canonical company cluster token ("co_<16-hex>")
// derived from a canonical company identifier.
func HashCompanyID(canonical string) string {
	norm := strings.ToLower(strings.TrimSpace(canonical))
	if norm == "" {
		return "co_0000000000000000"
	}
	sum := sha256.Sum256([]byte("vani:company:" + norm))
	return "co_" + hex.EncodeToString(sum[:8])
}

// BucketProb quantizes a probability or similarity score in [0, 1] to 0.05 steps.
func BucketProb(p float64) float64 {
	if math.IsNaN(p) || math.IsInf(p, 0) || p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	return math.Round(p*20) / 20
}

// BucketCoverage quantizes a 0-100 coverage score to nearest 5.
func BucketCoverage(c float64) int {
	if math.IsNaN(c) || math.IsInf(c, 0) || c <= 0 {
		return 0
	}
	if c >= 100 {
		return 100
	}
	return int(math.Round(c/5.0)) * 5
}

// BucketAgeDays maps raw posting age days into coarse representative buckets so
// exact timestamps cannot fingerprint postings.
func BucketAgeDays(days int) int {
	switch {
	case days <= 1:
		return 1
	case days <= 3:
		return 3
	case days <= 7:
		return 7
	case days <= 14:
		return 14
	case days <= 30:
		return 30
	case days <= 60:
		return 60
	case days <= 90:
		return 90
	default:
		return 120
	}
}

// BucketTitleRank clamps title signal rank into [-1, 3].
func BucketTitleRank(rank int) int {
	if rank < -1 {
		return -1
	}
	if rank > 3 {
		return 3
	}
	return rank
}

// BucketTitleHits clamps distinct target keyword title hits into [0, 3].
func BucketTitleHits(n int) int {
	if n < 0 {
		return 0
	}
	if n > 3 {
		return 3
	}
	return n
}

// BucketBodyHits clamps distinct target keyword body hits into [0, 4].
func BucketBodyHits(n int) int {
	if n < 0 {
		return 0
	}
	if n > 4 {
		return 4
	}
	return n
}

func snapshotSlotFrom(s jobinsight.Slot) SnapshotSlot {
	if s.Value == "" && !s.Answered && !s.HasP && !s.Disagree {
		return SnapshotSlot{}
	}
	out := SnapshotSlot{
		Value:    strings.TrimSpace(s.Value),
		Answered: s.Answered,
		HasP:     s.HasP,
		Disagree: s.Disagree,
	}
	if s.HasP {
		out.PBucket = BucketProb(s.P)
	}
	return out
}

func (s SnapshotSlot) toJobinsightSlot() jobinsight.Slot {
	return jobinsight.Slot{
		Value:    s.Value,
		Answered: s.Answered,
		P:        s.PBucket,
		HasP:     s.HasP,
		Disagree: s.Disagree,
	}
}

// ToInputs converts a FeatureSnapshotRow back into a text-free jobinsight.Inputs
// value for deterministic scoring and rankfit evaluation. Owner marks are always
// zeroed.
func (r FeatureSnapshotRow) ToInputs() jobinsight.Inputs {
	in := jobinsight.Inputs{
		RoleFit:           r.RoleFit.toJobinsightSlot(),
		DomainFit:         r.DomainFit.toJobinsightSlot(),
		Seniority:         r.Seniority.toJobinsightSlot(),
		Coverage:          float64(r.CoverageBucket),
		HasCoverage:       r.HasCoverage,
		PreferredEmployer: r.PreferredEmp,
		TitleSignals:      r.TitleSignals,
		TitleRank:         r.TitleRankBucket,
		Target:            r.Target,
		TitleHits:         r.TitleHitsBucket,
		BodyHits:          r.BodyHitsBucket,
		Semantic:          r.SemanticBucket,
		HasSemantic:       r.HasSemantic,
		AgeKnown:          r.AgeKnown,
		AgeDays:           r.AgeDays,
		SeenKnown:         r.SeenKnown,
		SeenDays:          r.SeenDays,
		AgeNeutral:        r.AgeNeutral,
		UndatedBoard:      r.UndatedBoard,
		KBMatch:           r.KBMatch.toJobinsightSlot(),
		Unsure:            r.Unsure,
		PartialOutage:     r.PartialOutage,
	}
	if !in.HasCoverage {
		in.Coverage = 0
	}
	if !in.HasSemantic {
		in.Semantic = 0
	}
	if len(r.PenaltySlots) > 0 {
		in.Penalties = make([]jobinsight.Penalty, 0, len(r.PenaltySlots))
		for _, p := range r.PenaltySlots {
			in.Penalties = append(in.Penalties, jobinsight.Penalty{
				Name: p.Slot,
				Slot: jobinsight.Slot{
					Answered: p.Answered,
					P:        p.PBucket,
					HasP:     p.HasP,
					Disagree: p.Disagree,
				},
			})
		}
	}
	return in
}

// BuildFeatureSnapshot exports every judged would_apply posting (yes, maybe, no)
// from s joined with recs into a deterministic, text-free, zero-PII JSONL
// snapshot sorted by key_sha256. Malformed label lines cause an error rather
// than a partial export.
func BuildFeatureSnapshot(
	s *Store,
	recs []ledger.Record,
	inputsFn func(ledger.Record) jobinsight.Inputs,
	companyIDFn func(ledger.Record) string,
) (FeatureSnapshotExport, error) {
	if s == nil {
		return FeatureSnapshotExport{}, errors.New("eval: store is required")
	}
	all, bad, err := s.Labels()
	if err != nil {
		return FeatureSnapshotExport{}, err
	}
	if bad > 0 {
		return FeatureSnapshotExport{}, fmt.Errorf("eval: %d malformed label lines; refusing to export a partial snapshot", bad)
	}
	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}
	keys := make([]posting.Key, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	var out FeatureSnapshotExport
	rows := make([]FeatureSnapshotRow, 0, len(keys))
	companies := map[string]bool{}

	for _, k := range keys {
		entry := all[k]
		verdict, ok := entry.Labels[WouldApply]
		if !ok {
			continue
		}
		if verdict == Skip {
			out.Redaction.SkippedVerdictsExcluded++
			continue
		}
		rec, found := byKey[k]
		if !found {
			out.Missing = append(out.Missing, k)
			continue
		}

		var in jobinsight.Inputs
		if inputsFn != nil {
			in = inputsFn(rec)
		}
		var canonicalCo string
		if companyIDFn != nil {
			canonicalCo = companyIDFn(rec)
		} else {
			canonicalCo = rec.Posting.Company
		}
		coID := HashCompanyID(canonicalCo)
		companies[coID] = true

		_, hasRank := parseRankAnnotation(rec.Annotations[ledger.AnnRank])
		ageDays := -1
		if in.AgeKnown {
			ageDays = BucketAgeDays(in.AgeDays)
		}
		seenDays := -1
		if in.SeenKnown {
			seenDays = BucketAgeDays(in.SeenDays)
		}

		row := FeatureSnapshotRow{
			V:               SnapshotSchemaVersion,
			KeySHA256:       HashPostingKey(k),
			CompanyID:       coID,
			Status:          string(rec.Status),
			HasRank:         hasRank,
			CoverageUnknown: ledger.CoverageUnknown(rec),
			AgeKnown:        in.AgeKnown,
			AgeDays:         ageDays,
			SeenKnown:       in.SeenKnown,
			SeenDays:        seenDays,
			AgeNeutral:      in.AgeNeutral,
			UndatedBoard:    in.UndatedBoard,
			RoleFit:         snapshotSlotFrom(in.RoleFit),
			DomainFit:       snapshotSlotFrom(in.DomainFit),
			Seniority:       snapshotSlotFrom(in.Seniority),
			HasCoverage:     in.HasCoverage,
			PreferredEmp:    in.PreferredEmployer,
			TitleSignals:    in.TitleSignals,
			Target:          in.Target,
			HasSemantic:     in.HasSemantic,
			KBMatch:         snapshotSlotFrom(in.KBMatch),
			Unsure:          in.Unsure,
			PartialOutage:   in.PartialOutage,
			WouldApply:      verdict,
			Source:          entry.Source,
			PSelect:         entry.PSelect,
		}
		if in.HasCoverage {
			row.CoverageBucket = BucketCoverage(in.Coverage)
		}
		if in.TitleSignals {
			row.TitleRankBucket = BucketTitleRank(in.TitleRank)
		}
		if in.Target {
			row.TitleHitsBucket = BucketTitleHits(in.TitleHits)
			row.BodyHitsBucket = BucketBodyHits(in.BodyHits)
		}
		if in.HasSemantic {
			row.SemanticBucket = BucketProb(in.Semantic)
		}
		if len(in.Penalties) > 0 {
			pens := make([]SnapshotPenalty, 0, len(in.Penalties))
			for _, p := range in.Penalties {
				slotName := strings.TrimSpace(p.Name)
				if !validSnapshotPenaltySlot(slotName) {
					continue
				}
				sp := SnapshotPenalty{
					Slot:     slotName,
					Answered: p.Slot.Answered,
					HasP:     p.Slot.HasP,
					Disagree: p.Slot.Disagree,
				}
				if p.Slot.HasP {
					sp.PBucket = BucketProb(p.Slot.P)
				}
				pens = append(pens, sp)
				out.Redaction.PenaltiesValuesStripped++
			}
			sort.Slice(pens, func(i, j int) bool { return pens[i].Slot < pens[j].Slot })
			row.PenaltySlots = pens
		}

		// Track stripped text fields (title, description, company, URL, location).
		out.Redaction.TextFieldsExcluded += 5
		rows = append(rows, row)
	}

	sort.Slice(rows, func(i, j int) bool {
		return rows[i].KeySHA256 < rows[j].KeySHA256
	})

	var buf bytes.Buffer
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			return FeatureSnapshotExport{}, err
		}
		if _, err := ValidateFeatureSnapshotLine(line); err != nil {
			return FeatureSnapshotExport{}, fmt.Errorf("eval: exported snapshot failed validation: %w", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}

	out.Data = buf.Bytes()
	out.Rows = len(rows)
	out.Redaction.KeysHashed = len(rows)
	out.Redaction.CompaniesClustered = len(companies)
	return out, nil
}

// WriteFeatureSnapshot writes an anonymized feature snapshot atomically.
func WriteFeatureSnapshot(path string, x FeatureSnapshotExport) error {
	return atomicfile.Write(path, x.Data)
}

// ParseFeatureSnapshot parses and strictly validates every line of a feature
// snapshot JSONL payload. Empty lines are ignored.
func ParseFeatureSnapshot(data []byte) ([]FeatureSnapshotRow, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), maxSnapshotLineBytes)
	var rows []FeatureSnapshotRow
	seen := map[string]bool{}
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		row, err := ValidateFeatureSnapshotLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		if seen[row.KeySHA256] {
			return nil, fmt.Errorf("line %d: duplicate key_sha256 %q", lineNo, row.KeySHA256)
		}
		seen[row.KeySHA256] = true
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan snapshot: %w", err)
	}
	return rows, nil
}

var (
	validStatuses = map[string]bool{
		string(posting.Live):      true,
		string(posting.Dropped):   true,
		string(posting.Unsure):    true,
		string(posting.Scored):    true,
		string(posting.Explained): true,
		string(posting.Digested):  true,
		string(posting.Dead):      true,
		string(posting.Duplicate): true,
	}
	validSlotEnums = func() map[string][]string {
		m := jdtriage.SlotValues()
		m[jdtriage.SlotDomainFit] = jdtriage.DomainFitOptionValues()
		m["kb_match"] = jobinsight.KBMatchOrder[:]
		return m
	}()
)

func validSnapshotPenaltySlot(slot string) bool {
	for _, sl := range jdtriage.Slots {
		if sl.Name == slot {
			return true
		}
	}
	return slot == jdtriage.SlotDomainFit
}

// ValidateFeatureSnapshotLine decodes one JSONL line with DisallowUnknownFields
// and enforces strict zero-text, zero-PII, and opaque-token invariants.
func ValidateFeatureSnapshotLine(raw []byte) (FeatureSnapshotRow, error) {
	if len(raw) > maxSnapshotLineBytes {
		return FeatureSnapshotRow{}, fmt.Errorf("snapshot line exceeds %d bytes", maxSnapshotLineBytes)
	}
	// First verify no free-text/PII string tokens exist anywhere in the JSON tree.
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid json: %w", err)
	}
	if err := checkNoFreeTextOrPII(generic, "$"); err != nil {
		return FeatureSnapshotRow{}, err
	}

	var row FeatureSnapshotRow
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&row); err != nil {
		return FeatureSnapshotRow{}, fmt.Errorf("schema decode: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return FeatureSnapshotRow{}, errors.New("trailing tokens after json object")
	}

	if row.V != SnapshotSchemaVersion {
		return FeatureSnapshotRow{}, fmt.Errorf("unsupported snapshot version %d (want %d)", row.V, SnapshotSchemaVersion)
	}
	if !validHash(row.KeySHA256) {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid key_sha256 %q", row.KeySHA256)
	}
	if !companyIDPattern.MatchString(row.CompanyID) {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid company_id %q (must match co_<16-hex>)", row.CompanyID)
	}
	if !validStatuses[row.Status] {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid status %q", row.Status)
	}
	if !slices.Contains(WouldApplyOptions, row.WouldApply) {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid would_apply %q", row.WouldApply)
	}
	if !validSource(row.Source) {
		return FeatureSnapshotRow{}, fmt.Errorf("invalid source %q", row.Source)
	}
	if row.Source == SourceManual {
		if row.PSelect != 0 {
			return FeatureSnapshotRow{}, errors.New("manual source must not carry p_select")
		}
	} else if !(row.PSelect >= MinInclusionProbability && row.PSelect <= 1) {
		return FeatureSnapshotRow{}, fmt.Errorf("p_select %v must be in [%g, 1]", row.PSelect, MinInclusionProbability)
	}
	if row.AgeDays < -1 || row.AgeDays > 3650 {
		return FeatureSnapshotRow{}, fmt.Errorf("age_days %d out of bounds", row.AgeDays)
	}
	if row.SeenDays < -1 || row.SeenDays > 3650 {
		return FeatureSnapshotRow{}, fmt.Errorf("seen_days %d out of bounds", row.SeenDays)
	}
	if row.CoverageBucket < 0 || row.CoverageBucket > 100 {
		return FeatureSnapshotRow{}, fmt.Errorf("coverage_bucket %d out of bounds", row.CoverageBucket)
	}
	if row.TitleRankBucket < -1 || row.TitleRankBucket > 3 {
		return FeatureSnapshotRow{}, fmt.Errorf("title_rank_bucket %d out of bounds", row.TitleRankBucket)
	}
	if row.TitleHitsBucket < 0 || row.TitleHitsBucket > 3 {
		return FeatureSnapshotRow{}, fmt.Errorf("title_hits_bucket %d out of bounds", row.TitleHitsBucket)
	}
	if row.BodyHitsBucket < 0 || row.BodyHitsBucket > 4 {
		return FeatureSnapshotRow{}, fmt.Errorf("body_hits_bucket %d out of bounds", row.BodyHitsBucket)
	}
	if math.IsNaN(row.SemanticBucket) || math.IsInf(row.SemanticBucket, 0) || row.SemanticBucket < 0 || row.SemanticBucket > 1 {
		return FeatureSnapshotRow{}, fmt.Errorf("semantic_bucket %v out of bounds", row.SemanticBucket)
	}

	if err := validateSnapshotSlot("role_fit", row.RoleFit); err != nil {
		return FeatureSnapshotRow{}, err
	}
	if err := validateSnapshotSlot(jdtriage.SlotDomainFit, row.DomainFit); err != nil {
		return FeatureSnapshotRow{}, err
	}
	if err := validateSnapshotSlot("seniority", row.Seniority); err != nil {
		return FeatureSnapshotRow{}, err
	}
	if err := validateSnapshotSlot("kb_match", row.KBMatch); err != nil {
		return FeatureSnapshotRow{}, err
	}
	for _, p := range row.PenaltySlots {
		if !validSnapshotPenaltySlot(p.Slot) {
			return FeatureSnapshotRow{}, fmt.Errorf("invalid penalty slot %q", p.Slot)
		}
		if math.IsNaN(p.PBucket) || math.IsInf(p.PBucket, 0) || p.PBucket < 0 || p.PBucket > 1 {
			return FeatureSnapshotRow{}, fmt.Errorf("penalty slot %q p_bucket %v out of bounds", p.Slot, p.PBucket)
		}
	}
	return row, nil
}

func validateSnapshotSlot(name string, s SnapshotSlot) error {
	if s.Value != "" && !slices.Contains(validSlotEnums[name], s.Value) {
		return fmt.Errorf("invalid %s value %q", name, s.Value)
	}
	if math.IsNaN(s.PBucket) || math.IsInf(s.PBucket, 0) || s.PBucket < 0 || s.PBucket > 1 {
		return fmt.Errorf("invalid %s p_bucket %v", name, s.PBucket)
	}
	return nil
}

func checkNoFreeTextOrPII(v any, path string) error {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if err := checkNoFreeTextOrPII(val, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		for i, val := range x {
			if err := checkNoFreeTextOrPII(val, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case string:
		if len(x) > maxSnapshotStringLen {
			return fmt.Errorf("%s exceeds max opaque token length (%d > %d)", path, len(x), maxSnapshotStringLen)
		}
		if strings.ContainsAny(x, " \t\r\n") {
			return fmt.Errorf("%s contains whitespace (free text rejected)", path)
		}
		if strings.Contains(x, "@") {
			return fmt.Errorf("%s contains '@' (email/PII rejected)", path)
		}
		if urlLikePattern.MatchString(x) {
			return fmt.Errorf("%s contains URL pattern (rejected)", path)
		}
		if rawATSKeyPattern.MatchString(x) {
			return fmt.Errorf("%s contains unhashed posting key prefix (rejected)", path)
		}
	}
	return nil
}

func parseRankAnnotation(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}
