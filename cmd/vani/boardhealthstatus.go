package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
)

// boardHealthFacet is what status says about the boards a run reads: the
// stale ones, the gone ones, the watched ones nothing tracks, the ones that
// used to list and now list none, and the ones that have never listed anything.
// All signals are computed from health.json and the folded ledger via
// evaluateBoardHealth (never from runs/last.json). Reporting only. Additive on
// status --json.
type boardHealthFacet struct {
	facet
	// Tracked is false when no run has written board health yet; the stale
	// list is then empty because nothing is known, not because nothing is wrong.
	Tracked bool `json:"tracked"`
	// Updated is when a run last folded its boards in.
	Updated        time.Time    `json:"updated,omitzero"`
	Stale          []staleBoard `json:"stale,omitempty"`
	StaleCount     int          `json:"stale_count,omitempty"`
	Gone           []staleBoard `json:"gone,omitempty"`
	GoneCount      int          `json:"gone_count,omitempty"`
	Untracked      []string     `json:"untracked,omitempty"`
	UntrackedCount int          `json:"untracked_count,omitempty"`
	Empty          []emptyBoard `json:"empty,omitempty"`
	EmptyCount     int          `json:"empty_count,omitempty"`
	EmptyNote      string       `json:"empty_note,omitempty"`
	// ListsNothing are watched boards whose good reads keep listing 0 with
	// nothing of theirs in the ledger (boardszero.go); ListsNothingNote says the
	// check could not run (the ledger could not be read).
	ListsNothing      []zeroBoard `json:"lists_nothing,omitempty"`
	ListsNothingCount int         `json:"lists_nothing_count,omitempty"`
	ListsNothingNote  string      `json:"lists_nothing_note,omitempty"`
	// GoneExpiryDays is the configured liveness.gone_board_expiry_days (0 when
	// automatic gone-board expiry is disabled). Additive.
	GoneExpiryDays int `json:"gone_expiry_days,omitempty"`
}

// boardHealthFacet reads board health and the ledger as they stand, judged at
// at. It writes nothing.
func (e *env) boardHealthFacet(cfg config.Config, at time.Time) boardHealthFacet {
	return e.boardHealthFacetFrom(cfg, at, nil)
}

// boardHealthFacetFrom is boardHealthFacet over a ledger fold the caller
// already holds (nil: read it once if any watched board needs it).
func (e *env) boardHealthFacetFrom(cfg config.Config, at time.Time, folded *foldedLedger) boardHealthFacet {
	doc, ok, warn := loadBoardHealthAt(boardHealthPath(e.stateDir), at)
	if !ok {
		f := boardHealthFacet{facet: facet{OK: true}}
		if warn != "" {
			f.OK, f.Reason = false, oneLine(warn, 300)
		}
		return f
	}
	var (
		recs      []ledger.Record
		hasLedger bool
		why       string
	)
	if needsLedgerCheck(doc, cfg.Watchlist, at) {
		switch {
		case folded != nil && folded.why != "":
			why = folded.why
		case folded != nil:
			recs, hasLedger = folded.recs, true
		default:
			snap, err := statusLedgerRead(filepath.Join(e.stateDir, "ledger"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				why = "the ledger could not be read: " + err.Error()
			} else {
				recs, hasLedger = snap.Records, true
			}
		}
	}
	// Both ledger checks (boards that used to list and now list none, and
	// boards that never listed) were skipped: each says so, so neither reads
	// as a clean check.
	var note, emptyNote string
	if why != "" {
		note = oneLine("boards that list nothing not checked: "+why, 300)
		emptyNote = oneLine("empty-board check skipped ("+why+")", 300)
	}
	eval := evaluateBoardHealth(doc, cfg.Watchlist, recs, hasLedger, at)
	return boardHealthFacet{
		facet:             facet{OK: true},
		Tracked:           true,
		Updated:           doc.Updated,
		Stale:             eval.Stale,
		StaleCount:        eval.StaleCount,
		Gone:              eval.Gone,
		GoneCount:         eval.GoneCount,
		Untracked:         eval.Untracked,
		UntrackedCount:    eval.UntrackedCount,
		Empty:             eval.Empty,
		EmptyCount:        eval.EmptyCount,
		ListsNothing:      eval.ListsNothing,
		ListsNothingCount: eval.ListsNothingCount,
		ListsNothingNote:  note,
		EmptyNote:         emptyNote,
		GoneExpiryDays:    cfg.Liveness.GoneBoardExpiryDays,
	}
}

// boardHealthLines are the status lines for f. A board nothing tracks, a health
// file no run has refreshed and a missing file are said, never read as "no
// stale board".
func boardHealthLines(f boardHealthFacet, at time.Time) []string {
	var out []string
	switch {
	case f.Reason != "":
		out = append(out, "board health: "+f.Reason)
	case !f.Tracked:
		out = append(out, "board health: no run has recorded it yet, so stale boards are not known")
	case !f.Updated.IsZero() && at.Sub(f.Updated) > boardStaleAfter:
		out = append(out, fmt.Sprintf("board health: last updated %s ago; no run has refreshed it, so it may be out of date",
			at.Sub(f.Updated).Round(time.Hour)))
	}
	staleKeys := make(map[string]bool, len(f.Stale))
	if f.StaleCount > 0 {
		out = append(out, fmt.Sprintf("stale boards (%d): no good read for over %s, so their postings are not refreshed:", f.StaleCount, boardStaleAfter))
		for _, s := range f.Stale {
			staleKeys[boardHealthKey(s.ATS, s.Token)] = true
			out = append(out, "  "+oneLine(staleBoardLineWith(s, at, f.GoneExpiryDays), 640))
		}
		if hidden := f.StaleCount - len(f.Stale); hidden > 0 {
			out = append(out, fmt.Sprintf("  (%d more)", hidden))
		}
	}
	var recentGone []staleBoard
	for _, g := range f.Gone {
		if !staleKeys[boardHealthKey(g.ATS, g.Token)] {
			recentGone = append(recentGone, g)
		}
	}
	if len(recentGone) > 0 {
		out = append(out, fmt.Sprintf("gone boards (%d): the ATS answered board not found:", len(recentGone)))
		for _, g := range recentGone {
			out = append(out, "  "+oneLine(staleBoardLineWith(g, at, f.GoneExpiryDays), 640))
		}
	}
	if f.UntrackedCount > 0 {
		out = append(out, fmt.Sprintf("boards not tracked yet (%d, no board health entry): %s", f.UntrackedCount, strings.Join(f.Untracked, ", ")))
	}
	if f.EmptyNote != "" {
		out = append(out, "boards that list nothing now: "+oneLine(f.EmptyNote, 300))
	} else if f.EmptyCount > 0 {
		out = append(out, fmt.Sprintf("boards that list nothing now though they listed before (%d):", f.EmptyCount))
		for _, b := range f.Empty {
			out = append(out, "  "+oneLine(emptyBoardLine(b), 400))
		}
		if hidden := f.EmptyCount - len(f.Empty); hidden > 0 {
			out = append(out, fmt.Sprintf("  (%d more)", hidden))
		}
	}
	return append(out, zeroBoardLines(f.ListsNothing, f.ListsNothingCount, f.ListsNothingNote)...)
}
