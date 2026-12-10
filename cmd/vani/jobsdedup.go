package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// jobsDedupMirrorJSON is one dual-token mirror board pair in `jobs dedup --json`.
type jobsDedupMirrorJSON struct {
	Keep          pipeline.BoardRef `json:"keep"`
	Drop          pipeline.BoardRef `json:"drop"`
	Shared        int               `json:"shared"`
	Folded        int               `json:"folded"`
	KeepTotal     int               `json:"keep_total"`
	DropTotal     int               `json:"drop_total"`
	Overlap       float64           `json:"overlap"`
	RemoveCommand string            `json:"remove_command"`
}

// jobsDedupReply is `vani jobs dedup --json`.
type jobsDedupReply struct {
	failure
	DryRun            bool                  `json:"dry_run"`
	Records           int                   `json:"records"`
	Subjects          int                   `json:"subjects"`
	Examined          int                   `json:"examined"`
	Compared          int                   `json:"compared"`
	Skipped           int                   `json:"skipped"`
	Foldable          int                   `json:"foldable"`
	Folded            int                   `json:"folded"`
	Kept              int                   `json:"kept"`
	Waiting           int                   `json:"waiting"`
	Written           int                   `json:"written"`
	Mirrors           []jobsDedupMirrorJSON `json:"mirrors"`
	WorkedOnUnread    []string              `json:"worked_on_unread,omitempty"`
	WorkedOnTolerated string                `json:"worked_on_tolerated,omitempty"`
	Warning           string                `json:"warning,omitempty"`
}

// jobsDedup runs an on-demand, unbounded fold-only sweep over digested employer
// postings (`pipeline.FoldDigestedEmployers`) and detects dual-token mirror
// boards. It defaults to dry-run preview (reading the ledger lock-free) and
// writes ledger events only with --apply. It never mutates config.json.
func (e *env) jobsDedup(args []string) error {
	fsFlags := e.newFlags("jobs dedup")
	apply := fsFlags.Bool("apply", false, "write duplicate events to the ledger (default is dry-run preview)")
	dry := fsFlags.Bool("dry-run", false, "preview folds and mirror boards without writing to the ledger (default)")
	asJSON := e.jsonFlag(fsFlags, "one JSON object on stdout")
	if err := parse(fsFlags, args); err != nil {
		return err
	}
	if *apply && *dry {
		return usagef("jobs dedup: --apply and --dry-run are exclusive")
	}
	dryRun := !*apply

	reply := jobsDedupReply{
		DryRun:  dryRun,
		Mirrors: []jobsDedupMirrorJSON{},
	}

	worked := readWorkedOn(e.stateDir)
	if len(worked.unread) > 0 {
		reply.WorkedOnUnread = slices.Clone(worked.unread)
		reply.Warning = worked.note()
		if !dryRun {
			err := fmt.Errorf("jobs dedup: owner's work unreadable (%s); refusing to apply, 0 postings folded", strings.Join(worked.unread, "; "))
			return e.reply(*asJSON, &reply, err, nil)
		}
	}

	l, closeLedger, err := e.dedupLedger(dryRun)
	if err != nil {
		return e.reply(*asJSON, &reply, err, nil)
	}
	defer closeLedger()

	ctx, cancel := signalContext()
	defer cancel()

	opt := pipeline.EmployerDedupOptions{
		Protected: func(k posting.Key) bool { return worked.keys[k] },
		WorkedOn:  worked.protects,
		DryRun:    dryRun,
	}
	rep, err := pipeline.FoldDigestedEmployers(ctx, l, now(), opt)
	if err != nil {
		return e.reply(*asJSON, &reply, fmt.Errorf("jobs dedup: %w", err), nil)
	}

	// Best-effort watchlist lookup to preserve exact token casing in suggested
	// `vani watchlist remove` commands. Never mutates config.json.
	watchTokens := map[pipeline.BoardRef]string{}
	if cfg, cfgErr := e.loadConfig(); cfgErr == nil {
		for _, b := range cfg.Watchlist {
			ref := pipeline.BoardRef{ATS: b.ATS, Token: strings.ToLower(strings.TrimSpace(b.Token))}
			watchTokens[ref] = b.Token
		}
	}

	mirrors := make([]jobsDedupMirrorJSON, 0, len(rep.Mirrors))
	for _, m := range rep.Mirrors {
		dropToken := m.Drop.Token
		if tok, ok := watchTokens[m.Drop]; ok && tok != "" {
			dropToken = tok
		}
		mirrors = append(mirrors, jobsDedupMirrorJSON{
			Keep:          m.Keep,
			Drop:          m.Drop,
			Shared:        m.Shared,
			Folded:        m.Folded,
			KeepTotal:     m.KeepTotal,
			DropTotal:     m.DropTotal,
			Overlap:       m.Overlap,
			RemoveCommand: fmt.Sprintf("vani watchlist remove --ats %s --token %s", shellQuote(string(m.Drop.ATS)), shellQuote(dropToken)),
		})
	}

	reply.Records = rep.Records
	reply.Subjects = rep.Subjects
	reply.Examined = rep.Examined
	reply.Compared = rep.Compared
	reply.Skipped = rep.Skipped
	reply.Foldable = rep.Foldable
	reply.Folded = rep.Written
	reply.Kept = rep.Kept
	reply.Waiting = rep.Waiting
	reply.Written = rep.Written
	reply.Mirrors = mirrors
	reply.WorkedOnTolerated = worked.tolerated()
	if note := worked.note(); note != "" {
		reply.Warning = note
	}

	return e.reply(*asJSON, &reply, nil, func() {
		if reply.DryRun {
			fmt.Fprintf(e.stdout, "digested employer dedup (dry-run): %d foldable, %d kept, %d waiting (of %d digested employer postings; 0 written)\n",
				reply.Foldable, reply.Kept, reply.Waiting, reply.Subjects)
			if reply.Foldable > 0 {
				fmt.Fprintf(e.stdout, "run with --apply to fold %d duplicate posting(s)\n", reply.Foldable)
			}
		} else {
			fmt.Fprintf(e.stdout, "digested employer dedup: %d folded, %d kept, %d waiting (of %d digested employer postings; %d written)\n",
				reply.Folded, reply.Kept, reply.Waiting, reply.Subjects, reply.Written)
		}
		if len(reply.Mirrors) > 0 {
			fmt.Fprintf(e.stdout, "dual-token mirror boards detected (%d):\n", len(reply.Mirrors))
			for _, m := range reply.Mirrors {
				fmt.Fprintf(e.stdout, "  %s:%s <-> %s:%s  shared %d (%.0f%% overlap; %d vs %d digested)\n",
					m.Keep.ATS, m.Keep.Token, m.Drop.ATS, m.Drop.Token, m.Shared, m.Overlap*100, m.KeepTotal, m.DropTotal)
				fmt.Fprintf(e.stdout, "    remove mirror: %s\n", m.RemoveCommand)
			}
		}
		if reply.Warning != "" {
			fmt.Fprintf(e.stdout, "warning: %s\n", reply.Warning)
		}
		if reply.WorkedOnTolerated != "" {
			fmt.Fprintf(e.stdout, "note: %s\n", reply.WorkedOnTolerated)
		}
	})
}

// dedupLedger returns a lock-free snapshot ledger for dry-run, or the
// exclusively locked ledger for --apply.
func (e *env) dedupLedger(dry bool) (ledger.Ledger, func(), error) {
	dir := filepath.Join(e.stateDir, "ledger")
	if dry {
		snap, err := ledger.ReadSnapshot(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, fmt.Errorf("jobs dedup: read the ledger: %w", err)
		}
		if snap.Torn {
			fmt.Fprintln(e.stderr, "vani: jobs dedup: the ledger ends in a torn line; it was left out")
		}
		return snapshotLedger{recs: snap.Records}, func() {}, nil
	}
	led, err := ledger.Open(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("jobs dedup: open the ledger: %w", err)
	}
	return led, func() { _ = led.Close() }, nil
}
