package pipeline

import (
	"errors"
	"reflect"
	"testing"

	"github.com/bharathvbcr/decide"
)

// An answer in which no slot was read, only skipped for structural reasons
// (an empty router's no_backend, a backend that serves nothing), is still no
// reading: the posting stays Live with ErrTriageUnavailable so the phase's
// unread breaker stops a misconfigured chain loudly. Only a real reading may
// make a posting Unsure (ErrTriageUnavailable's contract).
func TestAllStructuralNotAskedIsNoReadingAndStaysLive(t *testing.T) {
	for _, reason := range []decide.NotAskedReason{
		decide.ReasonNoBackend, decide.ReasonNotServed, decide.ReasonNoRoute,
		decide.ReasonTaskNotTrained, decide.ReasonSlotFiltered,
	} {
		t.Run(string(reason), func(t *testing.T) {
			sr := decide.SlotReading{Reading: decide.NotAsked, NotAskedReason: reason, Detail: string(reason)}
			ans := decide.Answer{Slots: map[string]decide.SlotReading{"remote": sr, "level": sr}}
			if !noReading(ans) {
				t.Fatalf("noReading(all %s) = false, want true", reason)
			}
			r, l, k := runnerWith(t, ans, nil)
			before := rec(t, l, k)
			if err := r.Advance(ctx, k); !errors.Is(err, ErrTriageUnavailable) {
				t.Fatalf("err = %v, want ErrTriageUnavailable", err)
			}
			if got := rec(t, l, k); !reflect.DeepEqual(got, before) {
				t.Fatalf("status %s, annotations %v: an all-structural answer was recorded", got.Status, got.Annotations)
			}
		})
	}
	// Mixed structural and transient: still no reading.
	mixed := decide.Answer{Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute},
		"level":  {Reading: decide.Unavailable},
	}}
	if !noReading(mixed) {
		t.Fatal("noReading(structural + unavailable) = false, want true")
	}
	// One real reading besides structural skips: a reading.
	read := decide.Answer{Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute},
		"level":  {Reading: decide.Answered, Value: "senior"},
	}}
	if noReading(read) {
		t.Fatal("noReading(structural + answered) = true, want false")
	}
}
