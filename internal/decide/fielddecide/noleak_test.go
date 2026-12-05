package fielddecide

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

// Invented canaries, not credentials or personal data: each is the shared
// marker ZQXV, the word canary, what it stands for and a serial number, so a
// hit in any sink names the place it came from.
const (
	canaryValue  = "ZQXV-canary-bank-value-0001"
	canaryLabel  = "ZQXV-canary-label-text-0002"
	canaryOption = "ZQXV-canary-option-text-0003"
	canaryID     = "ZQXV-canary-field-id-0004"
	canaryKey    = "ZQXV-canary-bank-key-0005"
)

// The recognisable strings below are seeded everywhere a caller can put text,
// then every place the package can write or return is searched for them.
func TestNoBankValueLabelOptionOrIdLeavesTheAsker(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevSlog := log.Writer(), slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(prevLog); slog.SetDefault(prevSlog) })

	dir := t.TempDir()
	var out [][]byte // everything returned, marshalled
	var errs []string

	bank := []autofill.Answer{
		{Key: canaryKey, Labels: []string{canaryLabel + " phone"}, Value: []string{canaryValue}},
		{Key: canaryKey + "2", Labels: []string{canaryLabel + " phone"}, Value: []string{canaryValue + "-b"}},
		{Key: canaryKey + "3", Labels: []string{canaryLabel + " phone"}, Value: []string{canaryValue}},                      // duplicate value
		{Key: canaryKey + "4", Labels: []string{canaryLabel + " phone"}, Value: []string{strings.Repeat(canaryValue, 100)}}, // oversize
	}
	inField := fieldtriage.Field{ID: canaryID, Label: canaryLabel + " phone", Kind: fieldtriage.KindText}
	selField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption + "-a", canaryOption + "-b", canaryOption + "-c"}}
	dupField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption, canaryOption}}
	bigField := fieldtriage.Field{ID: canaryID, Label: canaryLabel, Kind: fieldtriage.KindChoice, Options: []string{canaryOption, strings.Repeat(canaryOption, 100)}}

	replies := map[string]func(decide.Question) (decide.Answer, error){
		"answers":  pick(1),
		"abstains": pick(-1),
		"error": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New(canaryValue + canaryLabel)
		},
		"non-option": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Answered, Value: canaryValue + "-made-up", Detail: canaryValue}}}, nil
		},
		"leaky detail": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Failed, Detail: canaryOption + " " + canaryValue}}}, nil
		},
		"invalid": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.Join(decide.ErrInvalidQuestion, errors.New(canaryOption))
		},
	}
	for _, r := range replies {
		a := newAsker(true, &fake{reply: r}, dir)
		props := []Proposal{
			a.Select(context.Background(), selField),
			a.Select(context.Background(), dupField),
			a.Select(context.Background(), bigField),
		}
		in := a.Input(context.Background(), inField, bank)
		props = append(props, in.Proposal)
		// The whole result, not only its proposal: a candidate that became
		// marshallable would carry the bank value into any sink that writes it.
		whole, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, whole)
		for _, p := range props {
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
			if err := a.Record(p, 0); err != nil {
				errs = append(errs, err.Error())
			}
			if err := a.Record(p, 1); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	// The bank value is usable by the caller through the candidate, which is
	// not part of what is marshalled or logged.
	in := newAsker(true, &fake{reply: pick(0)}, dir).Input(context.Background(), inField, bank)
	if len(in.Candidates) == 0 || in.Candidates[0].Value != canaryValue {
		t.Fatalf("seed bank value is not a candidate: %+v", in.Candidates)
	}
	whole, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, whole)

	seeds := []string{"ZQXV"}
	var hay [][]byte
	hay = append(hay, out...)
	hay = append(hay, []byte(strings.Join(errs, "\n")), logs.Bytes())
	evs, skipped, err := ReadEvents(dir)
	if err != nil || skipped != 0 {
		t.Fatal(err, skipped)
	}
	if len(evs) == 0 {
		t.Fatal("no events were recorded: the test is not exercising the log")
	}
	b, _ := json.Marshal(evs)
	hay = append(hay, b)
	files := 0
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		raw, err := os.ReadFile(p)
		hay = append(hay, raw, []byte(p))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no files were written: the test is not exercising the log")
	}
	for i, h := range hay {
		for _, s := range seeds {
			if bytes.Contains(h, []byte(s)) {
				t.Errorf("seeded text %q found in sink %d: %.200s", s, i, h)
			}
		}
	}
}
