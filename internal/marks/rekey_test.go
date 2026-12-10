package marks

import (
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRekeyMovesMarkNoteResumeVersionAndStages(t *testing.T) {
	dir := Dir(t.TempDir())
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	tMove := t3.Add(time.Hour)

	const oldKey, newKey posting.Key = "dc:dice:1", "gh:acme:1"
	if _, err := SetApplied(dir, oldKey, 3, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := SetNote(dir, oldKey, "great team", t1); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStage(dir, oldKey, StageInterview, t2); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStage(dir, oldKey, StageRejected, t3); err != nil {
		t.Fatal(err)
	}

	moved, err := Rekey(dir, oldKey, newKey, tMove)
	if err != nil || !moved {
		t.Fatalf("Rekey = %v, %v", moved, err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[oldKey]; ok {
		t.Fatalf("oldKey still present: %+v", got[oldKey])
	}
	e, ok := got[newKey]
	if !ok {
		t.Fatal("newKey missing")
	}
	if e.Mark != Applied || !e.MarkedAt.Equal(t0) || e.ResumeVersion != 3 {
		t.Fatalf("mark = %+v", e)
	}
	if e.Note != "great team" || !e.NoteAt.Equal(t1) {
		t.Fatalf("note = %+v", e)
	}
	if e.Stage != StageRejected || e.Furthest != StageInterview || !e.StageAt.Equal(t3) {
		t.Fatalf("stage = %+v", e)
	}

	// Repeating Rekey when oldKey is already gone is a no-op.
	moved, err = Rekey(dir, oldKey, newKey, tMove.Add(time.Minute))
	if err != nil || moved {
		t.Fatalf("second Rekey = %v, %v; want false, nil", moved, err)
	}
}

func TestRekeyRefusesCollision(t *testing.T) {
	dir := Dir(t.TempDir())
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const oldKey, newKey posting.Key = "dc:dice:1", "gh:acme:1"
	if _, err := SetMark(dir, oldKey, Saved, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := SetNote(dir, newKey, "survivor note", t0); err != nil {
		t.Fatal(err)
	}

	moved, err := Rekey(dir, oldKey, newKey, t0.Add(time.Hour))
	if !errors.Is(err, ErrExists) || moved {
		t.Fatalf("Rekey collision = %v, %v; want false, ErrExists", moved, err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got[oldKey].Mark != Saved || got[newKey].Note != "survivor note" {
		t.Fatalf("collision mutated store: %+v", got)
	}
}

func TestRekeyMissingStoreIsNoOp(t *testing.T) {
	dir := Dir(t.TempDir())
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	moved, err := Rekey(dir, "dc:dice:1", "gh:acme:1", t0)
	if err != nil || moved {
		t.Fatalf("Rekey on missing store = %v, %v; want false, nil", moved, err)
	}
}
