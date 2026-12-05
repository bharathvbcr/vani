//go:build unix

package agentcli

import (
	"errors"
	"syscall"
	"testing"
)

// processRunning reports whether pid names a live process. A zombie still
// answers signal 0, so a caller polls until its parent reaps it.
func processRunning(t *testing.T, pid int) bool {
	t.Helper()
	err := syscall.Kill(pid, 0)
	switch {
	case err == nil, errors.Is(err, syscall.EPERM):
		return true
	case errors.Is(err, syscall.ESRCH):
		return false
	}
	t.Fatalf("signal 0 to pid %d: %v", pid, err)
	return false
}
