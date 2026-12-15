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
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// DedupReplayArchiveVersion is the schema version of a synthetic multi-day
// deduplication replay archive.
const DedupReplayArchiveVersion = "dedup-replay.v1"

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
	Version             string                `json:"version"`
	Description         string                `json:"description,omitempty"`
	Days                []ReplayDay           `json:"days"`
	GroundTruth         []ReplayClusterLabel  `json:"ground_truth"`
	SemanticGroundTruth []ReplaySemanticLabel `json:"semantic_ground_truth,omitempty"`
}

// ReplaySemanticLabel is the ground-truth semantic candidate and contrast-veto
// expectation for one posting key in the replay archive.
type ReplaySemanticLabel struct {
	Key               posting.Key `json:"key"`
	ExpectCandidateOf posting.Key `json:"expect_candidate_of,omitempty"`
	ExpectVeto        string      `json:"expect_veto,omitempty"`
	Category          string      `json:"category,omitempty"`
	Note              string      `json:"note,omitempty"`
}

// ReplayDay is one chronological batch of ledger events followed by a
// near-duplicate pass at Now.
type ReplayDay struct {
	Day    int           `json:"day"`
	Now    time.Time     `json:"now"`
	Events []ReplayEvent `json:"events"`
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
// AnnotateNearDuplicates and RepairWrongWayFolds.
type ReplayPosting struct {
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
// key.
type ReplayClusterLabel struct {
	Key         posting.Key `json:"key"`
	ClusterID   string      `json:"cluster_id"`
	SurvivorKey posting.Key `json:"survivor_key,omitempty"`
	Category    string      `json:"category"`
	Note        string      `json:"note,omitempty"`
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
	if a.Version != DedupReplayArchiveVersion {
		return fmt.Errorf("dedup replay: unsupported version %q (want %q)", a.Version, DedupReplayArchiveVersion)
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
	}
	seenLabel := map[posting.Key]bool{}
	for _, lbl := range a.GroundTruth {
		if lbl.Key == "" || lbl.ClusterID == "" || lbl.Category == "" {
			return fmt.Errorf("dedup replay: incomplete ground truth label %+v", lbl)
		}
		if seenLabel[lbl.Key] {
			return fmt.Errorf("dedup replay: duplicate ground truth label for %s", lbl.Key)
		}
		if !seenEventKey[lbl.Key] {
			return fmt.Errorf("dedup replay: ground truth key %s never appears in events", lbl.Key)
		}
		seenLabel[lbl.Key] = true
	}
	seenSem := map[posting.Key]bool{}
	for _, sl := range a.SemanticGroundTruth {
		if sl.Key == "" {
			return fmt.Errorf("dedup replay: incomplete semantic ground truth label %+v", sl)
		}
		if seenSem[sl.Key] {
			return fmt.Errorf("dedup replay: duplicate semantic ground truth label for %s", sl.Key)
		}
		if !seenEventKey[sl.Key] {
			return fmt.Errorf("dedup replay: semantic ground truth key %s never appears in events", sl.Key)
		}
		if sl.ExpectCandidateOf != "" && !seenEventKey[sl.ExpectCandidateOf] {
			return fmt.Errorf("dedup replay: semantic expected candidate %s never appears in events", sl.ExpectCandidateOf)
		}
		seenSem[sl.Key] = true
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

// DedupSurvivorMismatch records a posting whose predicted cluster root did not
// match its expected survivor key.
type DedupSurvivorMismatch struct {
	Key              posting.Key `json:"key"`
	ExpectedSurvivor posting.Key `json:"expected_survivor"`
	ActualRoot       posting.Key `json:"actual_root"`
	Category         string      `json:"category"`
}

// DedupReplayResult holds the full metrics, per-day reports, and mismatch
// details from running ReplayDedupArchive.
type DedupReplayResult struct {
	Metrics            DedupEvalMetrics        `json:"metrics"`
	DayReports         []NearDupReport         `json:"day_reports"`
	Mismatches         []DedupPairMismatch     `json:"mismatches,omitempty"`
	SurvivorMismatches []DedupSurvivorMismatch `json:"survivor_mismatches,omitempty"`
}

// ReplayDedupArchive ingests archive in chronological day order into a real
// ledger.File and runs RepairWrongWayFolds + AnnotateNearDuplicates each day
// using production-equivalent NearDupOptions callbacks (Protected, WorkedOn,
// CarryOver, SkipRepair: true) plus a deterministic offline semantic embedder
// and vector cache lookup (semantic.NewTitledSimilarity, semantic.TitleIndex,
// semantic.NewCachedDupVectorLookup) with no external API calls. deadline is
// the stage's NearDupOptions.Deadline; a day the deadline cuts (Partial) is an
// error, never a set of metrics.
func ReplayDedupArchive(ctx context.Context, archive *DedupReplayArchive, deadline time.Duration) (*DedupReplayResult, error) {
	return replayDedupArchive(ctx, archive, deadline, true)
}

func replayDedupArchive(ctx context.Context, archive *DedupReplayArchive, deadline time.Duration, withSemantic bool) (*DedupReplayResult, error) {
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
		emb      semantic.Embedder
		vecCache *semantic.VectorCache
	)
	if withSemantic {
		emb = semantic.NewFakeEmbedder(256, nil)
		semDir, err := os.MkdirTemp("", "vani-dedup-replay-sem-*")
		if err != nil {
			return nil, fmt.Errorf("dedup replay: semantic temp dir: %w", err)
		}
		defer os.RemoveAll(semDir)
		vecCache, err = semantic.OpenVectorCache(semDir, 0)
		if err != nil {
			return nil, fmt.Errorf("dedup replay: open vector cache: %w", err)
		}
	}

	var (
		dayReports      []NearDupReport
		policyCounts    DedupPolicyCounts
		semanticMetrics DedupSemanticMetrics
	)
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

		// Mirror production cmd/vani/runwire.go: RepairWrongWayFolds followed by
		// AnnotateNearDuplicates with SkipRepair: true.
		repairedN, err := RepairWrongWayFolds(ctx, led, day.Now, protectFn, workedOnFn, canCarryOverFn)
		if err != nil {
			return nil, fmt.Errorf("dedup replay: day %d repair: %w", day.Day, err)
		}

		opts := NearDupOptions{
			Protected:    protectFn,
			WorkedOn:     workedOnFn,
			CanCarryOver: canCarryOverFn,
			CarryOver:    carryOverFn,
			SkipRepair:   true,
			Deadline:     deadline,
		}
		if withSemantic {
			allDayRecs := led.All()
			titles := semantic.NewTitleIndex()
			docs := make([]semantic.Doc, 0, len(allDayRecs))
			for _, r := range allDayRecs {
				if r.Posting.Title == "" || r.Posting.Description == "" {
					continue
				}
				titles.Add(r.Posting.Title, r.Posting.Description)
				docs = append(docs, semantic.Doc{
					Key:         string(r.Key),
					Title:       r.Posting.Title,
					Description: r.Posting.Description,
				})
			}
			if len(docs) > 0 {
				if _, wErr := semantic.WarmDupVectorsWith(ctx, emb, vecCache, docs, len(docs), semantic.WarmOptions{DeferSave: true}); wErr != nil {
					return nil, fmt.Errorf("dedup replay: day %d warm dup vectors: %w", day.Day, wErr)
				}
			}
			opts.Similarity = semantic.NewTitledSimilarity(emb, vecCache, titles)
			opts.CachedVector = semantic.NewCachedDupVectorLookup(emb, vecCache)
		}

		rep, err := AnnotateNearDuplicates(ctx, led, day.Now, opts)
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

		if rep.SimilarityConfigured {
			semanticMetrics.SimilarityConfigured = true
		}
		semanticMetrics.SimilarityErrors += rep.SimilarityErrors
		semanticMetrics.DigestedSemanticCandidates += rep.DigestedSemanticCandidates
		semanticMetrics.DigestedVetoed += rep.DigestedVetoed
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

	ensureCat := func(name string) *DedupCategoryMetrics {
		m, ok := catCounts[name]
		if !ok {
			m = &DedupCategoryMetrics{}
			catCounts[name] = m
		}
		return m
	}

	// Count overall and per-category survivor accuracy for labeled postings
	// specifying an expected survivor, recording each mismatch for diagnostics.
	survivorChecked, survivorCorrect := 0, 0
	catSurvChecked := map[string]int{}
	catSurvCorrect := map[string]int{}
	var survivorMismatches []DedupSurvivorMismatch
	for _, lbl := range labels {
		ensureCat(lbl.Category)
		root := predRoot(lbl.Key)
		predClusters[lbl.Key] = root
		if lbl.SurvivorKey != "" {
			survivorChecked++
			catSurvChecked[lbl.Category]++
			if root == lbl.SurvivorKey {
				survivorCorrect++
				catSurvCorrect[lbl.Category]++
			} else {
				survivorMismatches = append(survivorMismatches, DedupSurvivorMismatch{
					Key:              lbl.Key,
					ExpectedSurvivor: lbl.SurvivorKey,
					ActualRoot:       root,
					Category:         lbl.Category,
				})
			}
		}
	}

	// Pairwise cluster evaluation across all unordered pairs of labeled postings.
	for i := 0; i < len(labels); i++ {
		for j := i + 1; j < len(labels); j++ {
			li, lj := labels[i], labels[j]
			trueSame := li.ClusterID == lj.ClusterID
			predSame := predClusters[li.Key] == predClusters[lj.Key]

			overall.Pairs++
			switch {
			case trueSame && predSame:
				overall.TP++
			case !trueSame && predSame:
				overall.FP++
				mismatches = append(mismatches, DedupPairMismatch{
					Kind: "fp", KeyA: li.Key, KeyB: lj.Key, Category: li.Category,
				})
			case trueSame && !predSame:
				overall.FN++
				mismatches = append(mismatches, DedupPairMismatch{
					Kind: "fn", KeyA: li.Key, KeyB: lj.Key, Category: li.Category,
				})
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
			} else if predSame {
				// Cross-category false merges penalize both involved categories so they
				// can never hide in per-category scores.
				for _, cat := range []string{li.Category, lj.Category} {
					cm := ensureCat(cat)
					cm.Pairs++
					cm.FP++
				}
			}
		}
	}

	survivorAcc := 1.0
	if survivorChecked > 0 {
		survivorAcc = roundMetric(float64(survivorCorrect) / float64(survivorChecked))
	}
	overall.finalize()
	overall.SurvivorAccuracy = survivorAcc
	categories := make(map[string]DedupCategoryMetrics, len(catCounts))
	for name, cm := range catCounts {
		cm.finalize()
		catAcc := 1.0
		if n := catSurvChecked[name]; n > 0 {
			catAcc = roundMetric(float64(catSurvCorrect[name]) / float64(n))
		}
		cm.SurvivorAccuracy = catAcc
		categories[name] = *cm
	}

	// Score semantic candidate annotations, contrast vetoes, and Rule 7
	// non-demotion compliance across labeled semantic postings.
	for _, sl := range archive.SemanticGroundTruth {
		r := recByKey[sl.Key]
		semanticMetrics.Pairs++
		if r.Status == posting.Duplicate {
			semanticMetrics.FalseDemotions++
		}
		gotCand := posting.Key(r.Annotations[AnnDupCandidateOf])
		gotCos := r.Annotations[AnnDupCosine]
		expectPos := sl.ExpectCandidateOf != ""
		predPos := gotCand != "" && gotCos != ""
		switch {
		case expectPos && predPos && gotCand == sl.ExpectCandidateOf:
			semanticMetrics.TP++
		case expectPos && predPos && gotCand != sl.ExpectCandidateOf:
			semanticMetrics.FN++
			semanticMetrics.FP++
		case expectPos && !predPos:
			semanticMetrics.FN++
		case !expectPos && predPos:
			semanticMetrics.FP++
		default:
			semanticMetrics.TN++
		}
		if expectPos {
			semanticMetrics.VetoChecked++
			if predPos && gotCand == sl.ExpectCandidateOf && r.Annotations[AnnDupVeto] == sl.ExpectVeto {
				semanticMetrics.VetoCorrect++
			}
		}
	}
	semanticMetrics.finalize()

	metrics := DedupEvalMetrics{
		Schema:           DedupEvalMetricsSchema,
		ArchiveVersion:   archive.Version,
		Days:             len(archive.Days),
		Postings:         len(labels),
		Overall:          overall,
		Categories:       categories,
		SurvivorAccuracy: survivorAcc,
		DupMethods:       dupMethods,
		WidenedGates:     widenedGates,
		PolicyCounts:     policyCounts,
		Semantic:         semanticMetrics,
	}

	return &DedupReplayResult{
		Metrics:            metrics,
		DayReports:         dayReports,
		Mismatches:         mismatches,
		SurvivorMismatches: survivorMismatches,
	}, nil
}
