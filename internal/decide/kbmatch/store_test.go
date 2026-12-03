package kbmatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/testutil/ownermode"
)

var (
	h64a = strings.Repeat("a", 64)
	h64b = strings.Repeat("b", 64)
)

func entry(v string, at time.Time) Entry {
	return Entry{Value: v, Model: "m", KB: h64a, Text: h64b, At: at}
}

func TestStoreRoundTripAndCurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", FileName)
	s, err := OpenStore(path)
	if err != nil || s.Len() != 0 {
		t.Fatalf("a missing store should be empty: %v, %d", err, s.Len())
	}
	at := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	if err := s.Put("gh:a:1", entry("core", at)); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || (ownermode.Enforced(t) && fi.Mode().Perm() != 0o600) {
		t.Errorf("store mode: %v %v", fi, err)
	}
	r, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := r.Lookup("gh:a:1", h64a, h64b); !ok || e.Value != "core" || !e.At.Equal(at) {
		t.Errorf("round trip lost the answer: %+v %v", e, ok)
	}
	// An answer given other text or another digest is not found, not a score of 0.
	if _, ok := r.Lookup("gh:a:1", h64a, h64a); ok {
		t.Errorf("an answer to other text was found")
	}
	if _, ok := r.Lookup("gh:a:1", h64b, h64b); ok {
		t.Errorf("an answer given another knowledge base was found")
	}
	if _, ok := r.Lookup("gh:a:2", h64a, h64b); ok {
		t.Errorf("an unknown key was found")
	}
}

// Answers recorded before kbmatch.backend "jev" became "openrouter" (2026-10-20)
// still read, keep their recorded backend, and sit beside new ones.
func TestStoreReadsAnswersFromTheJevBackend(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	at := `"model":"liquid/d1-ultra","kb":"` + h64a + `","text":"` + h64b + `","at":"2026-10-19T01:00:00Z","p":0.8`
	raw := `{"version":1,"entries":{` +
		`"gh:a:1":{"value":"core",` + at + `,"backend":"jev","mode":"focused"},` +
		`"gh:a:2":{"value":"partial",` + at + `,"backend":"openrouter","mode":"full"}}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("a store with jev answers was refused: %v", err)
	}
	for key, want := range map[string]Entry{"gh:a:1": {Value: "core", Backend: "jev"}, "gh:a:2": {Value: "partial", Backend: "openrouter"}} {
		e, ok := s.Lookup(key, h64a, h64b)
		if !ok || e.Value != want.Value || e.Backend != want.Backend || e.P != 0.8 {
			t.Errorf("%s: %+v %v, want %s from %s", key, e, ok, want.Value, want.Backend)
		}
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenStore(path); err != nil || r.Len() != 2 {
		t.Fatalf("resaved store: %v", err)
	}
}

func TestStoreRefusesWhatItCannotTrust(t *testing.T) {
	dir := t.TempDir()
	good := `"value":"core","model":"m","kb":"` + h64a + `","text":"` + h64b + `","at":"2026-10-20T01:00:00Z"`
	for name, raw := range map[string]string{
		"not json":       `{`,
		"trailing":       `{"version":1,"entries":{}} {}`,
		"unknown field":  `{"version":1,"entries":{},"extra":1}`,
		"wrong version":  `{"version":2,"entries":{}}`,
		"bad option":     `{"version":1,"entries":{"k":{"value":"perfect","model":"m","kb":"` + h64a + `","text":"` + h64b + `","at":"2026-10-20T01:00:00Z"}}}`,
		"short hash":     `{"version":1,"entries":{"k":{"value":"core","model":"m","kb":"x","text":"` + h64b + `","at":"2026-10-20T01:00:00Z"}}}`,
		"empty key":      `{"version":1,"entries":{"":{` + good + `}}}`,
		"p out of range": `{"version":1,"entries":{"k":{` + good + `,"p":7}}}`,
		"oversized":      `{"version":1,"entries":{},"pad":"` + strings.Repeat("x", maxFileBytes) + `"}`,
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".json")
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenStore(path); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: want ErrCorrupt, got %v", name, err)
		}
	}
}

func TestStorePutValidatesAndBounds(t *testing.T) {
	s, _ := OpenStore(filepath.Join(t.TempDir(), FileName))
	at := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	if err := s.Put("k", entry("nonsense", at)); err == nil {
		t.Errorf("Put took an off-list value")
	}
	if err := s.Put("", entry("core", at)); err == nil {
		t.Errorf("Put took an empty key")
	}
	if err := s.Put("k", Entry{Value: "core", KB: h64a, Text: h64b, P: -1}); err == nil {
		t.Errorf("Put took a negative probability")
	}
	for i := 0; i < MaxEntries+5; i++ {
		if err := s.Put(fmt.Sprintf("gh:a:%d", i), entry("partial", at.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	if s.Len() != MaxEntries {
		t.Errorf("store holds %d entries, want the cap %d", s.Len(), MaxEntries)
	}
	if _, ok := s.Lookup("gh:a:0", h64a, h64b); ok {
		t.Errorf("the oldest answer should have been dropped")
	}
	if _, ok := s.Lookup(fmt.Sprintf("gh:a:%d", MaxEntries+4), h64a, h64b); !ok {
		t.Errorf("the newest answer should be kept")
	}
}

func TestOpenLockedWaitsThenBusyAndRemovesCorruptOnlyUnderTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", FileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, _, err := OpenLocked(context.Background(), path, 100*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("a held store should be ErrBusy, got %v", err)
	}
	if time.Since(start) < 90*time.Millisecond {
		t.Errorf("OpenLocked did not wait for the lock")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the corrupt store was removed without the lock: %v", err)
	}
	// A holder that lets go within the wait lets the opener in.
	go func() { time.Sleep(60 * time.Millisecond); held() }()
	st, unlock, recovered, err := OpenLocked(context.Background(), path, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if !errors.Is(recovered, ErrCorrupt) || st.Len() != 0 {
		t.Errorf("recovered %v, len %d", recovered, st.Len())
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the corrupt store should be gone under the lock: %v", err)
	}
	if _, err := Lock(path); !errors.Is(err, ErrBusy) {
		t.Errorf("the lock should still be held, got %v", err)
	}
}

func TestLockExcludesASecondRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", FileName)
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(path); !errors.Is(err, ErrBusy) {
		t.Errorf("a second lock should be ErrBusy, got %v", err)
	}
	unlock()
	again, err := Lock(path)
	if err != nil {
		t.Fatalf("the lock should be free after unlock: %v", err)
	}
	again()
}

// fatEntries fills s with n answers whose keys and model names are as long as
// the store allows, so the byte limit is reached long before MaxEntries.
func fatEntries(t *testing.T, s *Store, n int, at time.Time) {
	t.Helper()
	pad := strings.Repeat("k", maxKeyBytes-12)
	for i := 0; i < n; i++ {
		e := entry("partial", at.Add(time.Duration(i)*time.Second))
		e.Model = strings.Repeat("m", maxModelLen)
		if err := s.Put(fmt.Sprintf("%s:%08d", pad, i), e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSaveAtTheByteLimitStillKeepsANewAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := NewStore(path)
	at := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	// Fewer entries than MaxEntries, but more bytes than maxFileBytes.
	fatEntries(t, s, MaxEntries/2, at)
	if s.Len() >= MaxEntries {
		t.Fatalf("setup: %d entries reached the count limit", s.Len())
	}
	fresh := entry("core", at.Add(24*time.Hour))
	if err := s.Put("gh:new:1", fresh); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatalf("Save at the byte limit refused the store: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxFileBytes {
		t.Fatalf("saved %d bytes, over the limit %d", info.Size(), maxFileBytes)
	}
	back, err := OpenStore(path)
	if err != nil {
		t.Fatalf("the saved store does not reopen: %v", err)
	}
	if _, ok := back.Lookup("gh:new:1", h64a, h64b); !ok {
		t.Errorf("the new answer was not kept")
	}
	if _, ok := back.Lookup(strings.Repeat("k", maxKeyBytes-12)+":00000000", h64a, h64b); ok {
		t.Errorf("the oldest answer should have gone first")
	}
	if back.Len() >= s.Len()+1 || back.Len() == 0 {
		t.Errorf("reopened %d entries; eviction should have trimmed the store", back.Len())
	}
	// A second save with the store already trimmed changes nothing.
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestSaveReportsHowManyAnswersItDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := NewStore(path)
	at := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	fatEntries(t, s, MaxEntries/2, at)
	if err := s.Put("gh:new:1", entry("core", at.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	held := s.Len()
	if s.Dropped() != 0 {
		t.Fatalf("Dropped %d before any Save", s.Dropped())
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := held - back.Len(); want < 1 || s.Dropped() != want || s.Len() != back.Len() {
		t.Errorf("Dropped %d, held %d then %d saved (want %d dropped)", s.Dropped(), held, back.Len(), want)
	}
	// A second Save of a store that already fits drops nothing more.
	was := s.Dropped()
	if err := s.Save(); err != nil || s.Dropped() != was {
		t.Errorf("second Save: err %v, Dropped %d, was %d", err, s.Dropped(), was)
	}
}

func TestSaveUnderTheLimitsDropsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := NewStore(path)
	at := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 50; i++ {
		if err := s.Put(fmt.Sprintf("gh:a:%d", i), entry("core", at.Add(time.Duration(i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if back, err := OpenStore(path); err != nil || back.Len() != 50 {
		t.Fatalf("reopened %v entries, err %v; want 50", back, err)
	}
	if s.Dropped() != 0 {
		t.Errorf("Dropped %d for a store under the limit", s.Dropped())
	}
}
