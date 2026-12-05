package fielddecide

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

// Invented canaries, not credentials or personal data: each is the shared
// marker ZQXV, the word canary, what it stands for and a serial number, so a
// hit in any sink names the place it came from.
const (
	canaryValue  = "ZQXV-canary-bank-value-0001"
	canaryLabel  = "ZQXV-canary-label-text-0002"
	canaryOption = "ZQXV-canary-option-text-0003"
	canaryID     = "ZQXV-canary-field-id-0004"
	canaryKey    = "ZQXV-canary-bank-key-0005"
)

// The recognisable strings below are seeded everywhere a caller can put text,
// then every place the package can write or return is searched for them.
func TestNoBankValueLabelOptionOrIdLeavesTheAsker(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevSlog := log.Writer(), slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(prevLog); slog.SetDefault(prevSlog) })

	dir := t.TempDir()
	var out [][]byte // everything returned, marshalled
	var errs []string

	bank := []autofill.Answer{
		{Key: canaryKey, Labels: []string{canaryLabel + " notice period"}, Value: []string{canaryValue}},
		{Key: canaryKey + "2", Labels: []string{canaryLabel + " notice period"}, Value: []string{canaryValue + "-b"}},
		{Key: canaryKey + "3", Labels: []string{canaryLabel + " notice period"}, Value: []string{canaryValue}},                      // duplicate value
		{Key: canaryKey + "4", Labels: []string{canaryLabel + " notice period"}, Value: []string{strings.Repeat(canaryValue, 100)}}, // oversize
	}
	inField := fieldtriage.Field{ID: canaryID, Label: canaryLabel + " notice period", Kind: fieldtriage.KindText}
	selField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption + "-a", canaryOption + "-b", canaryOption + "-c"}}
	dupField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption, canaryOption}}
	bigField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption, strings.Repeat(canaryOption, 100)}}

	replies := map[string]func(decide.Question) (decide.Answer, error){
		"answers":  pick(1),
		"abstains": pick(-1),
		"error": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New(canaryValue + canaryLabel)
		},
		"non-option": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Answered, Value: canaryValue + "-made-up", Detail: canaryValue}}}, nil
		},
		"leaky detail": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Failed, Detail: canaryOption + " " + canaryValue}}}, nil
		},
		"invalid": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.Join(decide.ErrInvalidQuestion, errors.New(canaryOption))
		},
	}
	for _, r := range replies {
		a := newAsker(true, &fake{reply: r}, dir)
		props := []Proposal{
			a.Select(context.Background(), selField),
			a.Select(context.Background(), dupField),
			a.Select(context.Background(), bigField),
		}
		in := a.Input(context.Background(), inField, bank)
		props = append(props, in.Proposal)
		// The whole result, not only its proposal: a candidate that became
		// marshallable would carry the bank value into any sink that writes it.
		whole, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, whole)
		for _, p := range props {
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
			if err := a.Record(p, 0); err != nil {
				errs = append(errs, err.Error())
			}
			if err := a.Record(p, 1); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	// The bank value is usable by the caller through the candidate, which is
	// not part of what is marshalled or logged.
	in := newAsker(true, &fake{reply: pick(0)}, dir).Input(context.Background(), inField, bank)
	if len(in.Candidates) == 0 || in.Candidates[0].Value != canaryValue {
		t.Fatalf("seed bank value is not a candidate: %+v", in.Candidates)
	}
	whole, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, whole)

	seeds := []string{"ZQXV"}
	var hay [][]byte
	hay = append(hay, out...)
	hay = append(hay, []byte(strings.Join(errs, "\n")), logs.Bytes())
	evs, skipped, err := ReadEvents(dir)
	if err != nil || skipped != 0 {
		t.Fatal(err, skipped)
	}
	if len(evs) == 0 {
		t.Fatal("no events were recorded: the test is not exercising the log")
	}
	b, _ := json.Marshal(evs)
	hay = append(hay, b)
	files := 0
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		raw, err := os.ReadFile(p)
		hay = append(hay, raw, []byte(p))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no files were written: the test is not exercising the log")
	}
	for i, h := range hay {
		for _, s := range seeds {
			if bytes.Contains(h, []byte(s)) {
				t.Errorf("seeded text %q found in sink %d: %.200s", s, i, h)
			}
		}
	}
}

// Personal data under the repo rule (name, contact, work authorization) never
// enters an input question: a personal saved answer is never a candidate, and
// a field whose own label is personal is not asked. The check is on what the
// backend is handed, not only on what comes back.
func TestPersonalAnswersNeverReachTheQuestion(t *testing.T) {
	neutral := []autofill.Answer{
		{Key: "preferred_topic", Value: []string{"distributed systems"}},
		{Key: "topic_preference", Labels: []string{"Preferred topic area"}, Value: []string{"compilers"}},
	}
	personal := []autofill.Answer{
		{Key: "preferred_name", Labels: []string{"Preferred topic"}, Value: []string{"PERS-1"}},         // personal key, neutral label
		{Key: "preferred_topic_2", Labels: []string{"Email-Address"}, Value: []string{"PERS-2"}},        // neutral key, personal label (hyphen, mixed case)
		{Key: "Preferred_Topic_PHONE", Value: []string{"PERS-3"}},                                       // underscored, mixed case
		{Key: "preferred-topic-3", Labels: []string{""}, Value: []string{"pers-4@example.test"}},        // empty label, contact-shaped value
		{Key: "preferred topic 4", Labels: []string{"LinkedIn"}, Value: []string{"PERS-5"}},             // personal label
		{Key: "preferred topic 5", Labels: []string{"Mobile_Number"}, Value: []string{"PERS-6"}},        // underscored label
		{Key: "preferred topic 6", Labels: []string{"preferred topic \xff"}, Value: []string{"PERS-7"}}, // a label the classifier cannot read
		{Key: "preferred topic 7", Labels: []string{"preferred topic " + strings.Repeat("x", fieldtriage.MaxLabelRunes)}, Value: []string{"PERS-8"}},
		{Key: "preferred topic 8", Labels: []string{"work_authorization"}, Value: []string{"PERS-9"}},
	}
	leaks := func(t *testing.T, f *fake, res InputResult) {
		t.Helper()
		for _, q := range f.asked {
			hay := string(q.Context) + "\n" + q.Prompt
			for _, s := range q.Slots {
				hay += "\n" + strings.Join(s.Options, "\n")
			}
			if strings.Contains(hay, "PERS") || strings.Contains(strings.ToLower(hay), "pers-4@") {
				t.Errorf("a personal saved answer is in the question handed to the backend:\n%s", hay)
			}
		}
		for _, c := range res.Candidates {
			if strings.Contains(strings.ToLower(c.Value), "pers") {
				t.Errorf("a personal saved answer is a candidate: %q (key %q)", c.Value, c.Key)
			}
		}
	}

	// Personal answers beside neutral ones: only the neutral ones are offered.
	f := &fake{reply: pick(0)}
	res := newAsker(true, f, t.TempDir()).Input(context.Background(), fieldtriage.Field{ID: "f", Label: "Preferred topic", Kind: fieldtriage.KindText}, append(append([]autofill.Answer{}, personal...), neutral...))
	if f.calls() != 1 || len(res.Candidates) != 2 {
		t.Fatalf("want one question over the two neutral answers: %d calls, candidates %v", f.calls(), res.Candidates)
	}
	leaks(t, f, res)

	// A pool where every candidate is personal is too small to ask.
	f = &fake{reply: pick(0)}
	res = newAsker(true, f, t.TempDir()).Input(context.Background(), fieldtriage.Field{ID: "f", Label: "Preferred topic", Kind: fieldtriage.KindText}, personal)
	if res.Proposal.Reading != decide.NotAsked || res.Proposal.Detail != "too_few_candidates" || f.calls() != 0 || res.Candidates != nil {
		t.Errorf("an all-personal pool: %+v, %d calls, candidates %v", res.Proposal, f.calls(), res.Candidates)
	}

	// A field whose own label is personal is not asked at all.
	for _, l := range []string{"First name", "Your First_Name", "E-MAIL", "home-address", "Phone number", "LinkedIn profile URL"} {
		f = &fake{reply: pick(0)}
		res = newAsker(true, f, t.TempDir()).Input(context.Background(), fieldtriage.Field{ID: "f", Label: l, Kind: fieldtriage.KindText}, append(append([]autofill.Answer{}, personal...), neutral...))
		if res.Proposal.Reading != decide.NotAsked || res.Proposal.Detail != "personal_field" || f.calls() != 0 || res.Candidates != nil {
			t.Errorf("%q: %+v, %d calls, candidates %v", l, res.Proposal, f.calls(), res.Candidates)
		}
	}
}

// A site can render the applicant's own emails or phones as a select's
// options; an option with a contact shape (fieldtriage.PersonalShape: email,
// web address, phone) or one the check cannot read keeps the whole field out
// of a question. The label is not read for names or places: "Country" is
// asked, and so are options that are numbers but not phone numbers.
func TestPersonalShapedOptionsNeverReachTheSelectQuestion(t *testing.T) {
	for name, o := range map[string][]string{
		"email among neutral":   {"Remote", "pers-1@example.test", "Hybrid"},
		"phone among neutral":   {"Remote", "+1 555 010 0199", "Hybrid"},
		"email and phone":       {"PERS-A@Example.Test", "(555) 010-0199"},
		"padded mixed-case url": {"Remote", "  WWW.Example.Test/pers  "},
		"ten digits":            {"Remote", "5550100199"},
		"local number":          {"Remote", "555-0100"},
		"not UTF-8":             {"Remote", "pers \xff"},
		"over the label cap":    {"Remote", strings.Repeat("x", fieldtriage.MaxLabelRunes+1)},
	} {
		f := &fake{reply: pick(0)}
		p := newAsker(true, f, t.TempDir()).Select(context.Background(), choiceField("Contact preference", o))
		if p.Reading != decide.NotAsked || p.Detail != "personal_field" || f.calls() != 0 {
			t.Errorf("%s: %+v, %d calls", name, p, f.calls())
		}
		for _, q := range f.asked {
			t.Errorf("%s: a personal-shaped option reached the backend: %q", name, q.Slots[0].Options)
		}
	}
	// Numbers that are not phone numbers, and place names, are still asked.
	for name, o := range map[string][]string{
		"years":      {"2019", "2020", "2021"},
		"small":      {"10", "25", "100"},
		"year range": {"2019-2023", "2024-2026"},
		"salary":     {"100000", "120000", "140000"},
		"countries":  {"Canada", "Mexico", "United States"},
	} {
		f := &fake{reply: pick(0)}
		p := newAsker(true, f, t.TempDir()).Select(context.Background(), choiceField("Country", o))
		if p.Reading != decide.Answered || f.calls() != 1 {
			t.Errorf("%s: %+v, %d calls; want it asked", name, p, f.calls())
		}
	}
}

// The field label is copied into the question's context, so a page that
// renders the applicant's own email or phone into a label must not reach the
// backend: a contact-shaped label reads personal_field in both families, and
// no request is built. "Country" (select) and a label with a year range are
// still asked.
func TestPersonalShapedLabelsNeverReachEitherQuestion(t *testing.T) {
	bank := []autofill.Answer{
		{Key: "notice", Labels: []string{"Send the code to"}, Value: []string{"two weeks"}},
		{Key: "notice_2", Labels: []string{"Send the code to"}, Value: []string{"one month"}},
	}
	for _, l := range []string{
		"Send the code to 555-0100?",
		"Send the code to +1 (555) 010-0199",
		"Is pers-1@example.test still where we send the code?",
		"Send the code to WWW.Example.Test/pers",
	} {
		f := &fake{reply: pick(0)}
		a := newAsker(true, f, t.TempDir())
		sel := a.Select(context.Background(), choiceField(l, []string{"Yes", "No"}))
		in := a.Input(context.Background(), fieldtriage.Field{ID: "f", Label: l, Kind: fieldtriage.KindText}, bank)
		for name, p := range map[string]Proposal{"select": sel, "input": in.Proposal} {
			if p.Reading != decide.NotAsked || p.Detail != "personal_field" {
				t.Errorf("%s %q: %+v", name, l, p)
			}
		}
		if f.calls() != 0 || in.Candidates != nil {
			t.Errorf("%q: %d calls, candidates %v", l, f.calls(), in.Candidates)
		}
		for _, q := range f.asked {
			t.Errorf("%q: a request was built: %s", l, q.Context)
		}
	}
	f := &fake{reply: pick(0)}
	a := newAsker(true, f, t.TempDir())
	if p := a.Select(context.Background(), choiceField("Country", []string{"Canada", "Mexico"})); p.Reading != decide.Answered {
		t.Errorf("Country select: %+v", p)
	}
	if p := a.Select(context.Background(), choiceField("Employment 2019-2023: send the code?", []string{"Yes", "No"})); p.Reading != decide.Answered {
		t.Errorf("year-range select: %+v", p)
	}
	if r := a.Input(context.Background(), fieldtriage.Field{ID: "f", Label: "Send the code to 2019-2023", Kind: fieldtriage.KindText}, bank); r.Reading != decide.Answered {
		t.Errorf("year-range input: %+v", r.Proposal)
	}
	if f.calls() != 3 {
		t.Errorf("%d calls, want 3", f.calls())
	}
}
