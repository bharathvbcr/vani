package fileid_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/fileid"
)

// The Windows index is two DWORD halves. Adding them, or shifting the high
// half by the wrong width, makes indexHigh=1,indexLow=0 the same file as
// indexHigh=0,indexLow=1. A zero pack is the zero ID, and a different volume
// or index must not land on the same ID.
func TestFromWindowsKeepsEveryPart(t *testing.T) {
	if got := fileid.FromWindows(0, 0, 0); got != (fileid.ID{}) {
		t.Fatalf("FromWindows(0,0,0) = %+v, want the zero ID", got)
	}
	hi, lo := fileid.FromWindows(7, 1, 0), fileid.FromWindows(7, 0, 1)
	if hi.Dev != 7 || lo.Dev != 7 {
		t.Fatalf("volume serial is not Dev: high %+v low %+v", hi, lo)
	}
	if hi.Ino != uint64(1)<<32 || lo.Ino != 1 {
		t.Fatalf("high %#x low %#x, want %#x and 1: the high half was not shifted", hi.Ino, lo.Ino, uint64(1)<<32)
	}
	if fileid.FromWindows(8, 1, 0) == hi {
		t.Fatal("a different volume serial packed to the same ID")
	}
	if fileid.FromWindows(7, 1, 2) == hi {
		t.Fatal("a different file index packed to the same ID")
	}
	if got := fileid.FromWindows(1, 0xFFFFFFFF, 0xFFFFFFFF).Ino; got != ^uint64(0) {
		t.Fatalf("full index packed to %#x, want both halves", got)
	}
	const wantIno = uint64(0x01020304)<<32 | 0x05060708
	if got := fileid.FromWindows(0xA1B2C3D4, 0x01020304, 0x05060708); got.Dev != 0xA1B2C3D4 || got.Ino != wantIno {
		t.Fatalf("got %+v, want the volume and high<<32|low", got)
	}
}

// The handle's ID and the path's agree, and a file renamed over the path gives
// the path a new ID while the open handle keeps the old one.
func TestOfAndStatFollowTheFileNotTheName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	if err := atomicfile.Write(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	held, err := fileid.Of(f)
	if err != nil {
		t.Fatal(err)
	}
	if held == (fileid.ID{}) {
		t.Fatal("Of gave the zero ID for a real file")
	}
	at := statID(t, path)
	if at != held {
		t.Fatalf("Stat %+v, Of %+v: one file, two IDs", at, held)
	}
	if err := atomicfile.Write(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got := statID(t, path); got == held {
		t.Fatalf("a file renamed over the path kept its ID %+v", got)
	}
	if again, err := fileid.Of(f); err != nil || again != held {
		t.Fatalf("the open handle's ID = %+v, %v; want %+v", again, err, held)
	}
}

func statID(t *testing.T, path string) fileid.ID {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := fileid.Stat(path, fi)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
