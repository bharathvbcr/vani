package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/decide"
)

// Fixture shadow evaluation: compares each (model, fixture_sha, prompt_hash)
// cohort in teacher_readings.jsonl without mixing readings across rubric
// versions (e.g. fixture v2 vs v3). Reports role_fit sensitivity/specificity
// (overall and engineering-titled), overall and engineering-title fit AUC on
// owner would_apply labels, pool-wide mismatch share, and CellTeacherWants
// candidate volume before promoting fixture v3.

type fixtureFitAUC struct {
	Pos    int     `json:"pos"`
	Neg    int     `json:"neg"`
	OK     bool    `json:"ok"`
	AUC    float64 `json:"auc"`
	Lo     float64 `json:"lo"`
	Hi     float64 `json:"hi"`
	PValue float64 `json:"p_value"`
	PExact bool    `json:"p_exact"`
}

type fixtureShadowRow struct {
	Model                  string         `json:"model"`
	FixtureVersion         int            `json:"fixture_version,omitempty"`
	FixtureSHA             string         `json:"fixture_sha"`
	PromptHash             string         `json:"prompt_hash"`
	JudgedRead             int            `json:"judged_read"`
	PoolRead               int            `json:"pool_read"`
	PoolPositive           int            `json:"pool_positive"`
	PoolMismatch           int            `json:"pool_mismatch"`
	Sensitivity            eval.Count     `json:"sensitivity"`
	Specificity            eval.Count     `json:"specificity"`
	EngSensitivity         eval.Count     `json:"engineering_sensitivity"`
	EngSpecificity         eval.Count     `json:"engineering_specificity"`
	FitAUC                 *fixtureFitAUC `json:"fit_auc,omitempty"`
	EngFitAUC              *fixtureFitAUC `json:"engineering_fit_auc,omitempty"`
	CellTeacherWantsPool   int            `json:"cell_teacher_wants_pool"`
	CellTeacherRejectsPool int            `json:"cell_teacher_rejects_pool"`
}

type fixtureShadow struct {
	Cohorts []fixtureShadowRow `json:"cohorts"`
}

// buildFixtureShadow evaluates each distinct (model, fixture_sha, prompt_hash)
// jd_triage cohort in store against sampled owner labels and the audit pool.
func buildFixtureShadow(done, sampled map[posting.Key]eval.Entry, store *eval.TeacherStore, cands []eval.AuditCandidate, eng func(posting.Key) bool) *fixtureShadow {
	if store == nil {
		return nil
	}
	groups := store.LatestByPrompt("")
	if len(groups) == 0 {
		return nil
	}
	// Owner verdicts from sampled labels (SelectedOnReading already excluded).
	owner := map[posting.Key]string{}
	for k, e := range sampled {
		v, ok := e.Labels[eval.WouldApply]
		if !ok {
			continue
		}
		if v == "yes" || v == "maybe" || v == "no" {
			owner[k] = v
		}
	}
	w := jobinsight.DefaultWeights()
	fitScore := func(val string) (float64, bool) {
		res := jobinsight.ScoreWith(jobinsight.Inputs{
			RoleFit: jobinsight.Slot{Value: val, Answered: true},
		}, w)
		if len(res.Factors) == 0 || !res.Factors[0].Known {
			return 0, false
		}
		return res.Factors[0].Value, true
	}

	keys := make([]eval.PromptGroup, 0, len(groups))
	for g := range groups {
		keys = append(keys, g)
	}
	slices.SortFunc(keys, func(a, b eval.PromptGroup) int {
		return cmp.Or(
			cmp.Compare(eval.FixtureVersionOfSHA(a.FixtureSHA), eval.FixtureVersionOfSHA(b.FixtureSHA)),
			cmp.Compare(a.Model, b.Model),
			cmp.Compare(a.FixtureSHA, b.FixtureSHA),
			cmp.Compare(a.PromptHash, b.PromptHash),
		)
	})

	out := &fixtureShadow{Cohorts: make([]fixtureShadowRow, 0, len(keys))}
	for idx, g := range keys {
		byKey := groups[g]
		row := fixtureShadowRow{
			Model:          g.Model,
			FixtureVersion: eval.FixtureVersionOfSHA(g.FixtureSHA),
			FixtureSHA:     g.FixtureSHA,
			PromptHash:     g.PromptHash,
		}
		var posVals, negVals []float64
		var engPosVals, engNegVals []float64

		// Sort keys for deterministic bootstrap inputs.
		rowKeys := make([]posting.Key, 0, len(byKey))
		for k := range byKey {
			rowKeys = append(rowKeys, k)
		}
		slices.Sort(rowKeys)

		for _, k := range rowKeys {
			tr := byKey[k]
			sl, ok := tr.Slots["role_fit"]
			if !ok || sl.Reading != string(decide.Answered) || sl.Value == "" {
				continue
			}
			row.PoolRead++
			pos := eval.PositiveReadings[sl.Value]
			if pos {
				row.PoolPositive++
			}
			if sl.Value == "mismatch_domain" || sl.Value == "mismatch_seniority" {
				row.PoolMismatch++
			}
			v, judged := owner[k]
			if !judged {
				continue
			}
			row.JudgedRead++
			isWanted := v == "yes" || v == "maybe"
			isEng := eng != nil && eng(k)
			if isWanted {
				row.Sensitivity.N++
				if pos {
					row.Sensitivity.Wanted++
				}
				if isEng {
					row.EngSensitivity.N++
					if pos {
						row.EngSensitivity.Wanted++
					}
				}
			} else {
				row.Specificity.N++
				if !pos {
					row.Specificity.Wanted++
				}
				if isEng {
					row.EngSpecificity.N++
					if !pos {
						row.EngSpecificity.Wanted++
					}
				}
			}
			if fv, ok := fitScore(sl.Value); ok {
				if isWanted {
					posVals = append(posVals, fv)
					if isEng {
						engPosVals = append(engPosVals, fv)
					}
				} else {
					negVals = append(negVals, fv)
					if isEng {
						engNegVals = append(engNegVals, fv)
					}
				}
			}
		}

		seedBase := uint64(idx+1) * 100
		row.FitAUC = computeFixtureFitAUC(posVals, negVals, seedBase+1)
		row.EngFitAUC = computeFixtureFitAUC(engPosVals, engNegVals, seedBase+2)

		if len(cands) > 0 {
			clone := slices.Clone(cands)
			for i := range clone {
				clone[i].Teacher = eval.TeacherUnread
				if !overlayEligible(clone[i]) {
					continue
				}
				if tr, ok := byKey[clone[i].Key]; ok {
					clone[i].Teacher = eval.TeacherViewOf(tr)
				}
			}
			plan := eval.AuditDraw(clone, done, "fixture-shadow", eval.AuditQuotas{Disagree: 1, DisagreeRejects: 1})
			for _, st := range plan.Strata {
				switch st.Source {
				case eval.CellTeacherWants:
					row.CellTeacherWantsPool = st.Pool
				case eval.CellTeacherRejects:
					row.CellTeacherRejectsPool = st.Pool
				}
			}
		}
		out.Cohorts = append(out.Cohorts, row)
	}
	return out
}

func computeFixtureFitAUC(pos, neg []float64, seed uint64) *fixtureFitAUC {
	res := &fixtureFitAUC{Pos: len(pos), Neg: len(neg)}
	auc, lo, hi, ok := rankfit.AUCWithInterval(pos, neg, rankfit.DefaultPartAUCResamples, seed)
	if !ok {
		return res
	}
	p, exact := rankfit.AUCPValue(pos, neg)
	res.OK, res.AUC, res.Lo, res.Hi, res.PValue, res.PExact = true, auc, lo, hi, p, exact
	return res
}

func (f *fixtureShadow) Markdown() string {
	if f == nil || len(f.Cohorts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Fixture prompt-hash shadow comparison\n\n")
	b.WriteString("Teacher readings grouped by (model, fixture_sha, prompt_hash) so v2 and v3 rubrics are compared without mixing prompts.\n\n")
	b.WriteString("| fixture | model | prompt_hash | sensitivity | eng sensitivity | eng fit AUC | pool mismatch | CellTeacherWants pool |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, c := range f.Cohorts {
		fv := "other"
		if c.FixtureVersion > 0 {
			fv = fmt.Sprintf("v%d", c.FixtureVersion)
		}
		ph := c.PromptHash
		if len(ph) > 12 {
			ph = ph[:12]
		}
		aucText := "insufficient"
		if c.EngFitAUC != nil && c.EngFitAUC.OK {
			aucText = fmt.Sprintf("%.2f (%.2f-%.2f)", c.EngFitAUC.AUC, c.EngFitAUC.Lo, c.EngFitAUC.Hi)
		}
		mismatch := "0/0"
		if c.PoolRead > 0 {
			mismatch = fmt.Sprintf("%d/%d (%.0f%%)", c.PoolMismatch, c.PoolRead, 100*float64(c.PoolMismatch)/float64(c.PoolRead))
		}
		fmt.Fprintf(&b, "| %s | %s | `%s` | %s | %s | %s | %s | %d |\n",
			fv, c.Model, ph, shortCount(c.Sensitivity), shortCount(c.EngSensitivity), aucText, mismatch, c.CellTeacherWantsPool)
	}
	return b.String()
}
