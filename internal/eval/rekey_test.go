package eval

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRekeyMovesLabelAndPreservesOtherLines(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	const oldKey, newKey, otherKey posting.Key = "dc:dice:1", "gh:acme:1", "gh:other:2"
	if err := s.Put(Entry{Key: oldKey, Labels: map[string]string{WouldApply: "yes"}, Source: SourceManual}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: otherKey, Labels: map[string]string{WouldApply: "no", WouldApplyReason: "level"}, Source: SourceManual}); err != nil {
		t.Fatal(err)
	}

	moved, err := s.Rekey(oldKey, newKey)
	if err != nil || !moved {
		t.Fatalf("Rekey = %v, %v", moved, err)
	}
	all, bad, err := s.Labels()
	if err != nil || bad != 0 {
		t.Fatalf("Labels = %v, bad=%d, err=%v", all, bad, err)
	}
	if _, ok := all[oldKey]; ok {
		t.Fatalf("oldKey still present")
	}
	if all[newKey].Labels[WouldApply] != "yes" {
		t.Fatalf("newKey label = %+v", all[newKey])
	}
	if all[otherKey].Labels[WouldApply] != "no" {
		t.Fatalf("otherKey label changed: %+v", all[otherKey])
	}
}

func TestRekeyRefusesCollisionAndToleratedSource(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	const oldKey, newKey posting.Key = "dc:dice:1", "gh:acme:1"
	if err := s.Put(Entry{Key: oldKey, Labels: map[string]string{WouldApply: "yes"}, Source: SourceManual}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: newKey, Labels: map[string]string{WouldApply: "no"}, Source: SourceManual}); err != nil {
		t.Fatal(err)
	}
	moved, err := s.Rekey(oldKey, newKey)
	if !errors.Is(err, ErrExists) || moved {
		t.Fatalf("collision Rekey = %v, %v; want false, ErrExists", moved, err)
	}

	// Future schema line referencing source key is refused with ErrTolerated.
	f, err := os.OpenFile(s.labelsPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"v":99,"key":"dc:dice:future","future":true}` + "\n")
	_ = f.Close()
	moved, err = s.Rekey("dc:dice:future", "gh:acme:clean")
	if !errors.Is(err, ErrTolerated) || moved {
		t.Fatalf("tolerated Rekey = %v, %v; want false, ErrTolerated", moved, err)
	}
}
