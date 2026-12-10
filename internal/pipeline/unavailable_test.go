package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// When no backend could read a posting (the day's LLM budget is spent, the
// provider is down, every call timed out) that is not an uncertain answer: the
// posting stays live so the next run triages it, instead of being marked unsure
// and never asked about again.
func TestTriageWithNoReadingStaysLive(t *testing.T) {
	ans := decide.Answer{Backend: "llm", Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.Unavailable, Detail: "error"},
		"level":  {Reading: decide.Unavailable, Detail: "deadline"},
	}}
	r, l, k := runnerWith(t, ans, nil)
	err := r.Advance(ctx, k)
	if !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("err = %v, want ErrTriageUnavailable", err)
	}
	if got := rec(t, l, k); got.Status != posting.Live {
		t.Fatalf("status %s, want live", got.Status)
	}
}

// One unavailable slot beside an answered slot is a partial outage: it defers
// with ErrTriageUnavailable and stays Live with no triage annotations written.
func TestPartlyUnavailableIsStillUnsure(t *testing.T) {
	ans := decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.Unavailable, Detail: "error"},
		"level":  {Reading: decide.Answered, Value: "senior"},
	}}
	r, l, k := runnerWith(t, ans, nil)
	before := rec(t, l, k)
	err := r.Advance(ctx, k)
	if !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("err = %v, want ErrTriageUnavailable", err)
	}
	got := rec(t, l, k)
	if got.Status != posting.Live {
		t.Fatalf("status %s, want live", got.Status)
	}
	if !reflect.DeepEqual(got, before) {
		t.Fatalf("partial outage mutated ledger record:\n got %+v\nwant %+v", got, before)
	}
	for annKey := range got.Annotations {
		if strings.HasPrefix(annKey, ledger.AnnTriagePrefix) {
			t.Errorf("unexpected triage annotation %s=%q on deferred partial-outage record", annKey, got.Annotations[annKey])
		}
	}
}

// Even when an answered slot would confidently drop the posting, a partial
// outage on another slot still defers uniformly before DropPolicy.Evaluate so
// a broken remote backend is never hidden from StopUnreadStreak.
func TestPartlyUnavailableWithConfidentDropStillDefers(t *testing.T) {
	ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
		"remote": jev("onsite", 0.99),
		"level":  {Reading: decide.Unavailable, Detail: "budget"},
	}}
	r, l, k := runnerWith(t, ans, nil)
	err := r.Advance(ctx, k)
	if !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("err = %v, want ErrTriageUnavailable", err)
	}
	if got := rec(t, l, k); got.Status != posting.Live {
		t.Fatalf("status %s, want live", got.Status)
	}
}

// Genuine model uncertainty (Abstained) or unusable output (Failed) beside an
// Answered slot is NOT an outage: it still advances to Unsure with triage.unsure set.
func TestFailedOrAbstainedBesideAnsweredAdvancesToUnsure(t *testing.T) {
	for _, rd := range []decide.Reading{decide.Failed, decide.Abstained} {
		t.Run(string(rd), func(t *testing.T) {
			ans := decide.Answer{Backend: "llm", Slots: map[string]decide.SlotReading{
				"remote": {Reading: rd, Detail: "unusable"},
				"level":  {Reading: decide.Answered, Value: "senior"},
			}}
			r, l, k := runnerWith(t, ans, nil)
			r.SkipScoring, r.SkipExplain = true, true
			if err := r.Advance(ctx, k); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			got := rec(t, l, k)
			if got.Status == posting.Live || got.Annotations["triage.unsure"] == "" {
				t.Fatalf("status %s, annotations %v: want unsure triage", got.Status, got.Annotations)
			}
		})
	}
}

// Running pipeline.Advance against 20 consecutive partial-outage postings stops
// with StopUnreadStreak and leaves all remaining postings Live.
func TestAdvanceStopsWithUnreadStreakOnPartialOutages(t *testing.T) {
	l := openLedger(t)
	const total = MaxConsecutiveUnread + 5
	for i := 0; i < total; i++ {
		p := ghPost(t, fmt.Sprintf("p%02d", i), fmt.Sprintf("job description %d", i))
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	partial := decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.Unavailable, Detail: "error"},
		"level":  {Reading: decide.Answered, Value: "senior"},
	}}
	r := &Runner{
		Ledger:      l,
		Triager:     &fakeTriager{ans: partial},
		Policy:      policy,
		SkipScoring: true,
		SkipExplain: true,
	}
	rep, err := Advance(ctx, AdvancePlan{Limit: total, Workers: 1}, AdvanceDeps{
		Records: l.All(),
		Advance: r.Advance,
		Runner:  r,
	})
	if !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("Advance err = %v, want ErrTriageUnavailable", err)
	}
	if rep.Stopped != StopUnreadStreak {
		t.Fatalf("Stopped = %q, want %q", rep.Stopped, StopUnreadStreak)
	}
	if rep.Unread != MaxConsecutiveUnread || rep.Deferred != total-MaxConsecutiveUnread {
		t.Fatalf("report = %+v, want Unread=%d Deferred=%d", rep, MaxConsecutiveUnread, total-MaxConsecutiveUnread)
	}
	for _, r := range l.All() {
		if r.Status != posting.Live {
			t.Errorf("%s status = %s, want live", r.Key, r.Status)
		}
	}
}

type blockingPartialTriager struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	ans     decide.Answer
}

func (b *blockingPartialTriager) Triage(ctx context.Context, _ posting.Posting) (decide.Answer, error) {
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return b.ans, nil
}

// Returning ErrTriageUnavailable on a partial outage must release ReadCache
// waiters with ok = false so they do not deadlock or inherit the outage.
func TestPartialOutageReleasesReadCacheWaiters(t *testing.T) {
	l := openLedger(t)
	p1 := ghPost(t, "c1", "identical description for cache test")
	p2 := ghPost(t, "c2", "identical description for cache test")
	for _, p := range []posting.Posting{p1, p2} {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	tr := &blockingPartialTriager{
		started: make(chan struct{}),
		release: make(chan struct{}),
		ans: decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
			"remote": {Reading: decide.Unavailable, Detail: "error"},
			"level":  {Reading: decide.Answered, Value: "senior"},
		}},
	}
	r := &Runner{
		Ledger:      l,
		Triager:     tr,
		Policy:      policy,
		SkipScoring: true,
		SkipExplain: true,
		Funnel:      Funnel{Cache: NewReadCache(), ModelID: "test-model"},
	}

	errCh := make(chan error, 2)
	go func() { errCh <- r.Advance(ctx, p1.Key) }()
	<-tr.started
	go func() { errCh <- r.Advance(ctx, p2.Key) }()
	close(tr.release)

	for i := 0; i < 2; i++ {
		if err := <-errCh; !errors.Is(err, ErrTriageUnavailable) {
			t.Fatalf("worker %d err = %v, want ErrTriageUnavailable", i, err)
		}
	}
	for _, k := range []posting.Key{p1.Key, p2.Key} {
		if got := rec(t, l, k); got.Status != posting.Live {
			t.Errorf("%s status = %s, want live", k, got.Status)
		}
	}
}
