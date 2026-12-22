// Package timelimit is the one place tests turn "this must not take long" into
// a wall-clock limit that also holds under the race detector.
//
// Such a limit exists to catch work that grew out of proportion (quadratic
// where it was linear), not to time the machine. The race detector alone makes
// this code several times slower, and CI runs the whole suite under it at once
// on a small runner, where linear work overran limits set without it by up to
// 2.8 times. A limit with too little room fails on every run, and then hides
// the next real failure.
package timelimit

import "time"

// raceFactor is how much longer a limit is under the race detector.
const raceFactor = 8

// Limit is d, or raceFactor times d when the test runs under the race detector.
func Limit(d time.Duration) time.Duration {
	if RaceEnabled {
		return raceFactor * d
	}
	return d
}
