package skillpick

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/decide"
)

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

func (f *fake) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) }

func pick(i int) func(decide.Question) (decide.Answer, error) {
	return func(q decide.Question) (decide.Answer, error) {
		r := decide.SlotReading{Reading: decide.Abstained, Detail: "noul"}
		if i >= 0 {
			r = decide.SlotReading{Reading: decide.Answered, Value: q.Slots[0].Options[i]}
		}
		return decide.Answer{Backend: "lappi", Slots: map[string]decide.SlotReading{q.Slots[0].Name: r}}, nil
	}
}

func names(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("skill%02d", i)
	}
	return out
}

const req = "Experience building and tuning GPU kernels for inference"

func TestDisabledAskerReadsNotAskedAndCallsNothing(t *testing.T) {
	b := &fake{reply: pick(0)}
	for name, a := range map[string]*Asker{"off": newAsker(false, b), "nil": nil} {
		p := a.Pick(context.Background(), req, names(3))
		if p.Reading != decide.NotAsked || p.Detail != "disabled" || p.Index != -1 || p.Options != 0 {
			t.Errorf("%s: %+v", name, p)
		}
		r := a.PickFrom(context.Background(), req, kbsync.Eligibility{}, kbsync.Bank{})
		if r.Reading != decide.NotAsked || r.Skills != nil {
			t.Errorf("%s PickFrom: %+v", name, r)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("%d backend calls while disabled", b.calls())
	}
	if p := newAsker(true, nil).Pick(context.Background(), req, names(3)); p.Detail != "no_backend" {
		t.Errorf("no backend: %+v", p)
	}
}

func TestOverSixteenOptionsIsNotAskedAndBoundaryIsAsked(t *testing.T) {
	b := &fake{reply: pick(1)}
	a := newAsker(true, b)
	if p := a.Pick(context.Background(), req, names(MaxOptions+1)); p.Reading != decide.NotAsked || p.Detail != "over_option_cap" || b.calls() != 0 {
		t.Fatalf("17 options: %+v calls %d", p, b.calls())
	}
	p := a.Pick(context.Background(), req, names(MaxOptions))
	if p.Reading != decide.Answered || p.Index != 1 || p.Options != MaxOptions || b.calls() != 1 {
		t.Fatalf("16 options: %+v calls %d", p, b.calls())
	}
	if p := a.Pick(context.Background(), req, names(1)); p.Detail != "too_few_options" {
		t.Errorf("1 option: %+v", p)
	}
}

func TestPickIsAnIndexIntoTheSkillsAndAbstainHasNone(t *testing.T) {
	b := &fake{reply: pick(2)}
	a := newAsker(true, b)
	skills := []string{"Go", "Rust", "CUDA"}
	p := a.Pick(context.Background(), req, skills)
	if p.Reading != decide.Answered || p.Index != 2 || p.Options != 3 {
		t.Fatalf("%+v", p)
	}
	q := b.asked[0]
	if q.Task != Task || len(q.Slots) != 1 || !slices.Equal(q.Slots[0].Options, skills) || !strings.Contains(string(q.Context), req) {
		t.Fatalf("question %+v", q)
	}
	if err := decide.ValidateQuestion(q); err != nil {
		t.Fatal(err)
	}
	b.reply = pick(-1)
	if p := a.Pick(context.Background(), req, skills); p.Reading != decide.Abstained || p.Index != -1 || p.Detail != "noul" {
		t.Fatalf("abstain: %+v", p)
	}
	b.reply = func(q decide.Question) (decide.Answer, error) {
		return decide.Answer{Slots: map[string]decide.SlotReading{"choice": {Reading: decide.Answered, Value: "Haskell"}}}, nil
	}
	if p := a.Pick(context.Background(), req, skills); p.Reading != decide.Failed || p.Detail != "not_an_option" || p.Index != -1 {
		t.Fatalf("an answer outside the options: %+v", p)
	}
}

func TestUnaskableInputsAreNotAskedWithoutACall(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b)
	for name, c := range map[string]struct {
		req    string
		skills []string
		want   string
	}{
		"empty requirement": {"  ", names(3), "invalid_requirement"},
		"long requirement":  {strings.Repeat("x ", MaxRequirementRunes), names(3), "invalid_requirement"},
		"bad utf8":          {"needs \xff\xfe", names(3), "invalid_requirement"},
		"sensitive":         {"Must have work authorization in the United States", names(3), "sensitive"},
		"duplicate skills":  {req, []string{"Go", "Go"}, "invalid_options"},
		"empty skill":       {req, []string{"Go", " "}, "invalid_options"},
	} {
		if p := a.Pick(context.Background(), c.req, c.skills); p.Reading != decide.NotAsked || p.Detail != c.want {
			t.Errorf("%s: %+v, want not_asked %s", name, p, c.want)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("%d backend calls", b.calls())
	}
}

// bankOf builds a bank of synthetic entries: id -> stack, each with one bullet
// named after it.
func bankOf(stacks map[string]string) kbsync.Bank {
	b := kbsync.Bank{Entries: map[string]kbsync.Entry{}, Bullets: map[string]kbsync.Bullet{}}
	for id, stack := range stacks {
		b.Entries[id] = kbsync.Entry{Title: "Role " + id, Stack: stack, Bullets: []string{"b-" + id}}
		b.Bullets["b-"+id] = kbsync.Bullet{Text: "did synthetic work " + id}
	}
	return b
}

func eligibleOnly(ids ...string) kbsync.Eligibility {
	el := kbsync.Eligibility{Bullets: map[string]bool{}, Why: map[string]string{}, EntryBullets: map[string][]string{}}
	for _, id := range ids {
		el.Bullets["b-"+id] = true
		el.EntryBullets[id] = []string{"b-" + id}
	}
	return el
}

func TestSkillsComeOnlyFromEligibleEntries(t *testing.T) {
	bank := bankOf(map[string]string{
		"e1": "Go, Rust; 2025",
		"e2": "COBOL, Fortran", // the owner's selection does not list this entry's bullet
		"e3": "rust, CUDA",     // a repeat, ignoring case
	})
	got := EligibleSkills(eligibleOnly("e1", "e3"), bank)
	if want := []string{"Go", "Rust", "CUDA"}; !slices.Equal(got, want) {
		t.Fatalf("eligible skills = %v, want %v", got, want)
	}
	if got := EligibleSkills(kbsync.Eligibility{}, bank); len(got) != 0 {
		t.Fatalf("with nothing eligible, skills = %v", got)
	}

	b := &fake{reply: pick(0)}
	r := newAsker(true, b).PickFrom(context.Background(), req, eligibleOnly("e1", "e3"), bank)
	if r.Reading != decide.Answered || !slices.Equal(r.Skills, []string{"Go", "Rust", "CUDA"}) {
		t.Fatalf("%+v", r)
	}
	for _, o := range b.asked[0].Slots[0].Options {
		if o == "COBOL" || o == "Fortran" {
			t.Errorf("ineligible skill %q was offered", o)
		}
	}
	if strings.Contains(string(b.asked[0].Context), "COBOL") {
		t.Error("an ineligible skill reached the context")
	}
}

func TestShortlistKeepsTheClosestSixteen(t *testing.T) {
	skills := names(40)
	skills[37] = "GPU kernels"
	skills[39] = "inference"
	got := Shortlist(req, skills)
	if len(got) != MaxOptions || got[0] != "GPU kernels" || got[1] != "inference" {
		t.Fatalf("shortlist = %v", got)
	}
	if again := Shortlist(req, skills); !slices.Equal(got, again) {
		t.Fatal("shortlist is not deterministic")
	}
	if got := Shortlist(req, names(5)); len(got) != 5 {
		t.Fatalf("a short list was cut: %v", got)
	}

	// More eligible skills than the cap are shortlisted, not refused.
	// Four entries keep each stack under the parser's size bound.
	bank := bankOf(map[string]string{
		"e1": strings.Join(skills[:10], ", "), "e2": strings.Join(skills[10:20], ", "),
		"e3": strings.Join(skills[20:30], ", "), "e4": strings.Join(skills[30:], ", "),
	})
	b := &fake{reply: pick(0)}
	r := newAsker(true, b).PickFrom(context.Background(), req, eligibleOnly("e1", "e2", "e3", "e4"), bank)
	if r.Options != MaxOptions || len(r.Skills) != MaxOptions || r.Skills[0] != "GPU kernels" {
		t.Fatalf("%+v %v", r.Proposal, r.Skills)
	}
}

const (
	secretSkill = "ZQXV-skill-text-5521"
	secretReq   = "ZQXV-requirement-text-6632"
)

// A seeded skill and requirement must appear nowhere the package can write or
// return: logs, marshalled results, errors, Details.
func TestNoSkillOrRequirementTextLeavesThePicker(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevSlog := log.Writer(), slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(prevLog); slog.SetDefault(prevSlog) })

	skills := []string{secretSkill, secretSkill + "-b", "Go"}
	replies := map[string]func(decide.Question) (decide.Answer, error){
		"answers":  pick(0),
		"abstains": pick(-1),
		"error": func(decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New(secretSkill + secretReq)
		},
		"non-option": func(decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{"choice": {Reading: decide.Answered, Value: secretSkill + "-x", Detail: secretReq}}}, nil
		},
		"detail": func(decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{"choice": {Reading: decide.Abstained, Detail: secretReq + " has spaces"}}}, nil
		},
	}
	var out [][]byte
	for name, rp := range replies {
		a := newAsker(true, &fake{reply: rp})
		for _, p := range []Proposal{
			a.Pick(context.Background(), secretReq+" gpu", skills),
			a.PickFrom(context.Background(), secretReq, eligibleOnly("e1"), bankOf(map[string]string{"e1": secretSkill + ", Go"})).Proposal,
		} {
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out = append(out, raw)
		}
	}
	out = append(out, logs.Bytes())
	for _, raw := range out {
		for _, s := range []string{secretSkill, secretReq} {
			if bytes.Contains(raw, []byte(s)) {
				t.Errorf("%q leaked into %s", s, raw)
			}
		}
	}
	// Skills are never marshalled either.
	r := Result{Proposal: notAsked("x"), Skills: skills}
	if raw, _ := json.Marshal(r); bytes.Contains(raw, []byte(secretSkill)) {
		t.Errorf("Result marshals its skills: %s", raw)
	}
}

// The shortlist reads every word of a requirement requirementText allows:
// MaxRequirementRunes of four-byte letters is past 2048 bytes, and a term after
// that point still counts.
func TestShortlistReadsTheWholeAllowedRequirement(t *testing.T) {
	req := strings.Repeat("\U0001D41A", 540) + " kubernetes"
	if _, ok := requirementText(req); !ok {
		t.Fatal("the requirement is not one requirementText allows")
	}
	if len(req) <= 2048 {
		t.Fatalf("requirement is %d bytes; the test needs one past 2048", len(req))
	}
	skills := make([]string, 0, MaxOptions+4)
	for i := 0; i < MaxOptions+3; i++ {
		skills = append(skills, fmt.Sprintf("skill%02d", i))
	}
	skills = append(skills, "Kubernetes")
	got := Shortlist(req, skills)
	if !slices.Contains(got, "Kubernetes") {
		t.Fatalf("Kubernetes, the one skill the requirement names, is not shortlisted: %v", got)
	}
}
