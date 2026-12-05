package atomicfile

import "os"

// SetAfterOpenHookForTest installs fn to run between OpenRead's open and its
// identity check, and returns a restore func. Tests only; not parallel-safe.
func SetAfterOpenHookForTest(fn func()) (restore func()) {
	prev := afterOpenHook
	afterOpenHook = fn
	return func() { afterOpenHook = prev }
}

// SetOpenReadFileForTest replaces the open OpenRead performs and returns a
// restore func. Tests only; not parallel-safe.
func SetOpenReadFileForTest(fn func(path string, flag int, perm os.FileMode) (*os.File, error)) (restore func()) {
	prev := openReadFile
	openReadFile = fn
	return func() { openReadFile = prev }
}

// OpenReadAttemptsForTest exposes the retry bound.
const OpenReadAttemptsForTest = openReadAttempts
