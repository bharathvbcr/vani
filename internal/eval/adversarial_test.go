package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// Concurrent Puts onto a torn/corrupt tail all fail closed and append nothing.
func TestConcurrentPutsOnTornTailLoseNothingAndSkipOnlyTheFragment(t *testing.T) {
	s, labelDir, _ := newStore(t)
	path := filepath.Join(labelDir, LabelsFile)
	torn := `{"v":1,"key":"gh:a:0","labels":{"work_mode":"rem`
	if err := os.WriteFile(path, []byte(torn), 0o644); err != nil {
		t.Fatal(err)
	}
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Put(Entry{Key: keyN(i), Labels: map[string]string{"work_mode": "remote"}}); err == nil {
				t.Errorf("Put(%s) succeeded over corrupt log, want error", keyN(i))
			}
		}()
	}
	wg.Wait()
	got, bad, err := s.Labels()
	if err != nil || bad != 1 || len(got) != 0 {
		t.Fatalf("labels %d bad %d err %v, want 0 and exactly 1", len(got), bad, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != torn {
		t.Fatalf("corrupt log was modified: err=%v raw=%q", err, string(raw))
	}
}

func TestPutAfterLoneCarriageReturnTail(t *testing.T) {
	s, labelDir, _ := newStore(t)
	if err := os.WriteFile(filepath.Join(labelDir, LabelsFile), []byte("\r"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
		t.Fatal(err)
	}
	got, bad, err := s.Labels()
	if err != nil || bad != 0 || len(got) != 1 {
		t.Fatalf("labels %d bad %d err %v", len(got), bad, err)
	}
}

func keyN(i int) posting.Key { return posting.Key(fmt.Sprintf("gh:a:%d", i)) }
