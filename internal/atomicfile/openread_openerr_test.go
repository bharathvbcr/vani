package atomicfile_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
// replace does.
func replaceLeaf(t *testing.T, path string, mk func(tmp string) error) {
	t.Helper()
	tmp := path + ".swap"
	if err := mk(tmp); err != nil {
		t.Skipf("cannot build the swap entry here: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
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
		replaceLeaf(t, path, func(tmp string) error { return os.Symlink(outside, tmp) })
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

func TestOpenReadFailedOpenLeafRemovedIsNotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	writeLeaf(t, path, "x")
	attempts := failOpen(t, 1<<30, func(int) { _ = os.Remove(path) })
	f, err := atomicfile.OpenRead(path)
	if f != nil {
		f.Close()
		t.Fatal("got a file")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v, want not-exist", err)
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
