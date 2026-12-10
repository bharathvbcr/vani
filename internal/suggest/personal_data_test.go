package suggest

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/decide"
)

type stubOwnerWords []string

func (w stubOwnerWords) FoundOwner(s string) []string {
	low := strings.ToLower(s)
	var hits []string
	for _, term := range w {
		if strings.Contains(low, strings.ToLower(term)) {
			hits = append(hits, term)
		}
	}
	return hits
}

type recDrafter struct{ calls []draft.Request }

func (d *recDrafter) Draft(_ context.Context, r draft.Request) (draft.Result, error) {
	d.calls = append(d.calls, r)
	return draft.Result{Draft: "draft", Model: "m"}, nil
}

type recAnswerer struct{ calls []draft.AnswerRequest }

func (a *recAnswerer) Answer(_ context.Context, r draft.AnswerRequest) (draft.AnswerResult, error) {
	a.calls = append(a.calls, r)
	return draft.AnswerResult{Answers: make([]draft.Answer, len(r.Questions)), Model: "m"}, nil
}

func TestSuggestRefusesPersonalLabelsOptionsAndPostingsWithZeroEgress(t *testing.T) {
	d := &fakeDecider{byLabel: map[string]decide.SlotReading{
		"Preferred channel?": answered(fieldtriage.Fact),
		"Why Modal?":         answered(fieldtriage.Essay),
	}}
	dr := &recDrafter{}
	ans := &recAnswerer{}

	req := Request{
		Job: draft.Job{Company: "Modal", Title: "Engineer", Description: strings.Repeat("Build distributed systems. ", 5)},
		Fields: []fieldtriage.Field{
			{ID: "f_email", Label: "Your email address", Kind: fieldtriage.KindText},
			{ID: "f_owner", Label: "Notes for Ada Lovelace", Kind: fieldtriage.KindLong},
			{ID: "f_opt", Label: "Preferred channel?", Kind: fieldtriage.KindChoice, Options: []string{"Portal", "applicant@example.test"}},
		},
	}
	out, err := Engine{D: d, Drafter: dr, Answerer: ans, Words: stubOwnerWords{"Ada Lovelace"}}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range out {
		if s.Status != Manual || s.Code != draft.CodePersonalData {
			t.Errorf("field %s = {Status:%q Code:%q}, want Manual/personal_data", s.ID, s.Status, s.Code)
		}
	}
	for _, asked := range d.asked {
		if strings.Contains(asked, "email") || strings.Contains(asked, "Ada Lovelace") {
			t.Errorf("personal label reached decision model: %q", asked)
		}
	}
	if len(dr.calls) != 0 {
		t.Errorf("drafter called %d times, want 0", len(dr.calls))
	}
	if len(ans.calls) != 0 {
		t.Errorf("answerer called %d times, want 0", len(ans.calls))
	}
}

func TestSuggestRefusesPostingWithContactShapeWithoutCallingDrafterOrAnswerer(t *testing.T) {
	d := &fakeDecider{byLabel: map[string]decide.SlotReading{
		"Why Modal?":      answered(fieldtriage.Essay),
		"Years of Go?":    answered(fieldtriage.Fact),
		"Remote capable?": answered(fieldtriage.Fact),
	}}
	dr := &recDrafter{}
	ans := &recAnswerer{}

	req := Request{
		Job: draft.Job{Company: "Modal", Title: "Engineer", Description: strings.Repeat("Build distributed systems. ", 5) + " Contact hr@modal.example for questions."},
		Fields: []fieldtriage.Field{
			{ID: "e1", Label: "Why Modal?", Kind: fieldtriage.KindLong},
			{ID: "f1", Label: "Years of Go?", Kind: fieldtriage.KindText},
			{ID: "c1", Label: "Remote capable?", Kind: fieldtriage.KindChoice, Options: []string{"Yes", "No"}},
		},
	}
	out, err := Engine{D: d, Drafter: dr, Answerer: ans}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range out {
		if s.Status != Manual || s.Code != draft.CodePersonalData {
			t.Errorf("field %s = {Status:%q Code:%q}, want Manual/personal_data", s.ID, s.Status, s.Code)
		}
	}
	if len(dr.calls) != 0 {
		t.Errorf("drafter called %d times on PII posting, want 0", len(dr.calls))
	}
	if len(ans.calls) != 0 {
		t.Errorf("answerer called %d times on PII posting, want 0", len(ans.calls))
	}
}
