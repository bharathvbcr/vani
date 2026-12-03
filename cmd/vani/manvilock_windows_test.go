//go:build windows

package main

import (
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// holdManviLock takes the lock Manvi's budget ledger takes on its lock file:
// an exclusive LockFileEx on byte 0 (Manvi's internal/filelock). Vani's
// filelock locks another byte on Windows, so it would not stand in for Manvi.
func holdManviLock(t *testing.T, f *os.File) {
	t.Helper()
	const failImmediately, exclusive = 0x1, 0x2
	ol := new(syscall.Overlapped)
	r, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx").Call(f.Fd(), failImmediately|exclusive, 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if r == 0 {
		t.Fatalf("lock %s as Manvi does: %v", f.Name(), err)
	}
}
