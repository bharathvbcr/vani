package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestBlake2bMatchesHashlib(t *testing.T) {
	empty := newBlake2b(nil, 64).digest(nil)
	if got := fmtHex(empty); got != "786a02f742015903c6c6fd852552d272912f4740e15847618a86e217f71f5419d25e1031afee585313896444934eb04b903a685b1448b755d56f701afe9be2ce" {
		t.Fatalf("empty blake2b: %s", got)
	}
	abc := newBlake2b(nil, 64).digest([]byte("abc"))
	if got := fmtHex(abc); got != "ba80a53f981c4d0d6a2797b69f12f6e94c212f14685ac4b74b12bb6fdbffa2d17d87c5392aab792dc252d5de4533cc9518d38aa8dbf1925ab92386edd4009923" {
		t.Fatalf("abc blake2b: %s", got)
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	keyed := newBlake2b(key, 8).digest(nil)
	if got := fmtHex(keyed); got != "b6fbe0459eb623da" {
		t.Fatalf("keyed empty: %s", got)
	}
}

func TestExportDoorFingerprintFile(t *testing.T) {
	const text = "The senior platform engineer builds reliable systems for the team in the city office every week"
	raw, err := ExportDoorFingerprints([]DoorPosting{{Key: "held-1", Text: text}}, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != DoorFormat || doc.NgramN != 8 || doc.NumPerm != 128 || doc.Seed != DoorSeed {
		t.Fatalf("header: %+v", doc)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Ngrams != 9 {
		t.Fatalf("n_ngrams: %+v", doc.Entries)
	}
	if doc.Entries[0].Signature[0] != "01c5dece6d155d9f" {
		t.Fatalf("sig0: %s", doc.Entries[0].Signature[0])
	}
	const want = "8e55d0f35df37ecc6c88a45abe67073d30bbeaa952233d987e67d8336efe711d"
	if doc.Digest != want {
		t.Fatalf("digest: %s", doc.Digest)
	}
	if path := os.Getenv("VANI_DOOR_EXPORT_OUT"); path != "" {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fmtHex(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}

func TestWordGramsEnforcesMaxNormalizedBytesAndDropsInvalidUTF8(t *testing.T) {
	// Words past MaxNormalizedBytes must be cut before tokenization.
	// Build a prefix that fills exactly MaxNormalizedBytes of valid ASCII words.
	const unit = "alpha beta gamma delta epsilon zeta eta theta "
	repeats := MaxNormalizedBytes / len(unit)
	prefix := strings.Repeat(unit, repeats)
	if pad := MaxNormalizedBytes - len(prefix); pad > 0 {
		prefix += strings.Repeat("x", pad)
	}
	if len(prefix) != MaxNormalizedBytes {
		t.Fatalf("prefix len = %d, want %d", len(prefix), MaxNormalizedBytes)
	}
	withTail := prefix + " tailone tailtwo tailthree tailfour tailfive tailsix tailseven taileight"
	gPrefix := wordGrams(prefix)
	gTail := wordGrams(withTail)
	if len(gPrefix) == 0 {
		t.Fatal("expected non-empty 8-grams for prefix")
	}
	if !slices.Equal(gPrefix, gTail) {
		t.Fatalf("wordGrams did not cap at MaxNormalizedBytes: prefix=%d grams, withTail=%d grams", len(gPrefix), len(gTail))
	}

	// Invalid UTF-8 bytes must be dropped (not treated as word separators),
	// matching NormalizeText / Python errors="ignore".
	if got := wordGrams("one two three four five six seven\xffeight"); len(got) != 0 {
		t.Fatalf("invalid utf-8 split a word into 8 words: got %d grams, want 0", len(got))
	}
	gBad := wordGrams("one two three four five six seven eight\xffnine")
	gClean := wordGrams("one two three four five six seven eightnine")
	if len(gBad) == 0 || !slices.Equal(gBad, gClean) {
		t.Fatalf("invalid utf-8 not dropped consistently: bad=%v clean=%v", gBad, gClean)
	}
	if got := wordGrams("\xff\xfe   \x80"); got != nil {
		t.Fatalf("only invalid utf-8 and whitespace: got %v, want nil", got)
	}
}

func TestExportLabelledFingerprintsSkipsShortPostings(t *testing.T) {
	s := exportStore(t)
	validText := "the senior platform engineer builds reliable distributed systems for the team"
	for _, k := range []posting.Key{"gh:missing", "gh:short", "gh:valid"} {
		if err := s.Put(Entry{Key: k, Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
			t.Fatal(err)
		}
	}
	ledger := map[posting.Key]string{
		"gh:valid": validText,
		"gh:short": "only five short ascii words",
	}
	raw, missing, err := ExportLabelledFingerprints(s, func(k posting.Key) (string, bool) {
		v, ok := ledger[k]
		return v, ok
	}, DoorSeed)
	if err != nil {
		t.Fatalf("unexpected error when valid posting exists: %v", err)
	}
	if !slices.Equal(missing, []posting.Key{"gh:missing", "gh:short"}) {
		t.Fatalf("missing = %v, want [gh:missing gh:short]", missing)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Key != "gh:valid" {
		t.Fatalf("entries = %+v, want single gh:valid", doc.Entries)
	}

	// Only short postings: must return an error and report the short key in missing.
	s2 := exportStore(t)
	if err := s2.Put(Entry{Key: "gh:onlyshort", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	_, missing2, err := ExportLabelledFingerprints(s2, func(posting.Key) (string, bool) {
		return "too short to form an eight gram", true
	}, DoorSeed)
	if err == nil {
		t.Fatal("expected error when zero postings have valid 8-grams")
	}
	if !slices.Equal(missing2, []posting.Key{"gh:onlyshort"}) {
		t.Fatalf("missing2 = %v, want [gh:onlyshort]", missing2)
	}
}

func TestExportLabelledFingerprintsSnapshotFirstDualEntryAndDedup(t *testing.T) {
	s := exportStore(t)
	snapChangedText := "original senior platform engineer role building reliable distributed systems every day"
	ledgerChangedText := "edited principal infrastructure engineer role operating multi region kubernetes clusters daily"
	snapPunctText := "Build, reliable distributed systems for the core platform team every week!"
	ledgerPunctText := "build reliable distributed systems for the core platform team every week"

	hChanged, err := s.PutText(snapChangedText)
	if err != nil {
		t.Fatal(err)
	}
	hPunct, err := s.PutText(snapPunctText)
	if err != nil {
		t.Fatal(err)
	}
	hShortSnap, err := s.PutText("too short")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Entry{
		{Key: "gh:changed", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hChanged},
		{Key: "gh:punct", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hPunct},
		{Key: "gh:short-snap", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hShortSnap},
	} {
		if err := s.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	ledger := map[posting.Key]string{
		"gh:changed":    ledgerChangedText,
		"gh:punct":      ledgerPunctText,
		"gh:short-snap": "ledger fallback has plenty of ascii words for an eight gram signature",
	}
	lookup := func(k posting.Key) (string, bool) { v, ok := ledger[k]; return v, ok }
	raw, missing, err := ExportLabelledFingerprints(s, lookup, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("missing = %v, want empty", missing)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// Expect 4 entries: gh:changed (snapshot), gh:changed#ledger (edited), gh:punct (deduped), gh:short-snap (ledger fallback).
	if len(doc.Entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(doc.Entries), doc.Entries)
	}
	wantKeys := []string{"gh:changed", "gh:changed#ledger", "gh:punct", "gh:short-snap"}
	for i, want := range wantKeys {
		if doc.Entries[i].Key != want {
			t.Errorf("entry %d key = %q, want %q", i, doc.Entries[i].Key, want)
		}
	}
	// Verify snapshot entry matches snapChangedText and #ledger entry matches ledgerChangedText.
	wantSnapSig := hexSignature(minhash(DoorSeed, wordGrams(snapChangedText)))
	wantLedgerSig := hexSignature(minhash(DoorSeed, wordGrams(ledgerChangedText)))
	if !slices.Equal(doc.Entries[0].Signature, wantSnapSig) {
		t.Errorf("gh:changed primary signature does not match cached snapshot")
	}
	if !slices.Equal(doc.Entries[1].Signature, wantLedgerSig) {
		t.Errorf("gh:changed#ledger signature does not match edited ledger text")
	}
	// Repeated export must be byte-identical.
	raw2, _, err := ExportLabelledFingerprints(s, lookup, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, raw2) {
		t.Fatalf("repeated fingerprint export is not deterministic")
	}
}

func TestExportLabelledFingerprintsLockedBoundedWaitAndConcurrency(t *testing.T) {
	// 1. Bounded wait when lock is held externally.
	oldWait := exportLockWait
	exportLockWait = 50 * time.Millisecond
	defer func() { exportLockWait = oldWait }()

	dir := t.TempDir()
	out := filepath.Join(dir, "export", "signatures.json")
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(out+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.TryLock(holder, true); err != nil {
		holder.Close()
		t.Fatal(err)
	}
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "texts"))
	if err != nil {
		holder.Close()
		t.Fatal(err)
	}
	called := false
	_, _, err = ExportLabelledFingerprintsLocked(out, s, func(posting.Key) (string, bool) {
		called = true
		return "one two three four five six seven eight nine", true
	}, DoorSeed)
	if !errors.Is(err, ErrExportBusy) {
		holder.Close()
		t.Fatalf("err = %v, want ErrExportBusy", err)
	}
	if called {
		t.Error("ledgerText called without holding lock")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("output file written without holding lock: %v", err)
	}
	_ = filelock.Unlock(holder)
	holder.Close()

	// 2. Parallel writers: slow writer A with older snapshot cannot overwrite newer writer B.
	exportLockWait = 5 * time.Second
	text1 := "first senior systems engineer building reliable distributed storage engines every week"
	text2 := "second staff platform engineer designing scalable inference pipelines across clusters daily"
	texts := map[posting.Key]string{"gh:1": text1, "gh:2": text2}
	if err := s.Put(Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _, err := ExportLabelledFingerprintsLocked(out, s, func(k posting.Key) (string, bool) {
			once.Do(func() {
				close(entered)
				<-release
			})
			v, ok := texts[k]
			return v, ok
		}, DoorSeed)
		if err != nil {
			t.Errorf("writer A: %v", err)
		}
	}()
	<-entered
	// While writer A holds the lock with only gh:1, writer B saves gh:2 and queues for the lock.
	if err := s.Put(Entry{Key: "gh:2", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer wg.Done()
		_, _, err := ExportLabelledFingerprintsLocked(out, s, func(k posting.Key) (string, bool) {
			v, ok := texts[k]
			return v, ok
		}, DoorSeed)
		if err != nil {
			t.Errorf("writer B: %v", err)
		}
	}()
	time.Sleep(150 * time.Millisecond)
	close(release)
	wg.Wait()

	final, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var doc doorFile
	if err := json.Unmarshal(final, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 2 || doc.Entries[0].Key != "gh:1" || doc.Entries[1].Key != "gh:2" {
		t.Fatalf("final signatures.json clobbered by stale writer: %+v", doc.Entries)
	}
}
