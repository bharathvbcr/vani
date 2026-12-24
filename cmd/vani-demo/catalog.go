package main

import (
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// catalogJSON is the list of everything the demo app can show, set or run. The
// app's own catalog is pinned to this file by a Swift test.
//
//go:embed catalog.json
var catalogJSON []byte

type Surface struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Group   string `json:"group"`
	Kind    string `json:"kind"`
	Labs    bool   `json:"labs"`
	Summary string `json:"summary"`
	Parent  string `json:"parent,omitempty"`
}

type Control struct {
	ID      string   `json:"id"`
	Surface string   `json:"surface"`
	Type    string   `json:"type"`
	Values  []string `json:"values,omitempty"`
	Labs    bool     `json:"labs"`
}

type Action struct {
	ID      string `json:"id"`
	Surface string `json:"surface"`
	Summary string `json:"summary"`
	Labs    bool   `json:"labs"`
}

// Anchor is a named place on a surface: a spotlight or cursor target, and when
// its kind is "region" also something that scrolls.
type Anchor struct {
	ID      string `json:"id"`
	Surface string `json:"surface"`
	Kind    string `json:"kind"`
}

type Catalog struct {
	Version  int       `json:"version"`
	Surfaces []Surface `json:"surfaces"`
	Controls []Control `json:"controls"`
	Actions  []Action  `json:"actions"`
	Anchors  []Anchor  `json:"anchors"`
}

const catalogVersion = 1

var (
	catalogID    = regexp.MustCompile(`^[a-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*$`)
	surfaceKinds = []string{"pane", "view", "sheet", "popover", "window", "section"}
	controlTypes = []string{"choice", "toggle", "text", "number"}
)

var embeddedCatalog = sync.OnceValues(func() (*Catalog, error) { return parseCatalog(catalogJSON) })

// parseCatalog reads and checks a catalog. A scenario is only as well checked as
// the catalog it is checked against, so a dangling parent or a repeated id is an
// error here.
func parseCatalog(raw []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	if c.Version != catalogVersion {
		return nil, fmt.Errorf("catalog: version %d, this vani-demo knows %d", c.Version, catalogVersion)
	}
	return &c, c.check()
}

func (c *Catalog) check() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("catalog: "+format, a...)) }
	if len(c.Surfaces) == 0 {
		bad("no surfaces")
	}
	surfaces := map[string]bool{}
	for _, s := range c.Surfaces {
		switch {
		case !catalogID.MatchString(s.ID):
			bad("surface id %q", s.ID)
		case surfaces[s.ID]:
			bad("surface %s is listed twice", s.ID)
		case !slices.Contains(surfaceKinds, s.Kind):
			bad("surface %s has kind %q", s.ID, s.Kind)
		}
		surfaces[s.ID] = true
	}
	for _, s := range c.Surfaces {
		if s.Parent != "" && !surfaces[s.Parent] {
			bad("surface %s has unknown parent %q", s.ID, s.Parent)
		}
	}
	controls := map[string]bool{}
	for _, k := range c.Controls {
		switch {
		case !catalogID.MatchString(k.ID):
			bad("control id %q", k.ID)
		case controls[k.ID]:
			bad("control %s is listed twice", k.ID)
		case !surfaces[k.Surface]:
			bad("control %s is on unknown surface %q", k.ID, k.Surface)
		case !slices.Contains(controlTypes, k.Type):
			bad("control %s has type %q", k.ID, k.Type)
		}
		controls[k.ID] = true
	}
	actions := map[string]bool{}
	for _, a := range c.Actions {
		switch {
		case !catalogID.MatchString(a.ID):
			bad("action id %q", a.ID)
		case actions[a.ID]:
			bad("action %s is listed twice", a.ID)
		case !surfaces[a.Surface]:
			bad("action %s is on unknown surface %q", a.ID, a.Surface)
		}
		actions[a.ID] = true
	}
	anchors := map[string]bool{}
	for _, a := range c.Anchors {
		switch {
		case !catalogID.MatchString(a.ID):
			bad("anchor id %q", a.ID)
		case anchors[a.ID]:
			bad("anchor %s is listed twice", a.ID)
		case !surfaces[a.Surface]:
			bad("anchor %s is on unknown surface %q", a.ID, a.Surface)
		case a.Kind != "anchor" && a.Kind != "region":
			bad("anchor %s has kind %q", a.ID, a.Kind)
		}
		anchors[a.ID] = true
	}
	return errors.Join(errs...)
}

func (c *Catalog) surface(id string) (Surface, error) {
	if i := slices.IndexFunc(c.Surfaces, func(s Surface) bool { return s.ID == id }); i >= 0 {
		return c.Surfaces[i], nil
	}
	return Surface{}, unknownID("surface", id, ids(c.Surfaces, func(s Surface) string { return s.ID }))
}

func (c *Catalog) control(id string) (Control, error) {
	if i := slices.IndexFunc(c.Controls, func(k Control) bool { return k.ID == id }); i >= 0 {
		return c.Controls[i], nil
	}
	return Control{}, unknownID("control", id, ids(c.Controls, func(k Control) string { return k.ID }))
}

func (c *Catalog) action(id string) (Action, error) {
	if i := slices.IndexFunc(c.Actions, func(a Action) bool { return a.ID == id }); i >= 0 {
		return c.Actions[i], nil
	}
	return Action{}, unknownID("action", id, ids(c.Actions, func(a Action) string { return a.ID }))
}

func (c *Catalog) hasAnchor(id string) bool {
	return slices.ContainsFunc(c.Anchors, func(a Anchor) bool { return a.ID == id })
}

func (c *Catalog) anchor(id string) error {
	if c.hasAnchor(id) {
		return nil
	}
	return unknownID("anchor", id, ids(c.Anchors, func(a Anchor) string { return a.ID }))
}

// region is an anchor that scrolls.
func (c *Catalog) region(id string) error {
	regions := slices.DeleteFunc(slices.Clone(c.Anchors), func(a Anchor) bool { return a.Kind != "region" })
	if slices.ContainsFunc(regions, func(a Anchor) bool { return a.ID == id }) {
		return nil
	}
	return unknownID("region", id, ids(regions, func(a Anchor) string { return a.ID }))
}

func ids[T any](list []T, id func(T) string) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = id(v)
	}
	return out
}

// unknownID names the ids that share the most leading text, so a typo is fixed
// without printing the catalog.
func unknownID(kind, id string, known []string) error {
	near := slices.Clone(known)
	common := func(k string) int {
		n := 0
		for n < len(k) && n < len(id) && k[n] == id[n] {
			n++
		}
		return n
	}
	slices.SortStableFunc(near, func(a, b string) int { return common(b) - common(a) })
	near = near[:min(len(near), 3)]
	if len(near) == 0 || common(near[0]) == 0 {
		return fmt.Errorf("unknown %s %q", kind, id)
	}
	return fmt.Errorf("unknown %s %q (near: %s)", kind, id, strings.Join(near, ", "))
}

func (c *Catalog) text() string {
	var b strings.Builder
	labs := func(on bool) string {
		if on {
			return " [labs]"
		}
		return ""
	}
	fmt.Fprintf(&b, "%d surfaces, %d controls, %d actions, %d anchors\n", len(c.Surfaces), len(c.Controls), len(c.Actions), len(c.Anchors))
	for _, s := range c.Surfaces {
		fmt.Fprintf(&b, "%-8s %-36s %s%s\n", s.Kind, s.ID, s.Title, labs(s.Labs))
	}
	for _, k := range c.Controls {
		fmt.Fprintf(&b, "%-8s %-36s %s%s\n", k.Type, k.ID, strings.Join(k.Values, "|"), labs(k.Labs))
	}
	for _, a := range c.Actions {
		fmt.Fprintf(&b, "%-8s %-36s %s%s\n", "action", a.ID, a.Summary, labs(a.Labs))
	}
	return b.String()
}
