package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const (
	readinessFileVersion = 1
	maxReadinessBytes    = 64 << 10
)

type readinessStore struct {
	Version int                        `json:"version"`
	Boards  map[string]readinessRecord `json:"boards"`
}

type readinessRecord struct {
	Tier                sources.ReadinessTier `json:"tier"`
	Reason              string                `json:"reason,omitempty"`
	VerifiedAt          time.Time             `json:"verified_at,omitzero"`
	ConsecutiveFailures int                   `json:"consecutive_failures,omitempty"`
	LastProbeAt         time.Time             `json:"last_probe_at,omitzero"`
	LastError           string                `json:"last_error,omitempty"`
}

func readinessPath(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "sources", "readiness.json")
}

// loadBoardReadiness returns the effective readiness table for all five
// multi-employer job boards, overlaying any persisted verification records
// from <stateDir>/sources/readiness.json onto sources.DefaultJobBoardReadiness.
func loadBoardReadiness(stateDir string) []sources.BoardReadiness {
	base := sources.DefaultJobBoardReadiness()
	path := readinessPath(stateDir)
	if path == "" {
		return base
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || len(raw) > maxReadinessBytes {
		return base
	}
	var st readinessStore
	if err := json.Unmarshal(raw, &st); err != nil || st.Version != readinessFileVersion || len(st.Boards) == 0 {
		return base
	}
	for i := range base {
		rec, ok := st.Boards[string(base[i].ATS)]
		if !ok || !rec.Tier.Valid() {
			continue
		}
		base[i].Tier = rec.Tier
		if rec.Reason != "" {
			base[i].Reason = rec.Reason
		} else if rec.Tier == sources.ReadinessVerified {
			base[i].Reason = "verified via vani source verify"
			base[i].NextStep = ""
		}
		if !rec.VerifiedAt.IsZero() {
			base[i].VerifiedAt = rec.VerifiedAt
		}
		if rec.ConsecutiveFailures > 0 {
			base[i].ConsecutiveFailures = rec.ConsecutiveFailures
		}
		if !rec.LastProbeAt.IsZero() {
			base[i].LastProbeAt = rec.LastProbeAt
		}
		if rec.LastError != "" {
			base[i].LastError = rec.LastError
		}
	}
	return base
}

// readinessOf returns the effective readiness record for ats.
func readinessOf(stateDir string, ats posting.ATS) (sources.BoardReadiness, bool) {
	for _, r := range loadBoardReadiness(stateDir) {
		if r.ATS == ats {
			return r, true
		}
	}
	return sources.BoardReadiness{}, false
}

// readinessLockWait bounds how long saveBoardReadiness waits for another
// command's read-modify-write of the readiness table.
const readinessLockWait = 10 * time.Second

// updateBoardReadiness performs a locked, atomic read-modify-write for one
// multi-employer board's readiness record in <stateDir>/sources/readiness.json.
// fn receives the previous persisted record (or the compiled-in default tier if
// none exists yet) and returns the updated record to persist.
func updateBoardReadiness(stateDir string, ats posting.ATS, fn func(prev readinessRecord) readinessRecord) (readinessRecord, error) {
	base, ok := sources.DefaultReadinessOf(ats)
	if !ok {
		return readinessRecord{}, fmt.Errorf("readiness: %q is not a multi-employer job board", ats)
	}
	path := readinessPath(stateDir)
	if path == "" {
		return readinessRecord{}, errors.New("readiness: state dir is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return readinessRecord{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), readinessLockWait)
	defer cancel()
	lk, err := filelock.Acquire(ctx, path+".lock")
	if err != nil {
		return readinessRecord{}, fmt.Errorf("readiness: lock: %w", err)
	}
	defer func() { _ = lk.Release() }()
	st := readinessStore{Version: readinessFileVersion, Boards: map[string]readinessRecord{}}
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 && len(raw) <= maxReadinessBytes {
		var prev readinessStore
		if json.Unmarshal(raw, &prev) == nil && prev.Version == readinessFileVersion && prev.Boards != nil {
			st.Boards = prev.Boards
		}
	}
	prev, exists := st.Boards[string(ats)]
	if !exists || !prev.Tier.Valid() {
		prev = readinessRecord{Tier: base.Tier, Reason: base.Reason}
	}
	next := fn(prev)
	if !next.Tier.Valid() {
		return readinessRecord{}, fmt.Errorf("readiness: invalid tier %q", next.Tier)
	}
	next.Reason = oneLine(next.Reason, 200)
	next.LastError = oneLine(next.LastError, 200)
	if !next.VerifiedAt.IsZero() {
		next.VerifiedAt = next.VerifiedAt.UTC()
	}
	if !next.LastProbeAt.IsZero() {
		next.LastProbeAt = next.LastProbeAt.UTC()
	}
	if next.ConsecutiveFailures < 0 {
		next.ConsecutiveFailures = 0
	}
	st.Boards[string(ats)] = next
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return readinessRecord{}, err
	}
	data = append(data, '\n')
	if err := atomicfile.Write(path, data); err != nil {
		return readinessRecord{}, err
	}
	return next, nil
}

// saveBoardReadiness persists one multi-employer board's readiness state to
// <stateDir>/sources/readiness.json atomically. The read-modify-write runs
// under <path>.lock, so two commands changing different boards at once both
// keep their decision (the atomic rename alone prevents a torn file, not a
// lost update).
func saveBoardReadiness(stateDir string, ats posting.ATS, tier sources.ReadinessTier, reason string, at time.Time) error {
	_, err := updateBoardReadiness(stateDir, ats, func(_ readinessRecord) readinessRecord {
		rec := readinessRecord{Tier: tier, Reason: reason}
		if tier == sources.ReadinessVerified {
			rec.VerifiedAt = at.UTC()
		}
		return rec
	})
	return err
}

// configCheckReadinessWarnings returns warning lines for any unverified or
// quarantined multi-employer job board present in wl.
func configCheckReadinessWarnings(wl []sources.Board, stateDir string) []string {
	byATS := map[posting.ATS]sources.BoardReadiness{}
	for _, r := range loadBoardReadiness(stateDir) {
		byATS[r.ATS] = r
	}
	var out []string
	seen := map[posting.ATS]bool{}
	for _, b := range wl {
		if seen[b.ATS] {
			continue
		}
		r, ok := byATS[b.ATS]
		if !ok || r.Tier == sources.ReadinessVerified {
			continue
		}
		seen[b.ATS] = true
		msg := fmt.Sprintf("board %s/%s (%s) is %s: %s", b.ATS, b.Token, r.Name, r.Tier, r.Reason)
		var meta []string
		if r.ConsecutiveFailures > 0 {
			meta = append(meta, fmt.Sprintf("consecutive_failures=%d", r.ConsecutiveFailures))
		}
		if !r.LastProbeAt.IsZero() {
			meta = append(meta, "last_probe_at="+r.LastProbeAt.UTC().Format(time.RFC3339))
		}
		if len(meta) > 0 {
			msg += " (" + strings.Join(meta, ", ") + ")"
		}
		if r.LastError != "" && r.LastError != r.Reason {
			msg += "; last_error: " + r.LastError
		}
		if r.NextStep != "" {
			msg += "; next step: " + r.NextStep
		}
		out = append(out, msg)
	}
	return out
}

// jobBoardStatusLines formats the readiness section for text `vani status`.
func jobBoardStatusLines(boards []sources.BoardReadiness, wl []sources.Board) []string {
	if len(boards) == 0 {
		return nil
	}
	watched := map[posting.ATS]bool{}
	for _, b := range wl {
		watched[b.ATS] = true
	}
	var lines []string
	lines = append(lines, "job boards:")
	for _, r := range boards {
		tag := ""
		if watched[r.ATS] {
			tag = " (watched)"
		}
		line := fmt.Sprintf("  %-2s %-13s %-11s%s", r.ATS, r.Name, r.Tier, tag)
		var meta []string
		if !r.VerifiedAt.IsZero() {
			meta = append(meta, "verified "+r.VerifiedAt.UTC().Format("2006-01-02"))
		}
		if !r.LastProbeAt.IsZero() {
			meta = append(meta, "last_probe_at="+r.LastProbeAt.UTC().Format(time.RFC3339))
		}
		if r.ConsecutiveFailures > 0 {
			meta = append(meta, fmt.Sprintf("consecutive_failures=%d", r.ConsecutiveFailures))
		}
		if r.LastError != "" {
			meta = append(meta, "last_error="+r.LastError)
		}
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, ", ") + ")"
		}
		if r.Tier != sources.ReadinessVerified && r.NextStep != "" {
			line += " — " + r.NextStep
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return lines
}
