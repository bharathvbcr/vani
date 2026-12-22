package timelimit

import (
	"testing"
	"time"
)

func TestLimitIsLongerOnlyUnderTheRaceDetector(t *testing.T) {
	want := 5 * time.Second
	if RaceEnabled {
		want = 40 * time.Second
	}
	if got := Limit(5 * time.Second); got != want {
		t.Fatalf("Limit(5s) = %v with RaceEnabled=%v, want %v", got, RaceEnabled, want)
	}
}
