package fielddecide

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/decide"
)

// answered is a proposal the asker could have made: select asks choice fields
// and input asks text fields.
func answered(family string, idx, n int) Proposal {
	kind := fieldtriage.KindChoice
	if family == FamilyInput {
		kind = fieldtriage.KindText
	}
	return Proposal{Family: family, FieldKind: kind, Reading: decide.Answered, Index: idx, Options: n}
}

func TestRecordAcceptedAndCorrected(t *testing.T) {
	dir := t.TempDir()
	a := newAsker(true, nil, dir)
	if err := a.Record(answered(FamilySelect, 2, 4), 2); err != nil {
		t.Fatal(err)
	}
	if err := a.Record(answered(FamilySelect, 2, 4), 0); err != nil {
		t.Fatal(err)
	}
	abst := Proposal{Family: FamilyInput, FieldKind: fieldtriage.KindText, Reading: decide.Abstained, Index: -1, Options: 3}
	if err := a.Record(abst, 1); err != nil {
		t.Fatal(err)
	}
	// The owner typed something that is none of the candidates.
	if err := a.Record(answered(FamilyInput, 1, 3), -1); err != nil {
		t.Fatal(err)
	}
	evs, skipped, err := ReadEvents(dir)
	if err != nil || len(evs) != 4 || skipped != 0 {
		t.Fatalf("%v %d %+v", err, skipped, evs)
	}
	want := []struct {
		res           string
		proposed, got int
	}{{"accepted", 2, 2}, {"corrected", 2, 0}, {"corrected", -1, 1}, {"corrected", 1, -1}}
	for i, w := range want {
		if evs[i].Result != w.res || evs[i].Proposed != w.proposed || evs[i].Chosen != w.got || evs[i].V != 1 || evs[i].Time == "" {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], w)
		}
	}
}

func TestRecordRefusesWhatIsNotAProposalOrIsOutOfRange(t *testing.T) {
	dir := t.TempDir()
	a := newAsker(true, nil, dir)
	bad := map[string]struct {
		p      Proposal
		chosen int
	}{
		"not asked":              {Proposal{Family: FamilySelect, FieldKind: "choice", Reading: decide.NotAsked, Index: -1, Options: 3}, 1},
		"abstain, none chosen":   {Proposal{Family: FamilySelect, FieldKind: "choice", Reading: decide.Abstained, Index: -1, Options: 3}, -1},
		"chosen past options":    {answered(FamilySelect, 0, 3), 3},
		"chosen below -1":        {answered(FamilySelect, 0, 3), -2},
		"index past options":     {answered(FamilySelect, 5, 3), 0},
		"options past cap":       {answered(FamilySelect, 0, decide.MaxOptions+1), 0},
		"unknown family":         {answered("other", 0, 3), 0},
		"unknown field kind":     {Proposal{Family: FamilySelect, FieldKind: "free text!", Reading: decide.Answered, Index: 0, Options: 3}, 0},
		"select of a text kind":  {Proposal{Family: FamilySelect, FieldKind: fieldtriage.KindText, Reading: decide.Answered, Index: 0, Options: 3}, 0},
		"input of a choice kind": {Proposal{Family: FamilyInput, FieldKind: fieldtriage.KindChoice, Reading: decide.Answered, Index: 0, Options: 3}, 0},
		"abstain with an index":  {Proposal{Family: FamilySelect, FieldKind: fieldtriage.KindChoice, Reading: decide.Abstained, Index: 2, Options: 3}, 1},
	}
	for name, tc := range bad {
		if err := a.Record(tc.p, tc.chosen); err == nil {
			t.Errorf("%s: recorded", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, EventDir, EventFile)); err == nil {
		t.Error("a refused event created the log")
	}
}

func TestEventLineHoldsOnlyClosedKeys(t *testing.T) {
	dir := t.TempDir()
	a := newAsker(true, nil, dir)
	if err := a.Record(answered(FamilySelect, 1, 3), 1); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, EventDir, EventFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if got := strings.Join(keys, ","); got != "chosen,family,field_kind,options,proposed,result,time,v" {
		t.Fatalf("keys = %s", got)
	}
}

func TestEventLogIsBoundedAndRotates(t *testing.T) {
	dir := t.TempDir()
	a := newAsker(true, nil, dir)
	for i := 0; i < MaxEventBytes/100; i++ {
		if err := a.Record(answered(FamilySelect, 1, 3), 1); err != nil {
			t.Fatal(err)
		}
	}
	live, err := os.Stat(filepath.Join(dir, EventDir, EventFile))
	if err != nil || live.Size() > MaxEventBytes {
		t.Fatalf("live log: %v %v", live, err)
	}
	if _, err := os.Stat(filepath.Join(dir, EventDir, EventRotated)); err != nil {
		t.Fatalf("no rotated generation: %v", err)
	}
}

// A log whose size cannot be read is an error, and the handle opened for it
// is closed, not leaked.
func TestAppendClosesTheLogWhenItsSizeCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	var opened *os.File
	prev := statLog
	statLog = func(f *os.File) (os.FileInfo, error) {
		opened = f
		return nil, errors.New("stat failed")
	}
	t.Cleanup(func() { statLog = prev })
	if err := newAsker(true, nil, dir).Record(answered(FamilySelect, 1, 3), 1); err == nil {
		t.Fatal("a failed stat recorded the event")
	}
	if opened == nil {
		t.Fatal("the log was never opened")
	}
	if err := opened.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the log handle was left open (Close = %v)", err)
	}
}

func TestATornLineDoesNotHideTheLog(t *testing.T) {
	dir := t.TempDir()
	a := newAsker(true, nil, dir)
	if err := a.Record(answered(FamilySelect, 1, 3), 1); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, EventDir, EventFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"v":1,"time":"20`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if evs, skipped, err := ReadEvents(dir); err != nil || len(evs) != 1 || skipped != 1 {
		t.Fatalf("after a torn write: %v skipped=%d %+v", err, skipped, evs)
	}
	if err := a.Record(answered(FamilySelect, 0, 3), 2); err != nil {
		t.Fatal(err)
	}
	// The fragment is still a line of its own, skipped and counted; the event
	// after it is whole.
	if evs, skipped, err := ReadEvents(dir); err != nil || len(evs) != 2 || skipped != 1 {
		t.Fatalf("after the next record: %v skipped=%d %+v", err, skipped, evs)
	}
}

// ReadEvents takes the log's lock, so it never reads the rotated generation
// before a rotation and the live file after it. A held lock is an error after
// eventLockWait, never a partial read.
func TestReadEventsWaitsForTheWriterLock(t *testing.T) {
	dir := t.TempDir()
	if err := newAsker(true, nil, dir).Record(answered(FamilySelect, 1, 3), 1); err != nil {
		t.Fatal(err)
	}
	prev := eventLockWait
	eventLockWait = 50 * time.Millisecond
	t.Cleanup(func() { eventLockWait = prev })
	held, err := filelock.Acquire(context.Background(), filepath.Join(dir, EventDir, EventFile)+".lock")
	if err != nil {
		t.Fatal(err)
	}
	if evs, _, err := ReadEvents(dir); err == nil {
		t.Fatalf("read %d events while a writer held the lock", len(evs))
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if evs, _, err := ReadEvents(dir); err != nil || len(evs) != 1 {
		t.Fatalf("after release: %v %+v", err, evs)
	}
}

// A line that decodes but breaks the event's own rules is skipped and counted
// like a torn one: the reader keeps the writer's invariants.
func TestReadSkipsEventsThatBreakTheFormat(t *testing.T) {
	dir := t.TempDir()
	if err := newAsker(true, nil, dir).Record(answered(FamilySelect, 1, 3), 1); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"other","field_kind":"choice","options":3,"proposed":0,"chosen":0,"result":"accepted"}`,
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"text","options":3,"proposed":0,"chosen":0,"result":"accepted"}`,
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"choice","options":3,"proposed":0,"chosen":1,"result":"accepted"}`,
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"choice","options":3,"proposed":-1,"chosen":-1,"result":"corrected"}`,
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"choice","options":3,"proposed":0,"chosen":7,"result":"corrected"}`,
		`{"v":2,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"choice","options":3,"proposed":0,"chosen":0,"result":"accepted"}`,
		`{"v":1,"time":"yesterday","family":"select","field_kind":"choice","options":3,"proposed":0,"chosen":0,"result":"accepted"}`,
		`{"v":1,"time":"2026-12-05T00:00:00Z","family":"select","field_kind":"choice","options":3,"proposed":0,"chosen":0,"result":"maybe"}`,
	}
	f, err := os.OpenFile(filepath.Join(dir, EventDir, EventFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Join(bad, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	evs, skipped, err := ReadEvents(dir)
	if err != nil || len(evs) != 1 || skipped != len(bad) {
		t.Fatalf("got %d events, %d skipped (want 1, %d): %v", len(evs), skipped, len(bad), err)
	}
}

// The event time is taken once the log lock is held, so the log's order is
// its time order: a decision that waited for the lock is not stamped with the
// moment it started waiting.
func TestEventTimeIsTakenUnderTheLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, EventDir), 0o700); err != nil {
		t.Fatal(err)
	}
	var tick atomic.Int64
	tick.Store(1)
	var called atomic.Bool
	prev := now
	now = func() time.Time { called.Store(true); return time.Unix(tick.Load()*3600, 0) }
	t.Cleanup(func() { now = prev })
	held, err := filelock.Acquire(context.Background(), filepath.Join(dir, EventDir, EventFile)+".lock")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- newAsker(true, nil, dir).Record(answered(FamilySelect, 1, 3), 1) }()
	for deadline := time.Now().Add(300 * time.Millisecond); !called.Load() && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	tick.Store(5)
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	evs, _, err := ReadEvents(dir)
	if err != nil || len(evs) != 1 {
		t.Fatalf("%v %+v", err, evs)
	}
	if want := time.Unix(5*3600, 0).UTC().Format(time.RFC3339); evs[0].Time != want {
		t.Fatalf("event time %s, want %s (the time the lock was taken)", evs[0].Time, want)
	}
}

// The newline that repairs a torn tail counts toward the size bound: a torn log
// one record short of the bound rotates instead of growing past what ReadEvents
// will read.
func TestATornTailAtTheSizeBoundStillRotates(t *testing.T) {
	probe := t.TempDir()
	if err := newAsker(true, nil, probe).Record(answered(FamilySelect, 0, 3), 2); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(probe, EventDir, EventFile))
	if err != nil {
		t.Fatal(err)
	}
	n := int(st.Size()) // one record's line, its newline included; the time stamp is fixed width

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, EventDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, EventDir, EventFile), bytes.Repeat([]byte{'x'}, MaxEventBytes-n), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := newAsker(true, nil, dir).Record(answered(FamilySelect, 0, 3), 2); err != nil {
		t.Fatal(err)
	}
	evs, skipped, err := ReadEvents(dir)
	if err != nil {
		t.Fatalf("the log grew past its bound: %v", err)
	}
	if len(evs) != 1 || skipped != 1 {
		t.Fatalf("got %d events, %d skipped; want the record and the torn fragment", len(evs), skipped)
	}
}
