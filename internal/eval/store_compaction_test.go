package eval

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestStoreRefusesWritesWhenMalformedLineExists(t *testing.T) {
	s, labelDir, _ := newStore(t)
	path := filepath.Join(labelDir, LabelsFile)
	if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
		t.Fatal(err)
	}
	// Inject a malformed line before another valid line.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not-valid-json\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Put(Entry{Key: "gh:a:2", Labels: map[string]string{"work_mode": "onsite"}}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Put on corrupt log: got %v, want ErrCorrupt", err)
	}
	if _, err := s.Clear("gh:a:1"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Clear on corrupt log: got %v, want ErrCorrupt", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("corrupt log was modified on refused write:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestStoreClearTombstoneAndReAdmit(t *testing.T) {
	s, labelDir, _ := newStore(t)
	afterCalls := 0
	s.AfterWrite = func() { afterCalls++ }

	// Clearing an absent key writes nothing and does not fire AfterWrite.
	had, err := s.Clear("gh:a:1")
	if err != nil || had {
		t.Fatalf("Clear absent: had=%v err=%v", had, err)
	}
	if afterCalls != 0 {
		t.Fatalf("AfterWrite called %d times for absent Clear", afterCalls)
	}
	if _, err := os.Stat(filepath.Join(labelDir, LabelsFile)); !os.IsNotExist(err) {
		t.Fatalf("Clear absent created %s: %v", LabelsFile, err)
	}

	// Set, then Clear, then verify key is gone from Labels().
	if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a:2", Labels: map[string]string{"work_mode": "hybrid"}}); err != nil {
		t.Fatal(err)
	}
	had, err = s.Clear("gh:a:1")
	if err != nil || !had {
		t.Fatalf("Clear live: had=%v err=%v", had, err)
	}
	if afterCalls != 3 {
		t.Fatalf("AfterWrite calls = %d, want 3", afterCalls)
	}
	got, bad, err := s.Labels()
	if err != nil || bad != 0 {
		t.Fatalf("Labels after Clear: err=%v bad=%d", err, bad)
	}
	if _, ok := got["gh:a:1"]; ok {
		t.Fatalf("cleared key still present in Labels(): %+v", got)
	}
	if len(got) != 1 || got["gh:a:2"].Labels["work_mode"] != "hybrid" {
		t.Fatalf("unexpected Labels() after Clear: %+v", got)
	}

	// Clearing again is a no-op.
	had, err = s.Clear("gh:a:1")
	if err != nil || had {
		t.Fatalf("second Clear: had=%v err=%v", had, err)
	}

	// Setting again after Clear restores the key in file order.
	if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "onsite"}}); err != nil {
		t.Fatal(err)
	}
	got, bad, err = s.Labels()
	if err != nil || bad != 0 || len(got) != 2 || got["gh:a:1"].Labels["work_mode"] != "onsite" {
		t.Fatalf("Labels after re-set: err=%v bad=%d got=%+v", err, bad, got)
	}
}

func TestStoreBackwardCompatEmptyOpAndRejectUnknownOp(t *testing.T) {
	s, labelDir, _ := newStore(t)
	path := filepath.Join(labelDir, LabelsFile)
	// Legacy v1 line omitting "op", followed by explicit clear, followed by unknown op.
	lines := strings.Join([]string{
		`{"v":1,"key":"gh:a:1","labels":{"work_mode":"remote"},"labeled_at":"2026-10-01T00:00:00Z"}`,
		`{"v":1,"key":"gh:a:2","labels":{"work_mode":"hybrid"},"labeled_at":"2026-10-01T00:00:01Z"}`,
		`{"v":1,"op":"clear","key":"gh:a:1","labeled_at":"2026-10-01T00:00:02Z"}`,
		`{"v":1,"op":"bogus","key":"gh:a:2","labels":{"work_mode":"onsite"},"labeled_at":"2026-10-01T00:00:03Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	got, bad, err := s.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if bad != 1 {
		t.Fatalf("bad = %d, want 1 for unknown op", bad)
	}
	if len(got) != 1 || got["gh:a:2"].Labels["work_mode"] != "hybrid" {
		t.Fatalf("got = %+v, want only gh:a:2=hybrid", got)
	}
	// Put refuses unknown op and clear op.
	if err := s.Put(Entry{Key: "gh:a:3", Op: "bogus", Labels: map[string]string{"work_mode": "remote"}}); err == nil {
		t.Fatal("Put accepted unknown op")
	}
	if err := s.Put(Entry{Key: "gh:a:3", Op: opClear}); err == nil {
		t.Fatal("Put accepted clear op")
	}
	// Clear entry with payload fails Validate.
	if err := (Entry{Key: "gh:a:3", Op: opClear, Labels: map[string]string{"work_mode": "remote"}}).Validate(); err == nil {
		t.Fatal("clear entry with labels passed Validate")
	}
}

func TestStoreCompactsOnDuplicateAndSizeThresholds(t *testing.T) {
	s, labelDir, _ := newStore(t)
	s.MaxDuplicateLines = 2
	path := filepath.Join(labelDir, LabelsFile)

	// 2 unique keys + 3 updates -> 5 lines total, 3 duplicates (> 2) -> compacts to 2 lines.
	for i, mode := range []string{"remote", "hybrid", "onsite", "remote"} {
		s.Now = func() time.Time { return time.Date(2026, 10, 1, 0, 0, i, 0, time.UTC) }
		if err := s.Put(Entry{Key: "gh:a:2", Labels: map[string]string{"work_mode": mode}}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "hybrid"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n"); n != 2 {
		t.Fatalf("expected compaction to 2 live lines, got %d:\n%s", n, raw)
	}
	// Sorted by key: gh:a:1 before gh:a:2.
	if idx1, idx2 := strings.Index(string(raw), `"gh:a:1"`), strings.Index(string(raw), `"gh:a:2"`); idx1 < 0 || idx2 < 0 || idx1 > idx2 {
		t.Fatalf("compacted lines not sorted by key:\n%s", raw)
	}
	got, bad, err := s.Labels()
	if err != nil || bad != 0 || len(got) != 2 || got["gh:a:1"].Labels["work_mode"] != "hybrid" || got["gh:a:2"].Labels["work_mode"] != "remote" {
		t.Fatalf("Labels after compaction: err=%v bad=%d got=%+v", err, bad, got)
	}

	// Size-based compaction and ErrFull when live set exceeds MaxLabelsBytes.
	s2, labelDir2, _ := newStore(t)
	s2.MaxLabelsBytes = 300
	s2.MaxDuplicateLines = 100
	for range 4 {
		if err := s2.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
			t.Fatal(err)
		}
	}
	raw2, err := os.ReadFile(filepath.Join(labelDir2, LabelsFile))
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw2)) > s2.MaxLabelsBytes {
		t.Fatalf("file size %d exceeds MaxLabelsBytes %d after compaction", len(raw2), s2.MaxLabelsBytes)
	}
	// Adding enough distinct keys to exceed 300 bytes even when compacted returns ErrFull.
	var fullErr error
	for i := range 10 {
		if err := s2.Put(Entry{Key: posting.Key(fmt.Sprintf("gh:full:%02d", i)), Labels: map[string]string{"work_mode": "remote"}}); err != nil {
			fullErr = err
			break
		}
	}
	if !errors.Is(fullErr, ErrFull) {
		t.Fatalf("expected ErrFull when live set exceeds MaxLabelsBytes, got %v", fullErr)
	}
}

func TestStoreConcurrentWritesAndCompaction(t *testing.T) {
	s, _, _ := newStore(t)
	s.MaxDuplicateLines = 3
	const workers = 6
	const rounds = 5
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := posting.Key(fmt.Sprintf("gh:c:%d", w))
			for r := range rounds {
				mode := []string{"remote", "hybrid", "onsite"}[r%3]
				if err := s.Put(Entry{Key: key, Labels: map[string]string{"work_mode": mode}}); err != nil {
					t.Errorf("Put(%s, %d): %v", key, r, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got, bad, err := s.Labels()
	if err != nil || bad != 0 || len(got) != workers {
		t.Fatalf("after concurrent compaction: err=%v bad=%d len=%d", err, bad, len(got))
	}
}
