package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func seedPrefilter(t *testing.T, stateDir string) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	read := func(fit, backend string) map[string]string {
		pre := ledger.AnnTriagePrefix + "role_fit"
		return map[string]string{pre: fit, pre + ledger.AnnTriageSuffixReading: "answered", pre + ledger.AnnTriageSuffixBackend: backend}
	}
	for i, c := range []struct {
		title string
		st    posting.Status
		ann   map[string]string
	}{
		{"Staff Software Engineer", posting.Live, nil},
		{"Software Engineer, Inference", posting.Live, nil},
		{"Engineering Manager", posting.Live, nil},
		{"Member of Technical Staff - Inference Runtime", posting.Live, nil},
		{"Staff\x1b[31m Engineer", posting.Live, nil},
		{"", posting.Live, nil},
		{"Technical Recruiter", posting.Explained, read("mismatch_domain", "d1-ultra")},
		{"Principal Engineer, Inference", posting.Explained, read("strong_fit", "d1-ultra")},
		{"Director of Sales", posting.Dropped, read("mismatch_domain", "title")}, // the title's own reading is no evidence
		{"Account Executive", posting.Explained, map[string]string{"triage.role_fit.reading": "abstained"}},
	} {
		p := posting.Posting{Key: posting.Key("gh:acme:" + string(rune('a'+i))), ATS: "gh", Company: "Acme", Title: c.title, Description: "jd"}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: p.Key, Status: c.st, Posting: &p, Annotations: c.ann}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrefilterDryRun(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	out, _ := mustCode(t, 0, "prefilter")
	if !strings.Contains(out, "prefilter is off") {
		t.Fatalf("no read entries: %q", out)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DropRules = []config.DropRule{{Slot: "seniority", Values: []string{"staff_plus", "manager"}, MinOpenRouterProb: 0.9},
		{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9}}
	cfg.TitleSignals.Read = []config.TitleRead{
		{Slot: "seniority", Value: "staff_plus", Match: []string{"Staff", "Principal"}, Unless: []string{"Member of Technical Staff"}},
		{Slot: "seniority", Value: "manager", Match: []string{"Manager", "Director"}},
		{Slot: "role_fit", Value: "mismatch_domain", Match: []string{"Recruiter", "Sales", "Account Executive"}, Unless: []string{"Engineer"}},
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	seedPrefilter(t, stateDir)
	events := filepath.Join(stateDir, "ledger", "events.jsonl")
	before, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}

	out, _ = mustCode(t, 0, "prefilter", "--list")
	for _, want := range []string{
		"3 of 6 live posting(s) would be dropped before triage (10 in the ledger)",
		`2  slot "seniority" = "staff_plus": title matched "Staff"`,
		`1  slot "seniority" = "manager": title matched "Manager"`,
		"read role_fit on 2 posting(s) it would drop (any status): mismatch_domain 1, strong_fit 1",
		"read strong_fit or partial_fit (false drops): 1",
		"gh:acme:h  Principal Engineer, Inference [strong_fit, explained]",
		"gh:acme:a\tStaff Software Engineer\t",
		"gh:acme:e\tStaff [31m Engineer\t", // the escape is shown as text, not sent to the terminal
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "Technical Staff") || strings.Contains(out, "gh:acme:b\t") {
		t.Errorf("unexpected output:\n%s", out)
	}
	after, err := os.ReadFile(events)
	if err != nil || string(after) != string(before) {
		t.Fatalf("prefilter wrote the ledger (%v)", err)
	}

	// Without --list only the summary is printed.
	out, _ = mustCode(t, 0, "prefilter")
	if strings.Contains(out, "gh:acme:a\t") {
		t.Errorf("listed without --list:\n%s", out)
	}
	if code, _, _ := do(t, "prefilter", "extra"); code != 2 {
		t.Errorf("a stray argument exited %d, want 2", code)
	}
}

// A title drop comes back through `retriage --title-drops` only once the
// configured rules no longer drop it.
func TestRetriageTitleDropsCommand(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DropRules = []config.DropRule{{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9}}
	cfg.TitleSignals.Read = []config.TitleRead{{Slot: "seniority", Value: "staff_plus", Match: []string{"Staff"}}}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	// The posting's board is watched, as a real title drop's is: one on a
	// board no longer watched is left dropped (stale).
	watchGreenhouse(t, cfgPath, "acme")
	if cfg, err = config.Load(cfgPath); err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	p := posting.Posting{Key: "gh:acme:1", ATS: "gh", Company: "Acme", Title: "Staff Engineer", Description: "jd"}
	ann := map[string]string{"triage.backend": "title", "triage.seniority": "staff_plus", "triage.seniority.reading": "answered"}
	if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: p.Key, Status: posting.Dropped, Posting: &p, Annotations: ann}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	out, _ := mustCode(t, 0, "retriage", "--title-drops", "--dry-run")
	if !strings.Contains(out, "0 posting(s) would be let back") {
		t.Fatalf("rules still drop it: %q", out)
	}
	// The unread retriage leaves it alone.
	if out, _ = mustCode(t, 0, "retriage"); !strings.Contains(out, "0 posting(s) returned to live") {
		t.Fatalf("unread retriage: %q", out)
	}
	cfg.TitleSignals.Read = nil
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if out, _ = mustCode(t, 0, "retriage", "--title-drops", "--dry-run"); !strings.Contains(out, "1 posting(s) would be let back") {
		t.Fatalf("dry run: %q", out)
	}
	// Its board is watched, so it waits, still dropped, for the board's next
	// listing to show it (a pending reopen; the listing applies it).
	if out, _ = mustCode(t, 0, "retriage", "--title-drops"); !strings.Contains(out, "1 posting(s) let back") ||
		!strings.Contains(out, "waiting for their board to list them again: 1") {
		t.Fatalf("run: %q", out)
	}
	snap, err := ledger.ReadSnapshot(filepath.Join(stateDir, "ledger"))
	if err != nil || len(snap.Records) != 1 || snap.Records[0].Status != posting.Dropped {
		t.Fatalf("after: %+v (%v)", snap.Records, err)
	}
	pending, err := pipeline.LoadPendingReopens(filepath.Join(stateDir, pipeline.PendingReopenFile), jobsT0)
	if err != nil || pending.Items[p.Key].Class != "title" {
		t.Fatalf("pending: %+v (%v)", pending, err)
	}
}

func TestPrefilterSaysWhenNothingWasReadByAModel(t *testing.T) {
	rep := prefilterReport{ByReason: map[string]int{}, RoleFit: map[string]int{}}
	var b strings.Builder
	writePrefilter(&b, rep, 0, false)
	if !strings.Contains(b.String(), "precision is unmeasured, not perfect") {
		t.Fatalf("%q", b.String())
	}
}

func TestDropPolicyWiresTitleReadsOnlyWhenConfigured(t *testing.T) {
	if p := dropPolicy(config.Config{}, "d1-ultra"); p.ReadTitle != nil || p.OpenRouter != "d1-ultra" {
		t.Fatalf("%+v", p)
	}
	cfg := config.Config{
		DropRules:    []config.DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
		TitleSignals: config.TitleSignals{Read: []config.TitleRead{{Slot: "seniority", Value: "manager", Match: []string{"Manager"}}}},
	}
	p := dropPolicy(cfg, "d1-ultra")
	if _, reason, dropped := p.EvaluateTitle("Engineering Manager", ""); !dropped || !strings.Contains(reason, `title matched "Manager"`) {
		t.Fatalf("dropped %v %q", dropped, reason)
	}
	if len(p.Rules) != 1 || p.Rules[0].MinOpenRouterProb != 0.9 {
		t.Fatalf("rules %+v", p.Rules)
	}
}

func TestPrefilterOfReportsDomainFitAndKBMatchFalseDrops(t *testing.T) {
	cfg := config.Config{
		DropRules: []config.DropRule{
			{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9},
		},
		TitleSignals: config.TitleSignals{
			Read: []config.TitleRead{
				{Slot: "seniority", Value: "staff_plus", Match: []string{"Staff"}},
			},
		},
	}
	p := dropPolicy(cfg, "d1-ultra")

	mkRec := func(key, title string, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:         posting.Key(key),
			Status:      posting.Explained,
			Posting:     posting.Posting{Key: posting.Key(key), ATS: "gh", Company: "Acme", Title: title, Description: "jd"},
			Annotations: ann,
		}
	}

	recs := []ledger.Record{
		// 1. Positive role_fit only -> false drop.
		mkRec("gh:acme:rf", "Staff Engineer RF", map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "d1-ultra",
		}),
		// 2. Negative role_fit, positive domain_fit -> false drop.
		mkRec("gh:acme:df", "Staff Engineer DF", map[string]string{
			"triage.role_fit":           "mismatch_seniority",
			"triage.role_fit.reading":   "answered",
			"triage.role_fit.backend":   "d1-ultra",
			"triage.domain_fit":         "partial_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.backend": "d1-ultra",
		}),
		// 3. Positive kb_match via lookup callback -> false drop.
		mkRec("gh:acme:kb-lookup", "Staff Engineer KB Lookup", nil),
		// 4. Positive kb_match via triage annotation -> false drop.
		mkRec("gh:acme:kb-ann", "Staff Engineer KB Ann", map[string]string{
			"triage.kb_match":         "partial",
			"triage.kb_match.reading": "answered",
			"triage.kb_match.backend": "llm",
		}),
		// 5. Positive on BOTH domain_fit and kb_match -> counted once in Read and Fits.
		mkRec("gh:acme:both", "Staff Engineer Both", map[string]string{
			"triage.domain_fit":         "strong_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.backend": "d1-ultra",
		}),
		// 6. Negative on domain_fit and kb_match -> counted in Read and tallies, NOT in Fits.
		mkRec("gh:acme:neg", "Staff Engineer Neg", map[string]string{
			"triage.domain_fit":         "mismatch_domain",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.backend": "d1-ultra",
		}),
		// 7. Title backend reading on domain_fit -> ignored (not counted in Read or Fits).
		mkRec("gh:acme:title", "Staff Engineer Title", map[string]string{
			"triage.domain_fit":         "strong_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.backend": pipeline.TitleBackend,
		}),
	}

	kbLookup := func(r ledger.Record) (jobinsight.Slot, bool) {
		switch r.Key {
		case "gh:acme:kb-lookup", "gh:acme:both":
			return jobinsight.Slot{Value: "core", Answered: true, P: 0.9, HasP: true}, true
		case "gh:acme:neg":
			return jobinsight.Slot{Value: "unrelated", Answered: true, P: 0.9, HasP: true}, true
		default:
			return jobinsight.Slot{}, false
		}
	}

	rep := prefilterOf(recs, p, nil, pipeline.ReopenScope{}, &jobinsight.RankContext{KBMatch: kbLookup})
	if rep.Read != 6 {
		t.Fatalf("Read = %d, want 6", rep.Read)
	}
	if len(rep.Fits) != 5 {
		t.Fatalf("len(Fits) = %d, want 5; fits=%+v", len(rep.Fits), rep.Fits)
	}
	gotKeys := make([]posting.Key, len(rep.Fits))
	byKey := map[posting.Key]prefilterRow{}
	for i, f := range rep.Fits {
		gotKeys[i] = f.Key
		byKey[f.Key] = f
	}
	wantKeys := []posting.Key{"gh:acme:rf", "gh:acme:df", "gh:acme:kb-lookup", "gh:acme:kb-ann", "gh:acme:both"}
	for i, wk := range wantKeys {
		if gotKeys[i] != wk {
			t.Fatalf("Fits keys = %v, want %v", gotKeys, wantKeys)
		}
	}
	if byKey["gh:acme:df"].DomainFit != "partial_fit" || byKey["gh:acme:df"].RoleFit != "mismatch_seniority" {
		t.Errorf("df row = %+v", byKey["gh:acme:df"])
	}
	if byKey["gh:acme:kb-lookup"].KBMatch != "core" {
		t.Errorf("kb-lookup row = %+v", byKey["gh:acme:kb-lookup"])
	}
	if byKey["gh:acme:kb-ann"].KBMatch != "partial" {
		t.Errorf("kb-ann row = %+v", byKey["gh:acme:kb-ann"])
	}
	if byKey["gh:acme:both"].DomainFit != "strong_fit" || byKey["gh:acme:both"].KBMatch != "core" {
		t.Errorf("both row = %+v", byKey["gh:acme:both"])
	}
	if rep.DomainFit["partial_fit"] != 1 || rep.DomainFit["strong_fit"] != 1 || rep.DomainFit["mismatch_domain"] != 1 {
		t.Errorf("DomainFit tallies = %+v", rep.DomainFit)
	}
	if rep.KBMatch["core"] != 2 || rep.KBMatch["partial"] != 1 || rep.KBMatch["unrelated"] != 1 {
		t.Errorf("KBMatch tallies = %+v", rep.KBMatch)
	}

	// Verify writePrefilter formats multi-signal false drops cleanly.
	var out strings.Builder
	writePrefilter(&out, rep, len(recs), false)
	for _, want := range []string{
		"gh:acme:rf  Staff Engineer RF [strong_fit, explained]",
		"gh:acme:df  Staff Engineer DF [role_fit:mismatch_seniority, domain_fit:partial_fit, explained]",
		"gh:acme:kb-lookup  Staff Engineer KB Lookup [kb_match:core, explained]",
		"gh:acme:both  Staff Engineer Both [domain_fit:strong_fit, kb_match:core, explained]",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("writePrefilter output lacks %q:\n%s", want, out.String())
		}
	}
}
