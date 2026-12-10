package letterstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRekeyMovesVersionsAndPointers(t *testing.T) {
	state := t.TempDir()
	s, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const oldKey, newKey = "dc:dice:1", "gh:acme:1"

	if has, err := s.Exists(oldKey); err != nil || has {
		t.Fatalf("Exists before save = %v, %v", has, err)
	}
	m1, err := s.Save(ctx, oldKey, "First letter for Acme.", "ok", []byte("%PDF-1.4\nbody"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Use(ctx, oldKey, m1.Version); err != nil {
		t.Fatal(err)
	}
	if has, err := s.Exists(oldKey); err != nil || !has {
		t.Fatalf("Exists after save = %v, %v", has, err)
	}

	if err := s.Rekey(ctx, oldKey, newKey); err != nil {
		t.Fatalf("Rekey: %v", err)
	}
	if has, err := s.Exists(oldKey); err != nil || has {
		t.Fatalf("oldKey still exists: %v, %v", has, err)
	}
	if has, err := s.Exists(newKey); err != nil || !has {
		t.Fatalf("newKey missing: %v, %v", has, err)
	}
	cur, err := s.Current(newKey)
	if err != nil || cur.Version != m1.Version {
		t.Fatalf("Current(newKey) = %+v, %v", cur, err)
	}
	used, err := s.Used(newKey)
	if err != nil || used.Version != m1.Version {
		t.Fatalf("Used(newKey) = %+v, %v", used, err)
	}
	txt, err := s.Text(newKey, m1.Version)
	if err != nil || txt != "First letter for Acme." {
		t.Fatalf("Text(newKey) = %q, %v", txt, err)
	}
	// Repeating Rekey after completion is a no-op.
	if err := s.Rekey(ctx, oldKey, newKey); err != nil {
		t.Fatalf("second Rekey: %v", err)
	}
}

func TestRekeyRefusesCollision(t *testing.T) {
	state := t.TempDir()
	s, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const oldKey, newKey = "dc:dice:1", "gh:acme:1"
	if _, err := s.Save(ctx, oldKey, "Copy letter.", "ok", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, newKey, "Survivor letter.", "ok", nil); err != nil {
		t.Fatal(err)
	}
	err = s.Rekey(ctx, oldKey, newKey)
	if CodeOf(err) != CodeExists {
		t.Fatalf("Rekey collision err = %v (code %q), want %q", err, CodeOf(err), CodeExists)
	}
	if txt, err := s.Text(oldKey, 1); err != nil || txt != "Copy letter." {
		t.Fatalf("oldKey mutated: %q, %v", txt, err)
	}
	if txt, err := s.Text(newKey, 1); err != nil || txt != "Survivor letter." {
		t.Fatalf("newKey mutated: %q, %v", txt, err)
	}
}

func TestRekeyResumesAfterCrashBetweenRenameAndKeyRewrite(t *testing.T) {
	state := t.TempDir()
	s, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const oldKey, newKey = "dc:dice:1", "gh:acme:1"
	if _, err := s.Save(ctx, oldKey, "Letter body.", "ok", nil); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("simulated crash")
	prev := afterRekeyStage
	afterRekeyStage = func(stage string) error {
		if stage == "rename" {
			return boom
		}
		return nil
	}
	err = s.Rekey(ctx, oldKey, newKey)
	afterRekeyStage = prev
	if !errors.Is(err, boom) {
		t.Fatalf("crashed Rekey err = %v, want boom", err)
	}
	// While half-moved, Current(newKey) reports damaged rather than silently wrong.
	if _, err := s.Current(newKey); CodeOf(err) != CodeDamaged {
		t.Fatalf("Current(newKey) while half-moved = %v, want CodeDamaged", err)
	}
	// Re-running Rekey finishes rewriting the key file.
	if err := s.Rekey(ctx, oldKey, newKey); err != nil {
		t.Fatalf("resume Rekey: %v", err)
	}
	if txt, err := s.Text(newKey, 1); err != nil || txt != "Letter body." {
		t.Fatalf("Text(newKey) after resume = %q, %v", txt, err)
	}
}

func TestRekeyNotFoundAndLockExclusive(t *testing.T) {
	state := t.TempDir()
	s, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.Rekey(ctx, "dc:dice:1", "gh:acme:1"); CodeOf(err) != CodeNotFound {
		t.Fatalf("empty store Rekey err = %v, want CodeNotFound", err)
	}
	lk, err := s.LockExclusive(ctx)
	if err != nil || lk != nil {
		t.Fatalf("LockExclusive on missing root = %v, %v; want nil, nil", lk, err)
	}
	if _, err := s.Save(ctx, "dc:dice:1", "Hello.", "ok", nil); err != nil {
		t.Fatal(err)
	}
	lk, err = s.LockExclusive(ctx)
	if err != nil || lk == nil {
		t.Fatalf("LockExclusive = %v, %v", lk, err)
	}
	defer lk.Close()
	if has, err := lk.Exists("dc:dice:1"); err != nil || !has {
		t.Fatalf("lk.Exists = %v, %v", has, err)
	}
	if err := lk.Rekey(ctx, "dc:dice:1", "gh:acme:1"); err != nil {
		t.Fatalf("lk.Rekey: %v", err)
	}
	// Verify key file on disk names the new key.
	b, err := os.ReadFile(filepath.Join(s.dir("gh:acme:1"), "key"))
	if err != nil || string(b) != "gh:acme:1" {
		t.Fatalf("key file = %q, %v", string(b), err)
	}
}
