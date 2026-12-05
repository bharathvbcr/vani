package fielddecide

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/decide"
)

// The event log answers "how often does the owner accept what the backend
// proposed?" and nothing else. One line per owner decision, under
// <state dir>/fielddecide/events.jsonl.
//
// An Event holds a version, a time, two closed names and three small integers.
// It has no field that could carry a bank value, a label, an option, a field id
// or a bank key, and Record refuses anything outside the closed sets, so a bug
// upstream cannot write one.
const (
	EventDir     = "fielddecide"
	EventFile    = "events.jsonl"
	EventRotated = "events.jsonl.1"
	// MaxEventBytes bounds the live file; the next line past it rotates.
	MaxEventBytes = 256 << 10

	ResultAccepted  = "accepted"
	ResultCorrected = "corrected"
)

// Event is one decision on one proposal. Proposed and Chosen are indexes into
// the question's options (-1: none, or an answer outside them).
type Event struct {
	V         int    `json:"v"`
	Time      string `json:"time"` // RFC 3339, UTC
	Family    string `json:"family"`
	FieldKind string `json:"field_kind"`
	Options   int    `json:"options"`
	Proposed  int    `json:"proposed"`
	Chosen    int    `json:"chosen"`
	Result    string `json:"result"`
}

var eventLockWait = 2 * time.Second

// now is the event clock, replaceable in tests.
var now = time.Now

// statLog reads the open log's size; tests replace it to make it fail.
var statLog = func(f *os.File) (os.FileInfo, error) { return f.Stat() }

// eventFor is the Event for the owner's final choice on p, or an error when p
// was not a proposal (not asked, failed) or anything is out of range. chosen
// is the index of the option the owner kept, or -1 for an answer outside them.
func eventFor(p Proposal, chosen int) (Event, error) {
	switch {
	case p.Family != FamilySelect && p.Family != FamilyInput:
		return Event{}, errors.New("fielddecide: event: unknown family")
	case p.FieldKind != fieldtriage.KindText && p.FieldKind != fieldtriage.KindLong && p.FieldKind != fieldtriage.KindChoice:
		return Event{}, errors.New("fielddecide: event: unknown field kind")
	case !familyKind(p.Family, p.FieldKind):
		return Event{}, errors.New("fielddecide: event: the family does not ask that field kind")
	case p.Options < 2 || p.Options > MaxOptions:
		return Event{}, fmt.Errorf("fielddecide: event: %d options", p.Options)
	case chosen < -1 || chosen >= p.Options:
		return Event{}, errors.New("fielddecide: event: chosen index out of range")
	}
	res := ResultCorrected
	switch p.Reading {
	case decide.Answered:
		if p.Index < 0 || p.Index >= p.Options {
			return Event{}, errors.New("fielddecide: event: proposed index out of range")
		}
		if chosen == p.Index {
			res = ResultAccepted
		}
	case decide.Abstained:
		if p.Index != -1 {
			return Event{}, errors.New("fielddecide: event: an abstain carries no index")
		}
		if chosen == -1 {
			return Event{}, errors.New("fielddecide: event: an abstain and no choice is not a decision")
		}
	default:
		return Event{}, errors.New("fielddecide: event: the field was not proposed")
	}
	ev := Event{V: 1, Time: stamp(), Family: p.Family, FieldKind: p.FieldKind,
		Options: p.Options, Proposed: p.Index, Chosen: chosen, Result: res}
	if err := validEvent(ev); err != nil {
		return Event{}, err
	}
	return ev, nil
}

// stamp is the event time as the log writes it.
func stamp() string { return now().UTC().Format(time.RFC3339) }

// familyKind reports whether family asks fields of kind: select asks choice
// fields, input asks text and long-text fields (Select, Input).
func familyKind(family, kind string) bool {
	switch family {
	case FamilySelect:
		return kind == fieldtriage.KindChoice
	case FamilyInput:
		return kind == fieldtriage.KindText || kind == fieldtriage.KindLong
	}
	return false
}

// validEvent is the event format both ends keep: eventFor checks every event
// it builds against it and readLog skips (and counts) a line that breaks it.
func validEvent(ev Event) error {
	_, terr := time.Parse(time.RFC3339, ev.Time)
	switch {
	case ev.V != 1:
		return errors.New("fielddecide: event: unknown version")
	case terr != nil:
		return errors.New("fielddecide: event: the time is not RFC 3339")
	case !familyKind(ev.Family, ev.FieldKind):
		return errors.New("fielddecide: event: unknown family or field kind")
	case ev.Options < 2 || ev.Options > MaxOptions:
		return errors.New("fielddecide: event: options out of range")
	case ev.Proposed < -1 || ev.Proposed >= ev.Options || ev.Chosen < -1 || ev.Chosen >= ev.Options:
		return errors.New("fielddecide: event: index out of range")
	case ev.Proposed == -1 && ev.Chosen == -1:
		return errors.New("fielddecide: event: no proposal and no choice")
	}
	accepted := ev.Proposed >= 0 && ev.Chosen == ev.Proposed
	switch {
	case ev.Result == ResultAccepted && accepted, ev.Result == ResultCorrected && !accepted:
		return nil
	}
	return errors.New("fielddecide: event: the result does not match the indexes")
}

// Record logs the owner's decision on p: chosen is the index of the option they
// kept (-1: one outside the options). Off, it records nothing. An error means
// nothing was recorded; callers warn and go on.
func (a *Asker) Record(p Proposal, chosen int) error {
	if !a.on() {
		return nil
	}
	ev, err := eventFor(p, chosen)
	if err != nil {
		return err
	}
	return appendEvent(a.stateDir, ev)
}

// appendEvent appends ev to the bounded log: a line that would pass
// MaxEventBytes first moves the live file to events.jsonl.1 (replacing the older
// one). The time stamp, size check, rotation and write are one step under
// events.jsonl.lock.
func appendEvent(stateDir string, ev Event) error {
	if stateDir == "" {
		return errors.New("fielddecide: no state directory to record the event in")
	}
	dir := filepath.Join(stateDir, EventDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("fielddecide: event log: %w", err)
	}
	live := filepath.Join(dir, EventFile)
	ctx, cancel := context.WithTimeout(context.Background(), eventLockWait)
	defer cancel()
	lock, err := filelock.Acquire(ctx, live+".lock")
	if err != nil {
		return fmt.Errorf("fielddecide: event log lock: %w", err)
	}
	defer func() { _ = lock.Release() }()
	// Stamped here, under the lock, so append order is time order; eventFor's
	// stamp only proved the event valid.
	ev.Time = stamp()
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	f, err := openLog(live)
	if err != nil {
		return err
	}
	// f is closed on every return; a rotation closes it first and sets it to
	// nil, so it is never closed twice.
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	st, err := statLog(f)
	if err != nil {
		return fmt.Errorf("fielddecide: event log: %w", err)
	}
	// A torn tail is repaired with a newline before the line, and that byte
	// counts toward the bound: ReadEvents refuses a file over MaxEventBytes.
	torn, err := atomicfile.TornTail(f)
	if err != nil {
		return fmt.Errorf("fielddecide: event log: %w", err)
	}
	need := int64(len(line))
	if torn {
		need++
	}
	if st.Size() > 0 && st.Size()+need > MaxEventBytes {
		err = f.Close()
		f = nil
		if err == nil {
			err = atomicfile.Rename(live, filepath.Join(dir, EventRotated))
		}
		if err == nil {
			f, err = openLog(live)
		}
		if err != nil {
			return fmt.Errorf("fielddecide: event log: %w", err)
		}
		torn = false // the torn tail moved with the rotated generation
	}
	if torn {
		line = append([]byte{'\n'}, line...)
	}
	if n, err := f.Write(line); err != nil || n != len(line) {
		if err == nil {
			err = errors.New("short write")
		}
		return fmt.Errorf("fielddecide: event log: %w", err)
	}
	return nil
}

func openLog(live string) (*os.File, error) {
	f, created, err := atomicfile.OpenAppend(live, os.O_APPEND)
	if err != nil {
		return nil, fmt.Errorf("fielddecide: event log: %w", err)
	}
	if created {
		if err := atomicfile.SyncNew(live); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("fielddecide: event log: %w", err)
		}
	}
	return f, nil
}

// ReadEvents returns the recorded events, oldest first (the rotated generation,
// then the live file), and how many lines it skipped because they were not
// events (validEvent): a torn last line left by a crash mid-append (appendEvent starts the
// next row on a new line, so the fragment stays a line of its own) or a hand
// edit. A caller shows skipped beside the events: a log that was partly
// unreadable is not a whole one. A missing log is empty; a file over
// MaxEventBytes is an error. It reads under the writer's lock (waiting at most
// eventLockWait), so a rotation cannot land between its two files.
func ReadEvents(stateDir string) ([]Event, int, error) {
	dir := filepath.Join(stateDir, EventDir)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventLockWait)
	defer cancel()
	lock, err := filelock.Acquire(ctx, filepath.Join(dir, EventFile)+".lock")
	if err != nil {
		return nil, 0, fmt.Errorf("fielddecide: event log lock: %w", err)
	}
	defer func() { _ = lock.Release() }()
	var out []Event
	skipped := 0
	for _, name := range []string{EventRotated, EventFile} {
		evs, n, err := readLog(filepath.Join(stateDir, EventDir, name))
		if err != nil {
			return nil, 0, err
		}
		out = append(out, evs...)
		skipped += n
	}
	return out, skipped, nil
}

func readLog(path string) ([]Event, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("fielddecide: event log: %w", err)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, MaxEventBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("fielddecide: event log: %w", err)
	}
	if len(raw) > MaxEventBytes {
		return nil, 0, fmt.Errorf("fielddecide: event log is over %d bytes", MaxEventBytes)
	}
	var out []Event
	skipped := 0
	for _, ln := range bytes.Split(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(ln)) == 0 {
			continue
		}
		var ev Event
		if json.Unmarshal(ln, &ev, json.RejectUnknownMembers(true)) != nil || validEvent(ev) != nil {
			skipped++
			continue
		}
		out = append(out, ev)
	}
	return out, skipped, nil
}
