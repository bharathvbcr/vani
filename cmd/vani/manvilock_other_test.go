//go:build !windows

package main

import (
	"os"
	"testing"

	"github.com/bharathvbcr/Vani/internal/filelock"
)

// holdManviLock takes the lock Manvi's budget ledger takes on its lock file.
// On Unix both Manvi and Vani flock the whole file, so Vani's filelock is the
// same lock.
func holdManviLock(t *testing.T, f *os.File) {
	t.Helper()
	if err := filelock.TryLock(f, true); err != nil {
		t.Fatal(err)
	}
}
