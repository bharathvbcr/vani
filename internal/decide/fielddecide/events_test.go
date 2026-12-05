package fielddecide

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

func answered(family string, idx, n int) Proposal {
	return Proposal{Family: family, FieldKind: fieldtriage.KindChoice, Reading: decide.Answered, Index: idx, Options: n}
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
	evs, err := ReadEvents(dir)
	if err != nil || len(evs) != 4 {
		t.Fatalf("%v %+v", err, evs)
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
		"not asked":            {Proposal{Family: FamilySelect, FieldKind: "choice", Reading: decide.NotAsked, Index: -1, Options: 3}, 1},
		"abstain, none chosen": {Proposal{Family: FamilySelect, FieldKind: "choice", Reading: decide.Abstained, Index: -1, Options: 3}, -1},
		"chosen past options":  {answered(FamilySelect, 0, 3), 3},
		"chosen below -1":      {answered(FamilySelect, 0, 3), -2},
		"index past options":   {answered(FamilySelect, 5, 3), 0},
		"options past cap":     {answered(FamilySelect, 0, decide.MaxOptions+1), 0},
		"unknown family":       {answered("other", 0, 3), 0},
		"unknown field kind":   {Proposal{Family: FamilySelect, FieldKind: "free text!", Reading: decide.Answered, Index: 0, Options: 3}, 0},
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
