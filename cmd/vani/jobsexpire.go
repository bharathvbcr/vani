package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	defaultExpireScrapesAge = "30d"
	expireScrapesReason     = "scrape expired"
)

type expireScrapesJSON struct {
	DryRun    bool   `json:"dry_run"`
	OlderThan string `json:"older_than"`
	Checked   int    `json:"checked"`
	Expired   int    `json:"expired"`
	Protected int    `json:"protected"`
	Fresh     int    `json:"fresh"`
	Note      string `json:"note,omitempty"`
}

func (e *env) jobsExpireScrapes(args []string) error {
	fs := e.newFlags("jobs expire-scrapes")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	dryRun := fs.Bool("dry-run", false, "preview closures without writing to the ledger")
	olderThanStr := fs.String("older-than", defaultExpireScrapesAge, "expire unrefreshed scrapes older than this duration (e.g. 30d, 720h)")
	if err := parse(fs, args); err != nil {
		return err
	}
	var out expireScrapesJSON
	err := func() error {
		if fs.NArg() != 0 {
			return usagef("jobs expire-scrapes: unexpected arguments")
		}
		olderThan, err := parseAgeDuration(*olderThanStr)
		if err != nil {
			return usagef("jobs expire-scrapes: --older-than %q: %v", *olderThanStr, err)
		}
		out.DryRun = *dryRun
		out.OlderThan = strings.TrimSpace(*olderThanStr)

		var warnNotes []string
		warnf := func(f string, a ...any) {
			msg := fmt.Sprintf(f, a...)
			warnNotes = append(warnNotes, msg)
			if !*asJSON {
				fmt.Fprintf(e.stderr, "vani: jobs expire-scrapes: %s\n", msg)
			}
		}
		protected := protectMarked(e.stateDir, warnf)
		worked := readWorkedOn(e.stateDir)

		ledgerDir := filepath.Join(e.stateDir, "ledger")
		var recs []ledger.Record
		var led ledger.Ledger
		if *dryRun {
			snap, err := ledger.ReadSnapshotScoped(ledgerDir, nil)
			if err != nil {
				return fmt.Errorf("jobs expire-scrapes: read ledger: %w", err)
			}
			recs = snap.Records
		} else {
			l, err := ledger.Open(ledgerDir)
			if errors.Is(err, ledger.ErrLocked) {
				hint := "another vani process holds the ledger lock; try again when it is done"
				if _, derr := liveDaemon(e.stateDir); derr == nil {
					hint = "the daemon is running and holds the ledger lock; stop it or try again when it is not running"
				}
				return fmt.Errorf("jobs expire-scrapes: %w (%s)", err, hint)
			}
			if err != nil {
				return fmt.Errorf("jobs expire-scrapes: open ledger: %w", err)
			}
			defer l.Close()
			led = l
			recs = l.All()
		}

		nowAt := now()
		cutoff := nowAt.Add(-olderThan)

		var targets []ledger.Record
		for _, r := range recs {
			if !isAnyScrapeKey(r.Key) || isClosedStatus(r.Status) {
				continue
			}
			out.Checked++
			refAt := r.LastEvent
			if refAt.IsZero() {
				refAt = r.FirstSeen
			}
			if !refAt.Before(cutoff) {
				out.Fresh++
				continue
			}
			if protected(r.Key) || worked.protects(r.Key, "") {
				out.Protected++
				continue
			}
			targets = append(targets, r)
		}

		if n := worked.note(); n != "" {
			warnNotes = append(warnNotes, n)
		}
		if len(warnNotes) > 0 {
			out.Note = strings.Join(warnNotes, "; ")
		}

		slices.SortFunc(targets, func(a, b ledger.Record) int {
			return cmp.Compare(a.Key, b.Key)
		})
		out.Expired = len(targets)

		if *dryRun || len(targets) == 0 {
			return nil
		}

		evs := make([]ledger.Event, 0, len(targets))
		for _, r := range targets {
			evs = append(evs, ledger.Event{
				V:      ledger.SchemaVersion,
				At:     nowAt,
				Key:    r.Key,
				Status: posting.Dead,
				Annotations: map[string]string{
					pipeline.DiedFromKey: string(r.Status),
					ledger.MissedRunsKey: "0",
				},
				Reason: expireScrapesReason,
			})
		}

		ctx, stop := signalContext()
		defer stop()
		if err := appendEventsBatched(ctx, led, evs); err != nil {
			return fmt.Errorf("jobs expire-scrapes: write ledger: %w", err)
		}
		return nil
	}()
	return e.reply(*asJSON, out, err, func() {
		if out.DryRun {
			fmt.Fprintf(e.stdout, "dry run: would expire %d scrape(s) older than %s (%d protected, %d fresh)\n",
				out.Expired, out.OlderThan, out.Protected, out.Fresh)
		} else {
			fmt.Fprintf(e.stdout, "expired %d scrape(s) older than %s (%d protected, %d fresh)\n",
				out.Expired, out.OlderThan, out.Protected, out.Fresh)
		}
		if out.Note != "" {
			fmt.Fprintf(e.stderr, "vani: jobs expire-scrapes: %s\n", out.Note)
		}
	})
}

func isAnyScrapeKey(k posting.Key) bool {
	if k.ATS() != posting.Page {
		return false
	}
	parts := strings.SplitN(string(k), ":", 3)
	return len(parts) == 3 && strings.HasSuffix(strings.ToLower(parts[1]), config.ScrapeSuffix)
}

func isClosedStatus(s posting.Status) bool {
	return s == posting.Dead || s == posting.Duplicate || s == posting.Dropped
}

// parseAgeDuration parses a positive duration string, accepting either a day
// count like "30d" or any Go time.ParseDuration string like "720h".
func parseAgeDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("must be a positive duration (e.g. 30d, 720h)")
	}
	if strings.HasSuffix(s, "d") {
		numStr := strings.TrimSuffix(s, "d")
		days, err := strconv.ParseInt(numStr, 10, 64)
		if err != nil || days <= 0 {
			return 0, errors.New("must be a positive duration (e.g. 30d, 720h)")
		}
		const maxDays = math.MaxInt64 / int64(24*time.Hour)
		if days > maxDays {
			return 0, errors.New("duration overflows")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, errors.New("must be a positive duration (e.g. 30d, 720h)")
	}
	return d, nil
}

func appendEventsBatched(ctx context.Context, led ledger.Ledger, evs []ledger.Event) error {
	for len(evs) > 0 {
		n := min(len(evs), ledger.MaxBatchEvents)
		if err := led.AppendBatch(ctx, evs[:n]); err != nil {
			return err
		}
		evs = evs[n:]
	}
	return nil
}
