package filelock

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// A lock taken on a data file (the feedback log locks itself) must exclude
// other lockers without blocking other handles' reads and writes of the data.
// Windows byte-range locks are mandatory, so a lock on byte 0 made the log
// unreadable to every other handle while it was held.
func TestLockedFileStaysReadableAndWritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(path, []byte("row\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	holder := open(t, path)
	if err := TryLock(holder, true); err != nil {
		t.Fatal(err)
	}
	other := open(t, path)
	if err := TryLock(other, true); !errors.Is(err, ErrWouldBlock) {
		t.Fatalf("second exclusive lock = %v, want ErrWouldBlock", err)
	}
	got, err := io.ReadAll(other)
	if err != nil || string(got) != "row\n" {
		t.Fatalf("read through another handle while locked = %q, %v", got, err)
	}
	if _, err := other.Write([]byte("more\n")); err != nil {
		t.Fatalf("write through another handle while locked: %v", err)
	}
	if err := Unlock(holder); err != nil {
		t.Fatal(err)
	}
	if err := TryLock(other, true); err != nil {
		t.Fatalf("lock after the holder unlocked: %v", err)
	}
}
