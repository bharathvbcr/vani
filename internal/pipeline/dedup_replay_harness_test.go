package pipeline

// The multi-day dedup replay harness (ported from #581, synthetic archive only).
// It lives in test files: nothing here ships in the binary, and there is no
// exporter from a real ledger. Archives are written by hand, never derived from
// the owner's ledger.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// DedupReplayArchiveVersion is the schema version of a synthetic multi-day
// deduplication replay archive.
const (
	DedupReplayArchiveVersionV1 = "dedup-replay.v1"
	DedupReplayArchiveVersion   = "dedup-replay.v2"
)

const (
	// MaxReplayArchiveBytes bounds the size of a replay archive loaded from disk.
	MaxReplayArchiveBytes = 16 << 20
	// MaxReplayDays bounds the number of day steps in one archive.
	MaxReplayDays = 365
	// MaxReplayEvents bounds the total number of events in one archive.
	MaxReplayEvents = 50000
)

// DedupReplayArchive is a synthetic, deterministic multi-day ledger stream
// paired with ground-truth cluster labels for offline deduplication evaluation.
type DedupReplayArchive struct {
	Version     string               `json:"version"`
	Description string               `json:"description,omitempty"`
	Days        []ReplayDay          `json:"days"`
	GroundTruth []ReplayClusterLabel `json:"ground_truth"`
}

// ReplayDay is one chronological batch of direct ledger seed events and/or
// synthetic board listings replayed through Reconcile, followed by
// RepairWrongWayFolds and AnnotateNearDuplicates at Now.
type ReplayDay struct {
	Day           int                  `json:"day"`
	Now           time.Time            `json:"now"`
	Events        []ReplayEvent        `json:"events,omitempty"`
	BoardListings []ReplayBoardListing `json:"board_listings,omitempty"`
}

// ReplayBoardListing is one synthetic board listing batch replayed through
// Reconciler.Reconcile (or Reconciler.ReconcilePartial when Partial is true).
type ReplayBoardListing struct {
	At       time.Time       `json:"at,omitempty"`
	Board    sources.Board   `json:"board"`
	Partial  bool            `json:"partial,omitempty"`
	Postings []ReplayPosting `json:"postings"`
}

// ReplayEvent is one synthetic ledger event in a ReplayDay.
type ReplayEvent struct {
	At      time.Time      `json:"at"`
	Key     posting.Key    `json:"key"`
	Status  posting.Status `json:"status"`
	Posting *ReplayPosting `json:"posting,omitempty"`
	// DuplicateOf is set only for pre-existing wrong-way duplicate seed events
	// used to exercise RepairWrongWayFolds during replay.
	DuplicateOf posting.Key `json:"duplicate_of,omitempty"`
	// Protected, WorkedOn, and CarryOver are boolean policy flags standing in
	// for the production NearDupOptions callbacks.
	Protected bool `json:"protected,omitempty"`
	WorkedOn  bool `json:"worked_on,omitempty"`
	CarryOver bool `json:"carry_over,omitempty"`
}

// ReplayPosting carries only the non-private posting fields read by
// Reconcile, AnnotateNearDuplicates, and RepairWrongWayFolds.
type ReplayPosting struct {
	Key         posting.Key `json:"key,omitempty"`
	ATS         posting.ATS `json:"ats"`
	Company     string      `json:"company"`
	Title       string      `json:"title"`
	Location    string      `json:"location,omitempty"`
	Remote      bool        `json:"remote,omitempty"`
	URL         string      `json:"url,omitempty"`
	ApplyURL    string      `json:"apply_url,omitempty"`
	Description string      `json:"description,omitempty"`
	SourceHost  string      `json:"source_host,omitempty"`
	PostedAt    time.Time   `json:"posted_at,omitzero"`
	SeenAt      time.Time   `json:"seen_at,omitzero"`
}

// ReplayClusterLabel is the ground-truth cluster assignment for one posting
// key. IngestClusterID and IngestSurvivorKey, when set, evaluate the posting
// against the ingest-only Reconcile checkpoint before RepairWrongWayFolds and
// AnnotateNearDuplicates run.
type ReplayClusterLabel struct {
	Key               posting.Key    `json:"key"`
	ClusterID         string         `json:"cluster_id"`
	SurvivorKey       posting.Key    `json:"survivor_key,omitempty"`
	IngestClusterID   string         `json:"ingest_cluster_id,omitempty"`
	IngestSurvivorKey posting.Key    `json:"ingest_survivor_key,omitempty"`
	Category          string         `json:"category"`
	ExpectedStatus    posting.Status `json:"expected_status,omitempty"`
	ExpectedLifecycle string         `json:"expected_lifecycle,omitempty"` // "kept", "carried_over", "waiting", "repaired"
	Note              string         `json:"note,omitempty"`
}

// maxStoredPairMismatches bounds the pair mismatches one stage stores for
// diagnostics: pairs grow with the square of the labels.
const maxStoredPairMismatches = 200

// scoreDedupPairs scores every unordered pair of labels, true cluster by
// clusterOf against predicted cluster pred, into overall and the per-category
// counts (ensureCat), and returns up to maxStoredPairMismatches mismatches with
// the number left out. A pair across categories counts in those categories only
// when it is a false merge, which penalizes both so it cannot hide; a correct
// cross-category merge is not a false merge in either.
func scoreDedupPairs(labels []ReplayClusterLabel, clusterOf func(ReplayClusterLabel) string, pred map[posting.Key]posting.Key, overall *DedupCategoryMetrics, ensureCat func(string) *DedupCategoryMetrics) (stored []DedupPairMismatch, omitted int) {
	keep := func(m DedupPairMismatch) {
		if len(stored) < maxStoredPairMismatches {
			stored = append(stored, m)
		} else {
			omitted++
		}
	}
	for i := 0; i < len(labels); i++ {
		for j := i + 1; j < len(labels); j++ {
			li, lj := labels[i], labels[j]
			trueSame := clusterOf(li) == clusterOf(lj)
			predSame := pred[li.Key] == pred[lj.Key]

			overall.Pairs++
			switch {
			case trueSame && predSame:
				overall.TP++
			case !trueSame && predSame:
				overall.FP++
				keep(DedupPairMismatch{Kind: "fp", KeyA: li.Key, KeyB: lj.Key, Category: li.Category})
			case trueSame && !predSame:
				overall.FN++
				keep(DedupPairMismatch{Kind: "fn", KeyA: li.Key, KeyB: lj.Key, Category: li.Category})
			default:
				overall.TN++
			}

			if li.Category == lj.Category {
				cm := ensureCat(li.Category)
				cm.Pairs++
				switch {
				case trueSame && predSame:
					cm.TP++
				case !trueSame && predSame:
					cm.FP++
				case trueSame && !predSame:
					cm.FN++
				default:
					cm.TN++
				}
			} else if !trueSame && predSame {
				for _, cat := range []string{li.Category, lj.Category} {
					cm := ensureCat(cat)
					cm.Pairs++
					cm.FP++
				}
			}
		}
	}
	return stored, omitted
}

// LoadDedupReplayArchive reads and validates a DedupReplayArchive JSON file.
func LoadDedupReplayArchive(path string) (*DedupReplayArchive, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: stat %s: %w", path, err)
	}
	if fi.Size() > MaxReplayArchiveBytes {
		return nil, fmt.Errorf("dedup replay: archive %s exceeds %d bytes", path, MaxReplayArchiveBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: read %s: %w", path, err)
	}
	var arch DedupReplayArchive
	if err := json.Unmarshal(raw, &arch); err != nil {
		return nil, fmt.Errorf("dedup replay: decode %s: %w", path, err)
	}
	if err := arch.Validate(); err != nil {
		return nil, err
	}
	return &arch, nil
}

// Validate checks structural invariants on a DedupReplayArchive.
func (a *DedupReplayArchive) Validate() error {
	if a == nil {
		return errors.New("dedup replay: nil archive")
	}
	if a.Version != DedupReplayArchiveVersion && a.Version != DedupReplayArchiveVersionV1 {
		return fmt.Errorf("dedup replay: unsupported version %q (want %q or %q)", a.Version, DedupReplayArchiveVersion, DedupReplayArchiveVersionV1)
	}
	if len(a.Days) == 0 {
		return errors.New("dedup replay: archive has no days")
	}
	if len(a.Days) > MaxReplayDays {
		return fmt.Errorf("dedup replay: too many days (%d > %d)", len(a.Days), MaxReplayDays)
	}
	if len(a.GroundTruth) == 0 {
		return errors.New("dedup replay: archive has no ground truth labels")
	}
	totalEvents := 0
	seenEventKey := map[posting.Key]bool{}
	for i, d := range a.Days {
		if i > 0 && d.Day <= a.Days[i-1].Day {
			return fmt.Errorf("dedup replay: days not strictly increasing at index %d (%d <= %d)", i, d.Day, a.Days[i-1].Day)
		}
		if d.Now.IsZero() {
			return fmt.Errorf("dedup replay: day %d has zero now timestamp", d.Day)
		}
		totalEvents += len(d.Events)
		if totalEvents > MaxReplayEvents {
			return fmt.Errorf("dedup replay: too many events (> %d)", MaxReplayEvents)
		}
		for _, ev := range d.Events {
			if ev.Key == "" {
				return fmt.Errorf("dedup replay: day %d has event with empty key", d.Day)
			}
			if !ev.Status.Valid() {
				return fmt.Errorf("dedup replay: day %d key %s has invalid status %q", d.Day, ev.Key, ev.Status)
			}
			seenEventKey[ev.Key] = true
		}
		for j, bl := range d.BoardListings {
			if bl.Board.ATS == "" || strings.TrimSpace(bl.Board.Token) == "" {
				return fmt.Errorf("dedup replay: day %d board_listing[%d] missing board ats or token", d.Day, j)
			}
			totalEvents += len(bl.Postings)
			if totalEvents > MaxReplayEvents {
				return fmt.Errorf("dedup replay: too many events (> %d)", MaxReplayEvents)
			}
			for k, p := range bl.Postings {
				if p.Key == "" {
					return fmt.Errorf("dedup replay: day %d board_listing[%d] posting[%d] has empty key", d.Day, j, k)
				}
				seenEventKey[p.Key] = true
			}
		}
	}
	seenLabel := map[posting.Key]bool{}
	for _, lbl := range a.GroundTruth {
		if lbl.Key == "" || lbl.ClusterID == "" || lbl.Category == "" {
			return fmt.Errorf("dedup replay: incomplete ground truth label %+v", lbl)
		}
		if lbl.IngestSurvivorKey != "" && lbl.IngestClusterID == "" {
			return fmt.Errorf("dedup replay: ground truth key %s sets ingest_survivor_key without ingest_cluster_id", lbl.Key)
		}
		if seenLabel[lbl.Key] {
			return fmt.Errorf("dedup replay: duplicate ground truth label for %s", lbl.Key)
		}
		if !seenEventKey[lbl.Key] {
			return fmt.Errorf("dedup replay: ground truth key %s never appears in events or board_listings", lbl.Key)
		}
		if lbl.ExpectedStatus != "" && !lbl.ExpectedStatus.Valid() {
			return fmt.Errorf("dedup replay: ground truth key %s has invalid expected_status %q", lbl.Key, lbl.ExpectedStatus)
		}
		switch lbl.ExpectedLifecycle {
		case "", "kept", "carried_over", "waiting", "repaired":
		default:
			return fmt.Errorf("dedup replay: ground truth key %s has unsupported expected_lifecycle %q", lbl.Key, lbl.ExpectedLifecycle)
		}
		seenLabel[lbl.Key] = true
	}
	return nil
}

// DedupPairMismatch records a false merge (FP) or missed merge (FN) for
// diagnostics when inspecting replay failures.
type DedupPairMismatch struct {
	Kind     string      `json:"kind"` // "fp" or "fn"
	KeyA     posting.Key `json:"key_a"`
	KeyB     posting.Key `json:"key_b"`
	Category string      `json:"category"`
}

// DedupSurvivorMismatch records a directional fold mismatch where a posting
// ended up with a different cluster survivor than expected.
type DedupSurvivorMismatch struct {
	Key      posting.Key `json:"key"`
	Expected posting.Key `json:"expected"`
	Actual   posting.Key `json:"actual"`
	Category string      `json:"category"`
}

// DedupLifecycleMismatch records a per-posting lifecycle or final status
// mismatch against ground truth.
type DedupLifecycleMismatch struct {
	Key               posting.Key    `json:"key"`
	Category          string         `json:"category"`
	ExpectedLifecycle string         `json:"expected_lifecycle,omitempty"`
	ActualLifecycle   string         `json:"actual_lifecycle,omitempty"`
	ExpectedStatus    posting.Status `json:"expected_status,omitempty"`
	ActualStatus      posting.Status `json:"actual_status,omitempty"`
}

// DedupReplayResult holds the full metrics, per-day reports, and mismatch
// details from running ReplayDedupArchive.
type DedupReplayResult struct {
	Metrics             DedupEvalMetrics         `json:"metrics"`
	DayReports          []NearDupReport          `json:"day_reports"`
	Mismatches          []DedupPairMismatch      `json:"mismatches,omitempty"`
	SurvivorMismatches  []DedupSurvivorMismatch  `json:"survivor_mismatches,omitempty"`
	LifecycleMismatches []DedupLifecycleMismatch `json:"lifecycle_mismatches,omitempty"`
	IngestMismatches    []DedupPairMismatch      `json:"ingest_mismatches,omitempty"`
	// MismatchesOmitted and IngestMismatchesOmitted count the pair mismatches
	// left out of the stored lists (maxStoredPairMismatches); the metrics count
	// every pair.
	MismatchesOmitted        int                     `json:"mismatches_omitted,omitempty"`
	IngestMismatchesOmitted  int                     `json:"ingest_mismatches_omitted,omitempty"`
	IngestSurvivorMismatches []DedupSurvivorMismatch `json:"ingest_survivor_mismatches,omitempty"`
}

// ReplayDedupArchive ingests archive in chronological day order into a real
// ledger.File: on each day it applies any direct seed events, replays any
// board_listings through a Reconciler wired with production-equivalent
// Protect/WorkedOn/CanCarryOver/CarryOver callbacks, captures an ingest-only
// checkpoint, and then runs RepairWrongWayFolds + AnnotateNearDuplicates with
// no external API calls. deadline is the stage's NearDupOptions.Deadline; a
// day the deadline cuts (Partial) is an error, never a set of metrics.
func ReplayDedupArchive(ctx context.Context, archive *DedupReplayArchive, deadline time.Duration) (*DedupReplayResult, error) {
	if err := archive.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "vani-dedup-replay-*")
	if err != nil {
		return nil, fmt.Errorf("dedup replay: temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	led, err := ledger.Open(tmpDir)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: open ledger: %w", err)
	}
	defer led.Close()

	protectedSet := map[posting.Key]bool{}
	workedOnSet := map[posting.Key]bool{}
	carryOverEligible := map[posting.Key]bool{}
	carriedOver := map[posting.Key]bool{}
	repairedKeys := map[posting.Key]bool{}
	waitingKeys := map[posting.Key]bool{}
	keptKeys := map[posting.Key]bool{}

	protectFn := func(k posting.Key) bool { return protectedSet[k] }
	workedOnFn := func(copyKey, survivorKey posting.Key) bool {
		if !workedOnSet[copyKey] || carriedOver[copyKey] {
			return false
		}
		// Mirror cmd/vani/neardupworked.go: if the survivor already has work or a
		// mark, folding loses nothing.
		if protectedSet[survivorKey] || workedOnSet[survivorKey] {
			return false
		}
		return true
	}
	canCarryOverFn := func(copyKey, _ posting.Key) bool {
		return carryOverEligible[copyKey] && !protectedSet[copyKey]
	}
	carryOverFn := func(copyKey, survivorKey posting.Key) bool {
		if !carryOverEligible[copyKey] {
			return false
		}
		carriedOver[copyKey] = true
		workedOnSet[survivorKey] = true
		return true
	}

	var (
		dayReports   []NearDupReport
		policyCounts DedupPolicyCounts
	)
	// ingestDupOf records only duplicate links written during Reconcile batches
	// (captured immediately after each day's Reconcile pass, before
	// RepairWrongWayFolds and AnnotateNearDuplicates run) so post-ingest folds
	// can never be credited as ingest-stage true positives on later days.
	ingestDupOf := map[posting.Key]posting.Key{}
	type dupSnapshot struct {
		status posting.Status
		dupOf  posting.Key
	}
	snapshotDups := func() map[posting.Key]dupSnapshot {
		recs := led.All()
		snap := make(map[posting.Key]dupSnapshot, len(recs))
		for _, r := range recs {
			snap[r.Key] = dupSnapshot{
				status: r.Status,
				dupOf:  posting.Key(r.Annotations[DuplicateOfKey]),
			}
		}
		return snap
	}

	for _, day := range archive.Days {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, ev := range day.Events {
			if ev.Protected {
				protectedSet[ev.Key] = true
			}
			if ev.WorkedOn {
				workedOnSet[ev.Key] = true
			}
			if ev.CarryOver {
				carryOverEligible[ev.Key] = true
			}
			le := ledger.Event{
				V:      ledger.SchemaVersion,
				At:     ev.At,
				Key:    ev.Key,
				Status: ev.Status,
			}
			if ev.DuplicateOf != "" {
				le.Annotations = map[string]string{DuplicateOfKey: string(ev.DuplicateOf)}
			}
			if ev.Posting != nil {
				p := posting.Posting{
					Key:         ev.Key,
					ATS:         ev.Posting.ATS,
					Company:     ev.Posting.Company,
					Title:       ev.Posting.Title,
					Location:    ev.Posting.Location,
					Remote:      ev.Posting.Remote,
					URL:         ev.Posting.URL,
					ApplyURL:    ev.Posting.ApplyURL,
					Description: ev.Posting.Description,
					SourceHost:  ev.Posting.SourceHost,
					PostedAt:    ev.Posting.PostedAt,
					SeenAt:      ev.Posting.SeenAt,
				}
				if p.SeenAt.IsZero() {
					p.SeenAt = ev.At
				}
				le.SeenAt = p.SeenAt
				le.Posting = &p
			}
			if err := led.Append(ctx, le); err != nil {
				return nil, fmt.Errorf("dedup replay: day %d append %s: %w", day.Day, ev.Key, err)
			}
		}

		// A seed can reopen (or refold) a record the ingest checkpoint linked:
		// drop every link the ledger no longer holds, so only a later Reconcile
		// batch can make it again. A link the seed left unchanged stays.
		if len(day.Events) > 0 && len(ingestDupOf) > 0 {
			now := snapshotDups()
			for k, of := range ingestDupOf {
				if cur, ok := now[k]; !ok || cur.status != posting.Duplicate || cur.dupOf != of {
					delete(ingestDupOf, k)
				}
			}
		}

		// Mirror production cmd/vani/runwire.go: configure one Reconciler per
		// day with the same Protect, WorkedOn, CanCarryOver, and CarryOver
		// callbacks and replay each board_listings batch before post-ingest
		// repair and near-duplicate annotation.
		if len(day.BoardListings) > 0 {
			beforeRec := snapshotDups()
			rec := NewReconciler(led)
			rec.Protect(protectFn)
			rec.WorkedOn(workedOnFn)
			rec.CanCarryOver(canCarryOverFn)
			rec.CarryOver(carryOverFn)

			for bi, bl := range day.BoardListings {
				at := bl.At
				if at.IsZero() {
					at = day.Now
				}
				listed := make([]posting.Posting, 0, len(bl.Postings))
				for _, rp := range bl.Postings {
					ats := rp.ATS
					if ats == "" {
						ats = bl.Board.ATS
					}
					company := rp.Company
					if company == "" {
						company = bl.Board.Company
					}
					seenAt := rp.SeenAt
					if seenAt.IsZero() {
						seenAt = at
					}
					listed = append(listed, posting.Posting{
						Key:         rp.Key,
						ATS:         ats,
						Company:     company,
						Title:       rp.Title,
						Location:    rp.Location,
						Remote:      rp.Remote,
						URL:         rp.URL,
						ApplyURL:    rp.ApplyURL,
						Description: rp.Description,
						SourceHost:  rp.SourceHost,
						PostedAt:    rp.PostedAt,
						SeenAt:      seenAt,
					})
				}
				var (
					sum    Summary
					recErr error
				)
				if bl.Partial {
					sum, recErr = rec.ReconcilePartial(ctx, bl.Board, listed, at)
				} else {
					sum, recErr = rec.Reconcile(ctx, bl.Board, listed, at)
				}
				if recErr != nil {
					return nil, fmt.Errorf("dedup replay: day %d reconcile board_listing[%d] (%s:%s): %w", day.Day, bi, bl.Board.ATS, bl.Board.Token, recErr)
				}
				// Reconcile skips a posting with no ATS key or one outside the
				// board's prefix and only counts it; scored as its own survivor it
				// would pass silently, so the replay fails instead.
				if sum.Invalid > 0 {
					return nil, fmt.Errorf("dedup replay: day %d board_listing[%d] (%s:%s): Reconcile skipped %d invalid posting(s)", day.Day, bi, bl.Board.ATS, bl.Board.Token, sum.Invalid)
				}
			}

			// Ingest-stage checkpoint: record only duplicate transitions written
			// during this day's Reconcile batches.
			afterRec := snapshotDups()
			for k, after := range afterRec {
				before, existed := beforeRec[k]
				if !existed {
					if after.status == posting.Duplicate && after.dupOf != "" {
						ingestDupOf[k] = after.dupOf
					}
					continue
				}
				if after.status == before.status && after.dupOf == before.dupOf {
					continue
				}
				if after.status == posting.Duplicate && after.dupOf != "" {
					ingestDupOf[k] = after.dupOf
				} else {
					delete(ingestDupOf, k)
				}
			}
		}

		// Mirror production cmd/vani/runwire.go: RepairWrongWayFolds followed by
		// AnnotateNearDuplicates with SkipRepair: true.
		dupBeforeRepair := map[posting.Key]bool{}
		for _, r := range led.All() {
			if r.Status == posting.Duplicate {
				dupBeforeRepair[r.Key] = true
			}
		}
		repairedN, err := RepairWrongWayFolds(ctx, led, day.Now, protectFn, workedOnFn, canCarryOverFn)
		if err != nil {
			return nil, fmt.Errorf("dedup replay: day %d repair: %w", day.Day, err)
		}
		if repairedN > 0 {
			for _, r := range led.All() {
				if dupBeforeRepair[r.Key] && r.Status != posting.Duplicate {
					repairedKeys[r.Key] = true
				}
			}
		}
		// Lifecycles are read from the stage's own per-posting decisions: a
		// candidate annotation is not written for every one (a digested
		// employer posting waits or is kept fold-only, with no event), and
		// owner-work protection covers every browsable status, not Digested
		// alone (survivorPolicy.canDemote).
		rep, err := AnnotateNearDuplicates(ctx, led, day.Now, NearDupOptions{
			Protected:    protectFn,
			WorkedOn:     workedOnFn,
			CanCarryOver: canCarryOverFn,
			CarryOver:    carryOverFn,
			SkipRepair:   true,
			Deadline:     deadline,
			noted: func(k posting.Key, waiting bool) {
				if waiting {
					waitingKeys[k] = true
				} else {
					keptKeys[k] = true
				}
			},
		})
		if err != nil {
			return nil, fmt.Errorf("dedup replay: day %d annotate: %w", day.Day, err)
		}
		if rep.Partial {
			// A cut stage leaves postings undecided: its metrics would measure
			// the host's load, not the matcher, and read as a regression.
			return nil, fmt.Errorf("dedup replay: day %d: the near-duplicate stage was cut by its %s deadline (Partial), so the replay measured nothing", day.Day, deadline)
		}
		rep.WrongWayRepaired += repairedN
		dayReports = append(dayReports, rep)

		policyCounts.WrongWayRepaired += rep.WrongWayRepaired
		policyCounts.DigestedBoardDuplicates += rep.DigestedBoardDuplicates
		policyCounts.DigestedBoardCarriedOver += rep.DigestedBoardCarriedOver
		policyCounts.DigestedBoardKept += rep.DigestedBoardKept
		policyCounts.DigestedBoardWaiting += rep.DigestedBoardWaiting
		policyCounts.ExactRoleRescued += rep.ExactRoleRescued
		policyCounts.ExcerptFolds += rep.ExcerptFolds
	}

	// Build predicted cluster roots and collect gate/method counts from final ledger.
	allRecs := led.All()
	recByKey := make(map[posting.Key]ledger.Record, len(allRecs))
	for _, r := range allRecs {
		recByKey[r.Key] = r
	}
	dupMethods := map[string]int{}
	widenedGates := map[string]int{}
	for _, r := range allRecs {
		if r.Status != posting.Duplicate {
			continue
		}
		if m := r.Annotations[AnnDupMethod]; m != "" {
			dupMethods[m]++
		}
		if w := r.Annotations[AnnDupWidened]; w != "" {
			for _, gate := range strings.Split(w, ",") {
				gate = strings.TrimSpace(gate)
				if gate != "" {
					widenedGates[gate]++
				}
			}
		}
	}

	predRoot := func(k posting.Key) posting.Key {
		cur := k
		for range 32 {
			r, ok := recByKey[cur]
			if !ok || r.Status != posting.Duplicate {
				break
			}
			next := posting.Key(r.Annotations[DuplicateOfKey])
			if next == "" || next == cur {
				break
			}
			cur = next
		}
		return cur
	}

	labels := archive.GroundTruth
	predClusters := make(map[posting.Key]posting.Key, len(labels))
	catCounts := map[string]*DedupCategoryMetrics{}
	var overall DedupCategoryMetrics
	var mismatches []DedupPairMismatch
	var survivorMismatches []DedupSurvivorMismatch
	var lifecycleMismatches []DedupLifecycleMismatch

	ensureCat := func(name string) *DedupCategoryMetrics {
		m, ok := catCounts[name]
		if !ok {
			m = &DedupCategoryMetrics{}
			catCounts[name] = m
		}
		return m
	}

	describeLifecycle := func(k posting.Key, finalStatus posting.Status) string {
		var tags []string
		if repairedKeys[k] {
			tags = append(tags, "repaired")
		}
		if carriedOver[k] && finalStatus == posting.Duplicate {
			tags = append(tags, "carried_over")
		}
		if keptKeys[k] && finalStatus != posting.Duplicate {
			tags = append(tags, "kept")
		}
		if waitingKeys[k] {
			tags = append(tags, "waiting")
		}
		if len(tags) == 0 {
			if finalStatus == posting.Duplicate {
				return "folded"
			}
			return "none"
		}
		return strings.Join(tags, ",")
	}

	matchesLifecycle := func(k posting.Key, want string, finalStatus posting.Status) bool {
		switch want {
		case "":
			return true
		case "repaired":
			return repairedKeys[k]
		case "carried_over":
			return carriedOver[k] && finalStatus == posting.Duplicate
		case "kept":
			return keptKeys[k] && finalStatus != posting.Duplicate
		case "waiting":
			return waitingKeys[k]
		default:
			return false
		}
	}

	// Count survivor accuracy and per-posting lifecycle expectations overall and per category.
	for _, lbl := range labels {
		cm := ensureCat(lbl.Category)
		root := predRoot(lbl.Key)
		predClusters[lbl.Key] = root
		if lbl.SurvivorKey != "" {
			overall.survivorChecked++
			cm.survivorChecked++
			if root == lbl.SurvivorKey {
				overall.survivorCorrect++
				cm.survivorCorrect++
			} else {
				survivorMismatches = append(survivorMismatches, DedupSurvivorMismatch{
					Key:      lbl.Key,
					Expected: lbl.SurvivorKey,
					Actual:   root,
					Category: lbl.Category,
				})
			}
		}
		if lbl.ExpectedLifecycle != "" || lbl.ExpectedStatus != "" {
			overall.lifecycleChecked++
			cm.lifecycleChecked++
			finalStatus := recByKey[lbl.Key].Status
			lifecycleOK := matchesLifecycle(lbl.Key, lbl.ExpectedLifecycle, finalStatus)
			statusOK := lbl.ExpectedStatus == "" || finalStatus == lbl.ExpectedStatus
			if lifecycleOK && statusOK {
				overall.lifecycleCorrect++
				cm.lifecycleCorrect++
			} else {
				lifecycleMismatches = append(lifecycleMismatches, DedupLifecycleMismatch{
					Key:               lbl.Key,
					Category:          lbl.Category,
					ExpectedLifecycle: lbl.ExpectedLifecycle,
					ActualLifecycle:   describeLifecycle(lbl.Key, finalStatus),
					ExpectedStatus:    lbl.ExpectedStatus,
					ActualStatus:      finalStatus,
				})
			}
		}
	}

	// Pairwise cluster evaluation across all unordered pairs of labeled postings.
	mismatches, mismatchesOmitted := scoreDedupPairs(labels, func(l ReplayClusterLabel) string { return l.ClusterID }, predClusters, &overall, ensureCat)

	overall.finalize()
	categories := make(map[string]DedupCategoryMetrics, len(catCounts))
	for name, cm := range catCounts {
		cm.finalize()
		categories[name] = *cm
	}

	// Evaluate ingest-stage checkpoint over labels carrying ingest ground truth.
	var (
		ingestMetrics            *DedupStageMetrics
		ingestMismatches         []DedupPairMismatch
		ingestMismatchesOmitted  int
		ingestSurvivorMismatches []DedupSurvivorMismatch
	)
	ingestLabels := make([]ReplayClusterLabel, 0, len(labels))
	for _, lbl := range labels {
		if lbl.IngestClusterID != "" {
			ingestLabels = append(ingestLabels, lbl)
		}
	}
	if len(ingestLabels) > 0 {
		ingestRoot := func(k posting.Key) posting.Key {
			cur := k
			for range 32 {
				next, ok := ingestDupOf[cur]
				if !ok || next == "" || next == cur {
					break
				}
				cur = next
			}
			return cur
		}
		ingestPredClusters := make(map[posting.Key]posting.Key, len(ingestLabels))
		ingestCatCounts := map[string]*DedupCategoryMetrics{}
		var ingestOverall DedupCategoryMetrics
		ensureIngestCat := func(name string) *DedupCategoryMetrics {
			m, ok := ingestCatCounts[name]
			if !ok {
				m = &DedupCategoryMetrics{}
				ingestCatCounts[name] = m
			}
			return m
		}
		for _, lbl := range ingestLabels {
			cm := ensureIngestCat(lbl.Category)
			root := ingestRoot(lbl.Key)
			ingestPredClusters[lbl.Key] = root
			if lbl.IngestSurvivorKey != "" {
				ingestOverall.survivorChecked++
				cm.survivorChecked++
				if root == lbl.IngestSurvivorKey {
					ingestOverall.survivorCorrect++
					cm.survivorCorrect++
				} else {
					ingestSurvivorMismatches = append(ingestSurvivorMismatches, DedupSurvivorMismatch{
						Key:      lbl.Key,
						Expected: lbl.IngestSurvivorKey,
						Actual:   root,
						Category: lbl.Category,
					})
				}
			}
		}
		ingestMismatches, ingestMismatchesOmitted = scoreDedupPairs(ingestLabels, func(l ReplayClusterLabel) string { return l.IngestClusterID }, ingestPredClusters, &ingestOverall, ensureIngestCat)
		ingestOverall.finalize()
		ingestCats := make(map[string]DedupCategoryMetrics, len(ingestCatCounts))
		for name, cm := range ingestCatCounts {
			cm.finalize()
			ingestCats[name] = *cm
		}
		ingestMetrics = &DedupStageMetrics{
			Postings:         len(ingestLabels),
			Overall:          ingestOverall,
			Categories:       ingestCats,
			SurvivorAccuracy: ingestOverall.SurvivorAccuracy,
		}
	}

	metrics := DedupEvalMetrics{
		Schema:            DedupEvalMetricsSchema,
		ArchiveVersion:    archive.Version,
		Days:              len(archive.Days),
		Postings:          len(labels),
		Overall:           overall,
		Categories:        categories,
		SurvivorAccuracy:  overall.SurvivorAccuracy,
		LifecycleAccuracy: overall.LifecycleAccuracy,
		Ingest:            ingestMetrics,
		DupMethods:        dupMethods,
		WidenedGates:      widenedGates,
		PolicyCounts:      policyCounts,
	}

	return &DedupReplayResult{
		Metrics:                  metrics,
		DayReports:               dayReports,
		Mismatches:               mismatches,
		MismatchesOmitted:        mismatchesOmitted,
		SurvivorMismatches:       survivorMismatches,
		LifecycleMismatches:      lifecycleMismatches,
		IngestMismatches:         ingestMismatches,
		IngestMismatchesOmitted:  ingestMismatchesOmitted,
		IngestSurvivorMismatches: ingestSurvivorMismatches,
	}, nil
}
