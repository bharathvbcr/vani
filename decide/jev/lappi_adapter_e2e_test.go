package jev

// The real Jev client against Lappi's qd-runtime Jev HTTP adapter (Lappi-decision,
// crates/qd-runtime/src/jev_http.rs). The adapter runs a scripted stub model there; this file
// runs here, so it is gated on QD_JEV_ENDPOINT and SKIPs as a whole without it. With an endpoint
// set, QD_JEV_TOKEN is required too (the adapter must ask for a token, or the wrong-bearer case
// cannot run) and a missing one fails the test rather than skipping that case. The endpoint must
// name a loopback host and no redirect is followed: the test sends QD_JEV_TOKEN there. The Lappi side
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
	"net/http/httptest"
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

// adapterEndpoint returns QD_JEV_ENDPOINT, checked as New checks an endpoint,
// when it names a loopback host. The adapter serves only on loopback (it
// refuses any other bind) and the test sends QD_JEV_TOKEN to this endpoint,
// while New accepts https to any host, so any other host is refused here
// before a request leaves.
func adapterEndpoint(raw string) (string, error) {
	u, err := checkEndpoint(raw)
	if err != nil {
		return "", err
	}
	if !isLoopbackHost(u.Hostname()) {
		return "", errors.New("QD_JEV_ENDPOINT must name a loopback host: the Lappi adapter serves only there, and the test sends its token to it")
	}
	return u.String(), nil
}

// adapterClient sends the test's requests and follows no redirect, so a
// loopback endpoint cannot hand a request and its bearer token to another
// address.
func adapterClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the adapter test follows no redirect")
		},
	}
}

func adapterBackend(t *testing.T, endpoint, key string) (*Backend, *netDoer) {
	t.Helper()
	d := &netDoer{c: adapterClient()}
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

// adapterSettings checks the two environment values the test needs once an
// endpoint is set: a loopback endpoint, and a token. An empty token is an error,
// not a skipped case, because a run that cannot send a wrong bearer has not
// pinned the 401 reading and must not look like a pass.
func adapterSettings(raw, token string) (string, error) {
	endpoint, err := adapterEndpoint(raw)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", errors.New("QD_JEV_TOKEN is not set: the adapter must ask for a token so the wrong-bearer case can run")
	}
	return endpoint, nil
}

func adapterQuestion(task, text string, slots ...decide.Slot) decide.Question {
	return decide.Question{Task: task, Prompt: "Does the posting fit?", Context: []byte(text), Slots: slots}
}

func TestLappiAdapter(t *testing.T) {
	raw := os.Getenv("QD_JEV_ENDPOINT")
	if raw == "" {
		t.Skip("QD_JEV_ENDPOINT is not set: no Lappi adapter to talk to")
	}
	token := os.Getenv("QD_JEV_TOKEN")
	endpoint, err := adapterSettings(raw, token)
	if err != nil {
		t.Fatal(err)
	}
	roleFit := decide.Slot{Name: "role_fit", Options: []string{"strong", "weak", "none"}}
	ctx := context.Background()

	t.Run("Answered", func(t *testing.T) {
		b, _ := adapterBackend(t, endpoint, token)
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
		b, _ := adapterBackend(t, endpoint, token)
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
		b, _ := adapterBackend(t, endpoint, token)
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
		b, d := adapterBackend(t, endpoint, token)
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
		b, d := adapterBackend(t, endpoint, token+"-wrong")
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

// The test sends QD_JEV_TOKEN to QD_JEV_ENDPOINT, and New accepts https to any
// host. The adapter serves only on loopback, so any other endpoint is refused
// before a request leaves.
func TestAdapterEndpointIsLoopbackOnly(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:41000/v1/decisions", "http://[::1]:41000/v1/decisions", "http://localhost:41000/v1/decisions"} {
		if _, err := adapterEndpoint(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://example.com/v1/decisions", "https://10.0.0.1/v1/decisions", "https://127.0.0.1.example.com/v1/decisions",
		"http://192.0.2.1/v1/decisions", "https://user:pw@127.0.0.1/v1/decisions", "ftp://127.0.0.1/v1/decisions", "not a url"} {
		if _, err := adapterEndpoint(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// An endpoint without a token must fail the test, never skip the wrong-bearer case.
func TestAdapterSettingsRequireToken(t *testing.T) {
	const ep = "http://127.0.0.1:41000/v1/decisions"
	if _, err := adapterSettings(ep, ""); err == nil {
		t.Error("an empty token was accepted")
	}
	if got, err := adapterSettings(ep, "t"); err != nil || got != ep {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := adapterSettings("https://example.com/x", "t"); err == nil {
		t.Error("a non-loopback endpoint was accepted")
	}
}

// A loopback endpoint must not hand the request, and its bearer token, on to
// another address by redirecting.
func TestAdapterClientFollowsNoRedirect(t *testing.T) {
	var reached int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++ }))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	req, err := http.NewRequest(http.MethodPost, first.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer canary-not-a-token")
	resp, err := adapterClient().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || reached != 0 {
		t.Fatalf("the redirect was followed (err %v, the other server reached %d times)", err, reached)
	}
}
