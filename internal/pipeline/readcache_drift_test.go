package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// TestReadCacheSeedSkipsBoundTextDrift verifies that ReadCache.seed rejects
// ledger records whose Title, Location, or (when non-evicted) Description
// disagrees with their bound triage.*_sha256 hashes, without hydrating evicted
// bodies from disk solely to check AnnTriageDescSHA256, while still seeding
// legacy records that have no bound hashes.
func TestReadCacheSeedSkipsBoundTextDrift(t *testing.T) {
	t.Run("location drift rejected and not inherited by new posting", func(t *testing.T) {
		l := openLedger(t)
		a := dupPost(t, "1", "Remote", longDesc)
		b := dupPost(t, "2", "Austin, TX", longDesc)
		reconcileFunnel(t, l, a, b)

		tr := &seqTriager{answers: []decide.Answer{
			okAns("remote", 0.95),
			okAns("onsite", 0.95),
		}}
		// Triage a under Location="Remote" (binds AnnTriageLocationSHA256 to "Remote").
		if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
			t.Fatal(err)
		}
		if tr.calls != 1 {
			t.Fatalf("calls = %d, want 1", tr.calls)
		}

		// Simulate a pre-existing stale ledger record where Location was mutated to
		// "Austin, TX" without clearing triage.* annotations.
		mutated := a
		mutated.Location = "Austin, TX"
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: a.Key,
			Status: rec(t, l, a.Key).Status, Posting: &mutated, Reason: "legacy stale refresh",
		}); err != nil {
			t.Fatal(err)
		}

		// Direct seed must skip a because Location disagrees with AnnTriageLocationSHA256.
		c := NewReadCache()
		c.seed(l, "m1")
		if _, ok := c.entries[readKey(mutated, "m1")]; ok {
			t.Fatal("ReadCache.seed indexed stale record whose Location drifted from AnnTriageLocationSHA256")
		}

		// Advancing b (same description + mutated location "Austin, TX") must NOT
		// inherit a's stale "remote" reading; it must invoke Stage 2 triage fresh.
		if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, b.Key); err != nil {
			t.Fatal(err)
		}
		if tr.calls != 2 {
			t.Fatalf("calls = %d, want 2 (b must not inherit stale reading from a)", tr.calls)
		}
		rb := rec(t, l, b.Key)
		if rb.Annotations[AnnTriageInheritedFrom] != "" {
			t.Fatalf("b unexpectedly inherited reading from %q", rb.Annotations[AnnTriageInheritedFrom])
		}
		if rb.Status != posting.Dropped {
			t.Fatalf("b status = %s, want dropped (fresh onsite reading)", rb.Status)
		}
	})

	t.Run("title and non-evicted description drift rejected", func(t *testing.T) {
		p := dupPost(t, "1", "Remote", longDesc)
		baseAnn := func() map[string]string {
			ann := map[string]string{
				AnnTriageModel:                       "m1",
				ledger.AnnTriagePrefix + "backend":   "jev",
				ledger.AnnTriagePrefix + "work_mode": "remote",
				ledger.AnnTriagePrefix + "work_mode" + ledger.AnnTriageSuffixReading: string(decide.Answered),
				DescHashKey: p.DescriptionHash(),
			}
			bindText(ann, p, ledger.AnnTriageDescSHA256, ledger.AnnTriageTitleSHA256, ledger.AnnTriageLocationSHA256)
			return ann
		}

		// Title drift on resident record.
		titleDrift := p
		titleDrift.Title = "Staff Software Engineer"
		lTitle := &memLedger{recs: map[posting.Key]ledger.Record{
			p.Key: {Key: p.Key, Status: posting.Triaged, Posting: titleDrift, Annotations: baseAnn()},
		}}
		c := NewReadCache()
		c.seed(lTitle, "m1")
		if len(c.entries) != 0 {
			t.Fatalf("title drift seeded %d entries, want 0", len(c.entries))
		}

		// Description drift on non-evicted record.
		descDrift := p
		descDrift.Description = longDesc + " Extra mutated text."
		lDesc := &memLedger{recs: map[posting.Key]ledger.Record{
			p.Key: {Key: p.Key, Status: posting.Triaged, Posting: descDrift, Annotations: baseAnn()},
		}}
		c = NewReadCache()
		c.seed(lDesc, "m1")
		if len(c.entries) != 0 {
			t.Fatalf("description drift seeded %d entries, want 0", len(c.entries))
		}

		// Legacy record with no bound hashes is still seeded.
		legacyAnn := baseAnn()
		delete(legacyAnn, ledger.AnnTriageDescSHA256)
		delete(legacyAnn, ledger.AnnTriageTitleSHA256)
		delete(legacyAnn, ledger.AnnTriageLocationSHA256)
		lLegacy := &memLedger{recs: map[posting.Key]ledger.Record{
			p.Key: {Key: p.Key, Status: posting.Triaged, Posting: p, Annotations: legacyAnn},
		}}
		c = NewReadCache()
		c.seed(lLegacy, "m1")
		if _, ok := c.entries[readKey(p, "m1")]; !ok {
			t.Fatal("legacy record without bound hashes was not seeded")
		}
	})

	t.Run("evicted record checks title and location without hydrating disk", func(t *testing.T) {
		dir := t.TempDir()
		base := reopenLedger(t, dir, nil)
		a := dupPost(t, "1", "Remote", longDesc)
		reconcileFunnel(t, base, a)
		tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
		if err := newRunner(base, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
			t.Fatal(err)
		}
		// Mutate Location on the dropped record without updating AnnTriageLocationSHA256.
		mutated := a
		mutated.Location = "Austin, TX"
		if err := base.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: a.Key,
			Status: posting.Dropped, Posting: &mutated, Reason: "stale location",
		}); err != nil {
			t.Fatal(err)
		}
		base = reopenLedger(t, dir, base)
		if r := base.All()[0]; !r.BodyEvicted {
			t.Fatalf("setup: expected evicted body")
		}

		cl := &getCountingLedger{Ledger: base}
		c := NewReadCache()
		c.seed(cl, "m1")
		if got := cl.gets.Load(); got != 0 {
			t.Fatalf("ReadCache.seed called Get %d times on evicted drifted record, want 0", got)
		}
		if len(c.entries) != 0 {
			t.Fatalf("evicted record with drifted Location seeded %d entries, want 0", len(c.entries))
		}
	})
}
