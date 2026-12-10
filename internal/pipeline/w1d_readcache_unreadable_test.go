package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// An evicted dropped record retains its ledger-owned DescriptionHash in memory,
// so ReadCache seeds it accurately without touching disk even if its on-disk
// body becomes unreadable. An evicted record with no DescriptionHash is skipped
// so it is never keyed under the hash of empty text.
func TestW1dReadCacheSeedSkipsUnreadableBody(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	a, b := dupPost(t, "1", "Remote", longDesc), dupPost(t, "2", "Remote", "Operate large ML serving fleets, remote.")
	reconcileFunnel(t, l, a, b)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95), okAns("onsite", 0.95)}}
	for _, k := range []posting.Key{a.Key, b.Key} {
		if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		if rec(t, l, k).Status != posting.Dropped {
			t.Fatalf("setup: %s is %s, want dropped", k, rec(t, l, k).Status)
		}
	}
	// Only a's line is edited, after the ledger evicted it: its read-back fails.
	path := filepath.Join(dir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	garbled := strings.Repeat("Z", len(longDesc))
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), longDesc, garbled)), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := rec(t, l, a.Key); !r.BodyEvicted {
		t.Fatalf("setup: a's body reads back (%q)", r.Posting.Description)
	}

	// Both a and b seed accurately from in-memory DescriptionHash without disk I/O,
	// and neither is keyed under the hash of empty text.
	c := NewReadCache()
	c.seed(l, "m1")
	if len(c.entries) != 2 {
		t.Fatalf("seeded %d readings, want 2 (a and b from ledger-owned DescriptionHash)", len(c.entries))
	}
	if e, ok := c.entries[readKey(a, "m1")]; !ok || e.from != a.Key {
		t.Fatalf("a was not seeded under its real description hash: %+v", e)
	}
	if e, ok := c.entries[readKey(b, "m1")]; !ok || e.from != b.Key {
		t.Fatalf("b was not seeded under its real description hash: %+v", e)
	}
	if _, ok := c.entries[readKey(posting.Posting{Title: a.Title, Location: a.Location}, "m1")]; ok {
		t.Fatal("a reading is keyed under the hash of empty text")
	}

	// An evicted record whose DescriptionHash is absent (e.g. an unhashed lean
	// record) must be skipped and never keyed under the hash of empty text.
	recs := l.All()
	for i := range recs {
		if recs[i].Key == a.Key {
			recs[i].DescriptionHash = ""
		}
	}
	c2 := NewReadCache()
	c2.Seed(recs, "m1")
	if len(c2.entries) != 1 {
		t.Fatalf("seeded %d readings, want 1 (b only when a has no DescriptionHash)", len(c2.entries))
	}
	for _, e := range c2.entries {
		if e.from != b.Key {
			t.Fatalf("seeded a reading from %s, want %s", e.from, b.Key)
		}
	}
	if _, ok := c2.entries[readKey(posting.Posting{Title: a.Title, Location: a.Location}, "m1")]; ok {
		t.Fatal("unhashed evicted record was keyed under the hash of empty text")
	}
}
