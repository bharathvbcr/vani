package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
)

func testPipelineLexicalScorer(t *testing.T, target string) *semantic.LexicalScorer {
	t.Helper()
	b := kbsync.Bank{
		Entries: map[string]kbsync.Entry{
			"e1": {
				Title:   "ML Systems Engineer",
				Stack:   `["Go", "Python", "PyTorch", "Kubernetes", "CUDA", "gRPC", "PostgreSQL"]`,
				Bullets: []string{"b1", "b2"},
			},
		},
		Bullets: map[string]kbsync.Bullet{
			"b1": {Text: "Built distributed LLM inference serving pipelines in Go and Python on Kubernetes."},
			"b2": {Text: "Designed low-latency gRPC microservices backed by PostgreSQL and CUDA kernels."},
		},
	}
	p, err := semantic.ProfileFromBank(b, target)
	if err != nil {
		t.Fatalf("ProfileFromBank: %v", err)
	}
	sc, err := semantic.NewLexicalScorer(p)
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}
	return sc
}

const (
	lexOffDomainTitle = "Pastry Chef"
	lexOffDomainDesc  = "Prepare breads, croissants and plated desserts for daily bakery service.\nDecorate custom wedding cakes and manage bakery ovens.\nOrder flour, butter and chocolate and keep the kitchen sanitary."
	lexOnDomainTitle  = "Software Engineer, ML Systems"
	lexOnDomainDesc   = "Build distributed LLM inference serving pipelines in Go and Python on Kubernetes.\nOptimize CUDA kernels and PyTorch model serving latency.\nDesign low-latency gRPC microservices backed by PostgreSQL."
)

func TestLexicalScreenSkipsOffDomainAndKeepsOnDomain(t *testing.T) {
	sc := testPipelineLexicalScorer(t, "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	l := openLedger(t)
	off := ghPost(t, "off1", lexOffDomainDesc)
	off.Title = lexOffDomainTitle
	on := ghPost(t, "on1", lexOnDomainDesc)
	on.Title = lexOnDomainTitle
	reconcileFunnel(t, l, off, on)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	ex := &countExplainer{}
	fo := &FailOpen{}
	gate := &LexicalGate{Scorer: sc, MinScore: 0.15, HoldoutPct: 0}
	r := newRunner(l, tr, Funnel{FailOpen: fo, Lexical: gate})
	r.Explainer = ex

	if err := r.Advance(ctx, off.Key); err != nil {
		t.Fatalf("Advance off-domain: %v", err)
	}
	if tr.calls != 0 || ex.calls != 0 {
		t.Fatalf("off-domain posting called triager=%d explainer=%d, want 0/0", tr.calls, ex.calls)
	}
	gotOff := rec(t, l, off.Key)
	if gotOff.Status != posting.Explained {
		t.Fatalf("off-domain status = %s, want %s", gotOff.Status, posting.Explained)
	}
	if gotOff.Annotations[AnnTriageSkipped] != CauseLexicalScreened {
		t.Fatalf("off-domain triage.skipped = %q, want %q", gotOff.Annotations[AnnTriageSkipped], CauseLexicalScreened)
	}
	if gotOff.Annotations[AnnLexicalScreen] != "screened" || gotOff.Annotations[AnnLexicalScore] == "" {
		t.Fatalf("off-domain lexical annotations missing: %v", gotOff.Annotations)
	}
	if gotOff.Annotations[AnnNotesSkipped] != CauseLexicalScreened {
		t.Fatalf("off-domain notes.skipped = %q, want %q", gotOff.Annotations[AnnNotesSkipped], CauseLexicalScreened)
	}

	if err := r.Advance(ctx, on.Key); err != nil {
		t.Fatalf("Advance on-domain: %v", err)
	}
	if tr.calls != 1 || ex.calls != 1 {
		t.Fatalf("on-domain posting called triager=%d explainer=%d, want 1/1", tr.calls, ex.calls)
	}
	gotOn := rec(t, l, on.Key)
	if gotOn.Annotations[AnnTriageSkipped] != "" {
		t.Fatalf("on-domain posting unexpectedly skipped: %v", gotOn.Annotations)
	}
	if fo.Counts().Total() != 0 {
		t.Fatalf("unexpected fail-open counts: %+v", fo.Counts())
	}
}

func TestLexicalScreenBypassesProtectedAndIncluded(t *testing.T) {
	sc := testPipelineLexicalScorer(t, "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	l := openLedger(t)
	prot := ghPost(t, "prot1", lexOffDomainDesc)
	prot.Title = lexOffDomainTitle
	incl := ghPost(t, "incl1", lexOffDomainDesc)
	incl.Title = "Special Pastry Chef"
	reconcileFunnel(t, l, prot, incl)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	gate := &LexicalGate{
		Scorer:     sc,
		MinScore:   0.50,
		HoldoutPct: 0,
		IncludeMatch: func(p posting.Posting) bool {
			return strings.Contains(p.Title, "Special")
		},
	}
	r := newRunner(l, tr, Funnel{Lexical: gate})
	r.Protect = func(k posting.Key) bool { return k == prot.Key }

	if err := r.Advance(ctx, prot.Key); err != nil {
		t.Fatalf("Advance protected: %v", err)
	}
	if err := r.Advance(ctx, incl.Key); err != nil {
		t.Fatalf("Advance included: %v", err)
	}
	if tr.calls != 2 {
		t.Fatalf("triager called %d times, want 2 (both protected and included must bypass)", tr.calls)
	}
	for _, k := range []posting.Key{prot.Key, incl.Key} {
		if got := rec(t, l, k); got.Annotations[AnnTriageSkipped] != "" {
			t.Errorf("%s was skipped despite bypass: %v", k, got.Annotations)
		}
	}
}

func TestLexicalScreenHoldoutSampling(t *testing.T) {
	sc := testPipelineLexicalScorer(t, "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	gate := &LexicalGate{Scorer: sc, MinScore: 0.50, HoldoutPct: 20.0}

	// Deterministic across repeated calls and approximates configured percentage.
	held := 0
	const total = 500
	var holdoutKey posting.Key
	for i := 0; i < total; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:hold%04d", i))
		h1 := gate.Holdout(k)
		h2 := gate.Holdout(k)
		if h1 != h2 {
			t.Fatalf("Holdout(%s) is non-deterministic", k)
		}
		if h1 {
			held++
			if holdoutKey == "" {
				holdoutKey = k
			}
		}
	}
	if held < 60 || held > 140 {
		t.Fatalf("holdout count %d of %d outside expected ~20%% band [60, 140]", held, total)
	}

	// End-to-end: a below-floor posting in the holdout set reaches Triager.Triage
	// and records AnnLexicalHoldout = "true".
	l := openLedger(t)
	p := ghPost(t, strings.TrimPrefix(string(holdoutKey), "gh:acme:"), lexOffDomainDesc)
	p.Key = holdoutKey
	p.Title = lexOffDomainTitle
	reconcileFunnel(t, l, p)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	r := newRunner(l, tr, Funnel{Lexical: gate})
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("Advance holdout: %v", err)
	}
	if tr.calls != 1 {
		t.Fatalf("holdout posting triager calls = %d, want 1", tr.calls)
	}
	got := rec(t, l, p.Key)
	if got.Annotations[AnnLexicalHoldout] != "true" || got.Annotations[AnnLexicalScreen] != "holdout" || got.Annotations[AnnLexicalScore] == "" {
		t.Fatalf("holdout annotations wrong: %v", got.Annotations)
	}
	if got.Annotations[AnnTriageSkipped] != "" {
		t.Fatalf("holdout posting must not set triage.skipped: %v", got.Annotations)
	}
}

func TestLexicalScreenFailOpenCounts(t *testing.T) {
	scValid := testPipelineLexicalScorer(t, "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	scGeneric := testPipelineLexicalScorer(t, "") // Profile.GenericTarget == true

	cases := []struct {
		name  string
		gate  *LexicalGate
		title string
		desc  string
	}{
		{
			name:  "too few lexical tokens",
			gate:  &LexicalGate{Scorer: scValid, MinScore: 0.15},
			title: "   ",
			desc:  "a an the of in on at to for and or but with from by as is are was were be been being",
		},
		{
			name:  "empty profile",
			gate:  &LexicalGate{ProfileEmpty: true, MinScore: 0.15},
			title: lexOffDomainTitle,
			desc:  lexOffDomainDesc,
		},
		{
			name:  "generic target",
			gate:  &LexicalGate{Scorer: scGeneric, MinScore: 0.15},
			title: lexOffDomainTitle,
			desc:  lexOffDomainDesc,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := ghPost(t, "fo1", tc.desc)
			p.Title = tc.title
			reconcileFunnel(t, l, p)

			tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
			fo := &FailOpen{}
			r := newRunner(l, tr, Funnel{FailOpen: fo, MinDescriptionRunes: 5, Lexical: tc.gate})
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatalf("Advance: %v", err)
			}
			if tr.calls != 1 {
				t.Fatalf("fail-open posting triager calls = %d, want 1", tr.calls)
			}
			if c := fo.Counts(); c.LexicalUnscoreable != 1 || c.Total() != 1 {
				t.Fatalf("FailOpenCounts = %+v, want LexicalUnscoreable=1", c)
			}
		})
	}
}
