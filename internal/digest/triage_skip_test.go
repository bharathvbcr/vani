package digest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/decide"
)

type panicTriager struct{ calls int }

func (p *panicTriager) Triage(context.Context, posting.Posting) (decide.Answer, error) {
	p.calls++
	return decide.Answer{}, nil
}

type noopScorer struct{}

func (noopScorer) Gap(context.Context, string, string) (resume.Gap, error) {
	return resume.Gap{NoMustHaves: true}, nil
}

func (noopScorer) Score(context.Context, string, string) (resume.Score, error) {
	return resume.Score{}, nil
}

type countExplainer struct{ calls int }

func (e *countExplainer) Explain(context.Context, ledger.Record) (string, error) {
	e.calls++
	return "note", nil
}

func TestTriageSkipEndToEndPipelineToDigestAndMarkDigested(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	p := posting.Posting{
		Key:         "gh:acme:thin-1",
		Company:     "Acme",
		Title:       "Platform Engineer",
		Location:    "Remote",
		URL:         "https://example.com/jobs/thin-1",
		Description: "",
	}
	if _, err := pipeline.Reconcile(ctx, l, sources.Board{ATS: "gh", Token: "acme"}, []posting.Posting{p}, day); err != nil {
		t.Fatal(err)
	}

	tr := &panicTriager{}
	ex := &countExplainer{}
	r := &pipeline.Runner{
		Ledger:    l,
		Triager:   tr,
		Scorer:    noopScorer{},
		Explainer: ex,
		Now:       func() time.Time { return day.Add(time.Minute) },
		Funnel: pipeline.Funnel{
			MinDescriptionRunes: 20,
			FailOpen:            &pipeline.FailOpen{},
			Notes: &pipeline.NotesGate{
				MinRelevance: 40,
				Relevance:    func(ledger.Record) (float64, bool) { return 0, false },
			},
		},
	}

	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if tr.calls != 0 || ex.calls != 0 {
		t.Fatalf("paid calls triager=%d explainer=%d, want 0/0", tr.calls, ex.calls)
	}

	got, ok := l.Get(p.Key)
	if !ok {
		t.Fatal("record missing after Advance")
	}
	if got.Status != posting.Explained {
		t.Fatalf("status = %s, want %s", got.Status, posting.Explained)
	}

	md, keys, shown := RenderShown([]ledger.Record{got}, nil, day.Add(2*time.Minute), Counts{New: 1}, Options{})
	if len(keys) != 1 || keys[0] != p.Key {
		t.Fatalf("RenderShown keys = %v, want [%s]", keys, p.Key)
	}
	if len(shown) != 1 || shown[0].Section != SectionUnranked {
		t.Fatalf("RenderShown shown = %+v, want section %q", shown, SectionUnranked)
	}
	if !strings.Contains(md, "triage skipped: description empty or too short") {
		t.Fatalf("digest missing skip explanation:\n%s", md)
	}
	if strings.Contains(md, "no triage reading recorded") {
		t.Fatalf("digest still says no triage reading recorded:\n%s", md)
	}
	if strings.Contains(md, "- Why unsure:") {
		t.Fatalf("skipped record should not render as Why unsure:\n%s", md)
	}

	if err := r.MarkDigested(ctx, keys); err != nil {
		t.Fatalf("MarkDigested: %v", err)
	}
	final, _ := l.Get(p.Key)
	if final.Status != posting.Digested {
		t.Fatalf("status after MarkDigested = %s, want %s", final.Status, posting.Digested)
	}
}

func TestWhyUnsureFiltersAnsweredSlotsAndFormatsSkipped(t *testing.T) {
	if got := WhyUnsure(map[string]string{
		pipeline.AnnTriageSkipped: pipeline.CauseEmptyDescription,
	}); got != "triage skipped: description empty or too short" {
		t.Fatalf("WhyUnsure(empty_description) = %q", got)
	}

	got := WhyUnsure(map[string]string{
		"triage.role_fit.reading":    "answered",
		"triage.seniority.reading":   "answered",
		"triage.sponsorship.reading": "abstained",
		"triage.work_mode.reading":   "failed",
	})
	want := "sponsorship read as abstained; work\\_mode read as failed"
	if got != want {
		t.Fatalf("WhyUnsure(partial) = %q, want %q", got, want)
	}

	if got := WhyUnsure(map[string]string{
		"triage.role_fit.reading": "answered",
	}); got != "no triage reading recorded" {
		t.Fatalf("WhyUnsure(all answered) = %q, want %q", got, "no triage reading recorded")
	}
}
