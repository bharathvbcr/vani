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

const (
	secretValue  = "ZQXV-bank-value-7741"
	secretLabel  = "ZQXV-label-text-8852"
	secretOption = "ZQXV-option-text-9963"
	secretID     = "ZQXV-field-id-1174"
	secretKey    = "ZQXV-bank-key-2285"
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
		{Key: secretKey, Labels: []string{secretLabel + " phone"}, Value: []string{secretValue}},
		{Key: secretKey + "2", Labels: []string{secretLabel + " phone"}, Value: []string{secretValue + "-b"}},
		{Key: secretKey + "3", Labels: []string{secretLabel + " phone"}, Value: []string{secretValue}},                      // duplicate value
		{Key: secretKey + "4", Labels: []string{secretLabel + " phone"}, Value: []string{strings.Repeat(secretValue, 100)}}, // oversize
	}
	inField := fieldtriage.Field{ID: secretID, Label: secretLabel + " phone", Kind: fieldtriage.KindText}
	selField := fieldtriage.Field{ID: secretID, Label: secretLabel, Kind: fieldtriage.KindChoice, Options: []string{secretOption + "-a", secretOption + "-b", secretOption + "-c"}}
	dupField := fieldtriage.Field{ID: secretID, Label: secretLabel, Kind: fieldtriage.KindChoice, Options: []string{secretOption, secretOption}}
	bigField := fieldtriage.Field{ID: secretID, Label: secretLabel, Kind: fieldtriage.KindChoice, Options: []string{secretOption, strings.Repeat(secretOption, 100)}}

	replies := map[string]func(decide.Question) (decide.Answer, error){
		"answers":  pick(1),
		"abstains": pick(-1),
		"error": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New(secretValue + secretLabel)
		},
		"non-option": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Answered, Value: secretValue + "-made-up", Detail: secretValue}}}, nil
		},
		"leaky detail": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{Slots: map[string]decide.SlotReading{SlotChoice: {Reading: decide.Failed, Detail: secretOption + " " + secretValue}}}, nil
		},
		"invalid": func(q decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.Join(decide.ErrInvalidQuestion, errors.New(secretOption))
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
	if len(in.Candidates) == 0 || in.Candidates[0].Value != secretValue {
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
