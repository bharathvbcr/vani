// Package ownermode lets a test assert the Unix permission bits Vani gives its
// private files (0600) and folders (0700) where the host keeps them.
//
// Windows does not: os.Stat reports 0666 for any writable file (0444 when
// read-only) and 0777 for a folder, whatever mode it was created with. There a
// file is private only through the access list it inherits from its folder
// (docs/RUNTIME.md, "Windows"). So on Windows a mode assertion cannot pass and
// proves nothing; the rest of the test still runs.
package ownermode

import (
	"runtime"
	"sync"
	"testing"
)

// Reason is why a mode check did not run.
const Reason = "Windows keeps no Unix permission bits; owner-only access there rests on the folder's inherited ACL, which this test does not check"

// AccessReason is why a test whose premise is a mode that denies access did not
// run.
const AccessReason = "Windows keeps no Unix permission bits: a read-only or unreadable mode set with os.Chmod does not stop this process there"

// RequireEnforced skips a test whose premise is a mode that denies access (a
// folder made read-only, a file made unreadable) where the host does not keep
// Unix permission bits.
func RequireEnforced(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip(AccessReason)
	}
}

var skipped sync.Map // test name -> struct{}: one visible skip per test

// Enforced reports whether the host keeps Unix permission bits, so a mode
// assertion means something. Use it to guard only the mode clause:
//
//	if err != nil || (ownermode.Enforced(t) && st.Mode().Perm() != 0o600) {
//
// Where it reports false it records, once per test, a skipped subtest named
// "unix mode", so "go test -v" shows that the check did not run rather than
// that it passed.
func Enforced(t testing.TB) bool {
	t.Helper()
	return keeps(t, "unix mode", Reason)
}

// DeniesAccess reports whether a mode set with os.Chmod stops this process
// reading or writing, so a test may rest a fault on it. Use it to guard the
// part of a test that does:
//
//	if !ownermode.DeniesAccess(t) {
//		return // the rest needs a read-only folder
//	}
//
// Where it reports false it records, once per test, a skipped subtest named
// "unix access".
func DeniesAccess(t testing.TB) bool {
	t.Helper()
	return keeps(t, "unix access", AccessReason)
}

// keeps reports whether the host keeps Unix permission bits; where it does
// not it records one skipped subtest named name per test.
func keeps(t testing.TB, name, reason string) bool {
	t.Helper()
	if runtime.GOOS != "windows" {
		return true
	}
	if _, dup := skipped.LoadOrStore(t.Name()+"/"+name, struct{}{}); !dup {
		if tt, ok := t.(*testing.T); ok {
			tt.Run(name, func(t *testing.T) { t.Skip(reason) })
		} else {
			t.Log(name + " check skipped: " + reason)
		}
	}
	return false
}
