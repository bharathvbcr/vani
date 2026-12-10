package manualtriage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func testSlots() map[string]string {
	out := map[string]string{}
	for name, opts := range jdtriage.SlotValues() {
		out[name] = opts[0]
	}
	return out
}

func TestRekeyMovesReadingAndRebindsTextHash(t *testing.T) {
	dir := Dir(t.TempDir())
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tMove := t0.Add(time.Hour)
	const oldKey, newKey posting.Key = "dc:dice:1", "gh:acme:1"

	oldP := posting.Posting{Key: oldKey, Title: "Senior ML Engineer", Location: "Remote", Description: "Build ML systems."}
	newP := posting.Posting{Key: newKey, Title: "Senior ML Engineer", Location: "Remote - US", Description: "Build ML systems at Acme."}
	slots := testSlots()
	rd := Reading{
		Key:    oldKey,
		Slots:  slots,
		Model:  "claude-sonnet-4-6",
		At:     t0,
		Text:   TextSHA256(oldP),
		Prompt: strings.Repeat("b", 64),
	}
	if err := Set(dir, rd); err != nil {
		t.Fatal(err)
	}

	moved, err := Rekey(dir, oldKey, newKey, TextSHA256(newP), tMove)
	if err != nil || !moved {
		t.Fatalf("Rekey = %v, %v", moved, err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[oldKey]; ok {
		t.Fatalf("oldKey still present")
	}
	movedRd, ok := got[newKey]
	if !ok {
		t.Fatal("newKey missing")
	}
	if movedRd.StateOf(newP, false) != Current {
		t.Fatalf("moved reading state = %s, want Current", movedRd.StateOf(newP, false))
	}
	if !movedRd.At.Equal(t0) || movedRd.Model != rd.Model {
		t.Fatalf("moved reading metadata lost: %+v", movedRd)
	}
}

func TestRekeyRefusesCollision(t *testing.T) {
	dir := Dir(t.TempDir())
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const oldKey, newKey posting.Key = "dc:dice:1", "gh:acme:1"
	slots := testSlots()
	for _, k := range []posting.Key{oldKey, newKey} {
		if err := Set(dir, Reading{
			Key: k, Slots: slots, Model: "claude-sonnet-4-6", At: t0,
			Text: strings.Repeat("a", 64), Prompt: strings.Repeat("b", 64),
		}); err != nil {
			t.Fatal(err)
		}
	}
	moved, err := Rekey(dir, oldKey, newKey, "", t0.Add(time.Hour))
	if !errors.Is(err, ErrExists) || moved {
		t.Fatalf("Rekey collision = %v, %v; want false, ErrExists", moved, err)
	}
}

func TestRekeyMissingStoreIsNoOp(t *testing.T) {
	dir := Dir(t.TempDir())
	moved, err := Rekey(dir, "dc:dice:1", "gh:acme:1", "", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || moved {
		t.Fatalf("Rekey missing = %v, %v; want false, nil", moved, err)
	}
}
