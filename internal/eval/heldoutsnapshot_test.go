package eval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestHeldoutExportCountsPostingsApartFromRows(t *testing.T) {
	s := exportStore(t)
	h, err := s.PutText("the labelled description")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h}); err != nil {
		t.Fatal(err)
	}
	x, err := BuildHeldoutExport(s, func(posting.Key) (string, bool) { return "an edited description", true })
	if err != nil {
		t.Fatal(err)
	}
	if x.Rows != 2 || x.Postings != 1 {
		t.Fatalf("rows %d postings %d, want 2 rows for 1 posting", x.Rows, x.Postings)
	}
}

// A labelled snapshot that is there but cannot be read must not be exported
// around: the labelled text would be missing from the held-out set unsaid.
func TestHeldoutExportRefusesAnUnreadableSnapshot(t *testing.T) {
	s := exportStore(t)
	h, err := s.PutText("the labelled description")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.textDir, h)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildHeldoutExport(s, func(posting.Key) (string, bool) { return "an edited description", true }); err == nil {
		t.Fatal("exported with an unreadable labelled snapshot")
	}
}

// A label whose snapshot was never cached exports from the ledger's text alone.
func TestHeldoutExportWithoutACachedSnapshot(t *testing.T) {
	s := exportStore(t)
	h := HashText("never cached")
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h}); err != nil {
		t.Fatal(err)
	}
	x, err := BuildHeldoutExport(s, func(posting.Key) (string, bool) { return "the current description", true })
	if err != nil || x.Rows != 1 || len(x.Missing) != 0 {
		t.Fatalf("rows %d missing %v err %v", x.Rows, x.Missing, err)
	}
}
