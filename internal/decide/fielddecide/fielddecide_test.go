package fielddecide

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

// fake is a backend that records every question it is asked.
type fake struct {
	mu    sync.Mutex
	asked []decide.Question
	reply func(q decide.Question) (decide.Answer, error)
}

func (f *fake) Serves(string) bool { return true }

func (f *fake) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	f.mu.Lock()
	f.asked = append(f.asked, q)
	f.mu.Unlock()
	return f.reply(q)
}

func (f *fake) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

// pick answers with the option at index i (or Abstained for i < 0).
func pick(i int) func(decide.Question) (decide.Answer, error) {
	return func(q decide.Question) (decide.Answer, error) {
		r := decide.SlotReading{Reading: decide.Abstained, Detail: "noul"}
		if i >= 0 {
			r = decide.SlotReading{Reading: decide.Answered, Value: q.Slots[0].Options[i],
				Lappi: &decide.LappiCalib{Score: 0.9, ConformalSet: []string{q.Slots[0].Options[i]}}}
		}
		return decide.Answer{Backend: "lappi", Slots: map[string]decide.SlotReading{q.Slots[0].Name: r}}, nil
	}
}

func opts(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("option %d", i)
	}
	return out
}

func choiceField(label string, options []string) fieldtriage.Field {
	return fieldtriage.Field{ID: "f1", Label: label, Kind: fieldtriage.KindChoice, Options: options}
}

func TestSelectChoiceIsAnIndexIntoTheFieldsOwnOptions(t *testing.T) {
	b := &fake{reply: pick(2)}
	a := newAsker(true, b, t.TempDir())
	f := choiceField("Preferred work arrangement", []string{"Remote", "Hybrid", "On-site"})
	p := a.Select(context.Background(), f)
	if p.Reading != decide.Answered || p.Index != 2 || p.Options != 3 || p.Family != FamilySelect || p.FieldKind != fieldtriage.KindChoice {
		t.Fatalf("proposal = %+v", p)
	}
	if b.calls() != 1 {
		t.Fatalf("%d backend calls", b.calls())
	}
	q := b.asked[0]
	if q.Task != TaskSelect || len(q.Slots) != 1 || q.Slots[0].Name != SlotChoice {
		t.Fatalf("question = %+v", q)
	}
	if got := strings.Join(q.Slots[0].Options, "|"); got != "Remote|Hybrid|On-site" {
		t.Fatalf("options asked = %q, want the field's own options in page order", got)
	}
	if !strings.Contains(string(q.Context), "Preferred work arrangement") {
		t.Fatalf("context lacks the label: %q", q.Context)
	}
	if err := decide.ValidateQuestion(q); err != nil {
		t.Fatal(err)
	}
}

func TestSelectAbstainHasNoIndex(t *testing.T) {
	a := newAsker(true, &fake{reply: pick(-1)}, t.TempDir())
	p := a.Select(context.Background(), choiceField("Team?", opts(4)))
	if p.Reading != decide.Abstained || p.Index != -1 {
		t.Fatalf("proposal = %+v", p)
	}
}

func TestSelectOptionCap(t *testing.T) {
	for _, n := range []int{decide.MaxOptions + 1, 50, 51, 201, 1000} {
		b := &fake{reply: pick(0)}
		p := newAsker(true, b, t.TempDir()).Select(context.Background(), choiceField("Country", opts(n)))
		if p.Reading != decide.NotAsked || p.Detail != "over_option_cap" || p.Index != -1 || b.calls() != 0 {
			t.Errorf("%d options: %+v, %d calls", n, p, b.calls())
		}
	}
	b := &fake{reply: pick(15)}
	p := newAsker(true, b, t.TempDir()).Select(context.Background(), choiceField("Country", opts(decide.MaxOptions)))
	if p.Reading != decide.Answered || p.Index != 15 || b.calls() != 1 {
		t.Errorf("exactly %d options: %+v, %d calls", decide.MaxOptions, p, b.calls())
	}
	b = &fake{reply: pick(0)}
	p = newAsker(true, b, t.TempDir()).Select(context.Background(), choiceField("Country", opts(1)))
	if p.Reading != decide.NotAsked || p.Detail != "too_few_options" || b.calls() != 0 {
		t.Errorf("one option: %+v", p)
	}
}

func TestOffReadsNotAskedAndTouchesNothing(t *testing.T) {
	dir := t.TempDir()
	b := &fake{reply: pick(0)}
	a := newAsker(false, b, dir)
	sel := a.Select(context.Background(), choiceField("Team?", opts(3)))
	in := a.Input(context.Background(), fieldtriage.Field{ID: "x", Label: "Notice period", Kind: fieldtriage.KindText}, bank3())
	for _, p := range []Proposal{sel, in.Proposal} {
		if p.Reading != decide.NotAsked || p.Detail != "disabled" || p.Index != -1 {
			t.Errorf("off proposal = %+v", p)
		}
	}
	if len(in.Candidates) != 0 {
		t.Errorf("off: %d candidates retrieved", len(in.Candidates))
	}
	if err := a.Record(Proposal{Family: FamilySelect, FieldKind: fieldtriage.KindChoice, Reading: decide.Answered, Index: 1, Options: 3}, 1); err != nil {
		t.Errorf("off Record: %v", err)
	}
	if b.calls() != 0 {
		t.Errorf("off: %d backend calls", b.calls())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("off: state dir not empty: %v", ents)
	}
	nb := newAsker(true, nil, dir)
	if p := nb.Select(context.Background(), choiceField("Team?", opts(3))); p.Reading != decide.NotAsked || p.Detail != "no_backend" {
		t.Errorf("no backend: %+v", p)
	}
}

func TestSensitiveFieldsAreNeverAsked(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b, t.TempDir())
	for name, f := range map[string]fieldtriage.Field{
		"label":  choiceField("Are you legally authorized to work here?", []string{"Yes", "No"}),
		"option": choiceField("Your background", []string{"Veteran", "Not a veteran"}),
		"gender": choiceField("Gender", []string{"A", "B"}),
	} {
		if p := a.Select(context.Background(), f); p.Reading != decide.NotAsked || p.Detail != "sensitive" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := a.Input(context.Background(), fieldtriage.Field{ID: "i", Label: "Visa sponsorship needed", Kind: fieldtriage.KindText}, bank3()); p.Detail != "sensitive" {
		t.Errorf("input: %+v", p)
	}
	if b.calls() != 0 {
		t.Errorf("%d calls", b.calls())
	}
}

func TestBackendOutcomesAreReadingsWithClosedDetails(t *testing.T) {
	f := choiceField("Team?", []string{"Alpha", "Beta"})
	for name, tc := range map[string]struct {
		reply  func(decide.Question) (decide.Answer, error)
		reason decide.Reading
		detail string
	}{
		"value outside the options": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Answered, Value: "Gamma"}}}, nil
		}, decide.Failed, "not_an_option"},
		"no slot": {func(q decide.Question) (decide.Answer, error) { return decide.Answer{}, nil }, decide.Failed, "no_reading"},
		"backend error": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New("boom Alpha secret")
		}, decide.Failed, "backend_error"},
		"invalid question": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, fmt.Errorf("%w: repeats option %q", decide.ErrInvalidQuestion, "Alpha")
		}, decide.NotAsked, "invalid_question"},
		"refused": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Refused, Detail: "task_not_trained"}}}, nil
		}, decide.Refused, "task_not_trained"},
		"free-text detail": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Failed, Detail: "Alpha: the model said Beta"}}}, nil
		}, decide.Failed, "invalid"},
		"unknown reading": {func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: "approved"}}}, nil
		}, decide.Failed, "unknown_reading"},
	} {
		p := newAsker(true, &fake{reply: tc.reply}, t.TempDir()).Select(context.Background(), f)
		if p.Reading != tc.reason || p.Detail != tc.detail || p.Index != -1 {
			t.Errorf("%s: %+v, want %s/%s", name, p, tc.reason, tc.detail)
		}
	}
}

func TestDuplicateOrOversizeOptionsAreNotAskedWithAFixedToken(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b, t.TempDir())
	for name, o := range map[string][]string{
		"duplicate": {"Same", "Same"},
		"empty":     {"Same", " "},
		"oversize":  {"Same", strings.Repeat("é", decide.MaxOptionBytes)},
	} {
		p := a.Select(context.Background(), choiceField("Team?", o))
		if p.Reading != decide.NotAsked || p.Detail != "invalid_options" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if b.calls() != 0 {
		t.Errorf("%d calls", b.calls())
	}
}

func bank3() []autofill.Answer {
	return []autofill.Answer{
		{Key: "notice", Labels: []string{"Notice period", "Notice"}, Value: []string{"two weeks"}},
		{Key: "notice_current", Labels: []string{"Current notice period"}, Value: []string{"one month"}},
		{Key: "relocate", Labels: []string{"Willing to relocate"}, Value: []string{"Open to it"}},
	}
}

func TestInputAsksOverRetrievedBankCandidates(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b, t.TempDir())
	r := a.Input(context.Background(), fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, bank3())
	if r.Reading != decide.Answered || r.Index != 0 || r.Family != FamilyInput || r.Options != 2 || len(r.Candidates) != 2 {
		t.Fatalf("result = %+v", r)
	}
	if r.Candidates[0].Key != "notice" || r.Candidates[0].Value != "two weeks" || r.Candidates[1].Key != "notice_current" {
		t.Fatalf("candidates = %+v", r.Candidates)
	}
	q := b.asked[0]
	if q.Task != TaskInput || strings.Join(q.Slots[0].Options, "|") != "two weeks|one month" {
		t.Fatalf("question = %+v", q)
	}
	// Retrieval is deterministic.
	for i := 0; i < 20; i++ {
		r2 := a.Input(context.Background(), fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, bank3())
		if fmt.Sprint(r2.Candidates) != fmt.Sprint(r.Candidates) {
			t.Fatalf("run %d: %+v", i, r2.Candidates)
		}
	}
}

func TestInputNotAskedCases(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b, t.TempDir())
	one := []autofill.Answer{{Key: "notice", Labels: []string{"Notice period"}, Value: []string{"two weeks"}}}
	same := []autofill.Answer{
		{Key: "notice", Labels: []string{"Notice period"}, Value: []string{"two weeks"}},
		{Key: "notice2", Labels: []string{"Notice period"}, Value: []string{"two weeks"}},
	}
	multi := []autofill.Answer{
		{Key: "notice", Labels: []string{"Notice period"}, Value: []string{"a", "b"}},
		{Key: "notice2", Labels: []string{"Notice period"}, Value: []string{"one month"}},
	}
	review := []autofill.Answer{
		{Key: "notice", Labels: []string{"Notice period"}, Value: []string{"two weeks"}, Review: true},
		{Key: "notice2", Labels: []string{"Notice period"}, Value: []string{"one month"}},
	}
	big := []autofill.Answer{
		{Key: "notice", Labels: []string{"Notice period"}, Value: []string{strings.Repeat("x", decide.MaxOptionBytes+1)}},
		{Key: "notice2", Labels: []string{"Notice period"}, Value: []string{"one month"}},
	}
	sens := []autofill.Answer{
		{Key: "visa_status", Labels: []string{"Notice period"}, Value: []string{"H-1B"}},
		{Key: "notice2", Labels: []string{"Notice period"}, Value: []string{"one month"}},
	}
	for name, tc := range map[string]struct {
		f    fieldtriage.Field
		bank []autofill.Answer
		why  string
	}{
		"empty bank":         {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, nil, "too_few_candidates"},
		"one candidate":      {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, one, "too_few_candidates"},
		"duplicate values":   {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, same, "too_few_candidates"},
		"multi-value answer": {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, multi, "too_few_candidates"},
		"review answer":      {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, review, "too_few_candidates"},
		"oversize value":     {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, big, "too_few_candidates"},
		"sensitive answer":   {fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, sens, "too_few_candidates"},
		"unrelated label":    {fieldtriage.Field{ID: "p", Label: "Favourite colour", Kind: fieldtriage.KindText}, bank3(), "too_few_candidates"},
		"choice field":       {choiceField("Notice period", opts(3)), bank3(), "not_input_field"},
		"empty label":        {fieldtriage.Field{ID: "p", Label: "  ", Kind: fieldtriage.KindText}, bank3(), "invalid_label"},
	} {
		r := a.Input(context.Background(), tc.f, tc.bank)
		if r.Reading != decide.NotAsked || r.Detail != tc.why || r.Index != -1 {
			t.Errorf("%s: %+v", name, r.Proposal)
		}
	}
	if b.calls() != 0 {
		t.Errorf("%d backend calls", b.calls())
	}
}

func TestInputKeepsAtMostMaxOptionsBestCandidates(t *testing.T) {
	var bank []autofill.Answer
	for i := 0; i < 40; i++ {
		bank = append(bank, autofill.Answer{Key: fmt.Sprintf("k%02d", i), Labels: []string{"Notice period"}, Value: []string{fmt.Sprintf("v%02d", i)}})
	}
	b := &fake{reply: pick(0)}
	r := newAsker(true, b, t.TempDir()).Input(context.Background(), fieldtriage.Field{ID: "p", Label: "Notice period", Kind: fieldtriage.KindText}, bank)
	if r.Options != decide.MaxOptions || len(r.Candidates) != decide.MaxOptions || r.Candidates[0].Key != "k00" {
		t.Fatalf("%+v", r)
	}
}

func TestPathsThatWouldHandBackAFilePathOrWritableStateAreNotUsed(t *testing.T) {
	// A symlinked events leaf is refused: the log never writes through it.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, EventDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, EventDir, EventFile)); err != nil {
		t.Fatal(err)
	}
	a := newAsker(true, &fake{reply: pick(0)}, dir)
	err := a.Record(Proposal{Family: FamilySelect, FieldKind: fieldtriage.KindChoice, Reading: decide.Answered, Index: 0, Options: 2}, 0)
	if err == nil {
		t.Fatal("recorded through a symlink")
	}
	if st, _ := os.Stat(outside); st.Size() != 0 {
		t.Fatal("wrote through the symlink")
	}
}

// TestWireTaskNames pins the task strings Vani asks of Lappi. They are the
// families the model registers (Lappi-decision qd-prep synth_form.rs
// FIELD_SELECT_FAMILY and FIELD_INPUT_FAMILY), so a rename on either side must
// change both.
func TestWireTaskNames(t *testing.T) {
	if TaskSelect != "form.field_select" || TaskInput != "form.field_input" {
		t.Fatalf("wire task names = %q, %q; want form.field_select, form.field_input", TaskSelect, TaskInput)
	}
}

// notServing is a backend that serves no task.
type notServing struct{ fake }

func (*notServing) Serves(string) bool { return false }

// Candidates come back only with a question that was asked: a not_asked
// reading (here, a task the backend does not serve) returns none, an
// abstention keeps them so the owner's choice can be recorded against them.
func TestInputReturnsCandidatesOnlyWhenItAsked(t *testing.T) {
	bank := []autofill.Answer{
		{Key: "years_experience", Labels: []string{"Years of experience"}, Value: []string{"5"}},
		{Key: "years_experience_python", Labels: []string{"Years of Python experience"}, Value: []string{"3"}},
	}
	f := fieldtriage.Field{ID: "f1", Label: "Years of experience", Kind: fieldtriage.KindText}
	in := newAsker(true, &notServing{}, t.TempDir()).Input(context.Background(), f, bank)
	if in.Reading != decide.NotAsked || in.Candidates != nil {
		t.Fatalf("not served: reading %s, %d candidates", in.Reading, len(in.Candidates))
	}
	in = newAsker(true, &fake{reply: pick(-1)}, t.TempDir()).Input(context.Background(), f, bank)
	if in.Reading != decide.Abstained || len(in.Candidates) != 2 {
		t.Fatalf("abstained: reading %s, %d candidates", in.Reading, len(in.Candidates))
	}
}

// An answer's wordings are read with their separators as spaces, as its key
// is: the guard patterns anchor on words, and "work_authorization" is one word
// to them until the underscore is a space.
func TestSensitiveAnswerReadsLabelSeparatorsAsSpaces(t *testing.T) {
	for _, l := range []string{"work_authorization", "work-authorization", "work.authorization"} {
		a := autofill.Answer{Key: "notes", Labels: []string{l}, Value: []string{"yes"}}
		if !personalAnswer(a, "yes") {
			t.Errorf("label %q is not read as sensitive", l)
		}
	}
}

type namedFake struct {
	name string
	fake
}

func (n *namedFake) Name() string { return n.name }

func TestNewAcceptsProviderAgnosticBackendAndTypedNil(t *testing.T) {
	// Any decide.Backend (e.g. SubQ or Gemini Decision, not just *lappi.Backend) works via New.
	b := &namedFake{name: "subq", fake: fake{reply: pick(1)}}
	a := New(true, b, t.TempDir())
	p := a.Select(context.Background(), choiceField("Work arrangement", []string{"Remote", "Hybrid", "On-site"}))
	if p.Reading != decide.Answered || p.Index != 1 {
		t.Fatalf("provider-agnostic New: proposal = %+v, want Answered index 1", p)
	}
	if b.calls() != 1 {
		t.Fatalf("calls = %d, want 1", b.calls())
	}

	// A typed-nil backend pointer must never panic and must behave as disabled.
	var typedNil *namedFake
	disabled := New(true, typedNil, t.TempDir())
	pNil := disabled.Select(context.Background(), choiceField("Work arrangement", []string{"Remote", "Hybrid"}))
	if pNil.Reading != decide.NotAsked {
		t.Fatalf("typed-nil backend: proposal = %+v, want NotAsked", pNil)
	}
}
