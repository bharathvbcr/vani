package resume

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/childenv"
	"github.com/bharathvbcr/Vani/internal/testutil/fakepath"
)

// TestHelperProcess is the fake DevPrism server: the test binary re-execs
// itself with VANI_FAKE_SERVER=1. It speaks newline-delimited JSON-RPC and
// interleaves noise (a notification, a server request, a stale response) before
// every real response. The jd_text argument selects the behaviour.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("VANI_FAKE_CAT") == "1" { // echo stdin, as cat does
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	}
	if os.Getenv("VANI_FAKE_SERVER") != "1" {
		return
	}
	runFakeServer()
	os.Exit(0)
}

func runFakeServer() {
	var logf *os.File
	if p := os.Getenv("VANI_FAKE_LOG"); p != "" {
		logf, _ = os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	}
	var sendMu sync.Mutex
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		sendMu.Lock()
		out.Write(append(b, '\n'))
		out.Flush()
		sendMu.Unlock()
	}
	concurrent := os.Getenv("VANI_FAKE_CONCURRENT") == "1"
	defaultDelayMS, _ := strconv.Atoi(os.Getenv("VANI_FAKE_DELAY_MS"))
	quietNoise := os.Getenv("VANI_FAKE_QUIET") == "1"
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if logf != nil {
			logf.Write(append(append([]byte{}, line...), '\n'))
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string `json:"name"`
				Arguments struct {
					JD         string `json:"jd_text"`
					PersonaID  string `json:"persona_id"`
					PageBudget int    `json:"page_budget"`
				} `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 {
			continue // notification: no reply
		}
		idCopy := append(json.RawMessage(nil), req.ID...)
		reply := func(result any) {
			if !quietNoise {
				send(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{}})
				send(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "ping"})
				send(map[string]any{"jsonrpc": "2.0", "id": 9999, "result": map[string]any{"stale": true}})
			}
			send(map[string]any{"jsonrpc": "2.0", "id": idCopy, "result": result})
		}
		switch req.Method {
		case "initialize":
			if os.Getenv("VANI_FAKE_INIT") == "ok" {
				reply(map[string]any{"protocolVersion": "x"})
			} else {
				send(map[string]any{"jsonrpc": "2.0", "id": idCopy,
					"error": map[string]any{"code": -32601, "message": "Method not found: initialize"}})
			}
		case "tools/list":
			prop := "jd_text"
			if os.Getenv("VANI_FAKE_TOOLS") == "v2" {
				prop = "job_text"
			}
			reply(map[string]any{"tools": []any{
				map[string]any{"name": "resume_score_and_select", "description": "d",
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{prop: map[string]any{"type": "string"}}}},
				map[string]any{"name": "resume_gap_analysis", "description": "other words",
					"inputSchema": map[string]any{"type": "object"}},
			}})
		case "tools/call":
			a := req.Params.Arguments
			if a.JD == "STOPREAD" {
				// Answer, then never read stdin again: the pipe fills and the
				// client's next large write cannot finish. Must run inline on
				// the scanner goroutine so stdin reading stops immediately.
				reply(gapPayload(a.PageBudget, "stopped"))
				time.Sleep(time.Minute)
				os.Exit(5)
			}
			toolName := req.Params.Name
			handleCall := func() {
				if msStr, ok := strings.CutPrefix(a.JD, "DELAY:"); ok {
					if ms, err := strconv.Atoi(msStr); err == nil && ms > 0 {
						time.Sleep(time.Duration(ms) * time.Millisecond)
					}
				} else if defaultDelayMS > 0 {
					time.Sleep(time.Duration(defaultDelayMS) * time.Millisecond)
				}
				switch a.JD {
				case "HANG":
					return
				case "SLOW":
					time.Sleep(500 * time.Millisecond)
				case "DIE":
					os.Exit(3)
				case "STDERR":
					fmt.Fprint(os.Stderr, strings.Repeat("x", 40000)+"TAILMARK")
					os.Exit(4)
				case "BIG":
					reply(map[string]any{"blob": strings.Repeat("A", 1<<20)})
					return
				case "ISERR":
					reply(map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": strings.Repeat("boom ", 400)}}})
					return
				case "RPCERR":
					send(map[string]any{"jsonrpc": "2.0", "id": idCopy,
						"error": map[string]any{"code": -32602, "message": "Missing required 'jd_text'"}})
					return
				case "ENV":
					var keys []string
					for _, kv := range os.Environ() {
						keys = append(keys, strings.SplitN(kv, "=", 2)[0])
					}
					reply(map[string]any{"env": keys})
					return
				case "WRAPPED":
					b, _ := json.Marshal(gapPayload(a.PageBudget, a.PersonaID))
					reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}})
					return
				case "STRUCT":
					reply(map[string]any{"structuredContent": gapPayload(a.PageBudget, a.PersonaID), "content": []any{}})
					return
				case "NOMUST":
					// DevPrism's 0 of 0: no must-have extracted, coverage 0.
					reply(map[string]any{"coveragePercentage": 0, "extractionEmpty": true, "mustHave": map[string]any{"items": []any{}}})
					return
				case "NULLNOMUST":
					// DevPrism's newer answer to no must-have: coverage is null.
					reply(map[string]any{"coveragePercentage": nil, "extractionEmpty": true, "mustHave": map[string]any{"items": []any{}}})
					return
				case "NULLEMPTYITEMS":
					reply(map[string]any{"coveragePercentage": nil, "mustHave": map[string]any{"items": []any{}}})
					return
				case "NULLWITHITEMS":
					// A null coverage next to must-haves is not a measurement and not "no must-haves".
					reply(map[string]any{"coveragePercentage": nil, "mustHave": map[string]any{"items": []any{map[string]any{"skill": "go", "status": "covered"}}}})
					return
				case "NULLNOMUSTHAVEKEY":
					reply(map[string]any{"coveragePercentage": nil, "extractionEmpty": true})
					return
				case "NOCOVERAGEKEY":
					reply(map[string]any{"extractionEmpty": true, "mustHave": map[string]any{"items": []any{}}})
					return
				case "BADSHAPE":
					reply(map[string]any{"unexpected": 1})
					return
				}
				switch toolName {
				case "resume_gap_analysis":
					reply(gapPayload(a.PageBudget, a.PersonaID))
				case "resume_score_and_select":
					reply(map[string]any{"pageBudget": a.PageBudget, "selectedBlocks": []any{
						map[string]any{"blockId": "blk-1", "score": 0.9},
						map[string]any{"blockId": "blk-2", "score": 0.5},
					}})
				case "resume_analyze_jd":
					reply(map[string]any{"profile": map[string]any{"roleTitle": "x"}, "metadata": map[string]any{}})
				default:
					reply(map[string]any{"ok": true})
				}
			}
			if concurrent {
				go handleCall()
			} else {
				handleCall()
			}
		}
	}
}

// gapPayload encodes page_budget in the coverage and persona in the first
// must-have so tests can see what the client sent.
func gapPayload(pageBudget int, persona string) map[string]any {
	if persona == "" {
		persona = "default"
	}
	return map[string]any{
		"coveragePercentage": pageBudget * 10,
		"mustHave": map[string]any{"items": []any{
			map[string]any{"skill": persona, "status": "covered"},
			map[string]any{"skill": "rust", "status": "weak", "evidence": []any{}},
			map[string]any{"skill": "cobol", "status": "missing"},
		}},
	}
}

func fakeConfig(t *testing.T, env ...string) Config {
	t.Helper()
	return Config{
		BinaryPath:   os.Args[0],
		Args:         []string{"-test.run=^TestHelperProcess$"},
		Env:          append([]string{"VANI_FAKE_SERVER=1"}, env...),
		CallTimeout:  5 * time.Second,
		StartTimeout: 10 * time.Second,
	}
}

func startFake(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestRoundTripMapsGapAndScore(t *testing.T) {
	c := startFake(t, fakeConfig(t))
	ctx := context.Background()

	g, err := c.Gap(ctx, "a job", "ai")
	if err != nil {
		t.Fatal(err)
	}
	// 20 proves page_budget:2 was sent; "ai" proves persona_id was sent.
	want := Gap{CoveragePct: 20, MustHaves: []Coverage{
		{"ai", "covered"}, {"rust", "weak"}, {"cobol", "missing"}}}
	if !reflect.DeepEqual(g, want) {
		t.Fatalf("Gap = %+v, want %+v", g, want)
	}

	g, err = c.Gap(ctx, "a job", "")
	if err != nil || g.MustHaves[0].Requirement != "default" {
		t.Fatalf("empty persona must be omitted, got %+v err %v", g, err)
	}

	s, err := c.Score(ctx, "a job", "ai")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.BlockIDs, []string{"blk-1", "blk-2"}) || s.Total != 0 || s.Components != nil {
		t.Fatalf("Score = %+v (Total/Components must stay zero: DevPrism emits none)", s)
	}

	raw, err := c.AnalyzeJD(ctx, "a job")
	if err != nil || !strings.Contains(string(raw), `"profile"`) {
		t.Fatalf("AnalyzeJD = %s, %v", raw, err)
	}
}

func TestHandshakeOrderAndMonotonicIDs(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "log")
	c := startFake(t, fakeConfig(t, "VANI_FAKE_LOG="+logPath))
	if _, err := c.Gap(context.Background(), "x", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Gap(context.Background(), "x", ""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(logPath)
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m struct {
			ID      *int   `json:"id"`
			Method  string `json:"method"`
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal([]byte(l), &m); err != nil || m.JSONRPC != "2.0" {
			t.Fatalf("bad line %q", l)
		}
		id := "-"
		if m.ID != nil {
			id = fmt.Sprint(*m.ID)
		}
		got = append(got, m.Method+"#"+id)
	}
	want := []string{"initialize#1", "notifications/initialized#-", "tools/list#2", "tools/call#3", "tools/call#4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wire order = %v, want %v", got, want)
	}
}

func TestInitializeSuccessAlsoAccepted(t *testing.T) {
	c := startFake(t, fakeConfig(t, "VANI_FAKE_INIT=ok"))
	if c.ToolsHash() == "" {
		t.Fatal("no tools hash")
	}
}

func TestToolsHashPin(t *testing.T) {
	c := startFake(t, fakeConfig(t))
	pin := c.ToolsHash()
	if len(pin) != 64 {
		t.Fatalf("hash %q", pin)
	}

	cfg := fakeConfig(t)
	cfg.PinnedToolsHash = pin
	startFake(t, cfg) // matching pin starts

	cfg = fakeConfig(t, "VANI_FAKE_TOOLS=v2")
	cfg.PinnedToolsHash = pin
	if _, err := Start(context.Background(), cfg); !errors.Is(err, ErrToolsChanged) {
		t.Fatalf("schema change: err = %v, want ErrToolsChanged", err)
	}
}

func TestHashToolsIgnoresOrderAndDescriptions(t *testing.T) {
	a, err := hashTools(json.RawMessage(`{"tools":[{"name":"a","description":"x","inputSchema":{"b":1,"a":2}},{"name":"b","inputSchema":{}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := hashTools(json.RawMessage(`{"tools":[{"name":"b","inputSchema":{}},{"name":"a","description":"y","inputSchema":{"a":2,"b":1}}]}`))
	c, _ := hashTools(json.RawMessage(`{"tools":[{"name":"b","inputSchema":{}},{"name":"a","inputSchema":{"a":3,"b":1}}]}`))
	if a != b || a == c {
		t.Fatalf("a=%s b=%s c=%s", a, b, c)
	}
	for _, bad := range []string{`{}`, `{"tools":[]}`, `nope`} {
		if _, err := hashTools(json.RawMessage(bad)); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%s: err = %v", bad, err)
		}
	}
}

func TestCallTimeoutThenLateResponseIgnored(t *testing.T) {
	cfg := fakeConfig(t)
	cfg.CallTimeout = 200 * time.Millisecond
	c := startFake(t, cfg)

	if _, err := c.Gap(context.Background(), "HANG", ""); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("HANG: err = %v, want ErrCallTimeout", err)
	}
}

func TestLateResponseAfterTimeoutDoesNotAnswerNextCall(t *testing.T) {
	cfg := fakeConfig(t)
	cfg.CallTimeout = 200 * time.Millisecond
	c := startFake(t, cfg)

	if _, err := c.Gap(context.Background(), "SLOW", "late"); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("SLOW: err = %v, want ErrCallTimeout", err)
	}
	c.cfg.CallTimeout = 5 * time.Second
	g, err := c.Gap(context.Background(), "next", "fresh")
	if err != nil {
		t.Fatal(err)
	}
	if g.MustHaves[0].Requirement != "fresh" {
		t.Fatalf("next call was answered by the stale response: %+v", g)
	}
}

func TestCallTimeoutIsCapped(t *testing.T) {
	cfg := Config{CallTimeout: time.Hour, StartTimeout: time.Hour}.withDefaults()
	if cfg.CallTimeout != MaxCallTimeout || cfg.StartTimeout != MaxStartTimeout || cfg.MaxResponseBytes != DefaultMaxResponseBytes {
		t.Fatalf("%+v", cfg)
	}
	if !reflect.DeepEqual(cfg.Args, []string{"--mcp"}) {
		t.Fatalf("default args = %v", cfg.Args)
	}
}

func TestOversizedResponseIsErrorAndStreamResyncs(t *testing.T) {
	cfg := fakeConfig(t)
	cfg.MaxResponseBytes = 64 << 10
	c := startFake(t, cfg)

	if _, err := c.Gap(context.Background(), "BIG", ""); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
	g, err := c.Gap(context.Background(), "after", "ok")
	if err != nil || g.MustHaves[0].Requirement != "ok" {
		t.Fatalf("stream did not resync: %+v %v", g, err)
	}
}

func TestServerDiesMidCallThenRestart(t *testing.T) {
	cfg := fakeConfig(t)
	cfg.MaxRestarts = 1
	c := startFake(t, cfg)
	pin := c.ToolsHash()

	if _, err := c.Gap(context.Background(), "DIE", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("DIE: err = %v, want ErrServerGone", err)
	}
	if _, err := c.Gap(context.Background(), "again", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("call on dead server: err = %v, want ErrServerGone", err)
	}
	if err := c.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if c.ToolsHash() != pin {
		t.Fatal("tool hash changed across restart")
	}
	if _, err := c.Gap(context.Background(), "alive", ""); err != nil {
		t.Fatalf("after restart: %v", err)
	}
	if err := c.Restart(context.Background()); !errors.Is(err, ErrRestartLimit) {
		t.Fatalf("second restart: err = %v, want ErrRestartLimit", err)
	}
}

func TestRestartRefusesChangedTools(t *testing.T) {
	cfg := fakeConfig(t)
	c := startFake(t, cfg)
	c.cfg.Env = append(append([]string{}, c.cfg.Env...), "VANI_FAKE_TOOLS=v2")
	if err := c.Restart(context.Background()); !errors.Is(err, ErrToolsChanged) {
		t.Fatalf("err = %v, want ErrToolsChanged", err)
	}
	if _, err := c.Gap(context.Background(), "x", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("after refused restart: err = %v", err)
	}
}

func TestToolErrorMapping(t *testing.T) {
	c := startFake(t, fakeConfig(t))

	_, err := c.Gap(context.Background(), "ISERR", "")
	var te *ToolError
	if !errors.As(err, &te) || !strings.HasPrefix(te.Message, "boom boom") {
		t.Fatalf("isError: err = %v", err)
	}
	if len(te.Message) > errMessageBytes+len("...[truncated]") {
		t.Fatalf("message not bounded: %d bytes", len(te.Message))
	}

	_, err = c.Gap(context.Background(), "RPCERR", "")
	if !errors.As(err, &te) || te.Code != -32602 || !strings.Contains(te.Message, "jd_text") {
		t.Fatalf("rpc error: err = %v", err)
	}

	if _, err = c.Gap(context.Background(), "BADSHAPE", ""); !errors.Is(err, ErrMalformed) {
		t.Fatalf("bad shape: err = %v, want ErrMalformed", err)
	}
	if _, err = c.Score(context.Background(), "BADSHAPE", ""); !errors.Is(err, ErrMalformed) {
		t.Fatalf("bad score shape: err = %v, want ErrMalformed", err)
	}
}

func TestWrappedAndStructuredResultsAreUnwrapped(t *testing.T) {
	c := startFake(t, fakeConfig(t))
	for _, jd := range []string{"WRAPPED", "STRUCT"} {
		g, err := c.Gap(context.Background(), jd, "p")
		if err != nil || g.CoveragePct != 20 {
			t.Fatalf("%s: %+v %v", jd, g, err)
		}
	}
}

func TestStderrIsBoundedAndReportedOnDeath(t *testing.T) {
	c := startFake(t, fakeConfig(t))
	_, err := c.Gap(context.Background(), "STDERR", "")
	if !errors.Is(err, ErrServerGone) {
		t.Fatalf("err = %v", err)
	}
	// stderr is drained concurrently; give the copier a moment.
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(c.Stderr(), "TAILMARK") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got := c.Stderr()
	if !strings.HasSuffix(got, "TAILMARK") || len(got) > stderrRingBytes {
		t.Fatalf("stderr len %d, suffix ok=%v", len(got), strings.HasSuffix(got, "TAILMARK"))
	}
	if len(err.Error()) > stderrRingBytes+200 {
		t.Fatalf("error text unbounded: %d", len(err.Error()))
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	r := &ringBuffer{max: 8}
	r.Write([]byte("0123456789"))
	r.Write([]byte("ab"))
	if r.String() != "456789ab" {
		t.Fatalf("%q", r.String())
	}
}

func TestChildEnvironmentIsMinimal(t *testing.T) {
	t.Setenv("VANI_SECRET_TOKEN", "hunter2")
	t.Setenv("ANTHROPIC_API_KEY", "sk-test")
	c := startFake(t, fakeConfig(t))
	raw, err := c.AnalyzeJD(context.Background(), "ENV")
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Env []string }
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out.Env)
	// The child gets childenv.Minimal's variables (on Windows also SystemRoot,
	// TEMP, TMP and USERPROFILE) and "VANI_FAKE_SERVER"; anything else is a leak.
	passed := map[string]bool{"VANI_FAKE_SERVER": true}
	for _, e := range childenv.Minimal() {
		k, _, _ := strings.Cut(e, "=")
		passed[k] = true
	}
	for _, k := range out.Env {
		if !passed[k] {
			// Go's runtime/exec may add nothing else; anything here is a leak.
			t.Errorf("unexpected env key %q in child (all: %v)", k, out.Env)
		}
	}
}

func TestCloseIsBoundedAndIdempotent(t *testing.T) {
	c, err := Start(context.Background(), fakeConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*closeGrace+time.Second {
		t.Fatalf("Close took %v", time.Since(start))
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Gap(context.Background(), "x", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("after Close: err = %v", err)
	}
}

// bigRequest is far larger than any pipe buffer, so its write cannot finish
// while the server is not reading.
var bigRequest = strings.Repeat("x", 4<<20)

// watchedStdin wraps a process's stdin and reports when a request of at
// least min bytes starts to be written, and when that write returns. Tests
// act on a write known to be in flight instead of on a timer. Every write
// and Close goes to the real pipe.
type watchedStdin struct {
	io.WriteCloser
	min      int
	once     sync.Once
	entered  chan struct{}
	returned chan struct{}
}

func (w *watchedStdin) Write(b []byte) (int, error) {
	if len(b) < w.min {
		return w.WriteCloser.Write(b)
	}
	first := false
	w.once.Do(func() { first = true; close(w.entered) })
	n, err := w.WriteCloser.Write(b)
	if first {
		close(w.returned)
	}
	return n, err
}

// watchStdin installs a watchedStdin on c's current process.
func watchStdin(c *Client, min int) *watchedStdin {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &watchedStdin{WriteCloser: c.p.stdin, min: min, entered: make(chan struct{}), returned: make(chan struct{})}
	c.p.stdin = w
	return w
}

// handDeadline is a context whose deadline the test ends by hand: Done
// closes on expire and Err is then context.DeadlineExceeded, so a call
// bounded by a deadline can be ended at a chosen moment, not a raced one.
type handDeadline struct {
	context.Context // Background: no values and no real deadline
	done            chan struct{}
	once            sync.Once
}

func newHandDeadline() *handDeadline {
	return &handDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (d *handDeadline) Done() <-chan struct{} { return d.done }

func (d *handDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (d *handDeadline) expire() { d.once.Do(func() { close(d.done) }) }

// stoppedServer starts the fake and makes it stop reading stdin. CallTimeout
// is the maximum so no real timer races the test; each test ends its calls
// through its own context.
func stoppedServer(t *testing.T) (*Client, *proc) {
	t.Helper()
	cfg := fakeConfig(t)
	cfg.CallTimeout = MaxCallTimeout
	c := startFake(t, cfg)
	if _, err := c.Gap(context.Background(), "STOPREAD", ""); err != nil {
		t.Fatalf("STOPREAD: %v", err)
	}
	return c, c.p
}

// gapAsync runs one Gap call. wait returns its error, or kills p and fails
// the test if it has not returned within limit: a blocked write must never
// hang the suite.
func gapAsync(t *testing.T, c *Client, p *proc, ctx context.Context, jd string) (wait func(limit time.Duration) error) {
	errc := make(chan error, 1)
	go func() {
		_, err := c.Gap(ctx, jd, "")
		errc <- err
	}()
	return func(limit time.Duration) error {
		t.Helper()
		select {
		case err := <-errc:
			return err
		case <-time.After(limit):
			p.cancel() // the dead child makes the stuck write fail, so the test can end
			<-errc
			t.Fatalf("the call did not return within %s", limit)
			return nil
		}
	}
}

// waitClosed fails the test if ch is not closed within limit.
func waitClosed(t *testing.T, ch <-chan struct{}, limit time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(limit):
		t.Fatalf("%s within %s", what, limit)
	}
}

// A DevPrism that stops reading stdin fills the pipe. A request write still
// in flight when the call's deadline ends must return ErrCallTimeout and kill
// the process rather than block forever holding c.mu: the stuck write
// returns, the next call sees ErrServerGone, and Restart recovers.
func TestWriteToServerThatStopsReadingIsBounded(t *testing.T) {
	c, p := stoppedServer(t)
	w := watchStdin(c, len(bigRequest))
	ctx := newHandDeadline()
	go func() {
		<-w.entered
		ctx.expire()
	}()
	if err := gapAsync(t, c, p, ctx, bigRequest)(10 * time.Second); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("blocked write: err = %v, want ErrCallTimeout", err)
	}
	waitClosed(t, w.returned, 2*closeGrace+time.Second, "the stuck write did not return")

	_ = c.Stderr() // the lock is free
	if _, err := c.Gap(context.Background(), "after", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("call after the killed process: err = %v, want ErrServerGone", err)
	}
	if err := c.Restart(context.Background()); err != nil {
		t.Fatalf("Restart after the kill: %v", err)
	}
	if _, err := c.Gap(context.Background(), "alive", ""); err != nil {
		t.Fatalf("call after Restart: %v", err)
	}
}

// A context cancelled while the write is in flight ends it the same way,
// without waiting for any deadline.
func TestBlockedWriteHonoursCancellation(t *testing.T) {
	c, p := stoppedServer(t)
	w := watchStdin(c, len(bigRequest))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-w.entered
		cancel()
	}()
	if err := gapAsync(t, c, p, ctx, bigRequest)(10 * time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write: err = %v, want context.Canceled", err)
	}
	waitClosed(t, w.returned, 2*closeGrace+time.Second, "the stuck write did not return")
	if _, err := c.Gap(context.Background(), "after", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("call after the killed process: err = %v, want ErrServerGone", err)
	}
}

// A deadline that ended before the request was written leaves nothing on the
// wire, so the healthy process is kept: the call reports ErrCallTimeout and
// the next call is answered by the same process.
func TestDeadlineBeforeWriteKeepsTheProcess(t *testing.T) {
	cfg := fakeConfig(t)
	cfg.CallTimeout = MaxCallTimeout
	c := startFake(t, cfg)
	w := watchStdin(c, 0)
	expired := newHandDeadline()
	expired.expire()
	if _, err := c.Gap(expired, "never sent", ""); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("expired deadline: err = %v, want ErrCallTimeout", err)
	}
	select {
	case <-w.entered:
		t.Fatal("a request was written after its deadline had ended")
	default:
	}
	c.mu.Lock()
	kept := c.p != nil && c.p.stdin == io.WriteCloser(w)
	c.mu.Unlock()
	if !kept {
		t.Fatal("the process was replaced although nothing was written")
	}
	if g, err := c.Gap(context.Background(), "next", "same"); err != nil || g.MustHaves[0].Requirement != "same" {
		t.Fatalf("next call on the kept process: %+v %v", g, err)
	}
}

// A child that dies while a request is being written fails the call with
// ErrServerGone (the write breaks), not a timeout, and Restart recovers.
func TestServerDiesMidWrite(t *testing.T) {
	c, p := stoppedServer(t)
	w := watchStdin(c, len(bigRequest))
	go func() {
		<-w.entered
		_ = p.cmd.Process.Kill()
	}()
	if err := gapAsync(t, c, p, context.Background(), bigRequest)(10 * time.Second); !errors.Is(err, ErrServerGone) {
		t.Fatalf("child died mid-write: err = %v, want ErrServerGone", err)
	}
	if err := c.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if _, err := c.Gap(context.Background(), "alive", ""); err != nil {
		t.Fatalf("call after Restart: %v", err)
	}
}

func TestStartFailures(t *testing.T) {
	if _, err := Start(context.Background(), Config{}); err == nil {
		t.Fatal("empty BinaryPath accepted")
	}
	if _, err := Start(context.Background(), Config{BinaryPath: fakepath.Abs("/nonexistent/devprism")}); err == nil {
		t.Fatal("missing binary accepted")
	}
	// A server that never answers the handshake must hit StartTimeout.
	cfg := fakeConfig(t)
	// A cat echoes our request back: the id matches but method is set, so it is ignored.
	cfg.Env = []string{"VANI_FAKE_CAT=1"}
	cfg.StartTimeout = 300 * time.Millisecond
	if _, err := Start(context.Background(), cfg); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("silent server: err = %v, want ErrCallTimeout", err)
	}
}

func waitPendingCount(t *testing.T, p *proc, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p.pendMu.Lock()
		n := len(p.pending)
		p.pendMu.Unlock()
		if n == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.pendMu.Lock()
	n := len(p.pending)
	p.pendMu.Unlock()
	t.Fatalf("pending count = %d, want %d", n, want)
}

func checkNoGoroutineLeak(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("goroutine leak: before=%d after=%d", before, runtime.NumGoroutine())
}

// Concurrent CallTool requests against an out-of-order async MCP server must
// overlap on the single stdio pipe and resolve to the exact caller by JSON-RPC id.
func TestConcurrentOutOfOrderResponsesMatchByID(t *testing.T) {
	c := startFake(t, fakeConfig(t, "VANI_FAKE_CONCURRENT=1"))
	const n = 8
	// Reverse delays so later requests finish well before earlier ones.
	delays := []int{240, 210, 180, 150, 120, 90, 60, 20}
	finishOrder := make(chan int, n)
	errs := make(chan error, n)

	start := time.Now()
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			persona := fmt.Sprintf("persona-%d", idx)
			g, err := c.Gap(context.Background(), fmt.Sprintf("DELAY:%d", delays[idx]), persona)
			if err != nil {
				errs <- fmt.Errorf("call %d: %w", idx, err)
				return
			}
			if len(g.MustHaves) == 0 || g.MustHaves[0].Requirement != persona {
				errs <- fmt.Errorf("call %d: got persona %+v, want %q", idx, g.MustHaves, persona)
				return
			}
			finishOrder <- idx
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	close(finishOrder)
	var order []int
	for idx := range finishOrder {
		order = append(order, idx)
	}
	// If calls were serialized, elapsed would be >= sum(delays) = 1070ms and
	// order[0] would be 0. Overlapping calls finish well under 700ms and the
	// fastest call finishes before the slowest one.
	if elapsed >= 800*time.Millisecond {
		t.Fatalf("calls appear serialized: elapsed %v (sum of delays = 1070ms)", elapsed)
	}
	if order[0] == 0 {
		t.Fatalf("expected out-of-order completion, finish order = %v", order)
	}
	waitPendingCount(t, c.p, 0)
}

// A stalled stdin write kills the process, returns ErrCallTimeout to the
// writing caller, fails all other in-flight callers with ErrServerGone, and
// leaks zero goroutines.
func TestConcurrentStalledWriteFailsAllInFlightCallers(t *testing.T) {
	before := runtime.NumGoroutine()
	cfg := fakeConfig(t, "VANI_FAKE_CONCURRENT=1")
	cfg.CallTimeout = MaxCallTimeout
	c, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	p := c.p

	const inflight = 2
	inFlightErrs := make(chan error, inflight)
	for range inflight {
		go func() {
			_, err := c.Gap(context.Background(), "HANG", "")
			inFlightErrs <- err
		}()
	}
	waitPendingCount(t, p, inflight)

	// Make the server stop reading stdin while the HANG callers remain pending.
	if _, err := c.Gap(context.Background(), "STOPREAD", ""); err != nil {
		t.Fatalf("STOPREAD: %v", err)
	}

	w := watchStdin(c, len(bigRequest))
	ctx := newHandDeadline()
	go func() {
		<-w.entered
		ctx.expire()
	}()
	if err := gapAsync(t, c, p, ctx, bigRequest)(10 * time.Second); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("stalled writer: err = %v, want ErrCallTimeout", err)
	}
	waitClosed(t, w.returned, 2*closeGrace+time.Second, "the stuck write did not return")

	for i := range inflight {
		select {
		case err := <-inFlightErrs:
			if !errors.Is(err, ErrServerGone) {
				t.Fatalf("in-flight caller %d: err = %v, want ErrServerGone", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("in-flight caller %d did not fail after stalled write kill", i)
		}
	}
	_ = c.Close()
	checkNoGoroutineLeak(t, before)
}

// A process crash mid-flight fails every concurrent in-flight caller with
// ErrServerGone and leaks zero goroutines.
func TestConcurrentProcessCrashFailsAllInFlightCallers(t *testing.T) {
	before := runtime.NumGoroutine()
	c, err := Start(context.Background(), fakeConfig(t, "VANI_FAKE_CONCURRENT=1"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	p := c.p

	const inflight = 3
	errs := make(chan error, inflight+1)
	for range inflight {
		go func() {
			_, err := c.Gap(context.Background(), "HANG", "")
			errs <- err
		}()
	}
	waitPendingCount(t, p, inflight)

	go func() {
		_, err := c.Gap(context.Background(), "DIE", "")
		errs <- err
	}()

	for i := range inflight + 1 {
		select {
		case err := <-errs:
			if !errors.Is(err, ErrServerGone) {
				t.Fatalf("caller %d: err = %v, want ErrServerGone", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("caller %d hung after process crash", i)
		}
	}
	_ = c.Close()
	checkNoGoroutineLeak(t, before)
}

// An oversized response line fails all currently in-flight callers with
// ErrResponseTooLarge, resyncs the stream for subsequent calls, and leaks zero
// goroutines.
func TestConcurrentOversizedResponseFailsAllInFlightCallersAndResyncs(t *testing.T) {
	before := runtime.NumGoroutine()
	cfg := fakeConfig(t, "VANI_FAKE_CONCURRENT=1")
	cfg.MaxResponseBytes = 64 << 10
	c, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	p := c.p

	const inflight = 2
	errs := make(chan error, inflight+1)
	for range inflight {
		go func() {
			_, err := c.Gap(context.Background(), "HANG", "")
			errs <- err
		}()
	}
	waitPendingCount(t, p, inflight)

	go func() {
		_, err := c.Gap(context.Background(), "BIG", "")
		errs <- err
	}()

	for i := range inflight + 1 {
		select {
		case err := <-errs:
			if !errors.Is(err, ErrResponseTooLarge) {
				t.Fatalf("caller %d: err = %v, want ErrResponseTooLarge", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("caller %d hung after oversized line", i)
		}
	}

	g, err := c.Gap(context.Background(), "after", "resynced")
	if err != nil || g.MustHaves[0].Requirement != "resynced" {
		t.Fatalf("stream did not resync: %+v %v", g, err)
	}
	waitPendingCount(t, p, 0)
	_ = c.Close()
	checkNoGoroutineLeak(t, before)
}

// Cancelling a caller context cleans up its pending entry immediately and a
// late response for that ID is discarded without disturbing other callers.
func TestConcurrentCancelCleansUpPendingAndDiscardsLateResponse(t *testing.T) {
	c := startFake(t, fakeConfig(t, "VANI_FAKE_CONCURRENT=1"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	if _, err := c.Gap(ctx, "DELAY:200", "cancelled"); !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("err = %v, want ErrCallTimeout", err)
	}
	waitPendingCount(t, c.p, 0)

	g, err := c.Gap(context.Background(), "DELAY:10", "fresh")
	if err != nil || g.MustHaves[0].Requirement != "fresh" {
		t.Fatalf("subsequent call failed: %+v %v", g, err)
	}
	// Wait past the cancelled call's 200ms late reply and ensure another call still works.
	time.Sleep(220 * time.Millisecond)
	g, err = c.Gap(context.Background(), "after-late", "still-fresh")
	if err != nil || g.MustHaves[0].Requirement != "still-fresh" {
		t.Fatalf("call after late reply failed: %+v %v", g, err)
	}
	waitPendingCount(t, c.p, 0)
}

// Restart and Close serialize with process lifecycle state without racing
// against active concurrent callers.
func TestConcurrentRestartAndCloseSerialized(t *testing.T) {
	cfg := fakeConfig(t, "VANI_FAKE_CONCURRENT=1")
	cfg.MaxRestarts = 4
	c, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := c.Gap(context.Background(), "DELAY:80", fmt.Sprintf("p%d", idx))
			if err != nil && !errors.Is(err, ErrServerGone) {
				t.Errorf("caller %d unexpected err: %v", idx, err)
			}
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	if err := c.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	wg.Wait()

	if g, err := c.Gap(context.Background(), "post-restart", "ok"); err != nil || g.MustHaves[0].Requirement != "ok" {
		t.Fatalf("post-restart call: %+v %v", g, err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func BenchmarkClientCallTool(b *testing.B) {
	const (
		delayMS = 10
		batch   = 16
	)
	for _, mode := range []struct {
		name string
		env  []string
	}{
		{"concurrent_server", []string{"VANI_FAKE_CONCURRENT=1", "VANI_FAKE_QUIET=1", fmt.Sprintf("VANI_FAKE_DELAY_MS=%d", delayMS)}},
		{"serial_server", []string{"VANI_FAKE_QUIET=1", fmt.Sprintf("VANI_FAKE_DELAY_MS=%d", delayMS)}},
	} {
		for _, workers := range []int{1, 4} {
			b.Run(fmt.Sprintf("%s/workers=%d", mode.name, workers), func(b *testing.B) {
				c, err := Start(context.Background(), Config{
					BinaryPath:   os.Args[0],
					Args:         []string{"-test.run=^TestHelperProcess$"},
					Env:          append([]string{"VANI_FAKE_SERVER=1"}, mode.env...),
					CallTimeout:  10 * time.Second,
					StartTimeout: 10 * time.Second,
				})
				if err != nil {
					b.Fatalf("Start: %v", err)
				}
				b.Cleanup(func() { _ = c.Close() })

				b.ResetTimer()
				var total time.Duration
				for range b.N {
					start := time.Now()
					jobs := make(chan int, batch)
					for i := range batch {
						jobs <- i
					}
					close(jobs)
					var wg sync.WaitGroup
					errCh := make(chan error, workers)
					for range workers {
						wg.Add(1)
						go func() {
							defer wg.Done()
							for range jobs {
								if _, err := c.Gap(context.Background(), "jd", ""); err != nil {
									errCh <- err
									return
								}
							}
						}()
					}
					wg.Wait()
					total += time.Since(start)
					close(errCh)
					if err := <-errCh; err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(b.N*batch)/total.Seconds(), "calls/s")
			})
		}
	}
}
