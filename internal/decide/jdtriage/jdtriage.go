// Package jdtriage defines the career.jd_triage question: four closed readings
// of a job posting. The answers only annotate; dropping a posting is an engine
// rule keyed on an annotation, and no personal data enters the question.
//
// fixture.json is the one definition of the task, question, context layout and
// options. Lappi only answers questions rendered exactly as it was trained, so
// Lappi-decision's generator keeps a byte-identical copy (checked by sha256 on
// both sides). Changing the file is a contract change: it needs a retrain.
package jdtriage

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

const (
	Task = "career.jd_triage"

	// FixtureVersionV2 is the pinned v2 fixture version (default until v3
	// completes shadow evaluation and Lappi-decision retrains career.jd_role_fit).
	FixtureVersionV2 = 2
	// FixtureVersionV3 is the target-relative role_fit fixture version.
	FixtureVersionV3 = 3
	// DefaultFixtureVersion is the fixture version used when none is selected.
	DefaultFixtureVersion = FixtureVersionV2

	// MaxContextBytes caps the rendered context (target, title, location,
	// description).
	MaxContextBytes = 24 << 10
	// MaxTargetSummaryBytes caps the target-role summary after whitespace is
	// collapsed.
	MaxTargetSummaryBytes = 1024

	FactContextTruncated = "context_truncated"

	// maxOptions is Lappi's choice-slot cap (caller-contract §4).
	maxOptions = 16
)

// FixtureJSON is the shared v2 fixture, byte for byte.
//
//go:embed fixture.json
var FixtureJSON []byte

// FixtureV3JSON is the shared v3 fixture (target-relative role_fit), byte for byte.
//
//go:embed fixture_v3.json
var FixtureV3JSON []byte

// Fixture is fixture.json decoded.
type Fixture struct {
	Version  int    `json:"fixture_version"`
	Task     string `json:"task"`
	Question string `json:"question"`
	Context  struct {
		Layout          string `json:"layout"`
		Target          string `json:"target"`
		TargetWhenEmpty string `json:"target_when_empty"`
		// SummaryRule and TruncateRule state the normalization and cut in
		// words for other implementations; NormalizeSummary and Render are
		// this one.
		SummaryRule     string `json:"summary_whitespace"`
		MaxSummaryBytes int    `json:"max_summary_bytes"`
		MaxBytes        int    `json:"max_bytes"`
		TruncateRule    string `json:"truncate"`
	} `json:"context"`
	// Families are the trained Lappi families, one per slot. Lappi's
	// training data carries one choice slot per example, so Lappi is asked
	// each slot as its own family with its own exact question; the OpenRouter
	// decision model and the LLM are asked all slots at once with Question.
	Families []Family `json:"families"`
}

// Family is one single-slot Lappi family.
type Family struct {
	Task     string   `json:"task"`
	Question string   `json:"question"`
	Slot     SlotSpec `json:"slot"`
}

// Option is one legal answer with the description the decision model judges it by.
type Option struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

// SlotSpec is one question slot.
type SlotSpec struct {
	Name    string   `json:"name"`
	Options []Option `json:"options"`
}

var (
	// Prompt is the fixed v2 question text.
	Prompt string
	// Slots is the table of slots and options, in fixture order.
	Slots []SlotSpec
	// Families are the Lappi v2 families, one per slot, in fixture order.
	Families []Family

	layout, targetTmpl string
	fixtureV2          Fixture
	fixtureV3          Fixture
)

func init() {
	f, err := parseFixture(FixtureJSON)
	if err != nil {
		panic(err) // a broken embedded file is a build defect; the tests catch it first
	}
	if f.Version != FixtureVersionV2 {
		panic(fmt.Sprintf("jdtriage: fixture.json has version %d, want %d", f.Version, FixtureVersionV2))
	}
	f3, err := parseFixture(FixtureV3JSON)
	if err != nil {
		panic(err) // a broken embedded file is a build defect; the tests catch it first
	}
	if f3.Version != FixtureVersionV3 {
		panic(fmt.Sprintf("jdtriage: fixture_v3.json has version %d, want %d", f3.Version, FixtureVersionV3))
	}
	fixtureV2, fixtureV3 = f, f3
	Prompt, Families = f.Question, f.Families
	Slots = make([]SlotSpec, len(f.Families))
	for i, fam := range f.Families {
		Slots[i] = fam.Slot
	}
	layout, targetTmpl = f.Context.Layout, f.Context.Target
}

// ValidFixtureVersion reports whether version is a supported triage fixture
// version (2 or 3).
func ValidFixtureVersion(version int) bool {
	return version == FixtureVersionV2 || version == FixtureVersionV3
}

// resolveFixtureVersion maps 0 to DefaultFixtureVersion and validates supported versions.
func resolveFixtureVersion(version int) (int, error) {
	if version == 0 {
		return DefaultFixtureVersion, nil
	}
	if !ValidFixtureVersion(version) {
		return 0, fmt.Errorf("jdtriage: unsupported fixture version %d (want %d or %d)", version, FixtureVersionV2, FixtureVersionV3)
	}
	return version, nil
}

// FixtureBytes returns the embedded fixture JSON bytes for version (0 defaults
// to DefaultFixtureVersion).
func FixtureBytes(version int) ([]byte, error) {
	v, err := resolveFixtureVersion(version)
	if err != nil {
		return nil, err
	}
	if v == FixtureVersionV3 {
		return FixtureV3JSON, nil
	}
	return FixtureJSON, nil
}

// FixtureFor returns the decoded fixture for version (0 defaults to
// DefaultFixtureVersion).
func FixtureFor(version int) (Fixture, error) {
	v, err := resolveFixtureVersion(version)
	if err != nil {
		return Fixture{}, err
	}
	if v == FixtureVersionV3 {
		return fixtureV3, nil
	}
	return fixtureV2, nil
}

// PromptFor returns the combined question prompt for version.
func PromptFor(version int) (string, error) {
	f, err := FixtureFor(version)
	if err != nil {
		return "", err
	}
	return f.Question, nil
}

// FamiliesFor returns the per-slot families for version, in fixture order.
func FamiliesFor(version int) ([]Family, error) {
	f, err := FixtureFor(version)
	if err != nil {
		return nil, err
	}
	return f.Families, nil
}

// DescriptionsFor returns the slot -> option -> description map for version.
func DescriptionsFor(version int) (map[string]map[string]string, error) {
	f, err := FixtureFor(version)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]string, len(f.Families))
	for _, fam := range f.Families {
		s := fam.Slot
		m := make(map[string]string, len(s.Options))
		for _, o := range s.Options {
			m[o.Value] = o.Description
		}
		out[s.Name] = m
	}
	return out, nil
}

// parseFixture decodes the fixture strictly and checks it agrees with the
// constants the renderer uses.
func parseFixture(raw []byte) (Fixture, error) {
	var f Fixture
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Fixture{}, fmt.Errorf("jdtriage: fixture: %w", err)
	}
	switch {
	case !ValidFixtureVersion(f.Version):
		return Fixture{}, fmt.Errorf("jdtriage: fixture version %d, want %d or %d", f.Version, FixtureVersionV2, FixtureVersionV3)
	case f.Task != Task:
		return Fixture{}, fmt.Errorf("jdtriage: fixture task %q, want %q", f.Task, Task)
	case f.Question == "":
		return Fixture{}, errors.New("jdtriage: fixture has no question")
	case f.Context.MaxBytes != MaxContextBytes || f.Context.MaxSummaryBytes != MaxTargetSummaryBytes:
		return Fixture{}, errors.New("jdtriage: fixture byte caps disagree with the renderer")
	case f.Context.TargetWhenEmpty != "":
		return Fixture{}, errors.New("jdtriage: fixture renders an empty target as text")
	case strings.Count(f.Context.Layout, "{target}") != 1 || strings.Count(f.Context.Target, "{summary}") != 1:
		return Fixture{}, errors.New("jdtriage: fixture layout placeholders are wrong")
	case len(f.Families) == 0:
		return Fixture{}, errors.New("jdtriage: fixture has no families")
	}
	names, tasks := map[string]bool{}, map[string]bool{}
	for _, fam := range f.Families {
		s := fam.Slot
		if s.Name == "" || names[s.Name] {
			return Fixture{}, fmt.Errorf("jdtriage: fixture slot %q is empty or repeated", s.Name)
		}
		names[s.Name] = true
		if !strings.HasPrefix(fam.Task, "career.") || fam.Task == Task || tasks[fam.Task] {
			return Fixture{}, fmt.Errorf("jdtriage: fixture family task %q is not a distinct career.* family", fam.Task)
		}
		tasks[fam.Task] = true
		if strings.TrimSpace(fam.Question) == "" || len(fam.Question) > 4096 {
			return Fixture{}, fmt.Errorf("jdtriage: fixture family %s has an empty or oversized question", fam.Task)
		}
		if len(s.Options) < 2 || len(s.Options) > maxOptions {
			return Fixture{}, fmt.Errorf("jdtriage: fixture slot %s has %d options", s.Name, len(s.Options))
		}
		seen := map[string]bool{}
		for _, o := range s.Options {
			if o.Value == "" || seen[o.Value] || strings.TrimSpace(o.Description) == "" {
				return Fixture{}, fmt.Errorf("jdtriage: fixture option %s/%q is empty, repeated or undescribed", s.Name, o.Value)
			}
			seen[o.Value] = true
		}
	}
	return f, nil
}

// SlotValues maps each slot to its legal values, in fixture order: what a
// drop rule may name.
func SlotValues() map[string][]string {
	m := make(map[string][]string, len(Slots))
	for _, s := range Slots {
		for _, o := range s.Options {
			m[s.Name] = append(m[s.Name], o.Value)
		}
	}
	return m
}

// Descriptions returns the table as the slot -> option -> description map
// jev.Config takes.
func Descriptions() map[string]map[string]string {
	out := make(map[string]map[string]string, len(Slots))
	for _, s := range Slots {
		m := make(map[string]string, len(s.Options))
		for _, o := range s.Options {
			m[o.Value] = o.Description
		}
		out[s.Name] = m
	}
	return out
}

// Question builds the triage question for p with no target-role summary
// using the default v2 fixture.
func Question(p posting.Posting) decide.Question {
	return buildFor(fixtureV2, p, "")
}

// QuestionFor builds the triage question for p with no target-role summary
// using the requested fixture version (0 defaults to DefaultFixtureVersion).
func QuestionFor(version int, p posting.Posting) (decide.Question, error) {
	f, err := FixtureFor(version)
	if err != nil {
		return decide.Question{}, err
	}
	return buildFor(f, p, ""), nil
}

// buildFor renders the question for f. The question text never varies with
// summary: the target summary goes into the context, so Lappi sees the exact
// trained question.
func buildFor(f Fixture, p posting.Posting, summary string) decide.Question {
	text, truncated := Render(p.Title, p.Location, p.Description, summary)
	qs := make([]decide.Slot, len(f.Families))
	for i, fam := range f.Families {
		opts := make([]string, len(fam.Slot.Options))
		for j, o := range fam.Slot.Options {
			opts[j] = o.Value
		}
		qs[i] = decide.Slot{Name: fam.Slot.Name, Options: opts}
	}
	return decide.Question{
		Task:     f.Task,
		Prompt:   f.Question,
		Context:  text,
		Slots:    qs,
		Facts:    map[string]string{FactContextTruncated: fmt.Sprint(truncated)},
		RecordID: string(p.Key),
	}
}

// Render lays out the context as fixture.json describes, cut to
// MaxContextBytes at a rune boundary. summary must already be normalized
// (NormalizeSummary).
func Render(title, location, description, summary string) ([]byte, bool) {
	target := ""
	if summary != "" {
		target = strings.Replace(targetTmpl, "{summary}", summary, 1)
	}
	full := strings.NewReplacer("{target}", target, "{title}", title, "{location}", location, "{description}", description).Replace(layout)
	if len(full) <= MaxContextBytes {
		return []byte(full), false
	}
	cut := MaxContextBytes
	for cut > 0 && !utf8.RuneStart(full[cut]) {
		cut--
	}
	return []byte(full[:cut]), true
}

// NormalizeSummary collapses whitespace runs to one space and trims, and
// refuses a summary over MaxTargetSummaryBytes.
func NormalizeSummary(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > MaxTargetSummaryBytes {
		return "", fmt.Errorf("jdtriage: target summary is %d bytes, max %d", len(s), MaxTargetSummaryBytes)
	}
	return s, nil
}

// Triager asks a Decider the triage question.
type Triager struct {
	D decide.Decider
	// TargetSummary is a non-identifying, user-written description of the
	// target roles (for example "ML systems / inference / agents engineering
	// roles"). It is rendered at the top of the context; never put personal
	// data in it.
	TargetSummary string
	// FixtureVersion selects which embedded fixture contract to use (0 defaults
	// to DefaultFixtureVersion, v2; 3 selects fixture_v3.json).
	FixtureVersion int
	// ExtraSlots, when non-empty, are appended to the question's slots so
	// additional decisions (e.g. category) are answered in one single flow.
	ExtraSlots []decide.Slot
}

// Triage asks D about p.
func (t Triager) Triage(ctx context.Context, p posting.Posting) (decide.Answer, error) {
	if t.D == nil {
		return decide.Answer{}, errors.New("jdtriage: no Decider")
	}
	f, err := FixtureFor(t.FixtureVersion)
	if err != nil {
		return decide.Answer{}, err
	}
	s, err := NormalizeSummary(t.TargetSummary)
	if err != nil {
		return decide.Answer{}, err
	}
	q := buildFor(f, p, s)
	if len(t.ExtraSlots) > 0 {
		q.Slots = append(append([]decide.Slot(nil), q.Slots...), t.ExtraSlots...)
	}
	return t.D.Decide(ctx, q)
}
