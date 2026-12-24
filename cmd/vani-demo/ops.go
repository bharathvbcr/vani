package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

// args are one control request's arguments. The commands, the scenario
// validator and the tour all build and check them here, so what a scenario may
// say and what the command line may say cannot drift.
type args map[string]any

const (
	maxTextBytes   = 8 << 10
	maxOpDuration  = 60 * time.Second
	maxWaitTimeout = 120 * time.Second
)

// The app's own limits (DemoDispatcher.swift). A looser one here would pass a
// scenario's check and fail the play half way.
const (
	maxCaption = 280
	maxTyping  = 30 * time.Second
	minWidth   = 640
	maxWidth   = 5120
	minHeight  = 480
	maxHeight  = 2880
)

// opSpec is what one op takes. check runs after the names and types are known
// to be right.
type opSpec struct {
	required, optional []string
	check              func(c *Catalog, a args) error
	// scenario ops may stand in a scenario; the rest belong to the player (the
	// recorder) or make no sense inside one.
	scenario bool
}

var opSpecs = map[string]opSpec{
	"hello": {}, "catalog": {}, "state": {}, "quit": {}, "record.status": {},
	// The app judges a take before it gives it its name. What it cannot know is
	// that the play broke off (partial), or how long the play was (at_least_s).
	"record.stop": {optional: []string{"partial", "at_least_s"}, check: func(_ *Catalog, a args) error {
		if n, ok := a.num("at_least_s"); ok && !(n >= 0 && n <= 3600) {
			return errors.New("at_least_s must be from 0 to 3600")
		}
		return nil
	}},
	"show": {required: []string{"surface"}, optional: []string{"job"}, scenario: true, check: func(c *Catalog, a args) error {
		if _, err := c.surface(a.str("surface")); err != nil {
			return err
		}
		return a.checkJob()
	}},
	"dismiss": {optional: []string{"surface"}, scenario: true, check: func(c *Catalog, a args) error {
		if _, ok := a["surface"]; !ok {
			return nil
		}
		_, err := c.surface(a.str("surface"))
		return err
	}},
	"set": {required: []string{"control", "value"}, optional: []string{"typing_ms"}, scenario: true, check: checkSet},
	"act": {required: []string{"action"}, scenario: true, check: func(c *Catalog, a args) error {
		_, err := c.action(a.str("action"))
		return err
	}},
	"select": {required: []string{"job"}, scenario: true, check: func(_ *Catalog, a args) error { return a.checkJob() }},
	"scroll": {required: []string{"region", "to"}, optional: []string{"duration_ms"}, scenario: true, check: checkScroll},
	"caption": {required: []string{"text"}, optional: []string{"style", "duration_ms"}, scenario: true, check: func(_ *Catalog, a args) error {
		if n := utf8.RuneCountInString(a.str("text")); n == 0 || n > maxCaption {
			return fmt.Errorf("text is %d characters, want 1 to %d", n, maxCaption)
		}
		return a.oneOf("style", "lower", "title")
	}},
	"spotlight": {required: []string{"anchor"}, optional: []string{"duration_ms"}, scenario: true, check: checkAnchor},
	"cursor":    {required: []string{"anchor"}, optional: []string{"click"}, scenario: true, check: checkAnchor},
	"clear":     {scenario: true},
	"window": {required: []string{"width", "height"}, scenario: true, check: func(_ *Catalog, a args) error {
		for _, d := range []struct {
			name     string
			min, max float64
		}{{"width", minWidth, maxWidth}, {"height", minHeight, maxHeight}} {
			if n, _ := a.num(d.name); n < d.min || n > d.max || n != math.Trunc(n) {
				return fmt.Errorf("%s must be a whole number from %.0f to %.0f", d.name, d.min, d.max)
			}
		}
		return nil
	}},
	"appearance": {required: []string{"mode"}, scenario: true, check: func(_ *Catalog, a args) error {
		return a.oneOf("mode", "light", "dark", "system")
	}},
	"activate": {scenario: true},
	"wait":     {required: []string{"until"}, optional: []string{"surface", "timeout_ms"}, scenario: true, check: checkWait},
	"snapshot": {required: []string{"name"}, scenario: true, check: func(_ *Catalog, a args) error { return checkFileName(a.str("name")) }},
	"record.start": {required: []string{"name"}, optional: []string{"fps", "codec"}, check: func(_ *Catalog, a args) error {
		if fps, ok := a.num("fps"); ok && (fps < 1 || fps > 60 || fps != math.Trunc(fps)) {
			return errors.New("fps must be a whole number from 1 to 60")
		}
		if err := a.oneOf("codec", "h264", "hevc"); err != nil {
			return err
		}
		return checkFileName(a.str("name"))
	}},
}

// argKinds is the JSON type of each argument, whatever op it is on.
var argKinds = map[string]string{
	"surface": "string", "control": "string", "action": "string", "region": "string", "text": "string",
	"style": "string", "anchor": "string", "mode": "string", "until": "string", "name": "string", "codec": "string",
	"click": "bool", "duration_ms": "number", "typing_ms": "number", "timeout_ms": "number", "width": "number",
	"height": "number", "fps": "number", "partial": "bool", "at_least_s": "number",
	// value, job and to take more than one type: their op's check settles it.
}

// checkOp says whether a request could be sent as it is.
func checkOp(c *Catalog, op string, a args) error {
	spec, ok := opSpecs[op]
	if !ok {
		return fmt.Errorf("unknown op %q", op)
	}
	for _, k := range spec.required {
		if _, ok := a[k]; !ok {
			return fmt.Errorf("%s: needs %q", op, k)
		}
	}
	for k, v := range a {
		if !slices.Contains(spec.required, k) && !slices.Contains(spec.optional, k) {
			return fmt.Errorf("%s: takes no %q", op, k)
		}
		if want := argKinds[k]; want != "" && kindOf(v) != want {
			return fmt.Errorf("%s: %q must be a %s", op, k, want)
		}
	}
	for k, most := range map[string]time.Duration{"duration_ms": maxOpDuration, "typing_ms": maxTyping, "timeout_ms": maxWaitTimeout} {
		if n, ok := a.num(k); ok && (n < 0 || n > float64(most.Milliseconds()) || n != math.Trunc(n)) {
			return fmt.Errorf("%s: %q must be a whole number from 0 to %d", op, k, most.Milliseconds())
		}
	}
	if spec.check != nil {
		if err := spec.check(c, a); err != nil {
			return fmt.Errorf("%s: %w", op, err)
		}
	}
	return nil
}

func kindOf(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "bool"
	case float64, int:
		return "number"
	}
	return "other"
}

func (a args) str(k string) string { s, _ := a[k].(string); return s }

func (a args) num(k string) (float64, bool) {
	switch n := a[k].(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

func (a args) oneOf(k string, values ...string) error {
	v, given := a[k]
	if !given {
		return nil
	}
	if s, ok := v.(string); !ok || !slices.Contains(values, s) {
		return fmt.Errorf("%s must be one of %v", k, values)
	}
	return nil
}

// checkJob is a posting key or a 1-based index.
func (a args) checkJob() error {
	v, given := a["job"]
	if !given {
		return nil
	}
	if s, ok := v.(string); ok && s != "" && len(s) <= 512 {
		return nil
	}
	if n, ok := a.num("job"); ok && n >= 1 && n == math.Trunc(n) && n <= 1e6 {
		return nil
	}
	return errors.New("job must be a posting key or an index from 1")
}

func checkAnchor(c *Catalog, a args) error { return c.anchor(a.str("anchor")) }

func checkSet(c *Catalog, a args) error {
	k, err := c.control(a.str("control"))
	if err != nil {
		return err
	}
	_, typed := a["typing_ms"]
	if typed && k.Type != "text" {
		return fmt.Errorf("%s is a %s; typing_ms is for text", k.ID, k.Type)
	}
	kind := kindOf(a["value"])
	switch k.Type {
	case "toggle":
		if kind != "bool" {
			return fmt.Errorf("%s is a toggle: value must be true or false", k.ID)
		}
	case "number":
		n, _ := a.num("value")
		if kind != "number" || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("%s takes a number", k.ID)
		}
	case "text":
		if kind != "string" || len(a.str("value")) > maxTextBytes {
			return fmt.Errorf("%s takes text of at most %d bytes", k.ID, maxTextBytes)
		}
	case "choice":
		if kind != "string" {
			return fmt.Errorf("%s takes one of its values", k.ID)
		}
		// A choice without listed values gets them from the data; the app
		// refuses one it does not have.
		if len(k.Values) > 0 && !slices.Contains(k.Values, a.str("value")) {
			return fmt.Errorf("%s: %q is not one of %v", k.ID, a.str("value"), k.Values)
		}
	}
	return nil
}

func checkScroll(c *Catalog, a args) error {
	if err := c.region(a.str("region")); err != nil {
		return err
	}
	if n, ok := a.num("to"); ok {
		if !(n >= 0 && n <= 1) {
			return errors.New("to must be from 0 to 1, top, end or an anchor")
		}
		return nil
	}
	switch to := a.str("to"); to {
	case "top", "end":
		return nil
	default:
		return c.anchor(to)
	}
}

func checkWait(c *Catalog, a args) error {
	if err := a.oneOf("until", "idle", "surface", "loaded"); err != nil {
		return err
	}
	_, given := a["surface"]
	if a.str("until") == "surface" && !given {
		return errors.New("until surface needs a surface")
	}
	if given {
		_, err := c.surface(a.str("surface"))
		return err
	}
	return nil
}

// appOpLimit is the app's own bound on an op that waits for its screen
// (DemoDispatcher.swift, Limits.total; a test holds the two together). The app must
// be the one to give up: a client that does first loses the connection, and the
// reason with it.
const (
	appOpLimit = 45 * time.Second
	actTimeout = appOpLimit + 15*time.Second
)

// opTimeout is how long a reply may take: the op's own time on screen, plus the
// app's bounded work after it.
func opTimeout(op string, a args) time.Duration {
	t := actTimeout
	switch op {
	case "hello", "catalog", "state", "quit", "record.status":
		return callTimeout
	case "record.stop":
		return stopTimeout
	case "wait":
		t = 30 * time.Second // the app's own limit when none is given
		if n, ok := a.num("timeout_ms"); ok {
			t = time.Duration(n) * time.Millisecond
		}
		return t + 5*time.Second
	}
	for _, k := range []string{"duration_ms", "typing_ms"} {
		if n, ok := a.num(k); ok {
			t += time.Duration(n) * time.Millisecond
		}
	}
	return t
}

// controlValue reads a command-line value as the control's type.
func controlValue(k Control, s string) (any, error) {
	switch k.Type {
	case "toggle":
		switch s {
		case "true", "on", "yes":
			return true, nil
		case "false", "off", "no":
			return false, nil
		}
		return nil, usagef("%s is a toggle: want on or off", k.ID)
	case "number":
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, usagef("%s takes a number, not %q", k.ID, s)
		}
		return n, nil
	}
	return s, nil
}

// jobRef is an index when it is all digits, else a posting key.
func jobRef(s string) any {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return s
}

func parseArgs(raw string) (args, error) {
	if raw == "" {
		return nil, nil
	}
	var a args
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, usagef("arguments are not a JSON object: %v", err)
	}
	return a, nil
}

// pretty is a control result as text.
type pretty jsontext.Value

func (p pretty) MarshalJSONTo(e *jsontext.Encoder) error {
	if len(p) == 0 {
		return e.WriteToken(jsontext.Null)
	}
	return e.WriteValue(jsontext.Value(p))
}

func (p pretty) text() string {
	v := jsontext.Value(slices.Clone(p))
	if len(v) == 0 || string(v) == "{}" {
		return "ok"
	}
	if err := v.Indent(); err != nil {
		return string(p)
	}
	return string(v)
}
