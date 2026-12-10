package ledger

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// Existing JSONL ledgers without Held events must replay identically, and Held
// records must preserve Posting.Description (never evicted) while keeping
// held_from intact across reopen.
func TestHeldStatusReplayAndDescriptionPreserved(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	// 1. Write a legacy ledger (no Held events) and verify replay matches.
	legacyKey := posting.Key("gh:acme:legacy-1")
	heldKey := posting.Key("gh:acme:held-1")
	deadKey := posting.Key("gh:acme:dead-1")

	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend := func(e Event) {
		t.Helper()
		if err := f.Append(ctx, e); err != nil {
			t.Fatalf("append %s (%s): %v", e.Key, e.Status, err)
		}
	}
	mustAppend(Event{
		V: SchemaVersion, At: t0, Key: legacyKey, Status: posting.Live,
		Posting:     &posting.Posting{Key: legacyKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Legacy Role", Description: "Legacy body text."},
		Annotations: map[string]string{"triage.role_fit": "strong_fit"},
		Reason:      "new",
	})
	mustAppend(Event{
		V: SchemaVersion, At: t0.Add(time.Hour), Key: legacyKey, Status: posting.Digested,
		Reason: "digest",
	})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen legacy ledger and verify exact state.
	f, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := f.Get(legacyKey)
	if !ok || rec.Status != posting.Digested || rec.BodyEvicted || rec.Posting.Description != "Legacy body text." || rec.Annotations["triage.role_fit"] != "strong_fit" {
		t.Fatalf("legacy replay mismatch: %+v", rec)
	}

	// 2. Append Held and Dead records and verify eviction behavior in memory.
	mustAppend(Event{
		V: SchemaVersion, At: t0, Key: heldKey, Status: posting.Explained,
		Posting:     &posting.Posting{Key: heldKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Held Role", Description: "Keep this description while held."},
		Annotations: map[string]string{"triage.role_fit": "strong_fit", "rank": "85"},
		Reason:      "explained",
	})
	mustAppend(Event{
		V: SchemaVersion, At: t0.Add(24 * time.Hour), Key: heldKey, Status: posting.Held,
		Annotations: map[string]string{"held_from": string(posting.Explained), MissedRunsKey: "1"},
		Reason:      "absent from board (1)",
	})
	mustAppend(Event{
		V: SchemaVersion, At: t0, Key: deadKey, Status: posting.Live,
		Posting: &posting.Posting{Key: deadKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Dead Role", Description: "Evict this description when dead."},
		Reason:  "new",
	})
	mustAppend(Event{
		V: SchemaVersion, At: t0.Add(48 * time.Hour), Key: deadKey, Status: posting.Dead,
		Reason: "absent",
	})

	// Check All() (which reflects in-memory eviction state without hydrating).
	byKey := map[posting.Key]Record{}
	for _, r := range f.All() {
		byKey[r.Key] = r
	}
	if hr := byKey[heldKey]; hr.Status != posting.Held || hr.BodyEvicted || hr.Posting.Description != "Keep this description while held." || hr.Annotations["held_from"] != string(posting.Explained) {
		t.Fatalf("in-memory Held record evicted or malformed: %+v", hr)
	}
	if dr := byKey[deadKey]; dr.Status != posting.Dead || !dr.BodyEvicted || dr.Posting.Description != "" {
		t.Fatalf("in-memory Dead record should be evicted: %+v", dr)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Reopen from disk and confirm replay preserves Held description and held_from.
	f2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	byKey = map[posting.Key]Record{}
	for _, r := range f2.All() {
		byKey[r.Key] = r
	}
	hr := byKey[heldKey]
	if hr.Status != posting.Held || hr.BodyEvicted || hr.Posting.Description != "Keep this description while held." {
		t.Fatalf("replayed Held record lost description: %+v", hr)
	}
	if hr.Annotations["held_from"] != string(posting.Explained) || hr.Annotations["rank"] != "85" || hr.MissedRuns != 1 {
		t.Fatalf("replayed Held annotations mismatch: %+v", hr)
	}
	if dr := byKey[deadKey]; dr.Status != posting.Dead || !dr.BodyEvicted {
		t.Fatalf("replayed Dead record should be evicted: %+v", dr)
	}

	// Verify the events file itself is intact JSONL.
	if st, err := os.Stat(filepath.Join(dir, eventsName)); err != nil || st.Size() == 0 {
		t.Fatalf("events file stat: %v %v", st, err)
	}
}
