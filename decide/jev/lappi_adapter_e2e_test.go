package jev

// The real Jev client against Lappi's qd-runtime Jev HTTP adapter (Lappi-decision,
// crates/qd-runtime/src/jev_http.rs). The adapter runs a scripted stub model there; this file
// runs here, so it is gated on QD_JEV_ENDPOINT and SKIPs without it. The Lappi side
// (cargo test -p qd-runtime --test jev_http -- --ignored) starts the adapter, sets the
// variables, runs this test, and FAILS if any subtest skipped or did not pass: a skip is not a
// result.
//
// What it pins is how the client reads each outcome of a model that has no abstain and no
// refusal in this dialect:
//
//	answered          -> Answered, Value, Jev.Probability = the model's own probability
//	noul (abstain)    -> Failed / missing_choice for that slot only, with no value
//	refusal           -> HTTP 422: Unavailable / transport plus an error, the backend stays on
//	wrong bearer      -> HTTP 401: ErrAuth, which latches this backend off (intended)
//
// The request contract the adapter reads: state is {"task": <trained task id>, "text": <context>}
// (and optionally "order": {slot: [options]}), and Config.Name is not "jev".

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/decide"
)

// netDoer sends the test's requests and records each response's status, so a
// subtest pins the status the adapter answered with and not only how the
// client read it: the client reads a 500 as it reads a 422, and a 403 as a 401.
type netDoer struct {
	c        *http.Client
	mu       sync.Mutex
	statuses []int
}

func (d *netDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := d.c.Do(req.WithContext(ctx))
	if resp != nil {
		d.mu.Lock()
		d.statuses = append(d.statuses, resp.StatusCode)
		d.mu.Unlock()
	}
	return resp, err
}

// first is the status of the first response, or 0 when none came back.
func (d *netDoer) first() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.statuses) == 0 {
		return 0
	}
	return d.statuses[0]
}

func adapterBackend(t *testing.T, key string) (*Backend, *netDoer) {
	t.Helper()
	endpoint := os.Getenv("QD_JEV_ENDPOINT")
	if endpoint == "" {
		t.Skip("QD_JEV_ENDPOINT is not set: no Lappi adapter to talk to")
	}
	d := &netDoer{c: &http.Client{Timeout: 15 * time.Second}}
	b, err := New(Config{
		Endpoint:    endpoint,
		Model:       "lappi-test",
		Key:         key,
		Name:        "lappi-adapter",
		Timeout:     10 * time.Second,
		MaxAttempts: 1,
		State: func(q decide.Question) any {
			return map[string]string{"task": q.Task, "text": string(q.Context)}
		},
	}, d)
	if err != nil {
		t.Fatal(err)
	}
	return b, d
}

func adapterQuestion(task, text string, slots ...decide.Slot) decide.Question {
	return decide.Question{Task: task, Prompt: "Does the posting fit?", Context: []byte(text), Slots: slots}
}

func TestLappiAdapter(t *testing.T) {
	token := os.Getenv("QD_JEV_TOKEN")
	roleFit := decide.Slot{Name: "role_fit", Options: []string{"strong", "weak", "none"}}
	ctx := context.Background()

	t.Run("Answered", func(t *testing.T) {
		b, _ := adapterBackend(t, token)
		a, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "@stub role_fit=strong@0.8\nposting", roleFit))
		if err != nil {
			t.Fatal(err)
		}
		rd := a.Slots["role_fit"]
		if a.Backend != "lappi-adapter" || rd.Reading != decide.Answered || rd.Value != "strong" {
			t.Fatalf("got backend %q reading %+v", a.Backend, rd)
		}
		if rd.Jev == nil || math.Abs(rd.Jev.Probability-0.8) > 1e-6 {
			t.Fatalf("the client must read the model's own probability, got %+v", rd.Jev)
		}
	})

	t.Run("Abstained", func(t *testing.T) {
		b, _ := adapterBackend(t, token)
		a, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "@stub role_fit=noul\nposting", roleFit))
		if err != nil {
			t.Fatalf("an abstention is not a transport fault: %v", err)
		}
		rd := a.Slots["role_fit"]
		if rd.Reading != decide.Failed || rd.Detail != "missing_choice" || rd.Value != "" || rd.Jev != nil {
			t.Fatalf("an abstention must read as not answered with no invented choice, got %+v", rd)
		}
		if !b.Serves("career.jd_triage") {
			t.Fatal("an abstention switched the backend off")
		}
	})

	t.Run("Mixed", func(t *testing.T) {
		b, _ := adapterBackend(t, token)
		x := decide.Slot{Name: "a", Options: []string{"x", "y"}}
		y := decide.Slot{Name: "b", Options: []string{"x", "y"}}
		a, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "@stub a=y\n@stub b=noul\nposting", x, y))
		if err != nil {
			t.Fatal(err)
		}
		if got := a.Slots["a"]; got.Reading != decide.Answered || got.Value != "y" {
			t.Fatalf("slot a: %+v", got)
		}
		if got := a.Slots["b"]; got.Reading != decide.Failed || got.Value != "" {
			t.Fatalf("slot b: %+v", got)
		}
	})

	t.Run("Refused", func(t *testing.T) {
		b, d := adapterBackend(t, token)
		// "noul" is qd's reserved abstain label, so an option of that name is a refusal of the
		// whole request (reserved_option_name) that this client's own validation lets through.
		reserved := decide.Slot{Name: "role_fit", Options: []string{"noul", "other"}}
		a, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "posting", reserved))
		if err == nil {
			t.Fatal("a refusal must reach the client as an error status, not as an answer")
		}
		if errors.Is(err, ErrAuth) {
			t.Fatalf("a refusal must never read as an auth failure (it would latch the backend off): %v", err)
		}
		if s := d.first(); s != http.StatusUnprocessableEntity {
			t.Fatalf("the refusal came back as HTTP %d, want 422: an adapter fault must not pass as a refusal", s)
		}
		rd := a.Slots["role_fit"]
		if rd.Reading != decide.Unavailable || rd.Detail != "transport" || rd.Value != "" {
			t.Fatalf("got %+v", rd)
		}
		if !b.Serves("career.jd_triage") {
			t.Fatal("a refusal switched the backend off")
		}
		again, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "@stub role_fit=weak\nposting", roleFit))
		if err != nil || again.Slots["role_fit"].Reading != decide.Answered {
			t.Fatalf("the backend must still answer after a refusal: %v %+v", err, again.Slots["role_fit"])
		}
	})

	t.Run("BadToken", func(t *testing.T) {
		if token == "" {
			t.Skip("QD_JEV_TOKEN is not set: the adapter is not asking for a token")
		}
		b, d := adapterBackend(t, token+"-wrong")
		a, err := b.Decide(ctx, adapterQuestion("career.jd_triage", "@stub role_fit=strong\nposting", roleFit))
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("want ErrAuth for a wrong token, got %v", err)
		}
		if s := d.first(); s != http.StatusUnauthorized {
			t.Fatalf("a wrong token came back as HTTP %d, want 401", s)
		}
		if rd := a.Slots["role_fit"]; rd.Reading != decide.Unavailable || rd.Detail != "auth" {
			t.Fatalf("got %+v", rd)
		}
		if b.Serves("career.jd_triage") {
			t.Fatal("a rejected key must switch this backend off, as it does for OpenRouter")
		}
	})
}
