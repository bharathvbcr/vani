// Package agentcli runs a coding-agent CLI headless as a Manvi llm.Provider:
// Claude Code (`claude -p`) or Antigravity (`agy -p`). One request becomes one
// process: the system prompt and the conversation go in, one settled reply
// comes out as a single text chunk.
//
// The child never inherits this process's environment. It gets HOME, USER,
// LOGNAME, TMPDIR, LANG, a fixed PATH and (Claude Code only) CLAUDE_CONFIG_DIR,
// so an API key in vani's environment (anthropic-account exec puts one there)
// is never billed by the CLI, which signs in with the user's own login. It runs
// in a fresh empty directory with tools, sessions, settings, MCP servers and
// slash commands off, and it is killed with its process group at the timeout.
package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/exefile"
)

// The CLIs this package can drive, by their provider name.
const (
	ClaudeCode  = "claude-code"
	Antigravity = "antigravity"
)

// Kinds lists every CLI provider name, in display order.
func Kinds() []string { return []string{ClaudeCode, Antigravity} }

// IsKind reports whether name is a CLI provider this package drives.
func IsKind(name string) bool { return slices.Contains(Kinds(), name) }

// Bounds on one call.
const (
	DefaultTimeout = 150 * time.Second
	MaxTimeout     = 10 * time.Minute
	// MaxOutputBytes bounds what the CLI may print. Its JSON envelope carries
	// usage and bookkeeping besides the answer, so this is well above any reply.
	MaxOutputBytes = 4 << 20
	// MaxPromptBytes bounds the prompt. Antigravity takes it as one argv entry
	// and macOS bounds the whole argv and environment at 1 MiB.
	MaxPromptBytes = 768 << 10
	// maxErrText bounds how much CLI output an error message quotes.
	maxErrText = 400
)

// Error codes, for a caller that maps them onto its own reply codes.
const (
	CodeNotInstalled = "not_installed"
	CodeNotLoggedIn  = "not_logged_in"
	CodeTimeout      = "timeout"
	CodeProvider     = "provider"
	CodeBadOutput    = "bad_output"
	CodeBadRequest   = "bad_request"
)

// Error is a failure with a code saying what kind it is.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// CodeOf is err's code, or CodeProvider for an error this package did not make.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout
	}
	return CodeProvider
}

func fail(code, format string, args ...any) error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

// Options configures one provider.
type Options struct {
	// Kind is ClaudeCode or Antigravity.
	Kind string
	// Binary is the CLI's absolute path; empty finds it (Resolve).
	Binary string
	// ConfigDir is Claude Code's CLAUDE_CONFIG_DIR, the folder holding the
	// login to use. Empty means the CLAUDE_CONFIG_DIR this process has, if any,
	// else the CLI's default (~/.claude). Ignored for Antigravity.
	ConfigDir string
	// Model is the model a request with no model of its own runs on; empty
	// leaves the choice to the CLI.
	Model string
	// Timeout bounds one call; zero means DefaultTimeout.
	Timeout time.Duration
	// Home is the user's home folder; empty means os.UserHomeDir.
	Home string
	// Getenv reads this process's environment (a seam for tests); nil is os.Getenv.
	Getenv func(string) string
}

// Provider is one CLI behind Manvi's llm.Provider seam.
type Provider struct {
	opt       Options
	bin       string
	home      string
	run       runner
	probe     func(ctx context.Context, bin string, env []string) agyTransport
	agyMu     sync.Mutex
	agyProbed bool
	agyMode   agyTransport
}

// agyTransport is how an Antigravity invocation passes its prompt to agy.
type agyTransport int

const (
	agyTransportArgv agyTransport = iota
	agyTransportStdin
	agyTransportStdinFlag
	agyTransportPromptFile
	agyTransportPrintFile
)

const agyProbeTimeout = 5 * time.Second

// runner starts one CLI process. It is replaced in tests.
type runner func(ctx context.Context, inv invocation) (stdout, stderr []byte, err error)

type invocation struct {
	bin     string
	args    []string
	env     []string
	dir     string
	stdin   []byte
	timeout time.Duration
}

// New checks opt and finds the CLI. A CLI that is not installed is an *Error
// with CodeNotInstalled naming where it looked.
func New(opt Options) (*Provider, error) {
	if !IsKind(opt.Kind) {
		return nil, fail(CodeBadRequest, "agentcli: unknown provider %q (want one of %v)", opt.Kind, Kinds())
	}
	if opt.Getenv == nil {
		opt.Getenv = os.Getenv
	}
	switch {
	case opt.Timeout == 0:
		opt.Timeout = DefaultTimeout
	case opt.Timeout < 0 || opt.Timeout > MaxTimeout:
		return nil, fail(CodeBadRequest, "agentcli: timeout %v is outside (0, %v]", opt.Timeout, MaxTimeout)
	}
	if opt.Model != "" && !modelRE.MatchString(opt.Model) {
		return nil, fail(CodeBadRequest, "agentcli: model %q is not a model id", opt.Model)
	}
	home := opt.Home
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, fail(CodeBadRequest, "agentcli: no home folder: %v", err)
		}
		home = h
	}
	bin, err := Resolve(opt.Kind, opt.Binary, home, opt.Getenv)
	if err != nil {
		return nil, err
	}
	return &Provider{opt: opt, bin: bin, home: home, run: runProcess}, nil
}

// Binary is the CLI this provider runs.
func (p *Provider) Binary() string { return p.bin }

// envBinary is the variable that names a CLI's path ahead of the usual places.
func envBinary(kind string) string {
	if kind == ClaudeCode {
		return "VANI_CLAUDE_BIN"
	}
	return "VANI_AGY_BIN"
}

// Resolve finds kind's CLI: explicit (a configured path) first, then the
// VANI_CLAUDE_BIN / VANI_AGY_BIN variable, then the places each installer puts
// it, then PATH. Claude Code's own install keeps its real binary under
// ~/.local/share/claude/versions/<version>; the newest one there is preferred
// over a ~/.local/bin/claude that may be a shell wrapper needing a login shell.
// An explicit or variable path that is not an executable file is an error, not
// a reason to look elsewhere.
func Resolve(kind, explicit, home string, getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, named := range []struct{ src, path string }{{"the configured path", explicit}, {envBinary(kind), getenv(envBinary(kind))}} {
		if named.path == "" {
			continue
		}
		if !filepath.IsAbs(named.path) {
			return "", fail(CodeNotInstalled, "agentcli: %s %q is not an absolute path", named.src, named.path)
		}
		if !executable(named.path) {
			return "", fail(CodeNotInstalled, "agentcli: %s %q is not an executable file", named.src, named.path)
		}
		return named.path, nil
	}
	var looked []string
	try := func(p string) (string, bool) {
		if p == "" {
			return "", false
		}
		looked = append(looked, p)
		return p, executable(p)
	}
	switch kind {
	case ClaudeCode:
		if p, ok := try(newestVersion(filepath.Join(home, ".local", "share", "claude", "versions"))); ok {
			return p, nil
		}
		for _, p := range []string{
			filepath.Join(home, ".claude", "local", exeName("claude")),
			filepath.Join(home, ".local", "bin", exeName("claude")),
			"/opt/homebrew/bin/claude",
			"/usr/local/bin/claude",
		} {
			if q, ok := try(p); ok {
				return q, nil
			}
		}
	case Antigravity:
		for _, p := range []string{
			filepath.Join(home, ".local", "bin", exeName("agy")),
			"/opt/homebrew/bin/agy",
			"/usr/local/bin/agy",
		} {
			if q, ok := try(p); ok {
				return q, nil
			}
		}
	}
	name := map[string]string{ClaudeCode: "claude", Antigravity: "agy"}[kind]
	if p, err := lookPath(name); err == nil && filepath.IsAbs(p) {
		return p, nil
	}
	looked = append(looked, name+" on PATH")
	return "", fail(CodeNotInstalled, "agentcli: %s is not installed (looked at %s; set %s or the configured path)", kind, strings.Join(looked, ", "), envBinary(kind))
}

// lookPath finds a command on PATH (a seam for tests).
var lookPath = exec.LookPath

// executable reports whether p is a program Resolve may return (exefile.Is).
// On Windows that is a file named .exe: Claude Code's Windows installer puts
// its launcher at ~/.local/bin/claude.exe, and the files in its versions folder
// have no extension, so they are never chosen there.
func executable(p string) bool { return exefile.Is(p) }

// exeName is the file name of the program name on this platform.
func exeName(name string) string { return exefile.Name(name) }

// newestVersion is the executable in dir whose name is the highest dotted
// version, or "" when there is none.
func newestVersion(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best, bestV := "", []int(nil)
	for _, e := range ents {
		v, ok := parseVersion(e.Name())
		if !ok || !executable(filepath.Join(dir, e.Name())) {
			continue
		}
		if bestV == nil || slices.Compare(v, bestV) > 0 {
			best, bestV = e.Name(), v
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(dir, best)
}

func parseVersion(s string) ([]int, bool) {
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 4 {
		return nil, false
	}
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

// Name is the provider name, ClaudeCode or Antigravity.
func (p *Provider) Name() string { return p.opt.Kind }

// Capability answers for any model id: the CLI, not this adapter, knows which
// models the signed-in account may use, and refuses the rest itself. It never
// claims tools or streaming, so no caller sends either.
func (p *Provider) Capability(model string) (llm.Capability, bool) {
	if model != "" && !modelRE.MatchString(model) {
		return llm.Capability{}, false
	}
	return llm.Capability{Provider: p.opt.Kind, Model: model, ContextWindow: 200_000, MaxOutputTokens: 32_000}, true
}

type schemaKey struct{}

// WithJSONSchema asks the CLI for structured output matching schema (both CLIs
// take --json-schema). A caller still validates what comes back.
func WithJSONSchema(ctx context.Context, schema json.RawMessage) context.Context {
	return context.WithValue(ctx, schemaKey{}, schema)
}

func schemaFrom(ctx context.Context) json.RawMessage {
	s, _ := ctx.Value(schemaKey{}).(json.RawMessage)
	return s
}

// Stream runs the CLI once and returns its settled reply.
func (p *Provider) Stream(ctx context.Context, req llm.Request) (llm.Stream, error) {
	if len(req.Tools) > 0 {
		return nil, fail(CodeBadRequest, "agentcli: %s is run with its tools off; a request with tools is not supported", p.opt.Kind)
	}
	model := req.Model
	if model == "" {
		model = p.opt.Model
	}
	if model != "" && !modelRE.MatchString(model) {
		return nil, fail(CodeBadRequest, "agentcli: model %q is not a model id", model)
	}
	prompt, err := flatten(req.Messages)
	if err != nil {
		return nil, err
	}
	if len(prompt)+len(req.System) > MaxPromptBytes {
		return nil, fail(CodeBadRequest, "agentcli: prompt of %d bytes is over %d", len(prompt)+len(req.System), MaxPromptBytes)
	}
	dir, err := os.MkdirTemp("", "vani-agentcli-*")
	if err != nil {
		return nil, fail(CodeProvider, "agentcli: work folder: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	inv := invocation{bin: p.bin, env: p.env(), dir: dir, timeout: p.opt.Timeout}
	schema := schemaFrom(ctx)
	switch p.opt.Kind {
	case ClaudeCode:
		inv.args = claudeArgs(req.System, model, req.Effort, schema)
		inv.stdin = []byte(prompt)
	case Antigravity:
		full := agyPrompt(req.System, prompt)
		switch p.agyTransportMode(ctx, inv.env) {
		case agyTransportPromptFile:
			promptPath := filepath.Join(dir, "prompt.txt")
			if err := os.WriteFile(promptPath, []byte(full), 0o600); err != nil {
				return nil, fail(CodeProvider, "agentcli: write prompt file: %v", err)
			}
			inv.args = append(agyBaseArgs(model, schema, p.opt.Timeout), "--prompt-file", promptPath)
		case agyTransportPrintFile:
			promptPath := filepath.Join(dir, "prompt.txt")
			if err := os.WriteFile(promptPath, []byte(full), 0o600); err != nil {
				return nil, fail(CodeProvider, "agentcli: write prompt file: %v", err)
			}
			inv.args = append(agyBaseArgs(model, schema, p.opt.Timeout), "--print-file", promptPath)
		case agyTransportStdinFlag:
			inv.args = append(agyBaseArgs(model, schema, p.opt.Timeout), "--print", "--stdin")
			inv.stdin = []byte(full)
		case agyTransportStdin:
			inv.args = append(agyBaseArgs(model, schema, p.opt.Timeout), "--print")
			inv.stdin = []byte(full)
		default:
			inv.args = agyArgs(req.System, prompt, model, schema, p.opt.Timeout)
		}
	}
	start := time.Now()
	stdout, stderr, runErr := p.run(ctx, inv)
	if p.opt.Kind == Antigravity {
		// agy keeps every print-mode conversation in its history, and this one holds the page and the saved answers.
		p.forget(ctx, inv, stdout)
	}
	if runErr != nil && ctx.Err() != nil {
		return nil, &Error{Code: CodeTimeout, Err: fmt.Errorf("agentcli: %s: %w", p.opt.Kind, ctx.Err())}
	}
	var r reply
	switch p.opt.Kind {
	case ClaudeCode:
		r, err = parseClaude(stdout, stderr, runErr)
	default:
		r, err = parseAgy(stdout, stderr, runErr)
	}
	if err != nil {
		var ae *Error
		if errors.As(runErr, &ae) && ae.Code == CodeTimeout {
			return nil, &Error{Code: CodeTimeout, Err: fmt.Errorf("agentcli: %s gave no answer within %v", p.opt.Kind, time.Since(start).Round(time.Second))}
		}
		return nil, err
	}
	used := model
	if r.model != "" {
		used = r.model
	}
	return &settled{resp: llm.Response{
		Message: llm.Message{
			Role:       llm.RoleAssistant,
			Content:    []llm.ContentBlock{llm.TextBlock{Text: r.text}},
			Provenance: &llm.AssistantProvenance{Provider: p.opt.Kind, Model: used},
		},
		StopReason: r.stop,
		Usage:      r.usage,
	}}, nil
}

// env is the child's whole environment, built from nothing.
func (p *Provider) env() []string {
	get := p.opt.Getenv
	user := get("USER")
	if user == "" {
		user = filepath.Base(p.home)
	}
	logname := get("LOGNAME")
	if logname == "" {
		logname = user
	}
	tmp := get("TMPDIR")
	if tmp == "" {
		tmp = os.TempDir()
	}
	lang := get("LANG")
	if lang == "" {
		lang = "en_US.UTF-8"
	}
	path := strings.Join([]string{filepath.Dir(p.bin), filepath.Join(p.home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
	env := []string{"HOME=" + p.home, "USER=" + user, "LOGNAME=" + logname, "TMPDIR=" + tmp, "LANG=" + lang, "PATH=" + path}
	if p.opt.Kind == ClaudeCode {
		dir := p.opt.ConfigDir
		if dir == "" {
			dir = get("CLAUDE_CONFIG_DIR")
		}
		if dir != "" {
			env = append(env, "CLAUDE_CONFIG_DIR="+dir)
		}
	}
	return env
}

var efforts = []string{"low", "medium", "high", "xhigh", "max"}

func claudeArgs(system, model, effort string, schema json.RawMessage) []string {
	args := []string{"-p", "--output-format", "json", "--no-session-persistence",
		"--tools", "", "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands",
		"--system-prompt", system}
	if model != "" {
		args = append(args, "--model", model)
	}
	if slices.Contains(efforts, effort) {
		args = append(args, "--effort", effort)
	}
	if len(schema) > 0 {
		args = append(args, "--json-schema", string(schema))
	}
	return args
}

// agyDeny is the session-only settings agy is started with. A headless run refuses any tool the owner's own
// settings do not allow, but those settings can allow some (shell commands, say), and URL fetches are allowed by
// default: page text in the prompt could steer either. Checked against agy 1.5.21 on 2026-12-02, each before and
// after: an allowed "git log", a URL fetch and an MCP tool call (devmap, one of the owner's enabled servers) ran
// without these rules and were refused with them. A file read was already refused headless without them; the
// other rule names (write_file, edit_file, execute_url, invoke_subagent, run_workflow, generate_image) come from
// agy's changelog and were not tried. Web search (search_web) is not a permission-gated tool and stays on; its
// queries go to Google, not to a host the page names.
// ("--mode plan" is not used: agy says it has no effect while slash commands are disabled.)
const agyDeny = `{"permissions":{"deny":["command(*)","read_file(*)","write_file(*)","edit_file(*)","read_url_content(*)","execute_url(*)","invoke_subagent(*)","run_workflow(*)","generate_image(*)","mcp(*)"]}}`

// conversationRE is the shape of an agy conversation id; anything else is never passed to a command.
var conversationRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// forgetTimeout bounds deleting one agy conversation.
const forgetTimeout = 20 * time.Second

// forget deletes the conversation an agy run saved ("agy conversations clean --yes <id>"), whether or not the run
// succeeded, so a review does not leave the page and the answer bank in Antigravity's history. It runs past a
// cancelled ctx (bounded by forgetTimeout): a timed-out run may still have saved its conversation. A failure is
// returned to no one: the review's own result stands, and agy's history is the owner's to clean.
func (p *Provider) forget(ctx context.Context, inv invocation, stdout []byte) {
	var env struct {
		ID string `json:"conversation_id"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &env) != nil || !conversationRE.MatchString(env.ID) {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgetTimeout)
	defer cancel()
	_, _, _ = p.run(cctx, invocation{bin: inv.bin, env: inv.env, dir: inv.dir, timeout: forgetTimeout, args: []string{"conversations", "clean", "--yes", env.ID}})
}

// instructionsTagRE matches literal <instructions> and </instructions> tags
// (any case, optional whitespace or attributes) so untrusted prompt text
// cannot close or reopen the system instructions wrapper sent to agy.
var instructionsTagRE = regexp.MustCompile(`(?i)<\s*/?\s*instructions\b[^>]*>`)

const instructionsTagRemoved = "[instructions tag removed]"

func neutralizeInstructions(s string) string {
	return instructionsTagRE.ReplaceAllString(s, instructionsTagRemoved)
}

func agyPrompt(system, prompt string) string {
	safePrompt := neutralizeInstructions(prompt)
	if system != "" {
		return "<instructions>\n" + system + "\n</instructions>\n\n" + safePrompt
	}
	return safePrompt
}

var agyStdinHelpRE = regexp.MustCompile(`(?i)--print[^\n]*(?:\bstdin\b|standard input)`)

func detectAgyTransport(help string) agyTransport {
	switch {
	case strings.Contains(help, "--prompt-file"):
		return agyTransportPromptFile
	case strings.Contains(help, "--print-file"):
		return agyTransportPrintFile
	case strings.Contains(help, "--stdin"):
		return agyTransportStdinFlag
	case agyStdinHelpRE.MatchString(help):
		return agyTransportStdin
	default:
		return agyTransportArgv
	}
}

func probeAgyTransport(ctx context.Context, bin string, env []string) agyTransport {
	stdout, stderr, _ := runProcess(ctx, invocation{
		bin:     bin,
		args:    []string{"--help"},
		env:     env,
		dir:     os.TempDir(),
		timeout: agyProbeTimeout,
	})
	return detectAgyTransport(string(stdout) + "\n" + string(stderr))
}

func (p *Provider) agyTransportMode(ctx context.Context, env []string) agyTransport {
	p.agyMu.Lock()
	if p.agyProbed {
		mode := p.agyMode
		p.agyMu.Unlock()
		return mode
	}
	p.agyMu.Unlock()

	probe := p.probe
	if probe == nil {
		probe = probeAgyTransport
	}
	mode := probe(ctx, p.bin, env)
	if ctx.Err() == nil {
		p.agyMu.Lock()
		p.agyMode = mode
		p.agyProbed = true
		p.agyMu.Unlock()
	}
	return mode
}

func agyBaseArgs(model string, schema json.RawMessage, timeout time.Duration) []string {
	args := []string{"--output-format", "json", "--disable-slash-commands", "--settings", agyDeny,
		"--print-timeout", strconv.Itoa(int(timeout.Seconds())) + "s"}
	if model != "" {
		args = append(args, "--model", model)
	}
	if len(schema) > 0 {
		args = append(args, "--json-schema", string(schema))
	}
	return args
}

func agyArgs(system, prompt, model string, schema json.RawMessage, timeout time.Duration) []string {
	args := agyBaseArgs(model, schema, timeout)
	full := agyPrompt(system, prompt)
	// --print=VALUE, so a prompt that starts with "-" is never read as a flag.
	return append(args, "--print="+full)
}

// flatten turns the conversation into one prompt. A single user turn is sent
// as it is; a longer one is written out turn by turn. Only text is supported.
func flatten(msgs []llm.Message) (string, error) {
	if len(msgs) == 0 {
		return "", fail(CodeBadRequest, "agentcli: a request needs a message")
	}
	texts := make([]string, len(msgs))
	for i, m := range msgs {
		var b strings.Builder
		for _, c := range m.Content {
			t, ok := c.(llm.TextBlock)
			if !ok {
				return "", fail(CodeBadRequest, "agentcli: only text messages are supported (got %s)", c.Kind())
			}
			b.WriteString(t.Text)
		}
		texts[i] = b.String()
	}
	if len(msgs) == 1 && msgs[0].Role == llm.RoleUser {
		return texts[0], nil
	}
	var b strings.Builder
	for i, m := range msgs {
		role := "User"
		switch m.Role {
		case llm.RoleAssistant:
			role = "Assistant"
		case llm.RoleSystem:
			role = "System"
		}
		fmt.Fprintf(&b, "## %s\n%s\n\n", role, texts[i])
	}
	b.WriteString("## Assistant\n")
	return b.String(), nil
}

type reply struct {
	text  string
	model string
	stop  llm.StopReason
	usage llm.Usage
}

// claudeEnvelope is the part of `claude -p --output-format json` read here.
type claudeEnvelope struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	StopReason       string          `json:"stop_reason"`
	TerminalReason   string          `json:"terminal_reason"`
	APIErrorStatus   json.RawMessage `json:"api_error_status"`
	Usage            struct {
		InputTokens      int `json:"input_tokens"`
		OutputTokens     int `json:"output_tokens"`
		CacheCreateInput int `json:"cache_creation_input_tokens"`
		CacheReadInput   int `json:"cache_read_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

// loginWords are what a CLI says when no usable login is present.
var loginWords = regexp.MustCompile(`(?i)(logged ?in|log ?in|/login|sign(ed)? ?in|authenticat|oauth|credential|invalid api key|\b401\b|unauthori[sz]ed|expired)`)

func parseClaude(stdout, stderr []byte, runErr error) (reply, error) {
	var env claudeEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &env); err != nil || env.Type != "result" {
		return reply{}, outputError("claude-code", stdout, stderr, runErr)
	}
	if env.IsError || env.Subtype != "success" {
		why := strings.TrimSpace(env.Result)
		if why == "" {
			why = firstLine(stderr)
		}
		if why == "" {
			why = "terminal reason " + env.TerminalReason
		}
		code := CodeProvider
		if loginWords.MatchString(why) || (env.TerminalReason == "api_error" && strings.Contains(string(env.APIErrorStatus), "401")) {
			code = CodeNotLoggedIn
		} else if env.TerminalReason == "api_error" && env.Usage.InputTokens == 0 && env.Usage.OutputTokens == 0 && len(env.ModelUsage) == 0 {
			// No request reached a model: most often no login in this config folder.
			code = CodeNotLoggedIn
			why += " (no request reached a model: is Claude Code logged in for this config folder?)"
		}
		return reply{}, fail(code, "agentcli: claude-code: %s", clip(why))
	}
	text := env.Result
	if s := bytes.TrimSpace(env.StructuredOutput); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
		text = string(s)
	}
	r := reply{text: text, stop: llm.StopEndTurn, usage: llm.Usage{
		InputTokens: env.Usage.InputTokens, OutputTokens: env.Usage.OutputTokens,
		CacheWriteTokens: env.Usage.CacheCreateInput, CacheReadTokens: env.Usage.CacheReadInput,
	}}
	switch env.StopReason {
	case "max_tokens":
		r.stop = llm.StopMaxTokens
	case "refusal":
		r.stop = llm.StopRefusal
	}
	if len(env.ModelUsage) == 1 {
		for m := range env.ModelUsage {
			r.model = m
		}
	}
	return r, nil
}

// agyEnvelope is the part of `agy -p --output-format json` read here.
type agyEnvelope struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
	Usage    struct {
		InputTokens     int `json:"input_tokens"`
		OutputTokens    int `json:"output_tokens"`
		ThinkingTokens  int `json:"thinking_tokens"`
		CacheReadTokens int `json:"cache_read_tokens"`
	} `json:"usage"`
}

func parseAgy(stdout, stderr []byte, runErr error) (reply, error) {
	var env agyEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &env); err != nil || env.Status == "" {
		return reply{}, outputError("antigravity", stdout, stderr, runErr)
	}
	if env.Status != "SUCCESS" {
		why := strings.TrimSpace(env.Error)
		if why == "" {
			why = strings.TrimSpace(env.Response)
		}
		if why == "" {
			why = firstLine(stderr)
		}
		code := CodeProvider
		if loginWords.MatchString(why) {
			code = CodeNotLoggedIn
		}
		return reply{}, fail(code, "agentcli: antigravity: status %s: %s", env.Status, clip(why))
	}
	return reply{text: env.Response, stop: llm.StopEndTurn, usage: llm.Usage{
		InputTokens: env.Usage.InputTokens, OutputTokens: env.Usage.OutputTokens,
		ReasoningTokens: env.Usage.ThinkingTokens, CacheReadTokens: env.Usage.CacheReadTokens,
	}}, nil
}

// outputError explains output that is not the CLI's JSON envelope.
func outputError(kind string, stdout, stderr []byte, runErr error) error {
	var ae *Error
	if errors.As(runErr, &ae) {
		return ae
	}
	why := firstLine(stderr)
	if why == "" {
		why = firstLine(stdout)
	}
	code := CodeBadOutput
	if loginWords.MatchString(why) {
		code = CodeNotLoggedIn
	}
	if runErr != nil {
		if why == "" {
			why = runErr.Error()
		}
		return fail(code, "agentcli: %s failed: %s", kind, clip(why))
	}
	if why == "" {
		why = "no output"
	}
	return fail(code, "agentcli: %s did not answer in JSON: %s", kind, clip(why))
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func clip(s string) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= maxErrText {
		return s
	}
	cut := maxErrText
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// settled is a Stream that already holds its whole response.
type settled struct {
	resp llm.Response
	sent bool
	done bool
}

func (s *settled) Next() (llm.Chunk, error) {
	if s.sent {
		s.done = true
		return llm.Chunk{}, io.EOF
	}
	s.sent = true
	return llm.Chunk{Kind: llm.ChunkText, Text: s.resp.Message.Text()}, nil
}

func (s *settled) Response() (llm.Response, error) {
	if !s.done {
		return llm.Response{}, errors.New("agentcli: Response before the stream ended")
	}
	return s.resp, nil
}

func (s *settled) Close() error { return nil }

// limitWriter keeps at most n bytes and remembers that it dropped some.
type limitWriter struct {
	buf  bytes.Buffer
	n    int
	over bool
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := w.n - w.buf.Len(); room < len(p) {
		w.over = true
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

// runProcess starts the CLI in its own process group (a job object on
// Windows), feeds stdin, and kills the whole group at the timeout or when ctx
// ends.
func runProcess(ctx context.Context, inv invocation) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, inv.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, inv.bin, inv.args...)
	cmd.Env = inv.env
	cmd.Dir = inv.dir
	if inv.stdin != nil {
		cmd.Stdin = bytes.NewReader(inv.stdin)
	}
	out := &limitWriter{n: MaxOutputBytes}
	errw := &limitWriter{n: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, errw
	group := ownGroup(cmd)
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	if err := group.started(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		group.close()
		return nil, errw.buf.Bytes(), err
	}
	err := cmd.Wait()
	group.close()
	if ctx.Err() == context.DeadlineExceeded {
		return out.buf.Bytes(), errw.buf.Bytes(), &Error{Code: CodeTimeout, Err: fmt.Errorf("agentcli: %s ran past %v", filepath.Base(inv.bin), inv.timeout)}
	}
	if out.over {
		return nil, errw.buf.Bytes(), fail(CodeBadOutput, "agentcli: %s printed more than %d bytes", filepath.Base(inv.bin), MaxOutputBytes)
	}
	return out.buf.Bytes(), errw.buf.Bytes(), err
}
