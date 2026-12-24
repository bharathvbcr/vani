// Command vani-demo drives the Vani Apply demo app: it sets up a throwaway root
// of invented data, starts the demo bundle on it, sends control requests, and
// plays scenarios while the app records itself. It never reads the owner's
// config, state or answer bank.
//
// The same binary is installed in the root as bin/vani, the only CLI the demo
// app runs. Started under that name it is the shim (shim.go): local commands go
// to the real vani with the network denied, paid and network commands get
// scripted answers, and everything else is refused.
package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Exit codes. A caller script tells "the app said no" from "the app is not
// there" without reading the text.
const (
	exitOK          = 0
	exitFailed      = 1
	exitUsage       = 2
	exitNotRunning  = 3
	exitRefused     = 4 // the app answered ok:false
	exitTimeout     = 5
	exitInterrupted = 130
)

func main() {
	if isShimName(os.Args[0]) {
		os.Exit(shimMain(os.Args[1:]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// isShimName reports whether the binary was started as "vani".
func isShimName(argv0 string) bool {
	return strings.TrimSuffix(filepath.Base(argv0), ".exe") == "vani"
}

// usageError is a mistake in the command line (exit 2).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

// tool is one invocation.
type tool struct {
	out, err io.Writer
	root     string // absolute, not yet checked
	json     bool
	catalog  func() (*Catalog, error)
}

type command struct {
	name, args, help string
	run              func(context.Context, *tool, []string) (any, error)
}

func commands() []command {
	return []command{
		{"setup", "[--reset] [--vani PATH]", "create the demo root and seed invented data", cmdSetup},
		{"launch", "[--app PATH] [--activate]", "start the demo app on the root, in the background", cmdLaunch},
		{"status", "", "root, app, window and recorder state", cmdStatus},
		{"catalog", "[--live]", "every surface, control, action and anchor", cmdCatalog},
		{"show", "SURFACE [--job KEY]", "open a pane, view, sheet or popover", cmdShow},
		{"dismiss", "[SURFACE]", "close one surface, or every sheet and popover", cmdDismiss},
		{"set", "CONTROL VALUE [--typing-ms N]", "set a picker, toggle, text or number", cmdSet},
		{"act", "ACTION", "run a named action", cmdAct},
		{"select", "KEY|INDEX", "select a job", cmdSelect},
		{"scroll", "REGION top|end|0..1|ANCHOR [--duration-ms N]", "scroll a region", cmdScroll},
		{"caption", "TEXT [--style lower|title] [--duration-ms N]", "show a caption", cmdCaption},
		{"spotlight", "ANCHOR [--duration-ms N]", "highlight an anchor", cmdSpotlight},
		{"cursor", "ANCHOR [--click]", "move the drawn cursor", cmdCursor},
		{"clear", "", "remove caption, spotlight and cursor", cmdClear},
		{"window", "WIDTH HEIGHT", "resize the window", cmdWindow},
		{"appearance", "light|dark|system", "switch the appearance", cmdAppearance},
		{"wait", "idle|loaded|surface [SURFACE] [--timeout-ms N]", "wait for the app", cmdWait},
		{"snap", "NAME | --all", "save a picture of the window, or one of every surface", cmdSnap},
		{"record", "start NAME [--fps N] [--codec h264|hevc] | stop | status", "record the window", cmdRecord},
		{"call", "OP [JSON]", "send one raw control request", cmdCall},
		{"play", "SCENARIO|FILE [--record NAME] [--speed N] [--dry-run]", "check and play a scenario", cmdPlay},
		{"tour", "[--labs|--all] [--record NAME] [--hold-ms N] [--print]", "play a tour built from the catalog", cmdTour},
		{"scenarios", "list | check [FILE...]", "list or check scenarios", cmdScenarios},
		{"reset", "", "delete the demo root", cmdReset},
		{"quit", "", "quit the demo app", cmdQuit},
	}
}

func run(ctx context.Context, args []string, out, errw io.Writer) int {
	t := &tool{out: out, err: errw, catalog: embeddedCatalog}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printUsage(errw)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	for _, c := range commands() {
		if c.name != args[0] {
			continue
		}
		res, err := c.run(ctx, t, args[1:])
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(errw, "usage: vani-demo %s %s\n  %s\n", c.name, c.args, c.help)
			return exitOK
		}
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("interrupted: %w", err)
		}
		return t.finish(ctx, res, err)
	}
	return t.finish(ctx, nil, usagef("unknown command %q (vani-demo help lists them)", args[0]))
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: vani-demo COMMAND [--root DIR] [--json] ...")
	for _, c := range commands() {
		fmt.Fprintf(w, "  %-10s %-55s %s\n", c.name, c.args, c.help)
	}
	fmt.Fprintln(w, "exit: 0 ok, 1 failed, 2 usage, 3 app not running, 4 refused by the app, 5 timeout, 130 interrupted")
}

// envelope is what --json prints, for a failure as for a success. A result
// beside an error is what had been done before it (a partial snap --all).
type envelope struct {
	OK     bool   `json:"ok"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
	Result any    `json:"result,omitempty"`
}

func (t *tool) finish(ctx context.Context, res any, err error) int {
	code, name := classify(ctx, err)
	if t.json {
		env := envelope{OK: err == nil, Result: res}
		if err != nil {
			env.Code, env.Error = name, err.Error()
		}
		b, merr := json.Marshal(env, jsontext.WithIndent("  "), json.Deterministic(true))
		if merr != nil {
			fmt.Fprintf(t.err, "vani-demo: encode the reply: %v\n", merr)
			return exitFailed
		}
		if _, werr := fmt.Fprintf(t.out, "%s\n", b); werr != nil {
			return exitFailed
		}
		return code
	}
	if res != nil {
		if werr := printText(t.out, res); werr != nil {
			fmt.Fprintf(t.err, "vani-demo: %v\n", werr)
			return exitFailed
		}
	}
	if err != nil {
		fmt.Fprintf(t.err, "vani-demo: %v\n", err)
	}
	return code
}

func classify(ctx context.Context, err error) (int, string) {
	var ce *controlError
	var ue usageError
	switch {
	case err == nil:
		return exitOK, ""
	case ctx.Err() != nil:
		return exitInterrupted, "interrupted"
	case errors.As(err, &ue):
		return exitUsage, "usage"
	case errors.Is(err, errNotRunning):
		return exitNotRunning, "not_running"
	case errors.As(err, &ce):
		if ce.Code == "timeout" {
			return exitTimeout, ce.Code
		}
		return exitRefused, ce.Code
	case errors.Is(err, context.DeadlineExceeded):
		return exitTimeout, "timeout"
	}
	return exitFailed, "failed"
}

// texter is a result with its own plain-text form.
type texter interface{ text() string }

func printText(w io.Writer, res any) error {
	switch r := res.(type) {
	case texter:
		_, err := fmt.Fprintln(w, strings.TrimRight(r.text(), "\n"))
		return err
	case string:
		_, err := fmt.Fprintln(w, r)
		return err
	}
	b, err := json.Marshal(res, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	if s := string(b); s != "{}" && s != "null" {
		_, err = fmt.Fprintln(w, s)
	}
	return err
}

// flags is a command's flag set with the two flags every command takes.
func (t *tool) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&t.root, "root", t.root, "demo root (default: VaniDemo/default in the caches directory)")
	fs.BoolVar(&t.json, "json", t.json, "one JSON object on stdout")
	return fs
}

var negativeNumber = regexp.MustCompile(`^-[0-9]*\.?[0-9]+$`)

// parse reads flags wherever they stand among the positionals (the flag package
// stops at the first one) and wants between min and max positionals; max < 0 is
// no limit. A negative number is a value, not a flag, and "--" ends the flags.
func (t *tool) parse(fs *flag.FlagSet, args []string, min, max int) ([]string, error) {
	pos, err := interleaved(fs, args)
	if err != nil {
		return nil, err
	}
	if len(pos) < min {
		return nil, usagef("%s: missing argument (vani-demo %s -h)", fs.Name(), fs.Name())
	}
	if max >= 0 && len(pos) > max {
		return nil, usagef("%s: unexpected argument %q", fs.Name(), pos[max])
	}
	if t.root, err = resolveRoot(t.root); err != nil {
		return nil, err
	}
	return pos, nil
}

// interleaved parses flags and positionals in any order.
func interleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		if args[0] == "--" {
			pos = append(pos, args[1:]...)
			break
		}
		if !strings.HasPrefix(args[0], "-") || args[0] == "-" || negativeNumber.MatchString(args[0]) {
			pos, args = append(pos, args[0]), args[1:]
			continue
		}
		before := len(args)
		// One flag at a time, so a positional after it is not taken for the end.
		n := 1
		if takesValue(fs, args[0]) && len(args) > 1 {
			n = 2
		}
		if err := fs.Parse(args[:n]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usagef("%s: %v", fs.Name(), err)
		}
		args = args[n:]
		if len(args) >= before {
			return nil, usagef("%s: cannot read %q", fs.Name(), args[0])
		}
	}
	return pos, nil
}

func takesValue(fs *flag.FlagSet, arg string) bool {
	name := strings.TrimLeft(arg, "-")
	if strings.Contains(name, "=") {
		return false
	}
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !b.IsBoolFlag()
}
