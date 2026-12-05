package atomicfile_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// failOpen makes OpenRead's open fail with EINVAL, after running swap(attempt),
// which lands the change a racing writer would make while the syscall ran. It
// fails on attempts up to and including failUpTo and opens for real after that.
// It returns the attempt counter.
func failOpen(t *testing.T, failUpTo int, swap func(attempt int)) *int {
	t.Helper()
	attempts := new(int)
	t.Cleanup(atomicfile.SetOpenReadFileForTest(func(p string, flag int, perm os.FileMode) (*os.File, error) {
		*attempts++
		if swap != nil {
			swap(*attempts)
		}
		if *attempts > failUpTo {
			return os.OpenFile(p, flag, perm)
		}
		return nil, &os.PathError{Op: "open", Path: p, Err: syscall.EINVAL}
	}))
	return attempts
}

func writeLeaf(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replaceLeaf renames a freshly made entry over path, as a writer's atomic
// replace does. Any setup failure is fatal: a test that could not build its
// scenario must not read as a pass (see symlinkEntry for the one skip).
func replaceLeaf(t *testing.T, path string, mk func(tmp string) error) {
	t.Helper()
	tmp := path + ".swap"
	if err := mk(tmp); err != nil {
		t.Fatalf("build the swap entry: %v", err)
	}
	if err := atomicfile.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// errPrivilegeNotHeld is Windows' ERROR_PRIVILEGE_NOT_HELD, which creating a
// symlink returns without the privilege. The named constant exists only in the
// windows syscall package and this file builds everywhere, so the number is
// compared.
const errPrivilegeNotHeld = syscall.Errno(1314)

// symlinkEntry builds a symlink to target. It skips only where creating a
// symlink is unsupported: errors.ErrUnsupported on any platform, or on Windows
// the missing-privilege error. Every other failure is returned and fatal.
func symlinkEntry(t *testing.T, target string) func(string) error {
	return func(tmp string) error {
		err := os.Symlink(target, tmp)
		var errno syscall.Errno
		missingPrivilege := runtime.GOOS == "windows" && errors.As(err, &errno) && errno == errPrivilegeNotHeld
		if err != nil && (missingPrivilege || errors.Is(err, errors.ErrUnsupported)) {
			t.Skipf("symlinks are not supported here: %v", err)
		}
		return err
	}
}

func newRegular(data string) func(string) error {
	return func(tmp string) error { return os.WriteFile(tmp, []byte(data), 0o600) }
}

func TestOpenReadFailedOpenLeafBecameSymlinkIsLinked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	outside := filepath.Join(t.TempDir(), "secret")
	writeLeaf(t, outside, "OUTSIDE")
	writeLeaf(t, path, "inside")
	attempts := failOpen(t, 1<<30, func(int) {
		replaceLeaf(t, path, symlinkEntry(t, outside))
	})
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if !errors.Is(err, atomicfile.ErrLinkedLeaf) {
		t.Fatalf("got %v, want ErrLinkedLeaf", err)
	}
	if *attempts != 1 {
		t.Fatalf("attempts = %d, want 1", *attempts)
	}
}

func TestOpenReadFailedOpenLeafReplacedIsRetriedAndReadsNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "old")
	attempts := failOpen(t, 1, func(n int) {
		if n == 1 {
			replaceLeaf(t, path, newRegular("new"))
		}
	})
	f, err := atomicfile.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if b, _ := io.ReadAll(f); string(b) != "new" {
		t.Fatalf("read %q, want the replacement", b)
	}
	if *attempts != 2 {
		t.Fatalf("attempts = %d, want 2", *attempts)
	}
}

func TestOpenReadFailedOpenLeafKeepsChangingIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "v0")
	attempts := failOpen(t, 1<<30, func(int) { replaceLeaf(t, path, newRegular("v")) })
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if !errors.Is(err, atomicfile.ErrChanging) {
		t.Fatalf("got %v, want ErrChanging", err)
	}
	if *attempts != atomicfile.OpenReadAttemptsForTest {
		t.Fatalf("attempts = %d, want %d", *attempts, atomicfile.OpenReadAttemptsForTest)
	}
}

func TestOpenReadFailedOpenOnStableLeafSurfacesTheError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "x")
	attempts := failOpen(t, 1<<30, nil)
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("got %v, want EINVAL", err)
	}
	if errors.Is(err, atomicfile.ErrChanging) || errors.Is(err, atomicfile.ErrLinkedLeaf) {
		t.Fatalf("misclassified: %v", err)
	}
	if *attempts != 1 {
		t.Fatalf("attempts = %d, want exactly 1", *attempts)
	}
}

// A failed open whose leaf then vanished is ambiguous. It must not read as
// "no file yet": callers start from empty on not-exist and may write fresh
// state, so the open error stands.
func TestOpenReadFailedOpenLeafRemovedKeepsTheOpenError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "x")
	attempts := failOpen(t, 1<<30, func(int) {
		if err := os.Remove(path); err != nil {
			t.Errorf("remove the leaf: %v", err)
		}
	})
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if _, serr := os.Lstat(path); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the leaf was not removed (lstat: %v), so the scenario did not run", serr)
	}
	if !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("got %v, want the open's EINVAL", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an ambiguous failure read as not-exist: %v", err)
	}
	if *attempts != 1 {
		t.Fatalf("attempts = %d, want 1", *attempts)
	}
}

// When the open itself reports not-exist, that is the answer, whether or not
// the leaf is still there.
func TestOpenReadFailedOpenNotExistIsNotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "x")
	var attempts int
	t.Cleanup(atomicfile.SetOpenReadFileForTest(func(p string, flag int, perm os.FileMode) (*os.File, error) {
		attempts++
		if err := os.Remove(path); err != nil {
			t.Errorf("remove the leaf: %v", err)
		}
		return nil, &os.PathError{Op: "open", Path: p, Err: syscall.ENOENT}
	}))
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if _, serr := os.Lstat(path); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the leaf was not removed (lstat: %v), so the scenario did not run", serr)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v, want not-exist", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

// The re-Lstat fails for a reason other than not-exist (the directory became
// unsearchable during the open): the open error stands.
func TestOpenReadFailedOpenLstatFailsKeepsTheOpenError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits do not make a directory unsearchable on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	writeLeaf(t, path, "x")
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	// Probe: a process that can search a mode-0 directory anyway (for example
	// with CAP_DAC_OVERRIDE) cannot provoke the failed Lstat.
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	_, probeErr := os.Lstat(path)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if probeErr == nil {
		t.Skip("this process can search a mode-0 directory")
	}
	var hookLstatErr error
	attempts := failOpen(t, 1<<30, func(int) {
		if err := os.Chmod(dir, 0); err != nil {
			t.Error(err)
		}
		_, hookLstatErr = os.Lstat(path)
	})
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if hookLstatErr == nil || errors.Is(hookLstatErr, os.ErrNotExist) {
		t.Fatalf("premise failed: the Lstat after the chmod gave %v, want a non-not-exist error", hookLstatErr)
	}
	if !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("got %v, want the open's EINVAL", err)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EACCES) {
		t.Fatalf("the Lstat's error replaced the open error: %v", err)
	}
	if *attempts != 1 {
		t.Fatalf("attempts = %d, want 1", *attempts)
	}
}

// A leaf swapped to a directory during the failed open is refused, not retried.
func TestOpenReadFailedOpenLeafBecameDirIsNotRegular(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "x")
	attempts := failOpen(t, 1<<30, func(int) {
		_ = os.Remove(path)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Error(err)
		}
	})
	_, err := atomicfile.OpenRead(path)
	if !errors.Is(err, atomicfile.ErrNotRegular) {
		t.Fatalf("got %v, want ErrNotRegular", err)
	}
	if *attempts != 1 {
		t.Fatalf("attempts = %d, want 1", *attempts)
	}
}
