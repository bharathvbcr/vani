package pipeline

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type dedupEvalPair struct {
	name          string
	expectDup     bool
	atsA, atsB    posting.ATS
	coA, coB      string
	titleA        string
	titleB        string
	locA, locB    string
	remoteA       bool
	remoteB       bool
	descA, descB  string
}

// TestNearDupFixtureEval runs a deterministic labeled corpus of duplicate and
// non-duplicate posting pairs through AnnotateNearDuplicates and logs structured
// precision, recall, F1, and false-merge metrics for the offline-eval workflow.
func TestNearDupFixtureEval(t *testing.T) {
	baseJD := words("duty", 100)
	wrappedJD := words("preamble", 20) + baseJD + words("footer", 20)
	nearSameJD := shares(95, 100)
	boilerplateOnlyJD := words("boilerplate", 25) + words("roleA", 75)
	boilerplateOtherJD := words("boilerplate", 25) + words("roleB", 75)

	pairs := []dedupEvalPair{
		// True duplicates (expectDup: true)
		{
			name: "dup_bracketed_remote_tag", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Senior Engineer", titleB: "Senior Engineer (Remote)",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
		{
			name: "dup_trailing_work_mode", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Senior Engineer", titleB: "Senior Engineer - Hybrid",
			locA: "San Francisco, CA", locB: "San Francisco, CA",
			descA: baseJD, descB: baseJD,
		},
		{
			name: "dup_requisition_number", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Staff Software Engineer", titleB: "Staff Software Engineer R-20431",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
		{
			name: "dup_legal_suffix_variants", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "ACME Corp", coB: "Acme, Inc.",
			titleA: "Backend Engineer", titleB: "Backend Engineer",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
		{
			name: "dup_minor_jd_edit", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Platform Engineer", titleB: "Platform Engineer",
			locA: "New York, NY", locB: "New York, NY",
			descA: baseJD, descB: nearSameJD,
		},
		{
			name: "dup_cross_board_wrapped_jd", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Dice,
			coA: "Acme", coB: "Acme",
			titleA: "Systems Engineer", titleB: "Systems Engineer",
			locA: "Seattle, WA", locB: "Seattle, WA",
			descA: baseJD, descB: wrappedJD,
		},
		{
			name: "dup_cross_board_earlier_wrapped", expectDup: true,
			atsA: posting.Dice, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Distributed Systems Engineer", titleB: "Distributed Systems Engineer",
			locA: "Austin, TX", locB: "Austin, TX",
			descA: wrappedJD, descB: baseJD,
		},
		{
			name: "dup_case_and_whitespace_title", expectDup: true,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "acme",
			titleA: "Senior   Backend Engineer", titleB: "senior backend engineer",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},

		// True non-duplicates (expectDup: false)
		{
			name: "nondup_different_seniority", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Staff Software Engineer - IAM", titleB: "Senior Staff Software Engineer - IAM",
			locA: "San Francisco, CA", locB: "San Francisco, CA",
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_level_dropped", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Software Engineer - Database Engine Internals", titleB: "Senior Software Engineer - Database Engine Internals",
			locA: "New York, NY", locB: "New York, NY",
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_different_bracketed_team", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Solutions Architect (Healthtech)", titleB: "Solutions Architect (Fintech)",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_different_internship_term", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Research Intern, Inference (Winter 2027)", titleB: "Research Intern, Inference (Summer 2027)",
			locA: "San Francisco, CA", locB: "San Francisco, CA",
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_different_cities_siblings", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Software Engineer", titleB: "Software Engineer",
			locA: "New York, NY", locB: "San Francisco, CA",
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_different_companies", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Globex",
			titleA: "Senior Software Engineer", titleB: "Senior Software Engineer",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
		{
			name: "nondup_boilerplate_overlap_only", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Software Engineer", titleB: "Software Engineer",
			locA: "Remote", locB: "Remote", remoteA: true, remoteB: true,
			descA: boilerplateOnlyJD, descB: boilerplateOtherJD,
		},
		{
			name: "nondup_distinct_remote_countries", expectDup: false,
			atsA: posting.Greenhouse, atsB: posting.Greenhouse,
			coA: "Acme", coB: "Acme",
			titleA: "Applied AI Engineer", titleB: "Applied AI Engineer",
			locA: "Remote - US", locB: "Remote - Germany", remoteA: true, remoteB: true,
			descA: baseJD, descB: baseJD,
		},
	}

	makeKey := func(t *testing.T, ats posting.ATS, id string) posting.Key {
		t.Helper()
		var (
			k   posting.Key
			err error
		)
		if ats == posting.Dice {
			k, err = posting.DiceKey("dice", id)
		} else {
			k, err = posting.GreenhouseKey("acme", id)
		}
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	var tp, fp, tn, fn int
	for _, tc := range pairs {
		l := openLedger(t)
		kA := makeKey(t, tc.atsA, "a-"+tc.name)
		kB := makeKey(t, tc.atsB, "b-"+tc.name)
		pA := posting.Posting{
			Key: kA, ATS: tc.atsA, Company: tc.coA, Title: tc.titleA,
			Location: tc.locA, Remote: tc.remoteA, Description: tc.descA,
		}
		pB := posting.Posting{
			Key: kB, ATS: tc.atsB, Company: tc.coB, Title: tc.titleB,
			Location: tc.locB, Remote: tc.remoteB, Description: tc.descB,
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: kA, Status: posting.Live, Posting: &pA}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: kB, Status: posting.Live, Posting: &pB}); err != nil {
			t.Fatal(err)
		}
		rep := annotate(t, l, t0.Add(2*time.Hour), NearDupOptions{})
		gotDup := rep.Duplicates > 0
		switch {
		case tc.expectDup && gotDup:
			tp++
		case tc.expectDup && !gotDup:
			fn++
			t.Errorf("pair %s: expected duplicate, got non-duplicate (report=%+v)", tc.name, rep)
		case !tc.expectDup && gotDup:
			fp++
			t.Errorf("pair %s: expected non-duplicate, got false merge (report=%+v)", tc.name, rep)
		default:
			tn++
		}
	}

	precision := 0.0
	if tp+fp > 0 {
		precision = float64(tp) / float64(tp+fp)
	}
	recall := 0.0
	if tp+fn > 0 {
		recall = float64(tp) / float64(tp+fn)
	}
	f1 := 0.0
	if precision+recall > 0 {
		f1 = 2 * precision * recall / (precision + recall)
	}
	falseMergeRate := 0.0
	if fp+tn > 0 {
		falseMergeRate = float64(fp) / float64(fp+tn)
	}

	metrics := map[string]any{
		"pairs":            len(pairs),
		"tp":               tp,
		"fp":               fp,
		"tn":               tn,
		"fn":               fn,
		"precision":        precision,
		"recall":           recall,
		"f1":               f1,
		"false_merge_rate": falseMergeRate,
	}
	raw, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DEDUP_EVAL_METRICS %s", raw)
}
