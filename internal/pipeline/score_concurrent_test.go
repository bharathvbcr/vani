package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
)

// TestPipelineMockDevPrism is a re-exec helper that speaks DevPrism's
// newline-delimited JSON-RPC stdio protocol in either serial or concurrent
// mode for pipeline scoring benchmarks.
func TestPipelineMockDevPrism(t *testing.T) {
	if os.Getenv("VANI_PIPE_MOCK_DEVPRISM") != "1" {
		return
	}
	concurrent := os.Getenv("VANI_PIPE_MOCK_CONCURRENT") == "1"
	delayMS, _ := strconv.Atoi(os.Getenv("VANI_PIPE_MOCK_DELAY_MS"))
	delay := time.Duration(delayMS) * time.Millisecond

	var sendMu sync.Mutex
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		sendMu.Lock()
		_, _ = out.Write(append(b, '\n'))
		_ = out.Flush()
		sendMu.Unlock()
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 8<<20)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		idCopy := append(json.RawMessage(nil), req.ID...)
		method := req.Method
		toolName := req.Params.Name

		handle := func() {
			switch method {
			case "initialize":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"error":   map[string]any{"code": -32601, "message": "Method not found: initialize"},
				})
			case "tools/list":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"result": map[string]any{"tools": []any{
						map[string]any{"name": "resume_score_and_select", "inputSchema": map[string]any{"type": "object"}},
						map[string]any{"name": "resume_gap_analysis", "inputSchema": map[string]any{"type": "object"}},
					}},
				})
			case "tools/call":
				if delay > 0 {
					time.Sleep(delay)
				}
				switch toolName {
				case "resume_gap_analysis":
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      idCopy,
						"result": map[string]any{
							"coveragePercentage": 75.0,
							"mustHave": map[string]any{"items": []any{
								map[string]any{"skill": "go", "status": "covered"},
								map[string]any{"skill": "rust", "status": "missing"},
							}},
						},
					})
				case "resume_score_and_select":
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      idCopy,
						"result": map[string]any{
							"pageBudget": 2,
							"selectedBlocks": []any{
								map[string]any{"blockId": "blk-1", "score": 0.9},
								map[string]any{"blockId": "blk-2", "score": 0.5},
							},
						},
					})
				default:
					send(map[string]any{"jsonrpc": "2.0", "id": idCopy, "result": map[string]any{"ok": true}})
				}
			}
		}

		if concurrent && method == "tools/call" {
			go handle()
		} else {
			handle()
		}
	}
	os.Exit(0)
}

func startPipelineMockClient(tb testing.TB, concurrent bool, delayMS int) *resume.Client {
	tb.Helper()
	env := []string{
		"VANI_PIPE_MOCK_DEVPRISM=1",
		fmt.Sprintf("VANI_PIPE_MOCK_DELAY_MS=%d", delayMS),
	}
	if concurrent {
		env = append(env, "VANI_PIPE_MOCK_CONCURRENT=1")
	}
	c, err := resume.Start(context.Background(), resume.Config{
		BinaryPath:   os.Args[0],
		Args:         []string{"-test.run=^TestPipelineMockDevPrism$"},
		Env:          env,
		CallTimeout:  10 * time.Second,
		StartTimeout: 10 * time.Second,
	})
	if err != nil {
		tb.Fatalf("resume.Start: %v", err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}

// memLedger is a lightweight thread-safe in-memory ledger for scoring benchmarks.
type benchMemLedger struct {
	mu    sync.Mutex
	recs  map[posting.Key]*ledger.Record
	order []posting.Key
}

func newBenchMemLedger(n int) *benchMemLedger {
	m := &benchMemLedger{recs: make(map[posting.Key]*ledger.Record, n)}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range n {
		k := posting.Key(fmt.Sprintf("gh:acme:%03d", i))
		m.recs[k] = &ledger.Record{
			Key:         k,
			Status:      posting.Triaged,
			FirstSeen:   at,
			LastEvent:   at,
			Annotations: map[string]string{},
			Posting: posting.Posting{
				Key:         k,
				Company:     "Acme",
				Title:       "Systems Engineer",
				Description: "Build distributed Go systems with strong concurrency.",
			},
		}
		m.order = append(m.order, k)
	}
	return m
}

func (m *benchMemLedger) Append(ctx context.Context, e ledger.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[e.Key]
	if !ok {
		r = &ledger.Record{Key: e.Key, Annotations: map[string]string{}, FirstSeen: e.At}
		m.recs[e.Key] = r
		m.order = append(m.order, e.Key)
	}
	r.LastEvent = e.At
	r.Status = e.Status
	if e.Posting != nil {
		r.Posting = *e.Posting
	}
	for k, v := range e.Annotations {
		r.Annotations[k] = v
	}
	return nil
}

func (m *benchMemLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	for _, e := range evs {
		if err := m.Append(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (m *benchMemLedger) Get(k posting.Key) (ledger.Record, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[k]
	if !ok {
		return ledger.Record{}, false
	}
	cp := *r
	cp.Annotations = make(map[string]string, len(r.Annotations))
	for ak, av := range r.Annotations {
		cp.Annotations[ak] = av
	}
	return cp, true
}

func (m *benchMemLedger) All() []ledger.Record {
	m.mu.Lock()
	keys := append([]posting.Key(nil), m.order...)
	m.mu.Unlock()
	out := make([]ledger.Record, 0, len(keys))
	for _, k := range keys {
		r, _ := m.Get(k)
		out = append(out, r)
	}
	return out
}

func (m *benchMemLedger) Close() error { return nil }

// BenchmarkScoreAnnotationsMockDevPrism benchmarks Runner.scoreAnnotations over
// a real resume.Client talking to either a concurrent or serial mock DevPrism.
func BenchmarkScoreAnnotationsMockDevPrism(b *testing.B) {
	const delayMS = 10
	rec := ledger.Record{
		Key: "gh:acme:1",
		Posting: posting.Posting{
			Company:     "Acme",
			Description: "Build distributed Go systems.",
		},
	}
	for _, mode := range []struct {
		name       string
		concurrent bool
	}{
		{"concurrent_server", true},
		{"serial_server", false},
	} {
		b.Run(mode.name, func(b *testing.B) {
			c := startPipelineMockClient(b, mode.concurrent, delayMS)
			r := &Runner{Scorer: c}
			b.ResetTimer()
			for range b.N {
				if _, err := r.scoreAnnotations(context.Background(), rec); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkAdvanceScoringMockDevPrism benchmarks multi-worker pipeline.Advance
// through the scoring stage over a single resume.Client talking to either a
// concurrent or serial mock DevPrism binary.
func BenchmarkAdvanceScoringMockDevPrism(b *testing.B) {
	const (
		delayMS  = 10
		postings = 16
	)
	for _, mode := range []struct {
		name       string
		concurrent bool
	}{
		{"concurrent_server", true},
		{"serial_server", false},
	} {
		for _, workers := range []int{1, 4} {
			b.Run(fmt.Sprintf("%s/workers=%d", mode.name, workers), func(b *testing.B) {
				c := startPipelineMockClient(b, mode.concurrent, delayMS)
				b.ResetTimer()
				var total time.Duration
				for range b.N {
					b.StopTimer()
					l := newBenchMemLedger(postings)
					r := &Runner{Ledger: l, Scorer: c, SkipExplain: true}
					b.StartTimer()
					start := time.Now()
					rep, err := Advance(context.Background(), AdvancePlan{
						Limit:   postings,
						Workers: workers,
					}, AdvanceDeps{
						Records: l.All(),
						Advance: r.Advance,
						Runner:  r,
					})
					total += time.Since(start)
					if err != nil || rep.Attempted != postings || rep.Failed != 0 {
						b.Fatalf("Advance err=%v rep=%+v", err, rep)
					}
				}
				perPosting := total / time.Duration(b.N*postings)
				b.ReportMetric(float64(perPosting.Microseconds())/1000.0, "ms/posting")
				b.ReportMetric(float64(b.N*postings)/total.Seconds(), "postings/s")
			})
		}
	}
}

type mockEmployerLookup map[string]EmployerInfo

func (m mockEmployerLookup) Employer(company string) EmployerInfo { return m[company] }

type concurrentTestScorer struct {
	gapFn   func(ctx context.Context, jd, persona string) (resume.Gap, error)
	scoreFn func(ctx context.Context, jd, persona string) (resume.Score, error)
}

func (s concurrentTestScorer) Gap(ctx context.Context, jd, persona string) (resume.Gap, error) {
	return s.gapFn(ctx, jd, persona)
}

func (s concurrentTestScorer) Score(ctx context.Context, jd, persona string) (resume.Score, error) {
	return s.scoreFn(ctx, jd, persona)
}

// Runner.scoreAnnotations must launch Gap and Score concurrently so a 2-party
// barrier between them completes immediately rather than deadlocking.
func TestScoreAnnotationsRunsGapAndScoreConcurrently(t *testing.T) {
	gapStarted := make(chan struct{})
	scoreStarted := make(chan struct{})
	sc := concurrentTestScorer{
		gapFn: func(ctx context.Context, _, _ string) (resume.Gap, error) {
			close(gapStarted)
			select {
			case <-scoreStarted:
				return resume.Gap{CoveragePct: 80, MustHaves: []resume.Coverage{{Requirement: "go", Status: "covered"}}}, nil
			case <-ctx.Done():
				return resume.Gap{}, ctx.Err()
			}
		},
		scoreFn: func(ctx context.Context, _, _ string) (resume.Score, error) {
			close(scoreStarted)
			select {
			case <-gapStarted:
				return resume.Score{BlockIDs: []string{"b1", "b2", "b3"}}, nil
			case <-ctx.Done():
				return resume.Score{}, ctx.Err()
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := &Runner{Scorer: sc}
	ann, err := r.scoreAnnotations(ctx, ledger.Record{Key: "gh:acme:1", Posting: posting.Posting{Description: "jd"}})
	if err != nil {
		t.Fatalf("scoreAnnotations: %v", err)
	}
	want := map[string]string{
		ledger.AnnRank:            "80",
		ledger.AnnCoverage:        "80",
		ledger.AnnBlocks:          "3",
		ledger.AnnCoverageUnknown: "",
	}
	if !reflect.DeepEqual(ann, want) {
		t.Fatalf("ann = %v, want %v", ann, want)
	}
}

// Runner.scoreAnnotations must produce identical ledger annotations to the
// sequential implementation across standard, preferred-employer, missing/weak,
// and NoMustHaves cases.
func TestScoreAnnotationsOutputParity(t *testing.T) {
	rec := ledger.Record{
		Key:     "gh:acme:42",
		Posting: posting.Posting{Company: "Acme", Description: "jd"},
	}
	cases := []struct {
		name      string
		gap       resume.Gap
		score     resume.Score
		preferEmp []string
		want      map[string]string
		wantFO    int
	}{
		{
			name: "coverage with missing, weak, and preferred employer boost",
			gap: resume.Gap{
				CoveragePct: 62.5,
				MustHaves: []resume.Coverage{
					{Requirement: "Go", Status: "covered"},
					{Requirement: "Kubernetes", Status: "weak"},
					{Requirement: "Rust", Status: "missing"},
				},
			},
			score:     resume.Score{BlockIDs: []string{"b1", "b2"}},
			preferEmp: []string{"ai_native"},
			want: map[string]string{
				ledger.AnnRank:            strconv.FormatFloat(62.5+ledger.EmployerRankBoost, 'f', -1, 64),
				ledger.AnnCoverage:        "62.5",
				ledger.AnnBlocks:          "2",
				ledger.AnnCoverageUnknown: "",
				ledger.AnnMissing:         "Rust; Kubernetes (weak)",
			},
		},
		{
			name: "no must haves clears rank/coverage/missing and records fail-open",
			gap:  resume.Gap{CoveragePct: 0, NoMustHaves: true},
			score: resume.Score{
				BlockIDs: []string{"b1"},
			},
			want: map[string]string{
				ledger.AnnRank:            "",
				ledger.AnnCoverage:        "",
				ledger.AnnMissing:         "",
				ledger.AnnBlocks:          "1",
				ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves,
			},
			wantFO: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fo := &FailOpen{}
			r := &Runner{
				Funnel: Funnel{FailOpen: fo},
				Scorer: concurrentTestScorer{
					gapFn:   func(context.Context, string, string) (resume.Gap, error) { return tc.gap, nil },
					scoreFn: func(context.Context, string, string) (resume.Score, error) { return tc.score, nil },
				},
				Employer:        mockEmployerLookup{"Acme": {Attributes: []string{"ai_native"}}},
				PreferEmployers: tc.preferEmp,
			}
			got, err := r.scoreAnnotations(context.Background(), rec)
			if err != nil {
				t.Fatalf("scoreAnnotations: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ann = %v, want %v", got, tc.want)
			}
			if fo.Counts().CoverageUnknown != tc.wantFO {
				t.Fatalf("CoverageUnknown = %d, want %d", fo.Counts().CoverageUnknown, tc.wantFO)
			}
		})
	}
}

// An error in either Gap or Score cancels the sibling call's context and
// returns the exact "pipeline: gap" or "pipeline: score" wrapped root error.
func TestScoreAnnotationsErrorWrappingAndSiblingCancellation(t *testing.T) {
	rec := ledger.Record{Key: "gh:acme:99", Posting: posting.Posting{Description: "jd"}}

	t.Run("gap error cancels score and wraps pipeline: gap", func(t *testing.T) {
		gapBoom := errors.New("gap boom")
		scoreCancelled := make(chan struct{})
		r := &Runner{
			Scorer: concurrentTestScorer{
				gapFn: func(context.Context, string, string) (resume.Gap, error) {
					return resume.Gap{}, gapBoom
				},
				scoreFn: func(ctx context.Context, _, _ string) (resume.Score, error) {
					<-ctx.Done()
					close(scoreCancelled)
					return resume.Score{}, ctx.Err()
				},
			},
		}
		_, err := r.scoreAnnotations(context.Background(), rec)
		if !errors.Is(err, gapBoom) {
			t.Fatalf("err = %v, want errors.Is(gapBoom)", err)
		}
		if !strings.HasPrefix(err.Error(), "pipeline: gap gh:acme:99: ") {
			t.Fatalf("err = %q, want prefix %q", err.Error(), "pipeline: gap gh:acme:99: ")
		}
		select {
		case <-scoreCancelled:
		default:
			t.Fatal("Score context was not cancelled when Gap failed")
		}
	})

	t.Run("score error cancels gap and wraps pipeline: score", func(t *testing.T) {
		scoreBoom := errors.New("score boom")
		gapCancelled := make(chan struct{})
		r := &Runner{
			Scorer: concurrentTestScorer{
				gapFn: func(ctx context.Context, _, _ string) (resume.Gap, error) {
					<-ctx.Done()
					close(gapCancelled)
					return resume.Gap{}, ctx.Err()
				},
				scoreFn: func(context.Context, string, string) (resume.Score, error) {
					return resume.Score{}, scoreBoom
				},
			},
		}
		_, err := r.scoreAnnotations(context.Background(), rec)
		if !errors.Is(err, scoreBoom) {
			t.Fatalf("err = %v, want errors.Is(scoreBoom)", err)
		}
		if !strings.HasPrefix(err.Error(), "pipeline: score gh:acme:99: ") {
			t.Fatalf("err = %q, want prefix %q", err.Error(), "pipeline: score gh:acme:99: ")
		}
		select {
		case <-gapCancelled:
		default:
			t.Fatal("Gap context was not cancelled when Score failed")
		}
	})
}
