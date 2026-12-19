package manualtriage

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestReanchorUpdatesCurrentReadingAndPreservesMetadata(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	prev := posting.Posting{
		Key:         "gh:acme:1",
		Title:       "Staff Engineer",
		Location:    "Remote",
		Description: "Build distributed Go services.",
	}
	next := prev
	next.Location = "Remote (US)"
	next.Description = "Pay range: USD 200k-240k\n\nBuild distributed Go services."

	rd := Reading{
		Key:        prev.Key,
		Slots:      goodSlots(),
		Model:      "claude-sonnet-5-5",
		At:         t0,
		Text:       TextSHA256(prev),
		Prompt:     hash('b'),
		TextSHA256: posting.RawSHA256(prev.Description),
		FixtureSHA: hash('c'),
		PromptHash: hash('d'),
	}
	must(t, Set(dir, rd))

	wrote, err := Reanchor(dir, prev, next)
	if err != nil || !wrote {
		t.Fatalf("Reanchor = (%v, %v), want (true, nil)", wrote, err)
	}

	m, err := Read(dir)
	must(t, err)
	got := m[prev.Key]
	if got.StateOf(next, false) != Current {
		t.Fatalf("StateOf(next) = %q, want Current", got.StateOf(next, false))
	}
	if got.Text != TextSHA256(next) {
		t.Errorf("Text = %q, want %q", got.Text, TextSHA256(next))
	}
	if got.TextSHA256 != posting.RawSHA256(next.Description) {
		t.Errorf("TextSHA256 = %q, want %q", got.TextSHA256, posting.RawSHA256(next.Description))
	}
	if got.Model != rd.Model || !got.At.Equal(rd.At) || got.Prompt != rd.Prompt || got.FixtureSHA != rd.FixtureSHA || got.PromptHash != rd.PromptHash {
		t.Errorf("metadata mutated by Reanchor: got=%+v want=%+v", got, rd)
	}

	// Repeating Reanchor with the old prev is a no-op because the reading is now anchored to next.
	wrote, err = Reanchor(dir, prev, next)
	if err != nil || wrote {
		t.Fatalf("second Reanchor = (%v, %v), want (false, nil)", wrote, err)
	}
}

func TestReanchorPreservesEmptyLegacyTextSHA256(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	prev := posting.Posting{Key: "gh:acme:2", Title: "Engineer", Location: "Austin, TX", Description: "Go backend"}
	next := prev
	next.Location = "Austin, TX; Remote"

	rd := Reading{
		Key:    prev.Key,
		Slots:  goodSlots(),
		Model:  "claude-sonnet-5-5",
		At:     t0,
		Text:   TextSHA256(prev),
		Prompt: hash('b'),
		// TextSHA256 intentionally empty (pre-2026-11-11 reading)
	}
	must(t, Set(dir, rd))

	wrote, err := Reanchor(dir, prev, next)
	if err != nil || !wrote {
		t.Fatalf("Reanchor = (%v, %v), want (true, nil)", wrote, err)
	}
	m, err := Read(dir)
	must(t, err)
	got := m[prev.Key]
	if got.StateOf(next, false) != Current {
		t.Fatalf("StateOf(next) = %q, want Current", got.StateOf(next, false))
	}
	if got.TextSHA256 != "" {
		t.Errorf("legacy reading had TextSHA256 fabricated: %q", got.TextSHA256)
	}
}

func TestReanchorNoOpsWhenMissingStaleOrUnchanged(t *testing.T) {
	// Missing store must not be created.
	missingDir := filepath.Join(t.TempDir(), "never-created")
	prev := posting.Posting{Key: "gh:acme:3", Title: "Engineer", Location: "NYC", Description: "Original"}
	next := prev
	next.Location = "NYC; Remote"
	if wrote, err := Reanchor(missingDir, prev, next); err != nil || wrote {
		t.Fatalf("missing store Reanchor = (%v, %v), want (false, nil)", wrote, err)
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("Reanchor created missing store directory: %v", err)
	}

	// Identical prev and next is a no-op.
	if wrote, err := Reanchor(missingDir, prev, prev); err != nil || wrote {
		t.Fatalf("identical Reanchor = (%v, %v), want (false, nil)", wrote, err)
	}

	// Stale reading (anchored to older text, not prev) must not be re-anchored.
	dir := filepath.Join(t.TempDir(), "retriage")
	older := prev
	older.Description = "Much older text"
	rd := Reading{
		Key:    prev.Key,
		Slots:  goodSlots(),
		Model:  "claude-sonnet-5-5",
		At:     t0,
		Text:   TextSHA256(older),
		Prompt: hash('b'),
	}
	must(t, Set(dir, rd))
	if wrote, err := Reanchor(dir, prev, next); err != nil || wrote {
		t.Fatalf("stale Reanchor = (%v, %v), want (false, nil)", wrote, err)
	}
	m, err := Read(dir)
	must(t, err)
	if m[prev.Key].Text != TextSHA256(older) {
		t.Fatalf("stale reading was unexpectedly modified: %+v", m[prev.Key])
	}

	// Mismatched or invalid keys return ErrInvalid.
	other := next
	other.Key = "gh:acme:other"
	if wrote, err := Reanchor(dir, prev, other); !errors.Is(err, ErrInvalid) || wrote {
		t.Fatalf("mismatched key Reanchor = (%v, %v), want ErrInvalid", wrote, err)
	}
	bad := prev
	bad.Key = ""
	if wrote, err := Reanchor(dir, bad, bad); !errors.Is(err, ErrInvalid) || wrote {
		t.Fatalf("empty key Reanchor = (%v, %v), want ErrInvalid", wrote, err)
	}
}

func TestReanchorFailClosedOnCorruptAndBusy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	prev := posting.Posting{Key: "gh:acme:4", Title: "Engineer", Location: "SF", Description: "Text A"}
	next := prev
	next.Location = "SF; Remote"
	rd := Reading{Key: prev.Key, Slots: goodSlots(), Model: "claude-sonnet-5-5", At: t0, Text: TextSHA256(prev), Prompt: hash('b')}
	must(t, Set(dir, rd))

	// Corrupt line before last -> ErrCorrupt, file untouched.
	path := file(dir)
	raw, err := os.ReadFile(path)
	must(t, err)
	corrupted := append([]byte("{corrupt\n"), raw...)
	must(t, os.WriteFile(path, corrupted, 0o600))

	if wrote, err := Reanchor(dir, prev, next); !errors.Is(err, ErrCorrupt) || wrote {
		t.Fatalf("corrupt Reanchor = (%v, %v), want ErrCorrupt", wrote, err)
	}
	after, err := os.ReadFile(path)
	must(t, err)
	if string(after) != string(corrupted) {
		t.Fatal("corrupt store was modified by Reanchor")
	}

	// Restore clean store and hold external flock -> ErrBusy.
	must(t, os.WriteFile(path, raw, 0o600))
	oldWait := lockWait
	lockWait = 50 * time.Millisecond
	defer func() { lockWait = oldWait }()

	held, err := filelock.TryAcquire(filepath.Join(dir, lockName))
	must(t, err)
	defer func() { _ = held.Release() }()

	if wrote, err := Reanchor(dir, prev, next); !errors.Is(err, ErrBusy) || wrote {
		t.Fatalf("busy Reanchor = (%v, %v), want ErrBusy", wrote, err)
	}
}

func TestReanchorConcurrentSafety(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	prev := posting.Posting{Key: "gh:acme:5", Title: "Engineer", Location: "Remote", Description: "Text A"}
	next := prev
	next.Location = "Remote, US"
	rd := Reading{Key: prev.Key, Slots: goodSlots(), Model: "claude-sonnet-5-5", At: t0, Text: TextSHA256(prev), Prompt: hash('b')}
	must(t, Set(dir, rd))

	const n = 8
	var wg sync.WaitGroup
	wroteCount := make(chan bool, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := Reanchor(dir, prev, next)
			if err != nil {
				t.Errorf("concurrent Reanchor: %v", err)
				return
			}
			if w {
				wroteCount <- true
			}
		}()
	}
	wg.Wait()
	close(wroteCount)
	if len(wroteCount) != 1 {
		t.Fatalf("wroteCount = %d, want exactly 1", len(wroteCount))
	}
	m, err := Read(dir)
	must(t, err)
	if m[prev.Key].StateOf(next, false) != Current {
		t.Fatalf("StateOf(next) = %q, want Current", m[prev.Key].StateOf(next, false))
	}
}
