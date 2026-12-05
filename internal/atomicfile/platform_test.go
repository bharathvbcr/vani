package atomicfile_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// A reader holding the file open must not stop Write from replacing it, and
// must keep reading the contents it opened: rename(2) on Unix, and the
// delete-sharing open plus POSIX rename on Windows, where os.Open and
// os.Rename alone fail with "Access is denied".
func TestWriteReplacesAFileAReaderHoldsOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := atomicfile.Write(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	r, err := atomicfile.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := atomicfile.Write(path, []byte("new")); err != nil {
		t.Fatalf("Write while a reader holds the file: %v", err)
	}
	buf := make([]byte, 8)
	n, _ := r.Read(buf)
	if got := string(buf[:n]); got != "old" {
		t.Errorf("the open reader reads %q, want the contents it opened (old)", got)
	}
	got, err := atomicfile.ReadFile(path)
	if err != nil || string(got) != "new" {
		t.Errorf("the path reads %q, %v; want new", got, err)
	}
}

// A move from another folder replaces the file the same way: rekeying a
// ledger renames a new events file over the one a reader holds.
func TestRenameAcrossFoldersOverAnOpenReader(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	path, src := filepath.Join(dir, "events.jsonl"), filepath.Join(other, "events.jsonl")
	if err := atomicfile.Write(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Write(src, []byte("new")); err != nil {
		t.Fatal(err)
	}
	r, err := atomicfile.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := atomicfile.Rename(src, path); err != nil {
		t.Fatalf("Rename from another folder while a reader holds the target: %v", err)
	}
	got, err := atomicfile.ReadFile(path)
	if err != nil || string(got) != "new" {
		t.Errorf("the path reads %q, %v; want new", got, err)
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the source is still there: %v", err)
	}
	// A missing source is reported as missing, with both full paths.
	err = atomicfile.Rename(src, path)
	var le *os.LinkError
	if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &le) || le.Old != src || le.New != path {
		t.Errorf("rename of a missing source = %v, want a LinkError naming both paths that is ErrNotExist", err)
	}
}

// An append-only handle must be able to cut a torn tail. On Windows an
// O_APPEND handle lacks the write-data access truncation needs.
func TestTruncateAnAppendHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	f, _, err := atomicfile.OpenAppend(path, os.O_APPEND)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("whole\ntorn")); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Truncate(f, 6); err != nil {
		t.Fatalf("Truncate of an O_APPEND handle: %v", err)
	}
	if _, err := f.Write([]byte("next\n")); err != nil {
		t.Fatal(err)
	}
	got, _ := atomicfile.ReadFile(path)
	if string(got) != "whole\nnext\n" {
		t.Errorf("file = %q, want the torn tail cut and the append after it", got)
	}
}

// Readers through ReadFile and a writer through Write, all at once: no read
// fails and every read is one whole version.
func TestReadFileAndWriteRaceCleanly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "view.json")
	a, b := bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte("b"), 4096)
	if err := atomicfile.Write(path, a); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				data := a
				if (i+w)%2 == 0 {
					data = b
				}
				if err := atomicfile.Write(path, data); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				got, err := atomicfile.ReadFile(path)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(got, a) && !bytes.Equal(got, b) {
					errs <- &os.PathError{Op: "read", Path: path, Err: os.ErrInvalid}
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
