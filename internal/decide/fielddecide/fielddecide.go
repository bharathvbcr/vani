// Package fielddecide asks the local decision backend (Lappi) about
// application-form fields: which of a field's own options fits (select), and
// which saved answer from the answer bank fits a text field (input).
//
// It is OFF by default (decide.field_decisions): an Asker built disabled reads
// not_asked on every question, retrieves nothing, calls nothing and writes
// nothing. Rule 7 holds: a reading is an index into options the caller already
// considers valid, or an abstain; nothing here fills a field.
//
// This path is beside, not in place of, two standing rules it does not touch:
// internal/decide/fieldtriage never sends a field's options to a triage model,
// and autofill allows 200 options where decide allows MaxOptions. A field with
// more than decide.MaxOptions options is never asked here. Both rules are
// owner-reserved until a later registration retires or scopes them.
//
// The input family puts saved answers into a question, so it takes a
// *lappi.Backend (answers on this Mac) and never a decide.Decider or Router,
// whose shadow and escalation fan out to cloud backends. Even so, no personal
// data enters that question (the repository rule has no local-model
// exception): a saved answer whose key, label or value is a name, a contact
// detail, work authorization or another guarded subject is never a candidate,
// and a field whose own label asks for one reads not_asked (personal_field)
// without retrieval or a call (fieldtriage.Personal is the one classifier).
// The select family's question holds only the page's own label and options,
// never a saved value; a select with an option shaped like an email address,
// web address or phone number (fieldtriage.PersonalShape) reads not_asked
// (personal_field). In both families a label shaped like a contact value
// reads personal_field too, since the label is copied into the question. A
// select's label is not read for names or places (Sensitive only), so
// "Country" is asked: the model chooses among the page's options and is not
// told an answer.
package fielddecide

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

// Provisional task names. A task is asked of Lappi only once it is configured
// and trained; until then the backend reads not_asked (not_served).
const (
	TaskSelect = "form.field_select"
	TaskInput  = "form.field_input"
	// SlotChoice is the one slot of both questions.
	SlotChoice = "choice"

	FamilySelect = "select"
	FamilyInput  = "input"

	// MaxOptions is the per-question option cap: decide's.
	MaxOptions = decide.MaxOptions
	// MaxCandidates is how many bank values one input question offers.
	MaxCandidates = MaxOptions

	askTimeout = 10 * time.Second
	// maxTokenBytes bounds a Detail.
	maxTokenBytes = 48
)

const (
	selectPrompt = "Which of this form field's options fits the field label? Choose one option, or abstain if none clearly fits."
	inputPrompt  = "Which of these saved answers is the one this form field asks for? Choose one answer, or abstain if none clearly fits."
	contextFm    = "Field label (untrusted text copied from a job site):\n%s"
)

// Proposal is what the backend said about one field, in indexes only. It holds
// no label, option, value or field id: Detail is a closed token.
type Proposal struct {
	Family    string         `json:"family"`
	FieldKind string         `json:"field_kind"`
	Reading   decide.Reading `json:"reading"`
	Detail    string         `json:"detail,omitempty"`
	// Index is the chosen option's index when Reading is Answered, else -1.
	Index int `json:"index"`
	// Options is how many options were asked (0 when nothing was asked).
	Options int `json:"options"`
	// Rank is a closed token (RankEmbedding, RankUnavailable, RankFailed) when
	// an embedding re-rank was asked for and "" otherwise.
	Rank string `json:"rank,omitempty"`
}

// Candidate is one bank value offered to an input question. It is for the
// caller to apply the answer; it is never marshalled, logged or recorded.
type Candidate struct {
	Key   string `json:"-"`
	Value string `json:"-"`
}

// InputResult is an input question's proposal and the candidates its Index
// points into: nil when the reading is not_asked, kept for any other reading
// (an abstention included) so the owner's choice can be recorded against them.
type InputResult struct {
	Proposal
	Candidates []Candidate `json:"-"`
}

// Backend is the part of a decide.Backend the asker uses.
type Backend interface {
	Serves(task string) bool
	Decide(ctx context.Context, q decide.Question) (decide.Answer, error)
}

// Asker asks fields of a decision backend. A nil Asker is a disabled one.
type Asker struct {
	enabled  bool
	b        Backend
	stateDir string
	rerank   *Rerank
}

// New returns an Asker backed by any provider-agnostic decide.Backend (such as
// *lappi.Backend or a scrubbed cloud decision backend). enabled turns on field
// decisions; b may be nil (every question then reads not_asked, no_backend);
// stateDir holds the event log.
func New(enabled bool, b decide.Backend, stateDir string) *Asker {
	var be Backend
	if !isNilBackend(b) {
		be = b
	}
	return newAsker(enabled, be, stateDir)
}

func isNilBackend(b decide.Backend) bool {
	if b == nil {
		return true
	}
	v := reflect.ValueOf(b)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

func newAsker(enabled bool, b Backend, stateDir string) *Asker {
	return &Asker{enabled: enabled, b: b, stateDir: stateDir}
}

func (a *Asker) on() bool { return a != nil && a.enabled }

// WithRerank returns a copy of a whose input candidates are ordered by rr (see
// retrieveRanked). A nil rr, the default, keeps the word-overlap retrieval.
func (a *Asker) WithRerank(rr *Rerank) *Asker {
	if a == nil {
		return nil
	}
	c := *a
	c.rerank = rr
	return &c
}

func notAsked(p Proposal, why string) Proposal {
	p.Reading, p.Detail, p.Index = decide.NotAsked, why, -1
	return p
}

func kindToken(k string) string {
	switch k {
	case fieldtriage.KindText, fieldtriage.KindLong, fieldtriage.KindChoice:
		return k
	}
	return "unknown"
}

// label returns f's label folded to single spaces, or a not_asked reason:
// invalid_label when it is empty, not UTF-8 or over fieldtriage.MaxLabelRunes,
// and personal_field when it has the shape of a contact value
// (fieldtriage.PersonalShape: an email address, web address or phone number).
// The label is copied into the question, so a page that renders the
// applicant's own email or phone into it must not reach the backend. Both
// families read their label here.
func label(f fieldtriage.Field) (string, string) {
	l := strings.Join(strings.Fields(f.Label), " ")
	if l == "" || !utf8.ValidString(l) || utf8.RuneCountInString(l) > fieldtriage.MaxLabelRunes {
		return "", "invalid_label"
	}
	if fieldtriage.PersonalShape(l) {
		return "", "personal_field"
	}
	return l, ""
}

func sensitive(texts ...string) bool {
	for _, t := range texts {
		if fieldtriage.Sensitive(t) != "" {
			return true
		}
	}
	return false
}

// Select asks which of f's own options fits it. f must be a choice field with
// 2..MaxOptions options; anything else, a sensitive label or option included,
// reads not_asked without a backend call.
func (a *Asker) Select(ctx context.Context, f fieldtriage.Field) Proposal {
	p := Proposal{Family: FamilySelect, FieldKind: kindToken(f.Kind), Index: -1}
	switch {
	case !a.on():
		return notAsked(p, "disabled")
	case a.b == nil:
		return notAsked(p, "no_backend")
	case f.Kind != fieldtriage.KindChoice:
		return notAsked(p, "not_choice_field")
	case len(f.Options) > MaxOptions:
		return notAsked(p, "over_option_cap")
	case len(f.Options) < 2:
		return notAsked(p, "too_few_options")
	}
	l, why := label(f)
	if why != "" {
		return notAsked(p, why)
	}
	if sensitive(l) || sensitive(f.Options...) {
		return notAsked(p, "sensitive")
	}
	// A site can render the applicant's own emails or phones as options: an
	// option with a contact shape, or one the check cannot read, keeps the
	// field out of a question. Options are not read for name or place words.
	for _, o := range f.Options {
		if fieldtriage.PersonalShape(o) {
			return notAsked(p, "personal_field")
		}
	}
	if !validOptions(f.Options) {
		return notAsked(p, "invalid_options")
	}
	return a.ask(ctx, p, TaskSelect, selectPrompt, fmt.Sprintf(contextFm, l), f.Options)
}

// Input asks which saved answer from bank fits the text field f. Candidates
// come from retrieval over the bank (retrieve.go): deterministic word overlap,
// or, with a Rerank (decide.embed_rerank), that pool ordered by embedding
// similarity of wordings; fewer than two reads not_asked without a backend call.
func (a *Asker) Input(ctx context.Context, f fieldtriage.Field, bank []autofill.Answer) InputResult {
	p := Proposal{Family: FamilyInput, FieldKind: kindToken(f.Kind), Index: -1}
	switch {
	case !a.on():
		return InputResult{Proposal: notAsked(p, "disabled")}
	case a.b == nil:
		return InputResult{Proposal: notAsked(p, "no_backend")}
	case f.Kind != fieldtriage.KindText && f.Kind != fieldtriage.KindLong:
		return InputResult{Proposal: notAsked(p, "not_input_field")}
	}
	l, why := label(f)
	if why != "" {
		return InputResult{Proposal: notAsked(p, why)}
	}
	if sensitive(l) {
		return InputResult{Proposal: notAsked(p, "sensitive")}
	}
	// A field asking for personal data (name, contact) is the applicant's to
	// fill: nothing is retrieved for it and nothing is asked.
	if fieldtriage.Personal(l) {
		return InputResult{Proposal: notAsked(p, "personal_field")}
	}
	// Embed only for a question that will be asked: not for a task Lappi does not
	// serve (the model would load and the cache be written for nothing).
	rr := a.rerank
	if !a.b.Serves(TaskInput) {
		rr = nil
	}
	cands, rank := retrieveRanked(ctx, rr, l, bank)
	p.Rank = rank
	if len(cands) < 2 {
		return InputResult{Proposal: notAsked(p, "too_few_candidates")}
	}
	values := make([]string, len(cands))
	for i, c := range cands {
		values[i] = c.Value
	}
	p = a.ask(ctx, p, TaskInput, inputPrompt, fmt.Sprintf(contextFm, l), values)
	if p.Reading == decide.NotAsked {
		return InputResult{Proposal: p}
	}
	return InputResult{Proposal: p, Candidates: cands}
}

// ask puts one single-slot question to the backend and maps its reply onto a
// Proposal: an index into options or a reading, never text from the reply.
func (a *Asker) ask(ctx context.Context, p Proposal, task, prompt, contextText string, options []string) Proposal {
	c := Choose(ctx, a.b, task, prompt, contextText, options)
	p.Reading, p.Detail, p.Index, p.Options = c.Reading, c.Detail, c.Index, c.Options
	return p
}

// Choice is the backend's reading of one single-slot question: an index into
// the options or a reading, never text from the reply.
type Choice struct {
	Reading decide.Reading
	// Detail is a closed token (see token), "" when there is none.
	Detail string
	// Index is the chosen option's index when Reading is Answered, else -1.
	Index int
	// Options is how many options were asked (0 when nothing was asked).
	Options int
}

// Choose puts one single-slot question to b and maps the reply onto a Choice.
// It is the one place a decision question to Lappi is asked and read: Select,
// Input and the skills picker (internal/decide/skillpick) all go through it, so
// the option checks, the timeout and the reply mapping are one implementation.
// Options that are empty, duplicated, not UTF-8 or over decide.MaxOptionBytes,
// a question decide rejects, and a task b does not serve all read not_asked
// without a call.
func Choose(ctx context.Context, b Backend, task, prompt, contextText string, options []string) Choice {
	c := Choice{Index: -1}
	if b == nil {
		c.Reading, c.Detail = decide.NotAsked, "no_backend"
		return c
	}
	if !validOptions(options) {
		c.Reading, c.Detail = decide.NotAsked, "invalid_options"
		return c
	}
	q := decide.Question{
		Task:    task,
		Prompt:  prompt,
		Context: []byte(contextText),
		Slots:   []decide.Slot{{Name: SlotChoice, Options: options}},
	}
	if decide.ValidateQuestion(q) != nil { // never surfaced: its text can echo an option
		c.Reading, c.Detail = decide.NotAsked, "invalid_question"
		return c
	}
	if !b.Serves(task) {
		c.Reading, c.Detail = decide.NotAsked, "not_served"
		return c
	}
	c.Options = len(options)
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	ans, err := b.Decide(ctx, q)
	if err != nil {
		if errors.Is(err, decide.ErrInvalidQuestion) {
			c.Options = 0
			c.Reading, c.Detail = decide.NotAsked, "invalid_question"
			return c
		}
		return failed(c, "backend_error")
	}
	r, ok := ans.Slots[SlotChoice]
	if !ok {
		return failed(c, "no_reading")
	}
	switch r.Reading {
	case decide.Answered:
		for i, o := range options {
			if o == r.Value {
				c.Reading, c.Index = decide.Answered, i
				return c
			}
		}
		return failed(c, "not_an_option")
	case decide.Abstained, decide.Refused, decide.Failed, decide.Unavailable, decide.NotAsked:
		c.Reading, c.Detail = r.Reading, token(r.Detail)
		return c
	}
	return failed(c, "unknown_reading")
}

func failed(c Choice, why string) Choice {
	c.Reading, c.Detail, c.Index = decide.Failed, why, -1
	return c
}

// validOptions reports whether options can all be put to the backend: none
// empty, none repeated, all UTF-8 and within decide.MaxOptionBytes.
func validOptions(options []string) bool {
	seen := make(map[string]bool, len(options))
	for _, o := range options {
		if strings.TrimSpace(o) == "" || !utf8.ValidString(o) || len(o) > decide.MaxOptionBytes || seen[o] {
			return false
		}
		seen[o] = true
	}
	return true
}

// token returns s when it is a short identifier of [a-z0-9_.:/-] and "invalid"
// otherwise, so a Detail can only ever be an identifier.
func token(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > maxTokenBytes {
		return "invalid"
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.' && r != ':' && r != '/' {
			return "invalid"
		}
	}
	return s
}
