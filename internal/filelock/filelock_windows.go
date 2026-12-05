//go:build windows

package filelock

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// The syscall package does not wrap LockFileEx, so it is called from
// kernel32 directly. LockFileEx locks are mandatory: while one handle holds a
// byte, every other handle's reads and writes of it fail. So the lock is one
// byte at lockOffset, far past the end of any file Vani writes, where it
// excludes other lockers without blocking data I/O on the file (a log locked
// by its own appender stays readable). A range past the end of the file is
// allowed, so an empty lock file works. Manvi's filelock locks byte 0, so on
// Windows the two do not exclude each other: no file may be locked by both
// (the LLM budget ledger's lock is Manvi's alone).
var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2

	errorLockViolation syscall.Errno = 33 // ERROR_LOCK_VIOLATION

	// lockOffset is the locked byte: the top of the signed 64-bit range, which no
	// file reaches.
	lockOffset uint64 = 1<<63 - 2
)

// lockOverlapped addresses the locked byte.
func lockOverlapped() *syscall.Overlapped {
	return &syscall.Overlapped{Offset: uint32(lockOffset & 0xffffffff), OffsetHigh: uint32(lockOffset >> 32)}
}

// TryLock takes a shared or exclusive lock on f's lock byte without waiting.
func TryLock(f *os.File, exclusive bool) error {
	flags := uintptr(lockfileFailImmediately)
	if exclusive {
		flags |= lockfileExclusiveLock
	}
	ol := lockOverlapped()
	r, _, err := procLockFileEx.Call(f.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if r != 0 {
		return nil
	}
	if errors.Is(err, errorLockViolation) || errors.Is(err, syscall.ERROR_IO_PENDING) {
		return ErrWouldBlock
	}
	return err
}

// Unlock releases the lock TryLock took on f.
func Unlock(f *os.File) error {
	ol := lockOverlapped()
	r, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if r != 0 {
		return nil
	}
	return err
}
