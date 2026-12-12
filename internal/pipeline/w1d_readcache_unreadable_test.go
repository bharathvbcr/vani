package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// A dropped record whose body cannot be read back:
//   - when DescHashKey is present in memory, seed keys the reading by its
//     stored description hash without touching disk (never under empty text);
//   - when DescHashKey is absent, seed falls back to ledger.Full and skips the
//     record so empty text is never hashed.
//
// Records whose body reads back still seed the cache.
func TestW1dReadCacheSeedSkipsUnreadableBody(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	noHashDesc := "Build distributed storage engines in Go, remote."
	a := dupPost(t, "1", "Remote", longDesc)
	b := dupPost(t, "2", "Remote", "Operate large ML serving fleets, remote.")
	noHash := dupPost(t, "3", "Remote", noHashDesc)
	reconcileFunnel(t, l, a, b, noHash)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95), okAns("onsite", 0.95), okAns("onsite", 0.95)}}
	for _, k := range []posting.Key{a.Key, b.Key, noHash.Key} {
		if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		if rec(t, l, k).Status != posting.Dropped {
			t.Fatalf("setup: %s is %s, want dropped", k, rec(t, l, k).Status)
		}
	}
	// Clear DescHashKey on noHash so seed must fall back to reading its body.
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: noHash.Key, Status: posting.Dropped,
		Annotations: map[string]string{DescHashKey: ""}, Reason: "clear desc hash",
	}); err != nil {
		t.Fatal(err)
	}
	l = reopenLedger(t, dir, l)

	// Garble both a's and noHash's bodies on disk after eviction so read-back fails.
	path := filepath.Join(dir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.ReplaceAll(string(raw), longDesc, strings.Repeat("Z", len(longDesc)))
	edited = strings.ReplaceAll(edited, noHashDesc, strings.Repeat("Y", len(noHashDesc)))
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := rec(t, l, a.Key); !r.BodyEvicted {
		t.Fatalf("setup: a's body reads back (%q)", r.Posting.Description)
	}
	if r := rec(t, l, noHash.Key); !r.BodyEvicted {
		t.Fatalf("setup: noHash's body reads back (%q)", r.Posting.Description)
	}

	c := NewReadCache()
	c.seed(l, "m1")
	if len(c.entries) != 2 {
		t.Fatalf("seeded %d readings, want 2 (a via DescHashKey and b)", len(c.entries))
	}
	if e, ok := c.entries[readKey(a, "m1")]; !ok || e.from != a.Key {
		t.Fatalf("a was not seeded from its in-memory DescHashKey: %+v", e)
	}
	if e, ok := c.entries[readKey(b, "m1")]; !ok || e.from != b.Key {
		t.Fatalf("b was not seeded: %+v", e)
	}
	if _, ok := c.entries[readKey(noHash, "m1")]; ok {
		t.Fatal("noHash with unreadable body and no DescHashKey was unexpectedly seeded")
	}
	if _, ok := c.entries[readKey(posting.Posting{Title: a.Title, Location: a.Location}, "m1")]; ok {
		t.Fatal("a reading is keyed under the hash of empty text")
	}
}
