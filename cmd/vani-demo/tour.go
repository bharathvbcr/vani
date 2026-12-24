package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// tourSet picks which surfaces a tour visits.
type tourSet int

const (
	tourPlain tourSet = iota // everything that is not labs
	tourLabs                 // labs only
	tourAll
)

func (t tourSet) takes(s Surface) bool {
	return t == tourAll || s.Labs == (t == tourLabs)
}

// tourStage is the posting that surfaces below one of the catalog's need, and the
// list it is in.
type tourStage struct{ under, job, view, sort string }

// plainList is how the app starts, and how a tour leaves it.
var plainList = tourStage{view: "new", sort: "default"}

// steps put the stage's list up. What follows the first is left out with it.
func (st tourStage) steps() []Step {
	list := []Step{
		{Op: "show", Args: args{"surface": "jobs"}},
		{Op: "set", Args: args{"control": "jobs.view", "value": st.view}},
		{Op: "set", Args: args{"control": "jobs.sort", "value": st.sort}},
		{Op: "wait", Args: args{"until": "loaded", "timeout_ms": 30000}},
	}
	list[0].skip = len(list) - 1
	// The Studio is a window and would stay beside the next pane.
	return append([]Step{{Op: "dismiss", Args: args{}}}, list...)
}

// stageOf is the index of the stage v needs, or -1.
func (c *Catalog) stageOf(stages []tourStage, v Surface) int {
	return slices.IndexFunc(stages, func(st tourStage) bool { return c.under(v, st.under) })
}

// tourStages has the inner surface before the one it lies in.
func tourStages() []tourStage {
	return []tourStage{
		// The Studio edits a tailored resume, and has more to show with a few versions.
		{under: "studio", job: seededKey(func(j demoJob) bool {
			return j.Mark == "applied" && seededVersions[roles[j.Role].Title+"@"+companies[j.Company].Name] > 1
		}), view: "applied", sort: "default"},
		// This posting has every card, and only a sort that lists a role's postings
		// apart shows the one naming the others.
		{under: "jobs.detail", job: seededKey(func(j demoJob) bool {
			return slices.ContainsFunc(demoJobs, func(o demoJob) bool { return o.Company == j.Company && o.Role == j.Role && o.Place != j.Place })
		}), view: "new", sort: "fresh"},
	}
}

// seededKey is the key of the first seeded job that fits, or "" and a tour that
// does not check.
func seededKey(fits func(demoJob) bool) string {
	i := slices.IndexFunc(demoJobs, fits)
	if i < 0 {
		return ""
	}
	p, err := demoJobs[i].posting(i+1, time.Time{})
	if err != nil {
		return ""
	}
	return string(p.Key)
}

// buildTour is a scenario that shows every surface of the set with its title
// and summary. It reads the catalog and nothing else, so a surface added there
// is in the next tour without anyone writing it in.
func buildTour(c *Catalog, set tourSet, holdMS int) *Scenario {
	names := map[tourSet]string{tourPlain: "tour", tourLabs: "tour-labs", tourAll: "tour-all"}
	titles := map[tourSet]string{tourPlain: "Vani Apply", tourLabs: "Vani Apply: opt-in features", tourAll: "Vani Apply: every screen"}
	s := &Scenario{Name: names[set], Title: titles[set], Description: "Built from the catalog.", Labs: set != tourPlain}
	add := func(op string, a args, hold int) { s.Steps = append(s.Steps, Step{Op: op, Args: a, HoldMS: hold}) }
	add("dismiss", args{}, 0)
	add("wait", args{"until": "loaded", "timeout_ms": 30000}, 0)
	add("caption", args{"text": s.Title, "style": "title"}, holdMS)
	add("clear", args{}, 0)
	// onList puts the jobs list in a state. Without the list there is nothing to
	// put, and what needs it says for itself that it is not there.
	onList := func(st tourStage) { s.Steps = append(s.Steps, st.steps()...) }
	stages := tourStages()
	var on *tourStage // the stage whose list is up
	for _, v := range c.Surfaces {
		if !set.takes(v) {
			continue
		}
		a := args{"surface": v.ID}
		i := c.stageOf(stages, v)
		switch {
		case i >= 0 && on != &stages[i]:
			on = &stages[i]
			onList(*on)
			a["job"] = on.job
		case i < 0 && on != nil:
			onList(plainList)
			on = nil
		}
		first := len(s.Steps)
		add("show", a, 0)
		add("wait", args{"until": "idle", "timeout_ms": 30000}, 0)
		if c.hasAnchor(v.ID) {
			add("spotlight", args{"anchor": v.ID}, 0)
		}
		add("caption", args{"text": tourCaption(v), "style": "lower"}, holdMS)
		add("clear", args{}, 0)
		if slices.Contains([]string{"sheet", "popover", "window"}, v.Kind) && !c.opensUnder(v, set) {
			add("dismiss", args{"surface": v.ID}, 0)
		}
		s.Steps[first].skip = len(s.Steps) - first - 1
	}
	if on != nil {
		onList(plainList)
	}
	add("dismiss", args{}, 0)
	return s
}

// under reports whether v is id or below it.
func (c *Catalog) under(v Surface, id string) bool {
	for range c.Surfaces { // a parent loop ends here
		if v.ID == id {
			return true
		}
		if v.Parent == "" {
			return false
		}
		p, err := c.surface(v.Parent)
		if err != nil {
			return false
		}
		v = p
	}
	return false
}

// opensUnder reports whether the next surface the tour visits lies inside v, so
// closing v would only have it opened again.
func (c *Catalog) opensUnder(v Surface, set tourSet) bool {
	i := slices.IndexFunc(c.Surfaces, func(s Surface) bool { return s.ID == v.ID })
	for _, next := range c.Surfaces[i+1:] {
		if set.takes(next) {
			return c.under(next, v.ID)
		}
	}
	return false
}

func tourCaption(s Surface) string {
	text := s.Title
	if sum := strings.TrimSpace(s.Summary); sum != "" {
		text += ": " + sum
	}
	if text == "" {
		text = s.ID
	}
	if utf8.RuneCountInString(text) > maxCaption {
		text = string([]rune(text)[:maxCaption])
	}
	return text
}

func cmdTour(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("tour")
	labs := fs.Bool("labs", false, "only the opt-in and off-by-default features")
	all := fs.Bool("all", false, "every surface")
	record := fs.String("record", "", "record the tour into out/NAME")
	hold := fs.Int("hold-ms", 2500, "how long each surface stays")
	speed := fs.Float64("speed", 1, "divide every hold and animation by this")
	show := fs.Bool("print", false, "print the scenario and send nothing")
	if _, err := t.parse(fs, argv, 0, 0); err != nil {
		return nil, err
	}
	if *labs && *all {
		return nil, usagef("tour: --labs and --all are exclusive")
	}
	c, err := t.catalog()
	if err != nil {
		return nil, err
	}
	set := tourPlain
	switch {
	case *labs:
		set = tourLabs
	case *all:
		set = tourAll
	}
	// Checked here so that --print refuses what the play would.
	if err := checkSpeed(*speed); err != nil {
		return nil, err
	}
	if *record != "" {
		if err := checkFileName(*record); err != nil {
			return nil, err
		}
	}
	s := buildTour(c, set, *hold)
	if err := s.check(c); err != nil {
		return nil, usageError{err.Error()} // the hold is all a command line can get wrong
	}
	if *show {
		raw, err := json.Marshal(s, json.Deterministic(true))
		return pretty(jsontext.Value(raw)), err
	}
	res, err := t.playScenario(ctx, s, *record, *speed, false)
	// The recording is whole, but a tour that left surfaces out has not shown
	// what was asked, and says so in its exit code too.
	if rep, ok := res.(playReport); ok && err == nil && len(rep.Skipped) > 0 {
		err = fmt.Errorf("the tour played to its end, but %d surfaces were not there to show", len(rep.Skipped))
	}
	return res, err
}
