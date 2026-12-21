package main

import (
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/track"
)

// scoringService constructs a complete, snapshot-scoped jobinsight.RankContext
// for a single workflow pass over a ledger snapshot. Every matching workflow
// (run-once, inbox, warm, digest, jobs list, notes drain, and prefilter) obtains
// its RankContext through this service so Target, Hits, BelowStaff, Semantic,
// KBMatch, Manual, DropRules, TitleRank, AgeNeutral, EscalateBelowP,
// HalfLifeDays, and Weights are populated from one place.
type scoringService struct {
	cfg      config.Config
	stateDir string
}

// newScoringService returns a scoring service bound to cfg and stateDir.
func newScoringService(cfg config.Config, stateDir string) *scoringService {
	return &scoringService{cfg: cfg, stateDir: stateDir}
}

// rankContext builds one complete jobinsight.RankContext over all and mk.
func (s *scoringService) rankContext(all []ledger.Record, mk map[posting.Key]marks.Mark, opts rankContextOpts) builtRankContext {
	return newRankContext(s.cfg, s.stateDir, all, mk, opts)
}

// defaultBelowStaff derives the implied seniority level from r's description
// when its body is resident, returning false for evicted records.
func defaultBelowStaff(r ledger.Record) (string, bool) {
	if r.BodyEvicted {
		return "", false
	}
	return expyears.BelowStaff(r.Posting.Description)
}

// rankContextOpts configures optional inputs and resident/memoized lookup
// overrides for newRankContext.
type rankContextOpts struct {
	Now             time.Time
	HalfLifeDays    float64
	ConfigErr       error
	IncludeSemantic bool
	Profile         profileFunc
	Target          bool
	Hits            func(ledger.Record) (title, body int)
	BelowStaff      func(ledger.Record) (level string, ok bool)
	TitleRankWrap   func(func(string) int) func(string) int

	// Optional lookup overrides used by callers with resident caches (newInsightWith).
	SemanticLookup func(cfg config.Config, stateDir string, profile profileFunc) (func(ledger.Record) (float64, bool), string)
	KBMatchLookup  func(cfg config.Config, stateDir string, profile profileFunc) (func(ledger.Record) (jobinsight.Slot, bool), string)
	ManualLookup   func(stateDir string) (func(ledger.Record, string) (string, bool), string)
}

// builtRankContext is the shared RankContext factory's output: the assembled
// RankContext, the weights provenance label ("hand" or "fitted <date>"), and
// any bounded warnings from unreadable or unusable ranking stores.
type builtRankContext struct {
	rc          jobinsight.RankContext
	weightsUsed string
	warnings    []string
}

func (b builtRankContext) warningString() string {
	return strings.Join(b.warnings, "; ")
}

func (b *builtRankContext) addWarning(w string) {
	if w != "" {
		b.warnings = append(b.warnings, w)
	}
}

// newRankContext is the single shared factory that builds a complete
// jobinsight.RankContext for `vani jobs`, the digest, and every pipeline
// scheduler (advance order, semantic warm, notes relevance, and notes drain).
// Every caller reads the same fitted weights, Platt calibration, drop rules,
// title signals, escalation threshold, age-neutral employers, kbmatch reads,
// manual readings, and user marks.
func newRankContext(cfg config.Config, stateDir string, all []ledger.Record, mk map[posting.Key]marks.Mark, opts rankContextOpts) builtRankContext {
	at := opts.Now
	if at.IsZero() {
		at = now()
	}
	halfLife := opts.HalfLifeDays
	if !(halfLife > 0) {
		halfLife = jobinsight.DefaultScoreHalfLifeDays
	}
	out := builtRankContext{
		rc:          jobinsight.NewRankContext(all, mk, at),
		weightsUsed: rankWeightsHand,
	}
	out.rc.HalfLifeDays = halfLife
	out.rc.Target, out.rc.Hits = opts.Target, opts.Hits
	if opts.BelowStaff != nil {
		out.rc.BelowStaff = opts.BelowStaff
	} else {
		out.rc.BelowStaff = belowStaffLookup(stateDir)
	}

	if opts.ConfigErr == nil {
		if opts.Hits == nil && !track.Blank(cfg.TargetSummary) {
			tm, err := jobinsight.NewTargetMatcher(nil, cfg.TargetSummary, all, func(r ledger.Record) bool {
				return !r.BodyEvicted && (jobview.InView("all", r, mk[r.Key]) || r.Status == posting.Live)
			})
			if err != nil {
				out.addWarning("target keywords: " + oneLine(err.Error(), 200))
			} else {
				out.rc.Target, out.rc.Hits = tm.HasTarget(), tm.Hits
			}
		}
		profile := opts.Profile
		if profile == nil {
			profile = onceProfile(cfg)
		}
		if opts.SemanticLookup != nil {
			var warn string
			out.rc.Semantic, warn = opts.SemanticLookup(cfg, stateDir, profile)
			out.addWarning(warn)
		} else if opts.IncludeSemantic && stateDir != "" {
			m, warn := semanticLookupKept(cfg, stateDir, nil, profile)
			out.rc.Semantic = semanticRank(m)
			out.addWarning(warn)
		}
		out.rc.DropRules, out.rc.TitleRank = rankRules(cfg)
		if out.rc.TitleRank != nil && opts.TitleRankWrap != nil {
			out.rc.TitleRank = opts.TitleRankWrap(out.rc.TitleRank)
		}
		out.rc.EscalateBelowP = rankEscalateBelowP(cfg)
		out.rc.AgeNeutral = jobinsight.AgeNeutralSet(cfg.AgeNeutralCompanies)
		if opts.KBMatchLookup != nil {
			var warn string
			out.rc.KBMatch, warn = opts.KBMatchLookup(cfg, stateDir, profile)
			out.addWarning(warn)
		} else if stateDir != "" {
			kb, warn, _ := kbmatchLookupKeyed(cfg, stateDir, nil, profile)
			out.rc.KBMatch = kb
			out.addWarning(warn)
		}
		w, used, warn := rankWeights(cfg)
		out.rc.Weights = w
		out.weightsUsed = used
		out.addWarning(warn)
	}

	// Manual readings live beside the ledger and need no config.
	if opts.ManualLookup != nil {
		var warn string
		out.rc.Manual, warn = opts.ManualLookup(stateDir)
		out.addWarning(warn)
	} else if stateDir != "" {
		manual, warn := manualLookup(stateDir)
		out.rc.Manual = manual
		out.addWarning(warn)
	}

	return out
}

// belowStaffLookup returns the default jobinsight.RankContext.BelowStaff
// callback when a caller does not supply a resident-memoized override: it
// evaluates expyears.BelowStaff directly on resident descriptions, and for
// evicted-body records lazily consults the stored jobfacts cache using body
// fingerprints from the ledger reader (closing the events file handle
// immediately after folding).
func belowStaffLookup(stateDir string) func(ledger.Record) (string, bool) {
	var (
		once  sync.Once
		store *jobfacts.Store
		rd    *ledger.Reader
	)
	load := func() {
		if stateDir == "" {
			return
		}
		v, err := jobinsight.Default()
		if err != nil {
			return
		}
		s := jobfacts.Open(filepath.Join(stateDir, "readmodel", "jobfacts"), jobfacts.Version(v))
		if s.Len() == 0 {
			return
		}
		r, err := ledger.OpenReader(filepath.Join(stateDir, "ledger"), ledger.ReaderOptions{
			Checkpoint: filepath.Join(stateDir, "readmodel", "ledger.checkpoint"),
		})
		if err != nil {
			return
		}
		_ = r.Close() // keep only in-memory body fingerprints; release file handle
		store = s
		rd = r
	}
	return func(r ledger.Record) (string, bool) {
		if !r.BodyEvicted {
			return expyears.BelowStaff(r.Posting.Description)
		}
		once.Do(load)
		if store == nil || rd == nil {
			return "", false
		}
		fp, ok := rd.BodyFP(r.Key)
		if !ok {
			return "", false
		}
		f, ok := store.Get(r.Key, jobfacts.InputOf(r.Posting, fp))
		if !ok {
			return "", false
		}
		return f.StaffLevel, f.StaffLevel != ""
	}
}

// readMarksForRanking loads the owner's marks once for a pipeline ranking
// stage. Unreadable stores emit a bounded warning and fall back to nil marks
// rather than aborting the run.
func readMarksForRanking(stateDir string, warnf func(string, ...any)) map[posting.Key]marks.Mark {
	if stateDir == "" {
		return nil
	}
	mk, err := marks.ReadMarks(marks.Dir(stateDir))
	if err != nil {
		if warnf != nil {
			warnf("ranking: marks unreadable, continuing without marks: %s", oneLine(err.Error(), 200))
		}
		return nil
	}
	return mk
}

// readMarkEntriesForRanking loads full mark entries once for callers that build
// an insight (notesRelevance, orderNotesDrain). Unreadable stores emit a
// bounded warning and fall back to nil marks.
func readMarkEntriesForRanking(stateDir string, warnf func(string, ...any)) map[posting.Key]marks.Entry {
	if stateDir == "" {
		return nil
	}
	m, err := marks.Read(marks.Dir(stateDir))
	if err != nil {
		if warnf != nil {
			warnf("ranking: marks unreadable, continuing without marks: %s", oneLine(err.Error(), 200))
		}
		return nil
	}
	return m
}

// marksOnly projects full mark entries to the Mark map RankContext reads.
func marksOnly(m map[posting.Key]marks.Entry) map[posting.Key]marks.Mark {
	if len(m) == 0 {
		return nil
	}
	out := make(map[posting.Key]marks.Mark, len(m))
	for k, e := range m {
		out[k] = e.Mark
	}
	return out
}
