package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

type evalExportSnapshotReply struct {
	Path      string                `json:"path"`
	Rows      int                   `json:"rows"`
	Missing   int                   `json:"missing"`
	Redaction eval.RedactionSummary `json:"redaction"`
	Warning   string                `json:"warning,omitempty"`
}

func (e *env) cmdEvalExportSnapshot(args []string) error {
	fs := e.newFlags("eval export-snapshot")
	outPath := fs.String("out", eval.DefaultSnapshotPath, "output path for anonymized feature snapshot JSONL")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout: path, row counts, and redaction summary")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *outPath == "" {
		return usagef("eval export-snapshot: --out path is required")
	}

	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	cfg, cfgErr := e.loadConfig()

	var co *samecompany.Companies
	hasTarget, hitsFn, kwWarn := false, (func(ledger.Record) (int, int))(nil), ""
	if cfgErr == nil {
		co = samecompany.NewCompanies(cfg.Watchlist)
		hasTarget, hitsFn, kwWarn = digestTargetHits(cfg)
	}
	// Pass nil marks to newRankContext so owner marks never leak into exported features.
	built := newRankContext(cfg, e.stateDir, recs, nil, rankContextOpts{
		ConfigErr:       cfgErr,
		IncludeSemantic: cfgErr == nil,
		Target:          hasTarget,
		Hits:            hitsFn,
		BelowStaff:      digestBelowStaff,
	})
	built.addWarning(kwWarn)

	exp, err := eval.BuildFeatureSnapshot(s, recs, func(r ledger.Record) jobinsight.Inputs {
		return jobinsight.InputsFor(r, built.rc)
	}, func(r ledger.Record) string {
		return co.ID(r.Key, r.Posting.Company)
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		return fmt.Errorf("eval export-snapshot: mkdir: %w", err)
	}
	if err := eval.WriteFeatureSnapshot(*outPath, exp); err != nil {
		return fmt.Errorf("eval export-snapshot: write: %w", err)
	}

	rep := evalExportSnapshotReply{
		Path:      *outPath,
		Rows:      exp.Rows,
		Missing:   len(exp.Missing),
		Redaction: exp.Redaction,
		Warning:   built.warningString(),
	}
	return e.reply(*asJSON, rep, nil, func() {
		fmt.Fprintf(e.stdout, "exported %d anonymized feature rows to %s\n", rep.Rows, rep.Path)
		fmt.Fprintf(e.stdout, "redaction summary: keys_hashed=%d companies_clustered=%d penalty_values_stripped=%d skipped_excluded=%d text_fields_excluded=%d\n",
			rep.Redaction.KeysHashed, rep.Redaction.CompaniesClustered,
			rep.Redaction.PenaltiesValuesStripped, rep.Redaction.SkippedVerdictsExcluded,
			rep.Redaction.TextFieldsExcluded)
		if rep.Missing > 0 {
			fmt.Fprintf(e.stdout, "missing from ledger: %d judged keys\n", rep.Missing)
		}
		if rep.Warning != "" {
			fmt.Fprintf(e.stderr, "vani: eval export-snapshot: %s\n", rep.Warning)
		}
	})
}

const (
	digestGatePass         = "pass"
	digestGateInsufficient = "insufficient"
	digestGateFail         = "fail"
)

type digestGateParity struct {
	Checked        int      `json:"checked"`
	Mismatches     int      `json:"mismatches"`
	MaxScoreDiff   float64  `json:"max_score_diff"`
	MaxRelDiff     float64  `json:"max_relevance_diff"`
	SampleMismatch []string `json:"sample_mismatch,omitempty"`
}

type digestGateInvariants struct {
	RankedCount          int  `json:"ranked_count"`
	UnrankedCount        int  `json:"unranked_count"`
	TopOpenCount         int  `json:"top_open_count"`
	BucketOrderOK        bool `json:"bucket_order_ok"`
	TopOpenOrderOK       bool `json:"top_open_order_ok"`
	CompanyCapOK         bool `json:"company_cap_ok"`
	TopOpenCompanyCapOK  bool `json:"top_open_company_cap_ok"`
}

type digestGatePrecision struct {
	K      int     `json:"k"`
	Wanted int     `json:"wanted"`
	N      int     `json:"n"`
	Lo     float64 `json:"lo"`
	Hi     float64 `json:"hi"`
}

type digestGateReply struct {
	failure
	Status     string                `json:"status"`
	Judged     int                   `json:"judged"`
	MinJudged  int                   `json:"min_judged"`
	Yes        int                   `json:"yes"`
	Maybe      int                   `json:"maybe"`
	No         int                   `json:"no"`
	Missing    int                   `json:"missing"`
	Parity     digestGateParity      `json:"parity"`
	Invariants digestGateInvariants  `json:"invariants"`
	NDCG10     float64               `json:"ndcg_10"`
	Precision  []digestGatePrecision `json:"precision,omitempty"`
	PartAUC    rankfit.PartAUC       `json:"part_auc"`
	Holdout    *rankfit.FitResult    `json:"holdout,omitempty"`
	Reasons    []string              `json:"reasons,omitempty"`
	Warning    string                `json:"warning,omitempty"`
}

func (e *env) cmdEvalDigestGate(args []string) error {
	fs := e.newFlags("eval digest-gate")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	minJudged := fs.Int("min-judged", rankfit.MinJudged, "minimum usable would_apply labels required before the gate can pass")
	seed := fs.Uint64("seed", 1, "deterministic seed for bootstrap and holdout evaluation")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout: gate status, parity, invariants, relevance metrics, and rankfit AUC")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *minJudged < 1 {
		return usagef("eval digest-gate: --min-judged must be at least 1")
	}

	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	lab, bad, err := s.Labels()
	if err != nil {
		return fmt.Errorf("eval digest-gate: labels unreadable: %w", err)
	}
	if bad > 0 {
		return fmt.Errorf("eval digest-gate: %d malformed label lines; refusing to run gate on partial labels", bad)
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	me, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return fmt.Errorf("eval digest-gate: read marks: %w", err)
	}
	cfg, cfgErr := e.loadConfig()

	marked := marksOnly(me)
	at := now()
	dopts, digWarn := digestOptions(cfg, e.stateDir)
	dopts.TopOpen = max(dopts.TopOpen, 10)
	if dopts.Companies == nil {
		dopts.Companies = samecompany.NewCompanies(cfg.Watchlist)
	}

	in, err := newInsightFor(cfg, cfgErr, e.stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, me)
	if err != nil {
		return fmt.Errorf("eval digest-gate: build jobs insight: %w", err)
	}

	_, _, shown := digest.RenderShown(recs, marked, at, digest.Counts{}, dopts)

	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}

	out := digestGateReply{
		MinJudged: *minJudged,
		Invariants: digestGateInvariants{
			BucketOrderOK:       true,
			TopOpenOrderOK:      true,
			CompanyCapOK:        true,
			TopOpenCompanyCapOK: true,
		},
		Warning: digWarn,
	}

	// 1. Check digest parity against `vani jobs` and digest invariants.
	var rankedShown, unrankedShown, topOpenShown []digest.Shown
	seenUnranked := false
	for _, sh := range shown {
		r, ok := byKey[sh.Key]
		if ok && !sh.NotScored {
			out.Parity.Checked++
			jobsRes := in.rc.ScoreOf(r)
			sd := math.Abs(sh.Result.Score - jobsRes.Score)
			rd := math.Abs(sh.Result.Relevance - jobsRes.Relevance)
			if sd > out.Parity.MaxScoreDiff {
				out.Parity.MaxScoreDiff = sd
			}
			if rd > out.Parity.MaxRelDiff {
				out.Parity.MaxRelDiff = rd
			}
			if sd > 1e-6 || rd > 1e-6 {
				out.Parity.Mismatches++
				if len(out.Parity.SampleMismatch) < 5 {
					out.Parity.SampleMismatch = append(out.Parity.SampleMismatch,
						fmt.Sprintf("%s (digest=%.3f/%.3f jobs=%.3f/%.3f)", sh.Key, sh.Result.Score, sh.Result.Relevance, jobsRes.Score, jobsRes.Relevance))
				}
			}
		}
		switch sh.Section {
		case digest.SectionRanked, digest.SectionCoverageUnknown, digest.SectionUnsure:
			if seenUnranked {
				out.Invariants.BucketOrderOK = false
			}
			rankedShown = append(rankedShown, sh)
		case digest.SectionUnranked:
			seenUnranked = true
			unrankedShown = append(unrankedShown, sh)
		case digest.SectionTopOpen:
			topOpenShown = append(topOpenShown, sh)
		}
	}
	out.Invariants.RankedCount = len(rankedShown)
	out.Invariants.UnrankedCount = len(unrankedShown)
	out.Invariants.TopOpenCount = len(topOpenShown)

	// Company cap on ranked prefix.
	if len(rankedShown) > 0 {
		perCoTotal := map[string]int{}
		for _, sh := range rankedShown {
			if r, ok := byKey[sh.Key]; ok {
				perCoTotal[dopts.Companies.ID(r.Key, r.Posting.Company)]++
			}
		}
		nonDeferred := 0
		for _, c := range perCoTotal {
			nonDeferred += min(c, jobinsight.DiversityPerCompany)
		}
		prefixCap := min(nonDeferred, jobinsight.DiversityWindow)
		counts := map[string]int{}
		for _, sh := range rankedShown[:prefixCap] {
			if r, ok := byKey[sh.Key]; ok {
				id := dopts.Companies.ID(r.Key, r.Posting.Company)
				if id != "" {
					counts[id]++
					if counts[id] > jobinsight.DiversityPerCompany {
						out.Invariants.CompanyCapOK = false
					}
				}
			}
		}
	}

	// Top open ordering and company cap.
	topCounts := map[string]int{}
	for i, sh := range topOpenShown {
		if i > 0 && topOpenShown[i-1].Result.Relevance+1e-6 < sh.Result.Relevance {
			out.Invariants.TopOpenOrderOK = false
		}
		if r, ok := byKey[sh.Key]; ok && i < jobinsight.DiversityWindow {
			id := dopts.Companies.ID(r.Key, r.Posting.Company)
			if id != "" {
				topCounts[id]++
				if topCounts[id] > jobinsight.DiversityPerCompany {
					out.Invariants.TopOpenCompanyCapOK = false
				}
			}
		}
	}

	// 2. Evaluate full-text relevance metrics and rankfit PartAUC on judged postings.
	w := jobinsight.DefaultWeights()
	if dopts.Weights != nil {
		w = *dopts.Weights
	}
	verdictByKey := make(map[posting.Key]string, len(lab))
	var items []rankfit.Item
	for k, entry := range lab {
		v, ok := entry.Labels[eval.WouldApply]
		if !ok || v == eval.Skip {
			continue
		}
		r, found := byKey[k]
		if !found {
			out.Missing++
			continue
		}
		verdictByKey[k] = v
		var grade int
		switch v {
		case "yes":
			out.Yes++
			grade = rankfit.GradeYes
		case "maybe":
			out.Maybe++
			grade = rankfit.GradeMaybe
		case "no":
			out.No++
			grade = rankfit.GradeNo
		default:
			continue
		}
		res := in.rc.ScoreOf(r)
		it, err := rankfit.ItemFrom(string(k), res, rankfit.Target{
			Grade:   grade,
			Judged:  true,
			Signal:  rankfit.SignalJudged,
			Source:  entry.Source,
			PSelect: entry.PSelect,
		})
		if err != nil {
			return fmt.Errorf("eval digest-gate: %w", err)
		}
		items = append(items, it)
	}
	out.Judged = out.Yes + out.Maybe + out.No

	// Compute NDCG@10 and Precision@K over judged rows that appeared in the digest.
	ordered := append(append([]digest.Shown(nil), rankedShown...), unrankedShown...)
	var digestGrades []float64
	for _, sh := range ordered {
		if v, ok := verdictByKey[sh.Key]; ok {
			switch v {
			case "yes":
				digestGrades = append(digestGrades, 2)
			case "maybe":
				digestGrades = append(digestGrades, 1)
			default:
				digestGrades = append(digestGrades, 0)
			}
		}
	}
	out.NDCG10 = gateNDCGAtK(digestGrades, 10)
	for _, k := range []int{5, 10} {
		n := min(k, len(digestGrades))
		if n == 0 {
			continue
		}
		wanted := 0
		for i := 0; i < n; i++ {
			if digestGrades[i] >= 1 {
				wanted++
			}
		}
		lo, hi, _ := eval.Wilson(wanted, n)
		out.Precision = append(out.Precision, digestGatePrecision{K: k, Wanted: wanted, N: n, Lo: lo, Hi: hi})
	}

	out.PartAUC = rankfit.BuildPartAUC(items, w, "local_digest_gate", nil, rankfit.DefaultPartAUCResamples, *seed)

	// 3. Determine verdict (fail closed below statistical floors or on regression).
	var regReasons []string
	if out.Parity.Mismatches > 0 {
		regReasons = append(regReasons, fmt.Sprintf("digest vs jobs parity mismatch on %d/%d rows (max score diff %.4f)",
			out.Parity.Mismatches, out.Parity.Checked, out.Parity.MaxScoreDiff))
	}
	if !out.Invariants.BucketOrderOK {
		regReasons = append(regReasons, "digest bucket ordering violated (ranked appeared after not_ranked)")
	}
	if !out.Invariants.TopOpenOrderOK {
		regReasons = append(regReasons, "top_open ordering violated (not sorted by Relevance descending)")
	}
	if !out.Invariants.CompanyCapOK {
		regReasons = append(regReasons, "digest ranked section exceeded canonical company cap")
	}
	if !out.Invariants.TopOpenCompanyCapOK {
		regReasons = append(regReasons, "digest top_open section exceeded canonical company cap")
	}

	var gateErr error
	switch {
	case len(regReasons) > 0:
		out.Status = digestGateFail
		out.Reasons = regReasons
		gateErr = fmt.Errorf("digest gate failed: %s", regReasons[0])
	case out.Judged < *minJudged:
		out.Status = digestGateInsufficient
		reason := fmt.Sprintf("insufficient judged labels: have %d, need at least %d", out.Judged, *minJudged)
		out.Reasons = []string{reason}
		gateErr = errors.New("digest gate insufficient: " + reason)
	case out.PartAUC.Status != rankfit.PartAUCOK:
		out.Status = digestGateInsufficient
		reason := fmt.Sprintf("insufficient class counts for PartAUC (status=%s, pos=%d, neg=%d, need >=%d each)",
			out.PartAUC.Status, out.PartAUC.Pos, out.PartAUC.Neg, rankfit.MinPartAUCClass)
		out.Reasons = []string{reason}
		gateErr = errors.New("digest gate insufficient: " + reason)
	default:
		// Check match x gate AUC regression.
		for _, row := range out.PartAUC.Rows {
			if row.Part == rankfit.PartMatchGate && (!row.OK || row.Hi < 0.50 || row.AUC < 0.50) {
				regReasons = append(regReasons, fmt.Sprintf("match x gate AUC regressed: %.3f (95%% CI %.3f-%.3f)", row.AUC, row.Lo, row.Hi))
			}
		}
		if len(regReasons) > 0 {
			out.Status = digestGateFail
			out.Reasons = regReasons
			gateErr = fmt.Errorf("digest gate failed: %s", regReasons[0])
		} else {
			out.Status = digestGatePass
		}
	}

	printText := func() {
		fmt.Fprintf(e.stdout, "digest gate: %s\n", out.Status)
		fmt.Fprintf(e.stdout, "judged labels: %d (yes=%d maybe=%d no=%d, min=%d, missing=%d)\n",
			out.Judged, out.Yes, out.Maybe, out.No, out.MinJudged, out.Missing)
		fmt.Fprintf(e.stdout, "parity (digest vs vani jobs): checked=%d mismatches=%d max_score_diff=%.6f max_rel_diff=%.6f\n",
			out.Parity.Checked, out.Parity.Mismatches, out.Parity.MaxScoreDiff, out.Parity.MaxRelDiff)
		fmt.Fprintf(e.stdout, "invariants: ranked=%d unranked=%d top_open=%d bucket_ok=%v top_open_ok=%v company_cap_ok=%v\n",
			out.Invariants.RankedCount, out.Invariants.UnrankedCount, out.Invariants.TopOpenCount,
			out.Invariants.BucketOrderOK, out.Invariants.TopOpenOrderOK, out.Invariants.CompanyCapOK && out.Invariants.TopOpenCompanyCapOK)
		fmt.Fprintf(e.stdout, "digest relevance: ndcg@10=%.3f part_auc_status=%s\n", out.NDCG10, out.PartAUC.Status)
		for _, r := range out.Reasons {
			fmt.Fprintf(e.stdout, "reason: %s\n", r)
		}
	}

	if !*asJSON {
		printText()
		return gateErr
	}
	return e.reply(*asJSON, &out, gateErr, printText)
}

func gateNDCGAtK(grades []float64, k int) float64 {
	if len(grades) == 0 || k <= 0 {
		return 0
	}
	n := min(len(grades), k)
	dcg := 0.0
	for i := 0; i < n; i++ {
		dcg += (math.Pow(2, grades[i]) - 1) / math.Log2(float64(i+2))
	}
	ideal := append([]float64(nil), grades...)
	for i := 0; i < len(ideal); i++ {
		for j := i + 1; j < len(ideal); j++ {
			if ideal[j] > ideal[i] {
				ideal[i], ideal[j] = ideal[j], ideal[i]
			}
		}
	}
	idcg := 0.0
	for i := 0; i < n; i++ {
		idcg += (math.Pow(2, ideal[i]) - 1) / math.Log2(float64(i+2))
	}
	if idcg == 0 {
		return 0
	}
	return dcg / idcg
}
