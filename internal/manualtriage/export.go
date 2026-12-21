package manualtriage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// ExportSchemaVersion is the versioned wire contract for materialized
	// manual-retriage exports consumed by Lappi-decision's `qd-prep job-pairs`.
	ExportSchemaVersion = "vani-retriage-export.v1"
	// ExportVersion is the teacher-compatible row version (`eval.TeacherRow.V`).
	ExportVersion = 1
)

// ExportSlot is one answered triage slot in the teacher store's nested object
// shape (`eval.TeacherSlot`). Manual retriage only persists fully answered
// readings, so Reading is always "answered" and Value is always a listed option.
type ExportSlot struct {
	Reading string `json:"reading"`
	Value   string `json:"value"`
}

// ExportRow is one materialized line in a `vani-retriage-export.v1` JSONL file.
// Its fields mirror `eval.TeacherRow` with an explicit contract `schema_version`
// and without event-log fields (`op`, `text`, `prompt`).
type ExportRow struct {
	SchemaVersion string                `json:"schema_version"`
	V             int                   `json:"v"`
	Key           posting.Key           `json:"key"`
	TextSHA256    string                `json:"text_sha256"`
	Model         string                `json:"model"`
	FixtureSHA    string                `json:"fixture_sha"`
	PromptHash    string                `json:"prompt_hash"`
	Slots         map[string]ExportSlot `json:"slots"`
	At            time.Time             `json:"at"`
}

// ExportResult is the deterministic materialized retriage export and its counts.
type ExportResult struct {
	// Data is the JSONL payload, one ExportRow per live bound reading, sorted by
	// key so repeated exports of the same folded state produce identical bytes.
	Data []byte
	// Rows is the number of live bound readings written to Data.
	Rows int
	// SkippedUnbound is the number of live readings omitted because they lacked
	// one or more teacher provenance hashes (text_sha256, fixture_sha, prompt_hash).
	SkippedUnbound int
}

// Export replays the retriage store at dir through Read (folding all set and
// clear events so cleared keys are removed) and materializes all live bound
// readings into the `vani-retriage-export.v1` JSONL contract.
func Export(dir string) (ExportResult, error) {
	m, err := Read(dir)
	if err != nil {
		return ExportResult{}, err
	}
	return ExportReadings(m)
}

// ExportReadings deterministically materializes a folded live reading map into
// the `vani-retriage-export.v1` JSONL contract. Only live readings carrying all
// three provenance hashes (TextSHA256, FixtureSHA, PromptHash) are emitted;
// unbound readings are counted in SkippedUnbound.
func ExportReadings(m map[posting.Key]Reading) (ExportResult, error) {
	keys := make([]posting.Key, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var buf bytes.Buffer
	res := ExportResult{}
	for _, k := range keys {
		rd := m[k]
		if rd.Key == "" {
			rd.Key = k
		}
		if rd.TextSHA256 == "" || rd.FixtureSHA == "" || rd.PromptHash == "" {
			res.SkippedUnbound++
			continue
		}
		if err := CheckSlots(rd.Slots); err != nil {
			return ExportResult{}, fmt.Errorf("manualtriage: export %s: %w", k, err)
		}
		if err := checkModel(rd.Model); err != nil {
			return ExportResult{}, fmt.Errorf("manualtriage: export %s: %w", k, err)
		}
		if rd.At.IsZero() {
			return ExportResult{}, fmt.Errorf("manualtriage: export %s: %w: zero time", k, ErrInvalid)
		}
		if !hexOK(rd.TextSHA256) || !hexOK(rd.FixtureSHA) || !hexOK(rd.PromptHash) {
			return ExportResult{}, fmt.Errorf("manualtriage: export %s: %w: provenance hash is not a sha256", k, ErrInvalid)
		}
		slots := make(map[string]ExportSlot, len(rd.Slots))
		for name, val := range rd.Slots {
			slots[name] = ExportSlot{Reading: "answered", Value: val}
		}
		row := ExportRow{
			SchemaVersion: ExportSchemaVersion,
			V:             ExportVersion,
			Key:           rd.Key,
			TextSHA256:    rd.TextSHA256,
			Model:         rd.Model,
			FixtureSHA:    rd.FixtureSHA,
			PromptHash:    rd.PromptHash,
			Slots:         slots,
			At:            rd.At.UTC(),
		}
		line, err := json.Marshal(row)
		if err != nil {
			return ExportResult{}, fmt.Errorf("manualtriage: export marshal %s: %w", k, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
		res.Rows++
	}
	res.Data = buf.Bytes()
	return res, nil
}

// WriteExport writes the materialized export atomically to path without
// following symlinks.
func WriteExport(path string, data []byte) error {
	if err := atomicfile.Write(path, data); err != nil {
		return fmt.Errorf("manualtriage: write export: %w", err)
	}
	return nil
}
