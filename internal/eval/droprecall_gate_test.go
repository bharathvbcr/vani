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
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

const (
	goldenFixturePath         = "testdata/drop_recall_golden.json"
	heldOutSplitName          = "d1-vani-jdtriage-2026-10-18"
	dropRecallScorecardSchema = "drop-recall-eval-scorecard.v1"
)

type dropRecallScorecard struct {
	Schema         string          `json:"schema"`
	Passed         bool            `json:"passed"`
	DropClassCount int             `json:"drop_class_count"`
	Failures       []string        `json:"failures,omitempty"`
	DropRecall     eval.DropRecall `json:"drop_recall"`
}

func formatDropRecallMarkdown(sc dropRecallScorecard) string {
	var b strings.Builder
	status := "PASS"
	if !sc.Passed {
		status = "FAIL"
	}
	dr := sc.DropRecall
	fmt.Fprintf(&b, "## Drop Recall Replay Evaluation — %s\n\n", status)
	fmt.Fprintf(&b, "- **Status**: `%s`", dr.Status)
	if dr.Reason != "" {
		fmt.Fprintf(&b, " (%s)", dr.Reason)
	}
	b.WriteByte('\n')
	fmt.Fprintf(&b, "- **Drop classes covered**: %d (min 10)\n", sc.DropClassCount)
	if dr.Missed != nil && dr.MissedYes != nil {
		fmt.Fprintf(&b, "- **Observed false-drop share**: wanted `%.4f` (posterior median `%.4f`, 95%% CI `[%.4f, %.4f]`), yes-only `%.4f` (posterior median `%.4f`, 95%% CI `[%.4f, %.4f]`)\n",
			dr.Missed.Observed, dr.Missed.Share, dr.Missed.Lo, dr.Missed.Hi,
			dr.MissedYes.Observed, dr.MissedYes.Share, dr.MissedYes.Lo, dr.MissedYes.Hi)
	}
	fmt.Fprintf(&b, "- **Excluded labels**: moved=%d, out_of_pool=%d, manual=%d, not_audit=%d\n\n",
		dr.Moved, dr.OutOfPool, dr.Manual, dr.NotAudit)

	b.WriteString("| Cell | Pool | Judged | Wanted Misses (K) | Yes Misses (K) | 95% Upper Bound | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---|\n")
	for _, c := range dr.Cells {
		cellStatus := "PASS"
		if strings.HasPrefix(c.Cell, eval.DroppedPrefix) {
			if c.Judged < eval.MinRecallCellJudged || c.Wanted.K != 0 || c.Yes.K != 0 {
				cellStatus = "**FAIL**"
			}
			fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | %.4f | %s |\n",
				c.Cell, c.Pool, c.Judged, c.Wanted.K, c.Yes.K, c.UpperBound, cellStatus)
		} else {
			fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | — | %s |\n",
				c.Cell, c.Pool, c.Judged, c.Wanted.K, c.Yes.K, cellStatus)
		}
	}

	if len(sc.Failures) > 0 {
		b.WriteString("\n### Gate Failures\n\n")
		for _, f := range sc.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
}

type dropRecallFixture struct {
	SchemaVersion  int                  `json:"schema_version"`
	Description    string               `json:"description"`
	PrimaryBackend string               `json:"primary_backend"`
	ShadowBackend  string               `json:"shadow_backend"`
	Exclude        config.Exclude       `json:"exclude"`
	TitleSignals   config.TitleSignals  `json:"title_signals"`
	DropRules      []dropRuleFixture    `json:"drop_rules"`
	Postings       []goldenPostingEntry `json:"postings"`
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
	auditLabels := make(map[posting.Key]eval.Entry, len(fx.Postings))

	t.Run("RunnerReplayAndDropRecall", func(t *testing.T) {
		checkedStaffModelGuard := 0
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
			if g.ExpectedStatus == posting.Unsure {
				// Rule 7: an uncertain posting is kept (AuditCell above). Since #607 the empty-description skip records
				// triage.skipped=empty_description and must not also claim a semantic triage.unsure reading;
				// every other unsure posting carries triage.unsure.
				skipped := rec.Annotations[pipeline.AnnTriageSkipped] == pipeline.CauseEmptyDescription
				unsure := rec.Annotations[ledger.AnnTriageUnsure] != ""
				switch {
				case skipped && unsure:
					t.Errorf("%s: empty-description skip also wrote triage.unsure (annotations=%v)", g.Key, rec.Annotations)
				case !skipped && !unsure:
					t.Errorf("%s: expected unsure annotation on %s, got annotations=%v", g.Key, rec.Key, rec.Annotations)
				}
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
				t.Errorf("%s: false drop on wanted baseline posting (would_apply=%q, cell=%q)", g.Key, g.WouldApply, cell)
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

		dr := eval.BuildDropRecall(auditLabels, members)
		var gateFailures []string
		fatalGate := false
		if dr.Status != eval.RecallEstimated {
			fatalGate = true
			gateFailures = append(gateFailures, fmt.Sprintf("BuildDropRecall status = %q (%s), want %q", dr.Status, dr.Reason, eval.RecallEstimated))
		}
		if dr.Missed == nil || dr.MissedYes == nil {
			fatalGate = true
			gateFailures = append(gateFailures, fmt.Sprintf("BuildDropRecall missed shares nil: missed=%v missedYes=%v", dr.Missed, dr.MissedYes))
		} else if dr.Missed.Observed != 0 || dr.MissedYes.Observed != 0 {
			gateFailures = append(gateFailures, fmt.Sprintf("observed false-drop share = (wanted=%v, yes=%v), want (0, 0)", dr.Missed.Observed, dr.MissedYes.Observed))
		}
		if dr.Moved != 0 || dr.OutOfPool != 0 || dr.Manual != 0 || dr.NotAudit != 0 {
			gateFailures = append(gateFailures, fmt.Sprintf("unexpected excluded labels: moved=%d outOfPool=%d manual=%d notAudit=%d",
				dr.Moved, dr.OutOfPool, dr.Manual, dr.NotAudit))
		}

		dropClassCount := 0
		for _, c := range dr.Cells {
			if !strings.HasPrefix(c.Cell, eval.DroppedPrefix) {
				continue
			}
			dropClassCount++
			if c.Judged < eval.MinRecallCellJudged {
				gateFailures = append(gateFailures, fmt.Sprintf("drop class %s has %d judged, want >= %d", c.Cell, c.Judged, eval.MinRecallCellJudged))
			}
			if c.Wanted.K != 0 || c.Yes.K != 0 {
				gateFailures = append(gateFailures, fmt.Sprintf("drop class %s has false drops: wanted=%d yes=%d", c.Cell, c.Wanted.K, c.Yes.K))
			}
			wantUB := 1 - math.Pow(0.05, 1/float64(c.Judged))
			if math.Abs(c.UpperBound-wantUB) > 1e-12 {
				gateFailures = append(gateFailures, fmt.Sprintf("drop class %s UpperBound = %.15f, want %.15f (n=%d)", c.Cell, c.UpperBound, wantUB, c.Judged))
			}
		}
		if dropClassCount < 10 {
			gateFailures = append(gateFailures, fmt.Sprintf("covered %d drop classes, want at least 10", dropClassCount))
		}

		sc := dropRecallScorecard{
			Schema:         dropRecallScorecardSchema,
			Passed:         len(gateFailures) == 0,
			DropClassCount: dropClassCount,
			Failures:       gateFailures,
			DropRecall:     dr,
		}
		md := formatDropRecallMarkdown(sc)
		t.Log("\n" + md)

		if summaryPath := os.Getenv("VANI_DROPRECALL_EVAL_SUMMARY"); summaryPath != "" {
			if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
				t.Fatalf("mkdir drop recall summary dir: %v", err)
			}
			if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
				t.Fatalf("write drop recall summary %s: %v", summaryPath, err)
			}
		}
		if jsonPath := os.Getenv("VANI_DROPRECALL_EVAL_JSON"); jsonPath != "" {
			rawJSON, err := json.MarshalIndent(sc, "", "  ")
			if err != nil {
				t.Fatalf("marshal drop recall scorecard: %v", err)
			}
			rawJSON = append(rawJSON, '\n')
			if err := os.MkdirAll(filepath.Dir(jsonPath), 0o755); err != nil {
				t.Fatalf("mkdir drop recall scorecard dir: %v", err)
			}
			if err := os.WriteFile(jsonPath, rawJSON, 0o644); err != nil {
				t.Fatalf("write drop recall scorecard %s: %v", jsonPath, err)
			}
		}

		if fatalGate {
			t.Fatalf("drop recall gate failed: %s", strings.Join(gateFailures, "; "))
		}
		for _, f := range gateFailures {
			t.Errorf("%s", f)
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

		names := eval.Names{OpenRouter: fx.PrimaryBackend}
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

		findRoleFitPromo := func(ps []eval.Promotion) (eval.Promotion, bool) {
			for _, p := range ps {
				if p.Slot == "role_fit" && p.Shadow == fx.ShadowBackend && p.Primary == fx.PrimaryBackend {
					return p, true
				}
			}
			return eval.Promotion{}, false
		}

		basePromo, ok := findRoleFitPromo(heldOut.Promotions)
		if !ok {
			t.Fatalf("baseline held-out promotions missing role_fit (%s vs %s): %+v",
				fx.ShadowBackend, fx.PrimaryBackend, heldOut.Promotions)
		}
		if verdict := heldOut.Verdict(basePromo); verdict != "promotable" {
			t.Fatalf("baseline held-out role_fit verdict = %q (asked=%d paired=%d primaryOnly=%d shadowOnly=%d), want promotable",
				verdict, basePromo.Asked, basePromo.Paired, basePromo.PrimaryOnly, basePromo.ShadowOnly)
		}

		// Plant a shadow regression: make the shadow predict the wrong role_fit
		// option on every held-out posting while keeping the primary intact.
		regressedRecs := make([]ledger.Record, len(recs))
		heldSet := make(map[posting.Key]bool, len(heldOut.HeldOut))
		for _, k := range heldOut.HeldOut {
			heldSet[k] = true
		}
		pre := ledger.AnnTriagePrefix + "role_fit"
		for i, r := range recs {
			cp := r
			cp.Annotations = make(map[string]string, len(r.Annotations))
			for k, v := range r.Annotations {
				cp.Annotations[k] = v
			}
			if heldSet[r.Key] {
				if labels, has := triageByKey[r.Key]; has {
					wrong := "mismatch_domain"
					if labels["role_fit"] == "mismatch_domain" {
						wrong = "strong_fit"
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
			t.Fatalf("BuildHeldOut regressed: %v", err)
		}
		regPromo, ok := findRoleFitPromo(regHeldOut.Promotions)
		if !ok {
			t.Fatalf("regressed held-out promotions missing role_fit: %+v", regHeldOut.Promotions)
		}
		if verdict := regHeldOut.Verdict(regPromo); !strings.HasPrefix(verdict, "not promotable") {
			t.Fatalf("planted shadow regression verdict = %q (primaryOnly=%d shadowOnly=%d), want not promotable",
				verdict, regPromo.PrimaryOnly, regPromo.ShadowOnly)
		}
	})

	t.Run("PrefilterDropsAndClosedStrata", func(t *testing.T) {
		extMembers := make([]eval.RecallMember, 0, len(fx.Postings)+4)
		extLabels := make(map[posting.Key]eval.Entry, len(fx.Postings)+7)
		for _, g := range fx.Postings {
			rec, ok := recByKey[g.Key]
			if !ok {
				t.Fatalf("missing ledger record for %s", g.Key)
			}
			cell := eval.AuditCell(eval.AuditCandidate{
				Key:     rec.Key,
				Dropped: rec.Status == posting.Dropped,
				Class:   eval.DropClass(rec, evalRules),
			})
			extMembers = append(extMembers, eval.RecallMember{Key: g.Key, Cell: cell})
			src := cell
			if cell == eval.CellKept {
				src = "decile:10"
			}
			extLabels[g.Key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     g.Key,
				Labels:  map[string]string{eval.WouldApply: g.WouldApply},
				Source:  src,
				PSelect: 0.25,
			}
		}

		// Exercise listing-time pre-ledger prefilter drops via ListedDropsRecorded
		// and PrefilterSample, verifying they land in DropRecall.Prefilter rather
		// than OutOfPool or any drop cell.
		prefilterCases := []struct {
			company      string
			title        string
			location     string
			wouldApply   string
			expectedRule string
		}{
			{
				company:      "Northwind Systems",
				title:        "Summer Software Intern",
				location:     "Seattle, WA",
				wouldApply:   "no",
				expectedRule: "exclude_title",
			},
			{
				company:      "Silverpine Networks",
				title:        "Backend Engineer",
				location:     "Blarghtown",
				wouldApply:   "no",
				expectedRule: "exclude_location_unrecognised",
			},
			{
				company:      "Bluepine Labs",
				title:        "Enterprise Account Executive",
				location:     "Austin, TX",
				wouldApply:   "no",
				expectedRule: "read_role_fit",
			},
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
		pfWouldApply := make(map[posting.Key]string, len(prefilterCases))
		for i, pf := range prefilterCases {
			p := posting.Posting{
				ATS:      posting.Greenhouse,
				Company:  pf.company,
				Title:    pf.title,
				Location: pf.location,
			}
			if !dropListed(p) {
				t.Errorf("prefilterCases[%d] (%q / %q) was not dropped at listing time", i, pf.title, pf.location)
				continue
			}
			if gotRule := recordedRules[len(recordedRules)-1]; gotRule != pf.expectedRule {
				t.Errorf("prefilterCases[%d] rule = %q, want %q", i, gotRule, pf.expectedRule)
			}
			pfWouldApply[pipeline.PrefilterKey(p)] = pf.wouldApply
		}
		pfRows, pfSeen := pfSample.Week(pfWeek)
		if pfSeen != len(prefilterCases) || len(pfRows) != len(prefilterCases) {
			t.Fatalf("PrefilterSample week rows=%d seen=%d, want %d", len(pfRows), pfSeen, len(prefilterCases))
		}
		for _, row := range pfRows {
			cell := eval.AuditCell(eval.AuditCandidate{Key: row.Key, Dropped: true, Class: row.Class()})
			if !strings.HasPrefix(cell, eval.PrefilterStratumPrefix) {
				t.Errorf("prefilter row %s cell = %q, want prefix %q", row.Key, cell, eval.PrefilterStratumPrefix)
			}
			extLabels[row.Key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     row.Key,
				Labels:  map[string]string{eval.WouldApply: pfWouldApply[row.Key]},
				Source:  cell,
				PSelect: 0.5,
			}
		}

		// Exercise Closed strata (closed:dead, closed:duplicate:shingle) through
		// AuditCell, BuildDropRecall (OutOfPool), and BuildRelevance (Closed).
		closedCases := []struct {
			key          posting.Key
			closedClass  string
			wouldApply   string
			expectedCell string
		}{
			{key: "gh:northwind:cld01", closedClass: "dead", wouldApply: "no", expectedCell: "closed:dead"},
			{key: "gh:bluepine:cld02", closedClass: "dead", wouldApply: "yes", expectedCell: "closed:dead"},
			{key: "gh:cedarridge:dup01", closedClass: "duplicate:shingle", wouldApply: "no", expectedCell: "closed:duplicate:shingle"},
			{key: "gh:harborlight:dup02", closedClass: "duplicate:shingle", wouldApply: "maybe", expectedCell: "closed:duplicate:shingle"},
		}
		wantClosed := map[string]eval.Count{}
		for _, cp := range closedCases {
			cell := eval.AuditCell(eval.AuditCandidate{Key: cp.key, Closed: true, Class: cp.closedClass})
			if cell != cp.expectedCell {
				t.Errorf("closed posting %s AuditCell = %q, want %q", cp.key, cell, cp.expectedCell)
			}
			extMembers = append(extMembers, eval.RecallMember{Key: cp.key, Cell: cell})
			extLabels[cp.key] = eval.Entry{
				V:       eval.SchemaVersion,
				Key:     cp.key,
				Labels:  map[string]string{eval.WouldApply: cp.wouldApply},
				Source:  cell,
				PSelect: 0.5,
			}
			c := wantClosed[cell]
			c.N++
			if cp.wouldApply == "yes" || cp.wouldApply == "maybe" {
				c.Wanted++
			}
			wantClosed[cell] = c
		}

		dr := eval.BuildDropRecall(extLabels, extMembers)
		if dr.Status != eval.RecallEstimated {
			t.Fatalf("BuildDropRecall status = %q (%s), want %q", dr.Status, dr.Reason, eval.RecallEstimated)
		}
		if dr.Missed == nil || dr.MissedYes == nil {
			t.Fatalf("BuildDropRecall missed shares nil: missed=%v missedYes=%v", dr.Missed, dr.MissedYes)
		}
		if dr.Missed.Observed != 0 || dr.MissedYes.Observed != 0 {
			t.Errorf("observed false-drop share = (wanted=%v, yes=%v), want (0, 0)", dr.Missed.Observed, dr.MissedYes.Observed)
		}
		if dr.Prefilter != len(prefilterCases) {
			t.Errorf("BuildDropRecall Prefilter = %d, want %d", dr.Prefilter, len(prefilterCases))
		}
		if dr.OutOfPool != len(closedCases) {
			t.Errorf("BuildDropRecall OutOfPool = %d, want %d", dr.OutOfPool, len(closedCases))
		}
		if dr.Moved != 0 || dr.Manual != 0 || dr.NotAudit != 0 {
			t.Errorf("unexpected excluded labels: moved=%d manual=%d notAudit=%d",
				dr.Moved, dr.Manual, dr.NotAudit)
		}
		if again := eval.BuildDropRecall(extLabels, extMembers); !reflect.DeepEqual(dr, again) {
			t.Error("BuildDropRecall is not deterministic across repeated calls")
		}

		rel := eval.BuildRelevance(extLabels, recs, nil, eval.DefaultPrecisionKs, eval.Names{OpenRouter: fx.PrimaryBackend})
		gotClosed := map[string]eval.Count{}
		for _, row := range rel.Closed {
			gotClosed[row.Source] = row.Count
		}
		for _, stratum := range []string{"closed:dead", "closed:duplicate:shingle"} {
			if gotClosed[stratum] != wantClosed[stratum] {
				t.Errorf("BuildRelevance Closed[%q] = %+v, want %+v", stratum, gotClosed[stratum], wantClosed[stratum])
			}
		}
	})
}
