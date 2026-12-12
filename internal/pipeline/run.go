package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TitleDrops reports whether the policy drops a posting by its title alone (a
// title exclusion or title reading), or is nil when the policy has neither
// exclusions nor title readings.
func (p DropPolicy) TitleDrops() func(string) bool {
	if !p.Prefilters() {
		return nil
	}
	return func(title string) bool {
		_, _, dropped := p.EvaluatePosting(posting.Posting{Title: title})
		return dropped
	}
}

// ListedFieldMask identifies which posting fields are complete at listing time
// and therefore safe for listing-time prefiltering (DropPolicy.ListedDropsFor).
type ListedFieldMask uint8

const (
	FieldTitle ListedFieldMask = 1 << iota
	FieldCompany
	FieldLocation
	FieldRemote
	FieldDescription

	// ListedFieldsAll includes every field a listing row may populate.
	ListedFieldsAll = FieldTitle | FieldCompany | FieldLocation | FieldRemote | FieldDescription
)

// ListedDrops reports whether the policy drops a posting from what a board's
// listing says of it (workday.Options.DropListed: title, company, location),
// or is nil when the policy has neither exclusions nor title readings.
func (p DropPolicy) ListedDrops() func(posting.Posting) bool {
	if !p.Prefilters() {
		return nil
	}
	return func(post posting.Posting) bool {
		_, _, dropped := p.EvaluatePosting(post)
		return dropped
	}
}

// ListedDropsFor reports whether the policy drops a posting using only the
// fields enabled in mask, or is nil when the policy has neither exclusions nor
// title readings (or mask is empty). When FieldLocation is omitted from mask,
// Locations and OnlyLocations exclusion checks are skipped. Any non-nil
// recorder receives the original unmasked posting alongside the matched rule
// so prefilter audit samples retain all raw listing fields for diagnostics.
func (p DropPolicy) ListedDropsFor(mask ListedFieldMask, record ...func(post posting.Posting, rule string)) func(posting.Posting) bool {
	if !p.Prefilters() || mask == 0 {
		return nil
	}
	return func(post posting.Posting) bool {
		_, reason, dropped := p.EvaluatePostingFor(post, mask)
		if dropped {
			rule := PrefilterRule(reason)
			for _, rec := range record {
				if rec != nil {
					rec(post, rule)
				}
			}
		}
		return dropped
	}
}

// PrefilterDropper reports whether the runner would drop a record before
// asking any backend (a live posting an exclusion or the policy's title
// reading drops), or is nil when the policy has neither. It is
// AdvancePlan.TitleDrop.
func (p DropPolicy) PrefilterDropper() func(ledger.Record) bool {
	return p.PrefilterDropperProtected(nil)
}

// PrefilterDropperProtected is PrefilterDropper with mark protection:
// exclusions are skipped for live records where protect(r.Key) is true,
// matching Runner.Advance.
func (p DropPolicy) PrefilterDropperProtected(protect func(posting.Key) bool) func(ledger.Record) bool {
	if !p.Prefilters() {
		return nil
	}
	return func(r ledger.Record) bool {
		if r.Status != posting.Live {
			return false
		}
		_, _, dropped := p.EvaluatePostingProtected(r.Key, r.Posting, protect)
		return dropped
	}
}

// BoardCounts is what the listing stage read: how many boards were configured
// and how many of them could be read.
type BoardCounts struct {
	Configured, Read int
}

// RunStages are the stages of one daily run. Run owns their order and the
// rules between them; the caller owns what each stage does (it wires the
// concrete egress client, sources, ledger and decision backends) and keeps
// whatever the stages hand to each other.
type RunStages struct {
	// Start assembles what the run needs to triage and returns what ends it.
	// It comes first: a run that cannot triage must not fetch boards for
	// nothing. Required.
	Start func(ctx context.Context) (stop func(), err error)
	// Drain folds what the browser extension spooled into the ledger Live
	// before the boards are read; the advance phase picks them up with the
	// rest. It reports its own trouble as warnings. Optional.
	Drain func(ctx context.Context)
	// Boards lists and reconciles every configured board and records what each
	// board did for the run record. A single bad board is a warning inside it,
	// and its postings are left untouched (an unread board must never count as
	// "every posting disappeared"). Required.
	Boards func(ctx context.Context) (BoardCounts, error)
	// NearDups runs the near-duplicate stage over the ledger. Required.
	NearDups func(ctx context.Context) error
	// Exclusions drops the kept postings the configured exclusions now match
	// and reopens the excluded ones they no longer match, before anything is
	// advanced. Optional.
	Exclusions func(ctx context.Context) error
	// Logos refreshes company icons for the Jobs list: bounded, warn-only.
	// Optional.
	Logos func(ctx context.Context)
	// Plan is the advance plan; Skip ends the run after the listing. Required.
	Plan func() AdvancePlan
	// Warm runs before the advance phase and never fails the run. Optional.
	Warm func(ctx context.Context)
	// DrainNotes runs after Warm and before the main advance phase to explain
	// scored postings deferred by an earlier day's notes budget. Optional. A
	// non-nil error ends the run after handing its report to Advanced.
	DrainNotes func(ctx context.Context) (AdvanceReport, error)
	// Deps is what the advance phase runs against, read after Warm. Required.
	Deps func() AdvanceDeps
	// Advanced receives the advance report however the phase ended (a refused
	// or failed phase leaves a report too). Optional.
	Advanced func(AdvanceReport)
	// Backfill runs after the advance phase when it ended without an error and the
	// run was not cancelled: it spends what the phase left of a bounded budget on
	// postings already triaged (the escalation backfill). It shares the ledger
	// the run holds and never fails the run. Optional.
	Backfill func(ctx context.Context)
}

// ErrNoBoardRead means boards were configured and none could be read.
var ErrNoBoardRead = errors.New("no board could be read")

// Run is one daily pass: start, drain the spool, list and reconcile the boards,
// annotate near-duplicates, apply exclusions, refresh logos, then advance postings. It fails as a
// whole only when no board could be read, the ledger fails or a stage that
// must run fails. The same Advance serves every other caller of the phase.
func Run(ctx context.Context, st RunStages) error {
	if st.Start == nil || st.Boards == nil || st.NearDups == nil || st.Plan == nil || st.Deps == nil {
		return fmt.Errorf("run: %w: a required stage is missing", ErrStageMissing)
	}
	stop, err := st.Start(ctx)
	if err != nil {
		return err
	}
	if stop != nil {
		defer stop()
	}
	if st.Drain != nil {
		st.Drain(ctx)
	}
	counts, err := st.Boards(ctx)
	if err != nil {
		return err
	}
	if counts.Configured > 0 && counts.Read == 0 {
		return ErrNoBoardRead
	}
	if err := st.NearDups(ctx); err != nil {
		return err
	}
	if st.Exclusions != nil {
		if err := st.Exclusions(ctx); err != nil {
			return err
		}
	}
	if st.Logos != nil {
		st.Logos(ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	plan := st.Plan()
	if plan.Skip {
		plan.warnf("advance phase skipped (--list-only): new postings stay live for the next run")
		return nil
	}
	if st.Warm != nil {
		st.Warm(ctx)
	}
	var drainRep AdvanceReport
	if st.DrainNotes != nil {
		var derr error
		drainRep, derr = st.DrainNotes(ctx)
		if derr != nil {
			if st.Advanced != nil {
				st.Advanced(drainRep)
			}
			return derr
		}
	}
	rep, err := Advance(ctx, plan, st.Deps())
	rep = MergeAdvanceReports(drainRep, rep)
	if st.Advanced != nil {
		st.Advanced(rep)
	}
	if err == nil && st.Backfill != nil && ctx.Err() == nil {
		st.Backfill(ctx)
	}
	return err
}
