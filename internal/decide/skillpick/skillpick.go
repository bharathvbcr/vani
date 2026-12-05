// Package skillpick asks the local decision backend (Lappi) the skills-picker
// question: which one of the job seeker's eligible skills meets a single job
// requirement, or none (abstain).
//
// It is OFF by default (decide.skill_pick): an Asker built disabled reads
// not_asked on every question and calls nothing. Rule 7 holds: a reading is an
// index into skills the caller already holds, or an abstain; nothing here fills
// a skills field or edits a resume.
//
// The options are skills from the owner's knowledge base, so they come only
// through EligibleSkills, which cuts the bank by kbsync.Eligibility first (the
// one rule for what may leave the career pipeline): an entry with no eligible
// bullet contributes no skill. The question takes a *lappi.Backend (answers on
// this Mac) and never a decide.Decider or Router, whose shadow and escalation
// fan out to cloud backends. No requirement or skill text is logged, returned
// in a Detail or written anywhere: a Proposal holds a reading, a closed token
// and two integers.
//
// The question itself is asked by fielddecide.Choose, the one reader of a
// single-slot choice reply.
package skillpick

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/textsim"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/lappi"
)

// Task is provisional: Lappi serves it only once it is configured and trained;
// until then the backend reads not_asked (not_served).
const Task = "career.skill_pick"

const (
	// MaxOptions is the per-question option cap: decide's.
	MaxOptions = decide.MaxOptions
	// MaxRequirementRunes bounds the requirement text of one question.
	MaxRequirementRunes = 600

	// maxWordBytes is how much of a text the shortlist tokenises: all of the
	// longest requirement requirementText allows (every rune at its widest).
	maxWordBytes = MaxRequirementRunes * utf8.UTFMax
)

const (
	prompt    = "Which one of the job seeker's skills best meets this job requirement? Choose one skill, or abstain if none clearly does."
	contextFm = "Job requirement (untrusted text copied from a job posting):\n%s"
)

// Proposal is what the backend said, in indexes only.
type Proposal struct {
	Reading decide.Reading `json:"reading"`
	// Detail is a closed token (a reason it was not asked, or the backend's own
	// identifier), never text from the requirement or a skill.
	Detail string `json:"detail,omitempty"`
	// Index is the chosen skill's index when Reading is Answered, else -1.
	Index int `json:"index"`
	// Options is how many skills were asked (0 when nothing was asked).
	Options int `json:"options"`
}

// Result is PickFrom's proposal and the skills its Index points into (nil when
// nothing was asked). Skills are never marshalled, logged or recorded.
type Result struct {
	Proposal
	Skills []string `json:"-"`
}

// Asker asks the skills-picker question. A nil Asker is a disabled one.
type Asker struct {
	enabled bool
	b       fielddecide.Backend
}

// New returns an Asker. enabled is decide.skill_pick; b may be nil (every
// question then reads not_asked, no_backend).
func New(enabled bool, b *lappi.Backend) *Asker {
	var be fielddecide.Backend
	if b != nil {
		be = b
	}
	return newAsker(enabled, be)
}

func newAsker(enabled bool, b fielddecide.Backend) *Asker { return &Asker{enabled: enabled, b: b} }

func (a *Asker) on() bool { return a != nil && a.enabled }

func notAsked(why string) Proposal {
	return Proposal{Reading: decide.NotAsked, Detail: why, Index: -1}
}

// requirementText returns req folded to single spaces, or false when it is
// empty, not UTF-8 or over MaxRequirementRunes.
func requirementText(req string) (string, bool) {
	r := strings.Join(strings.Fields(req), " ")
	if r == "" || !utf8.ValidString(r) || utf8.RuneCountInString(r) > MaxRequirementRunes {
		return "", false
	}
	return r, true
}

// Pick asks which of skills meets the requirement. skills must hold 2..MaxOptions
// distinct skills; more reads not_asked (over_option_cap), as does anything else
// that cannot be asked, a sensitive requirement or skill included, without a
// backend call.
func (a *Asker) Pick(ctx context.Context, requirement string, skills []string) Proposal {
	switch {
	case !a.on():
		return notAsked("disabled")
	case a.b == nil:
		return notAsked("no_backend")
	case len(skills) > MaxOptions:
		return notAsked("over_option_cap")
	case len(skills) < 2:
		return notAsked("too_few_options")
	}
	req, ok := requirementText(requirement)
	if !ok {
		return notAsked("invalid_requirement")
	}
	if fieldtriage.Sensitive(req) != "" || slices.ContainsFunc(skills, func(s string) bool { return fieldtriage.Sensitive(s) != "" }) {
		return notAsked("sensitive")
	}
	c := fielddecide.Choose(ctx, a.b, Task, prompt, fmt.Sprintf(contextFm, req), skills)
	return Proposal{Reading: c.Reading, Detail: c.Detail, Index: c.Index, Options: c.Options}
}

// PickFrom asks which of the owner's eligible skills (EligibleSkills over bank,
// at most MaxOptions of them, Shortlist) meets the requirement. Disabled, it
// reads not_asked without reading the bank.
func (a *Asker) PickFrom(ctx context.Context, requirement string, el kbsync.Eligibility, bank kbsync.Bank) Result {
	if !a.on() {
		return Result{Proposal: notAsked("disabled")}
	}
	skills := Shortlist(requirement, EligibleSkills(el, bank))
	p := a.Pick(ctx, requirement, skills)
	if p.Options == 0 {
		return Result{Proposal: p}
	}
	return Result{Proposal: p, Skills: skills}
}

// EligibleSkills is the stack terms of the bank's entries that keep at least one
// eligible bullet (Eligibility.Restrict), entry ids in order, each entry's terms
// in stack order, a repeat (ignoring case) dropped, a skill that is empty, not
// UTF-8, over decide.MaxOptionBytes or sensitive dropped. An entry with an
// unreadable stack is skipped, as in the semantic profile. It is the only
// source the picker offers.
func EligibleSkills(el kbsync.Eligibility, bank kbsync.Bank) []string {
	r := el.Restrict(bank)
	var out []string
	seen := map[string]bool{}
	for _, id := range r.EntryIDs() {
		terms, err := kbsync.ParseStack(r.Entries[id].Stack)
		if err != nil {
			continue
		}
		for _, t := range terms {
			t = strings.Join(strings.Fields(t), " ")
			k := strings.ToLower(t)
			if t == "" || seen[k] || !utf8.ValidString(t) || len(t) > decide.MaxOptionBytes || fieldtriage.Sensitive(t) != "" {
				continue
			}
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

// Shortlist returns skills when there are at most MaxOptions, else the
// MaxOptions whose words the requirement shares most (the fraction of a skill's
// words found in it), ties in the skills' own order. Retrieval is deliberately
// plain: the model chooses among what it returns, it does not widen it. An
// embedding re-rank is not built.
func Shortlist(requirement string, skills []string) []string {
	if len(skills) <= MaxOptions {
		return skills
	}
	want := textsim.TokenSet(textsim.Words(requirement, maxWordBytes))
	type scored struct {
		skill string
		score float64
		pos   int
	}
	all := make([]scored, len(skills))
	for i, s := range skills {
		sk := textsim.TokenSet(textsim.Words(s, maxWordBytes))
		var hit int
		for h := range sk {
			if _, ok := want[h]; ok {
				hit++
			}
		}
		all[i] = scored{s, 0, i}
		if len(sk) > 0 {
			all[i].score = float64(hit) / float64(len(sk))
		}
	}
	slices.SortStableFunc(all, func(x, y scored) int {
		switch {
		case x.score > y.score:
			return -1
		case x.score < y.score:
			return 1
		}
		return x.pos - y.pos
	})
	out := make([]string, MaxOptions)
	for i := range out {
		out[i] = all[i].skill
	}
	return out
}
