//go:build windows

package agentcli

import (
	"errors"
	"syscall"
	"testing"
)

// errorInvalidParameter is ERROR_INVALID_PARAMETER, what OpenProcess gives
// for a pid no process has.
const errorInvalidParameter syscall.Errno = 87

// processRunning reports whether pid names a process that has not exited.
func processRunning(t *testing.T, pid int) bool {
	t.Helper()
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, errorInvalidParameter) {
		return false
	}
	if err != nil {
		t.Fatalf("open pid %d: %v", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	ev, err := syscall.WaitForSingleObject(h, 0)
	if err != nil {
		t.Fatalf("wait on pid %d: %v", pid, err)
	}
	return ev != syscall.WAIT_OBJECT_0
}
