package eval_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

const (
	goldenFixturePath = "testdata/drop_recall_golden.json"
	heldOutSplitName  = "d1-vani-jdtriage-2026-10-18"
)

type dropRecallFixture struct {
	SchemaVersion  int                    `json:"schema_version"`
	Description    string                 `json:"description"`
	TargetSummary  string                 `json:"target_summary"`
	PrimaryBackend string                 `json:"primary_backend"`
	ShadowBackend  string                 `json:"shadow_backend"`
	Exclude        config.Exclude         `json:"exclude"`
	TitleSignals   config.TitleSignals    `json:"title_signals"`
	DropRules      []dropRuleFixture      `json:"drop_rules"`
	Postings       []goldenPostingEntry   `json:"postings"`
	PrefilterDrops []prefilterDropFixture `json:"prefilter_drops"`
	ClosedPostings []closedPostingFixture `json:"closed_postings"`
}

type prefilterDropFixture struct {
	Company      string `json:"company"`
	Title        string `json:"title"`
	Location     string `json:"location"`
	Remote       bool   `json:"remote,omitempty"`
	WouldApply   string `json:"would_apply"`
	ExpectedRule string `json:"expected_rule"`
}

type closedPostingFixture struct {
	Key          posting.Key `json:"key"`
	Company      string      `json:"company"`
	Title        string      `json:"title"`
	Location     string      `json:"location"`
	ClosedClass  string      `json:"closed_class"`
	WouldApply   string      `json:"would_apply"`
	ExpectedCell string      `json:"expected_cell"`
}

type dropRuleFixture struct {
	Slot              string   `json:"slot"`
	Values            []string `json:"values"`
	MinOpenRouterProb float64  `json:"min_openrouter_prob,omitempty"`
	MinLappiScore     float64  `json:"min_lappi_score,omitempty"`
}

type goldenPostingEntry struct {
	Key                             posting.Key                   `json:"key"`
	Company                         string                        `json:"company"`
	Title                           string                        `json:"title"`
	Location                        string                        `json:"location"`
	Remote                          bool                          `json:"remote,omitempty"`
	Description                     string                        `json:"description"`
	WouldApply                      string                        `json:"would_apply"`
	ExpectedCell                    string                        `json:"expected_cell"`
	ExpectedStatus                  posting.Status                `json:"expected_status,omitempty"`
	ExpectedExcludeMatch            bool                          `json:"expected_exclude_match,omitempty"`
	ExpectedTitleDrop               bool                          `json:"expected_title_drop,omitempty"`
	ExpectedLocationUnreadable      bool                          `json:"expected_location_unreadable,omitempty"`
	ExpectedFalseDrop               bool                          `json:"expected_false_drop,omitempty"`
	CheckTitleUnless                bool                          `json:"check_title_unless,omitempty"`
	CheckStaffTitleDescGuard        bool                          `json:"check_staff_title_desc_guard,omitempty"`
	CheckStaffEmptyDescGuard        bool                          `json:"check_staff_empty_desc_guard,omitempty"`
	CheckStaffModelDescGuard        bool                          `json:"check_staff_model_desc_guard,omitempty"`
	CheckExcludeOverTitlePrecedence bool                          `json:"check_exclude_over_title_precedence,omitempty"`
	TriageLabels                    map[string]string             `json:"triage_labels,omitempty"`
	Primary                         map[string]decide.SlotReading `json:"primary,omitempty"`
	Shadow                          map[string]decide.SlotReading `json:"shadow,omitempty"`
}

func (g goldenPostingEntry) toPosting(now time.Time) posting.Posting {
	return posting.Posting{
		Key:         g.Key,
		ATS:         posting.Greenhouse,
		Company:     g.Company,
		Title:       g.Title,
		Location:    g.Location,
		Remote:      g.Remote,
		URL:         "https://example.invalid/jobs/" + string(g.Key),
		Description: g.Description,
		SeenAt:      now,
	}
}

func loadGoldenFixture(t *testing.T) (dropRecallFixture, []byte) {
	t.Helper()
	raw, err := os.ReadFile(goldenFixturePath)
	if err != nil {
		t.Fatalf("read golden fixture %s: %v", goldenFixturePath, err)
	}
	var fx dropRecallFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse golden fixture %s: %v", goldenFixturePath, err)
	}
	if fx.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", fx.SchemaVersion)
	}
	if fx.PrimaryBackend == "" || fx.ShadowBackend == "" {
		t.Fatalf("fixture must set primary_backend and shadow_backend")
	}
	if len(fx.Postings) < 40 {
		t.Fatalf("fixture has %d postings, want at least 40", len(fx.Postings))
	}
	if probs := fx.TitleSignals.ReadProblems(); len(probs) > 0 {
		t.Fatalf("fixture title_signals invalid: %v", probs)
	}
	seen := make(map[posting.Key]bool, len(fx.Postings))
	triageLabeled := 0
	for i, p := range fx.Postings {
		if p.Key == "" {
			t.Fatalf("postings[%d] has empty key", i)
		}
		if seen[p.Key] {
			t.Fatalf("duplicate posting key %q", p.Key)
		}
		seen[p.Key] = true
		if !slices.Contains(eval.WouldApplyOptions, p.WouldApply) {
			t.Fatalf("posting %s has invalid would_apply %q", p.Key, p.WouldApply)
		}
		if p.ExpectedCell == "" {
			t.Fatalf("posting %s has empty expected_cell", p.Key)
		}
		if len(p.TriageLabels) > 0 {
			triageLabeled++
		}
	}
	if triageLabeled < eval.MinPromotionLabels {
		t.Fatalf("fixture has %d triage-labeled postings, want at least %d", triageLabeled, eval.MinPromotionLabels)
	}
	return fx, raw
}

func buildPolicies(fx dropRecallFixture) (pipeline.DropPolicy, []eval.DropRule) {
	pRules := make([]pipeline.DropRule, len(fx.DropRules))
	eRules := make([]eval.DropRule, len(fx.DropRules))
	for i, r := range fx.DropRules {
		pRules[i] = pipeline.DropRule{
			Slot:              r.Slot,
			Values:            r.Values,
			MinOpenRouterProb: r.MinOpenRouterProb,
			MinLappiScore:     r.MinLappiScore,
		}
		eRules[i] = eval.DropRule{
			Slot:   r.Slot,
			Values: r.Values,
		}
	}
	policy := pipeline.DropPolicy{
		Rules:      pRules,
		OpenRouter: fx.PrimaryBackend,
		ReadTitle: func(title string) []pipeline.TitleReading {
			reads := fx.TitleSignals.Reads(title)
			out := make([]pipeline.TitleReading, len(reads))
			for i, r := range reads {
				out[i] = pipeline.TitleReading{Slot: r.Slot, Value: r.Value, Matched: r.Matched}
			}
			return out
		},
		Exclude:                  fx.Exclude.Match,
		ExcludeUnreadable:        fx.Exclude.LocationUnreadable,
		ExcludeReadsDescriptions: fx.Exclude.ReadsDescriptions,
	}
	return policy, eRules
}

type stubTriager struct {
	backend string
	byKey   map[posting.Key]decide.Answer
	calls   map[posting.Key]int
}

func (s *stubTriager) Triage(_ context.Context, p posting.Posting) (decide.Answer, error) {
	s.calls[p.Key]++
	ans, ok := s.byKey[p.Key]
	if !ok {
		return decide.Answer{}, fmt.Errorf("stubTriager: unexpected triage call for %s", p.Key)
	}
	return ans, nil
}

func TestDropRecallReplayGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	fx, raw := loadGoldenFixture(t)
	policy, evalRules := buildPolicies(fx)
	fixedNow := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	t.Run("PersonalDataHygiene", func(t *testing.T) {
		text := string(raw)
		emailRE := regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
		if m := emailRE.FindString(text); m != "" {
			t.Errorf("fixture contains email-like string %q", m)
		}
		phoneRE := regexp.MustCompile(`(?:\+?1[\s.\-]?)?\(?\d{3}\)?[\s.\-]\d{3}[\s.\-]\d{4}`)
		if m := phoneRE.FindString(text); m != "" {
			t.Errorf("fixture contains phone-like string %q", m)
		}
		ssnRE := regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
		if m := ssnRE.FindString(text); m != "" {
			t.Errorf("fixture contains SSN-like string %q", m)
		}
		lower := strings.ToLower(text)
		forbiddenFields := []string{
			`"email"`, `"phone"`, `"ssn"`, `"passport"`, `"home_address"`,
			`"street_address"`, `"full_name"`, `"first_name"`, `"last_name"`,
			`"applicant_name"`, `"candidate_name"`, `"date_of_birth"`,
			`"work_authorization_status"`, `"visa_status"`,
		}
		for _, field := range forbiddenFields {
			if strings.Contains(lower, field) {
				t.Errorf("fixture contains forbidden personal field %s", field)
			}
		}
	})

	t.Run("Tier0ExclusionsAndPrecedence", func(t *testing.T) {
		var liveRecs []ledger.Record
		wantDropKeys := map[posting.Key]bool{}
		wantUnreadKeys := map[posting.Key]bool{}
		checkedTitleUnless := 0
		checkedStaffTitleGuard := 0
		checkedStaffEmptyDescGuard := 0
		checkedPrecedence := 0

		for _, g := range fx.Postings {
			p := g.toPosting(fixedNow)
			liveRecs = append(liveRecs, ledger.Record{Key: g.Key, Status: posting.Live, Posting: p})

			why, excluded := fx.Exclude.Match(p)
			if excluded != g.ExpectedExcludeMatch {
				t.Errorf("%s: Exclude.Match = (%q, %v), want %v", g.Key, why, excluded, g.ExpectedExcludeMatch)
			}
			if excluded {
				wantDropKeys[g.Key] = true
			}

			unreadable := fx.Exclude.LocationUnreadable(p)
			if unreadable != g.ExpectedLocationUnreadable {
				t.Errorf("%s: LocationUnreadable = %v, want %v (location=%q, remote=%v)", g.Key, unreadable, g.ExpectedLocationUnreadable, p.Location, p.Remote)
			}
			if unreadable && !excluded {
				wantUnreadKeys[g.Key] = true
			}

			ans, reason, dropped := policy.EvaluatePosting(p)
			wantPreDrop := g.ExpectedExcludeMatch || g.ExpectedTitleDrop
			if dropped != wantPreDrop {
				t.Errorf("%s: EvaluatePosting dropped=%v (backend=%q, reason=%q), want %v", g.Key, dropped, ans.Backend, reason, wantPreDrop)
			}
			if g.ExpectedExcludeMatch && ans.Backend != pipeline.ExcludeBackend {
				t.Errorf("%s: EvaluatePosting backend=%q, want %q", g.Key, ans.Backend, pipeline.ExcludeBackend)
			}
			if g.ExpectedTitleDrop && ans.Backend != pipeline.TitleBackend {
				t.Errorf("%s: EvaluatePosting backend=%q, want %q", g.Key, ans.Backend, pipeline.TitleBackend)
			}

			if g.CheckTitleUnless {
				checkedTitleUnless++
				if excluded || dropped {
					t.Errorf("%s: title_unless boundary posting was wrongly dropped (excluded=%v, dropped=%v)", g.Key, excluded, dropped)
				}
			}
			if g.CheckStaffTitleDescGuard {
				checkedStaffTitleGuard++
				if dropped {
					t.Errorf("%s: staff_plus title description guard failed to abstain (reason=%q)", g.Key, reason)
				}
			}
			if g.CheckStaffEmptyDescGuard {
				checkedStaffEmptyDescGuard++
				if dropped {
					t.Errorf("%s: staff_plus empty description guard failed to abstain (reason=%q)", g.Key, reason)
				}
			}
			if g.CheckExcludeOverTitlePrecedence {
				checkedPrecedence++
				if len(fx.TitleSignals.Reads(p.Title)) == 0 {
					t.Errorf("%s: precedence fixture does not trigger TitleSignals.Reads", g.Key)
				}
				if !dropped || ans.Backend != pipeline.ExcludeBackend {
					t.Errorf("%s: Exclude did not take precedence over ReadTitle (dropped=%v, backend=%q)", g.Key, dropped, ans.Backend)
				}
			}
		}

		if checkedTitleUnless == 0 || checkedStaffTitleGuard == 0 || checkedStaffEmptyDescGuard == 0 || checkedPrecedence == 0 {
			t.Fatalf("missing boundary coverage: title_unless=%d staff_desc=%d staff_empty=%d precedence=%d",
				checkedTitleUnless, checkedStaffTitleGuard, checkedStaffEmptyDescGuard, checkedPrecedence)
		}

		ch := pipeline.ExclusionChanges(liveRecs, policy, nil)
		if len(ch.Drop) != len(wantDropKeys) || len(ch.Reasons) != len(ch.Drop) {
			t.Fatalf("ExclusionChanges dropped %d (reasons %d), want %d", len(ch.Drop), len(ch.Reasons), len(wantDropKeys))
		}
		for _, r := range ch.Drop {
			if !wantDropKeys[r.Key] {
				t.Errorf("ExclusionChanges unexpectedly dropped %s", r.Key)
			}
		}
		if len(ch.Unread) != len(wantUnreadKeys) {
			t.Fatalf("ExclusionChanges unread %d, want %d", len(ch.Unread), len(wantUnreadKeys))
		}
		for _, r := range ch.Unread {
			if !wantUnreadKeys[r.Key] {
				t.Errorf("ExclusionChanges unexpectedly marked %s unread", r.Key)
			}
		}
		if len(ch.Reopen) != 0 {
			t.Errorf("ExclusionChanges reopen = %d, want 0 for live records", len(ch.Reopen))
		}
	})

	// Replay every posting through pipeline.Runner with a deterministic stub Triager.
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	stub := &stubTriager{
		backend: fx.PrimaryBackend,
		byKey:   make(map[posting.Key]decide.Answer, len(fx.Postings)),
		calls:   make(map[posting.Key]int, len(fx.Postings)),
	}
	ctx := context.Background()
	for _, g := range fx.Postings {
		p := g.toPosting(fixedNow)
		if len(g.Primary) > 0 {
			stub.byKey[g.Key] = decide.Answer{
				Backend: fx.PrimaryBackend,
				Slots:   g.Primary,
				Shadow:  g.Shadow,
			}
		}
		ev := ledger.Event{
			V:       ledger.SchemaVersion,
			At:      fixedNow,
			SeenAt:  fixedNow,
			Key:     g.Key,
			Status:  posting.Live,
			Posting: &p,
			Reason:  "synthetic fixture ingest",
		}
		if err := l.Append(ctx, ev); err != nil {
			t.Fatalf("ledger.Append(%s): %v", g.Key, err)
		}
	}

	runner := &pipeline.Runner{
		Ledger:      l,
		Triager:     stub,
		Policy:      policy,
		Now:         func() time.Time { return fixedNow },
		SkipScoring: true,
		SkipExplain: true,
	}
	for _, g := range fx.Postings {
		if err := runner.Advance(ctx, g.Key); err != nil {
			t.Fatalf("runner.Advance(%s): %v", g.Key, err)
		}
	}

	recs := l.All()
	recByKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		recByKey[r.Key] = r
	}

	var members []eval.RecallMember
	auditLabels := make(map[posting.Key]eval.Entry, len(fx.Postings)+len(fx.PrefilterDrops)+len(fx.ClosedPostings))
	var finalDropRecall eval.DropRecall
	var finalClosed []eval.StratumRow
	var finalSlots []eval.GateSlotVerdict

	t.Run("RunnerReplayAndDropRecall", func(t *testing.T) {
		checkedStaffModelGuard := 0
		falseDropYes := 0
		falseDropMaybe := 0
		for _, g := range fx.Postings {
			rec, ok := recByKey[g.Key]
			if !ok {
				t.Fatalf("missing ledger record for %s", g.Key)
			}
			isDropped := rec.Status == posting.Dropped
			class := eval.DropClass(rec, evalRules)
			cell := eval.AuditCell(eval.AuditCandidate{
				Key:     rec.Key,
				Dropped: isDropped,
				Class:   class,
			})
			if cell != g.ExpectedCell {
				t.Errorf("%s: AuditCell = %q (status=%s, class=%q, ann=%v), want %q",
					g.Key, cell, rec.Status, class, rec.Annotations, g.ExpectedCell)
			}
			if g.ExpectedStatus == posting.Unsure && rec.Annotations[ledger.AnnTriageUnsure] == "" {
				t.Errorf("%s: expected unsure annotation on %s, got annotations=%v", g.Key, rec.Key, rec.Annotations)
			}
			if (g.ExpectedExcludeMatch || g.ExpectedTitleDrop) && stub.calls[g.Key] != 0 {
				t.Errorf("%s: Tier 0 dropped posting unexpectedly called Triager (%d times)", g.Key, stub.calls[g.Key])
			}
			if g.CheckStaffModelDescGuard {
				checkedStaffModelGuard++
				if isDropped {
					t.Errorf("%s: staff_plus model description guard failed; posting was dropped", g.Key)
				}
				if got := rec.Annotations[ledger.AnnTriagePrefix+"seniority"]; got != "staff_plus" {
					t.Errorf("%s: stored seniority annotation = %q, want staff_plus (Rule 7 must not mutate stored reading)", g.Key, got)
				}
			}
			if (g.WouldApply == "yes" || g.WouldApply == "maybe") && isDropped {
				if !g.ExpectedFalseDrop {
					t.Errorf("%s: unexpected false drop on wanted baseline posting (would_apply=%q, cell=%q)", g.Key, g.WouldApply, cell)
				} else if g.WouldApply == "yes" {
					falseDropYes++
				} else {
					falseDropMaybe++
				}
			} else if g.ExpectedFalseDrop {
				t.Errorf("%s: expected_false_drop posting was not dropped (status=%s, would_apply=%q)", g.Key, rec.Status, g.WouldApply)
			}

			members = append(members, eval.RecallMember{Key: g.Key, Cell: cell})
			src := cell
			if cell == eval.CellKept {
				src = "decile:10"
			}
			auditLabels[g.Key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     g.Key,
				Labels:  map[string]string{eval.WouldApply: g.WouldApply},
				Source:  src,
				PSelect: 0.25,
			}
		}
		if checkedStaffModelGuard == 0 {
			t.Fatal("fixture missing check_staff_model_desc_guard case")
		}
		if falseDropYes == 0 || falseDropMaybe == 0 {
			t.Fatalf("fixture must cover both yes and maybe false-drop boundaries (got yes=%d maybe=%d)", falseDropYes, falseDropMaybe)
		}

		// Exercise pre-ledger Prefilter drops via pipeline.DropPolicy.ListedDropsRecorded
		// and pipeline.PrefilterSample. Pre-ledger drops live outside the ledger and
		// must be counted in DropRecall.Prefilter rather than OutOfPool or any cell.
		if len(fx.PrefilterDrops) == 0 {
			t.Fatal("fixture missing prefilter_drops cases")
		}
		pfSample := pipeline.NewPrefilterSample(50)
		pfWeek := "2026-W44"
		var recordedRules []string
		dropListed := policy.ListedDropsRecorded(func(post posting.Posting, rule string) {
			recordedRules = append(recordedRules, rule)
			pfSample.Note(post, rule, pfWeek, fixedNow)
		})
		if dropListed == nil {
			t.Fatal("policy.ListedDropsRecorded returned nil")
		}
		pfWouldApply := make(map[posting.Key]string, len(fx.PrefilterDrops))
		for i, pf := range fx.PrefilterDrops {
			p := posting.Posting{
				ATS:      posting.Greenhouse,
				Company:  pf.Company,
				Title:    pf.Title,
				Location: pf.Location,
				Remote:   pf.Remote,
			}
			if !dropListed(p) {
				t.Errorf("prefilter_drops[%d] (%q / %q) was not dropped at listing time", i, pf.Title, pf.Location)
				continue
			}
			if gotRule := recordedRules[len(recordedRules)-1]; gotRule != pf.ExpectedRule {
				t.Errorf("prefilter_drops[%d] rule = %q, want %q", i, gotRule, pf.ExpectedRule)
			}
			pfWouldApply[pipeline.PrefilterKey(p)] = pf.WouldApply
		}
		pfRows, pfSeen := pfSample.Week(pfWeek)
		if pfSeen != len(fx.PrefilterDrops) || len(pfRows) != len(fx.PrefilterDrops) {
			t.Fatalf("PrefilterSample week rows=%d seen=%d, want %d", len(pfRows), pfSeen, len(fx.PrefilterDrops))
		}
		for _, row := range pfRows {
			cell := eval.AuditCell(eval.AuditCandidate{Key: row.Key, Dropped: true, Class: row.Class()})
			if !strings.HasPrefix(cell, eval.PrefilterStratumPrefix) {
				t.Errorf("prefilter row %s cell = %q, want prefix %q", row.Key, cell, eval.PrefilterStratumPrefix)
			}
			auditLabels[row.Key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     row.Key,
				Labels:  map[string]string{eval.WouldApply: pfWouldApply[row.Key]},
				Source:  cell,
				PSelect: 0.5,
			}
		}

		// Exercise Closed strata (closed:dead, closed:duplicate:shingle) through
		// AuditCell, BuildDropRecall (OutOfPool), and eval.BuildRelevance (Closed).
		if len(fx.ClosedPostings) == 0 {
			t.Fatal("fixture missing closed_postings cases")
		}
		wantClosed := map[string]eval.Count{}
		for _, cp := range fx.ClosedPostings {
			cell := eval.AuditCell(eval.AuditCandidate{Key: cp.Key, Closed: true, Class: cp.ClosedClass})
			if cell != cp.ExpectedCell {
				t.Errorf("closed posting %s AuditCell = %q, want %q", cp.Key, cell, cp.ExpectedCell)
			}
			members = append(members, eval.RecallMember{Key: cp.Key, Cell: cell})
			auditLabels[cp.Key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     cp.Key,
				Labels:  map[string]string{eval.WouldApply: cp.WouldApply},
				Source:  cell,
				PSelect: 0.5,
			}
			c := wantClosed[cell]
			c.N++
			if cp.WouldApply == "yes" || cp.WouldApply == "maybe" {
				c.Wanted++
			}
			wantClosed[cell] = c
		}

		dr := eval.BuildDropRecall(auditLabels, members)
		finalDropRecall = dr
		if dr.Status != eval.RecallEstimated {
			t.Fatalf("BuildDropRecall status = %q (%s), want %q", dr.Status, dr.Reason, eval.RecallEstimated)
		}
		if dr.Missed == nil || dr.MissedYes == nil {
			t.Fatalf("BuildDropRecall missed shares nil: missed=%v missedYes=%v", dr.Missed, dr.MissedYes)
		}
		if dr.Missed.Observed <= 0 || dr.MissedYes.Observed <= 0 {
			t.Errorf("expected non-zero false-drop share from boundary cases, got wanted=%v yes=%v", dr.Missed.Observed, dr.MissedYes.Observed)
		}
		if dr.Missed.Observed < dr.MissedYes.Observed {
			t.Errorf("wanted false-drop share (%v) < yes-only share (%v)", dr.Missed.Observed, dr.MissedYes.Observed)
		}
		if dr.Prefilter != len(fx.PrefilterDrops) {
			t.Errorf("BuildDropRecall Prefilter = %d, want %d", dr.Prefilter, len(fx.PrefilterDrops))
		}
		if dr.OutOfPool != len(fx.ClosedPostings) {
			t.Errorf("BuildDropRecall OutOfPool = %d, want %d (closed postings)", dr.OutOfPool, len(fx.ClosedPostings))
		}
		if dr.Moved != 0 || dr.Manual != 0 || dr.NotAudit != 0 {
			t.Errorf("unexpected excluded labels: moved=%d manual=%d notAudit=%d",
				dr.Moved, dr.Manual, dr.NotAudit)
		}

		dropClassCount := 0
		totalFalseDropsWanted := 0
		totalFalseDropsYes := 0
		for _, c := range dr.Cells {
			if !strings.HasPrefix(c.Cell, eval.DroppedPrefix) {
				continue
			}
			dropClassCount++
			if c.Judged < eval.MinRecallCellJudged {
				t.Errorf("drop class %s has %d judged, want >= %d", c.Cell, c.Judged, eval.MinRecallCellJudged)
			}
			zeroMissUB := 1 - math.Pow(0.05, 1/float64(c.Judged))
			if c.Wanted.K == 0 {
				if math.Abs(c.UpperBound-zeroMissUB) > 1e-12 {
					t.Errorf("drop class %s UpperBound = %.15f, want %.15f (n=%d)", c.Cell, c.UpperBound, zeroMissUB, c.Judged)
				}
			} else {
				totalFalseDropsWanted += c.Wanted.K
				totalFalseDropsYes += c.Yes.K
				if c.UpperBound <= zeroMissUB || c.UpperBound > 1.0 {
					t.Errorf("drop class %s with k=%d misses has UpperBound=%.6f, want in (%.6f, 1.0]",
						c.Cell, c.Wanted.K, c.UpperBound, zeroMissUB)
				}
			}
		}
		if dropClassCount < 10 {
			t.Errorf("covered %d drop classes, want at least 10", dropClassCount)
		}
		if totalFalseDropsWanted != falseDropYes+falseDropMaybe || totalFalseDropsYes != falseDropYes {
			t.Errorf("false drops in drop cells = (wanted=%d, yes=%d), want (%d, %d)",
				totalFalseDropsWanted, totalFalseDropsYes, falseDropYes+falseDropMaybe, falseDropYes)
		}

		rel := eval.BuildRelevance(auditLabels, recs, nil, eval.DefaultPrecisionKs, eval.Names{OpenRouter: fx.PrimaryBackend, UseDomainFit: true})
		finalClosed = rel.Closed
		gotClosed := map[string]eval.Count{}
		for _, row := range rel.Closed {
			gotClosed[row.Source] = row.Count
		}
		for _, stratum := range []string{"closed:dead", "closed:duplicate:shingle"} {
			want, ok := wantClosed[stratum]
			if !ok {
				t.Fatalf("fixture missing expected closed stratum %q", stratum)
			}
			if gotClosed[stratum] != want {
				t.Errorf("BuildRelevance Closed[%q] = %+v, want %+v", stratum, gotClosed[stratum], want)
			}
		}

		if again := eval.BuildDropRecall(auditLabels, members); !reflect.DeepEqual(dr, again) {
			t.Error("BuildDropRecall is not deterministic across repeated calls")
		}

		// Verify BuildDropRecall returns RecallInsufficient on an under-labeled subset.
		underLabeled := make(map[posting.Key]eval.Entry, len(auditLabels))
		droppedFromTitleRoleFit := 0
		for k, e := range auditLabels {
			if e.Source == "dropped:title:role_fit" {
				droppedFromTitleRoleFit++
				if droppedFromTitleRoleFit > 1 {
					continue
				}
			}
			underLabeled[k] = e
		}
		insuff := eval.BuildDropRecall(underLabeled, members)
		if insuff.Status != eval.RecallInsufficient {
			t.Fatalf("under-labeled BuildDropRecall status = %q, want %q", insuff.Status, eval.RecallInsufficient)
		}
		if !strings.Contains(insuff.Reason, "dropped:title:role_fit") {
			t.Errorf("under-labeled reason %q should name dropped:title:role_fit", insuff.Reason)
		}
	})

	t.Run("HeldOutPromotionAndRegression", func(t *testing.T) {
		sp, err := eval.LookupSplit(heldOutSplitName)
		if err != nil {
			t.Fatalf("LookupSplit(%q): %v", heldOutSplitName, err)
		}
		dir := t.TempDir()
		store, err := eval.NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
		if err != nil {
			t.Fatalf("eval.NewStore: %v", err)
		}
		store.Now = func() time.Time { return fixedNow }

		triageByKey := make(map[posting.Key]map[string]string, len(fx.Postings))
		for _, g := range fx.Postings {
			if len(g.TriageLabels) == 0 {
				continue
			}
			triageByKey[g.Key] = g.TriageLabels
			entry := eval.Entry{
				V:          eval.SchemaVersion,
				Key:        g.Key,
				Labels:     g.TriageLabels,
				TextSHA256: eval.HashText(g.Description),
				LabeledAt:  fixedNow,
			}
			if err := store.Put(entry); err != nil {
				t.Fatalf("store.Put(%s): %v", g.Key, err)
			}
		}

		names := eval.Names{OpenRouter: fx.PrimaryBackend, UseDomainFit: true}
		_, heldOut, err := eval.BuildHeldOut(recs, store, names, sp)
		if err != nil {
			t.Fatalf("BuildHeldOut baseline: %v", err)
		}
		if heldOut.Ranked < eval.MinPromotionLabels {
			t.Fatalf("heldOut.Ranked = %d, want >= %d", heldOut.Ranked, eval.MinPromotionLabels)
		}
		if len(heldOut.HeldOut) != sp.Size {
			t.Fatalf("len(heldOut.HeldOut) = %d, want %d", len(heldOut.HeldOut), sp.Size)
		}

		findSlotPromo := func(ps []eval.Promotion, slot string) (eval.Promotion, bool) {
			for _, p := range ps {
				if p.Slot == slot && p.Shadow == fx.ShadowBackend && p.Primary == fx.PrimaryBackend {
					return p, true
				}
			}
			return eval.Promotion{}, false
		}

		heldSet := make(map[posting.Key]bool, len(heldOut.HeldOut))
		for _, k := range heldOut.HeldOut {
			heldSet[k] = true
		}

		allSlots := jdtriage.AllSlots()
		if len(allSlots) != 5 {
			t.Fatalf("expected 5 triage slots (4 fixture + domain_fit), got %d", len(allSlots))
		}

		for _, sl := range allSlots {
			basePromo, ok := findSlotPromo(heldOut.Promotions, sl.Name)
			if !ok {
				t.Fatalf("baseline held-out promotions missing %s (%s vs %s): %+v",
					sl.Name, fx.ShadowBackend, fx.PrimaryBackend, heldOut.Promotions)
			}
			baseVerdict := heldOut.Verdict(basePromo)
			if baseVerdict != "promotable" {
				t.Fatalf("baseline held-out %s verdict = %q (asked=%d paired=%d primaryOnly=%d shadowOnly=%d), want promotable",
					sl.Name, baseVerdict, basePromo.Asked, basePromo.Paired, basePromo.PrimaryOnly, basePromo.ShadowOnly)
			}

			// Plant a shadow regression for this slot: make the shadow predict a
			// wrong legal option on every held-out posting while keeping primary intact.
			regressedRecs := make([]ledger.Record, len(recs))
			pre := ledger.AnnTriagePrefix + sl.Name
			for i, r := range recs {
				cp := r
				cp.Annotations = make(map[string]string, len(r.Annotations))
				for k, v := range r.Annotations {
					cp.Annotations[k] = v
				}
				if heldSet[r.Key] {
					if labels, has := triageByKey[r.Key]; has {
						wrong := sl.Options[0].Value
						if labels[sl.Name] == wrong {
							wrong = sl.Options[1].Value
						}
						cp.Annotations[pre+ledger.AnnTriageSuffixShadow] = wrong
						cp.Annotations[pre+ledger.AnnTriageSuffixShadowReading] = string(decide.Answered)
						cp.Annotations[pre+ledger.AnnTriageSuffixShadowBackend] = fx.ShadowBackend
					}
				}
				regressedRecs[i] = cp
			}

			_, regHeldOut, err := eval.BuildHeldOut(regressedRecs, store, names, sp)
			if err != nil {
				t.Fatalf("BuildHeldOut regressed (%s): %v", sl.Name, err)
			}
			regPromo, ok := findSlotPromo(regHeldOut.Promotions, sl.Name)
			if !ok {
				t.Fatalf("regressed held-out promotions missing %s: %+v", sl.Name, regHeldOut.Promotions)
			}
			regVerdict := regHeldOut.Verdict(regPromo)
			blocked := strings.HasPrefix(regVerdict, "not promotable")
			if !blocked {
				t.Fatalf("planted shadow regression for %s verdict = %q (primaryOnly=%d shadowOnly=%d), want not promotable",
					sl.Name, regVerdict, regPromo.PrimaryOnly, regPromo.ShadowOnly)
			}

			var acc, cov float64
			if basePromo.Asked > 0 {
				cov = float64(basePromo.ShadowAnswered) / float64(basePromo.Asked)
			}
			if basePromo.ShadowAnswered > 0 {
				acc = float64(basePromo.ShadowCorrect) / float64(basePromo.ShadowAnswered)
			}
			lo, hi, _ := eval.Wilson(basePromo.ShadowCorrect, basePromo.ShadowAnswered)
			finalSlots = append(finalSlots, eval.GateSlotVerdict{
				Slot:              sl.Name,
				Labeled:           basePromo.Asked,
				Answered:          basePromo.ShadowAnswered,
				Correct:           basePromo.ShadowCorrect,
				Coverage:          cov,
				Accuracy:          acc,
				AccuracyLo:        lo,
				AccuracyHi:        hi,
				Verdict:           baseVerdict,
				RegressionBlocked: &blocked,
			})
		}
	})

	t.Run("StructuredReportEmission", func(t *testing.T) {
		rep := eval.GateReport{
			Mode:          eval.GateModeDeterministic,
			GeneratedAt:   fixedNow,
			Backend:       fx.PrimaryBackend,
			ShadowBackend: fx.ShadowBackend,
			Overall:       eval.BuildGateRecallSummary(finalDropRecall),
			Classes:       eval.BuildGateClasses(finalDropRecall),
			Closed:        finalClosed,
			Slots:         finalSlots,
			DropRecall:    finalDropRecall,
			Passed:        !t.Failed(),
		}
		if _, err := rep.JSON(); err != nil {
			t.Fatalf("GateReport.JSON: %v", err)
		}
		md := rep.Markdown()
		for _, want := range []string{"role_fit", "seniority", "sponsorship", "work_mode", "domain_fit", "closed:dead", "closed:duplicate:shingle"} {
			if !strings.Contains(md, want) {
				t.Errorf("GateReport.Markdown missing %q", want)
			}
		}
		if dir := os.Getenv("VANI_EVAL_REPORT_DIR"); dir != "" {
			jsonPath := filepath.Join(dir, "deterministic-triage-report.json")
			mdPath := filepath.Join(dir, "deterministic-triage-report.md")
			if err := rep.WriteFiles(jsonPath, mdPath); err != nil {
				t.Fatalf("GateReport.WriteFiles: %v", err)
			}
		}
	})
}
