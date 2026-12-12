package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Each store of the owner's work protects the postings it names, and only
// those; an empty state directory protects nothing and every check ran.
func TestWorkedOnReadsEachStoreOfTheOwnersWork(t *testing.T) {
	state := t.TempDir()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if w := readWorkedOn(state); w.protects("dc:dice:x", noSurvivor) || w.note() != "" {
		t.Fatalf("an empty state protected a posting (note %q)", w.note())
	}
	if _, err := marks.SetMark(marks.Dir(state), "dc:dice:marked", marks.Saved, at); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetNote(marks.Dir(state), "dc:dice:noted", "a note", at); err != nil {
		t.Fatal(err)
	}
	putEntry(t, state, eval.Entry{Key: "dc:dice:labelled", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	rvSave(t, state, "dc:dice:resume", nil)
	st, err := letterstore.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(context.Background(), "dc:dice:letter", "Letter for Acme.", "", nil); err != nil {
		t.Fatal(err)
	}
	w := readWorkedOn(state)
	for _, k := range []posting.Key{"dc:dice:marked", "dc:dice:noted", "dc:dice:labelled", "dc:dice:resume", "dc:dice:letter"} {
		if !w.protects(k, noSurvivor) {
			t.Errorf("%s is not protected", k)
		}
	}
	for _, k := range []posting.Key{"dc:dice:untouched", "gh:acme:1"} {
		if w.protects(k, noSurvivor) {
			t.Errorf("%s is protected", k)
		}
	}
	if n := w.note(); n != "" {
		t.Fatalf("note %q", n)
	}
}

// A line its store does not read but that names a posting key protects that
// posting and is counted, and the store is not failed: an older schema
// version, a store whose own reader refuses it (marks without their lock), a
// manual triage line its reader rejects. Other postings are not protected and
// the note stays empty: nothing of the owner's could be hidden.
func TestWorkedOnToleratesLinesThatNameAPosting(t *testing.T) {
	for _, tc := range []struct {
		name          string
		break_        func(t *testing.T, state string)
		want          []posting.Key
		wantTolerated string
	}{
		{"marks without their lock", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{\"v\":1,\"key\":\"gh:acme:1\",\"mark\":\"saved\"}\n")
		}, []posting.Key{"gh:acme:1"}, "marks: read by key"},
		{"a label line of another schema version", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			appendStoreFile(t, filepath.Join(state, "eval", "labels", "labels.jsonl"), "{\"v\":99,\"key\":\"dc:dice:7\",\"future\":true}\n")
		}, []posting.Key{"gh:acme:1", "dc:dice:7"}, "labels: 1 line(s) read by key"},
		{"a manual triage line its reader rejects", func(t *testing.T, state string) {
			writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"v\":1,\"key\":\"dc:dice:3\",\"op\":\"unknown\"}\n{\"v\":1,\"key\":\"dc:dice:4\",\"op\":\"unknown\"}\n")
		}, []posting.Key{"dc:dice:3", "dc:dice:4"}, "manual triage: read by key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.break_(t, state)
			w := readWorkedOn(state)
			for _, k := range tc.want {
				if !w.protects(k, noSurvivor) {
					t.Errorf("%s is not protected", k)
				}
			}
			if w.protects("dc:dice:untouched", noSurvivor) {
				t.Error("a posting no store names is protected")
			}
			if n := w.note(); n != "" {
				t.Fatalf("note %q: a tolerated line is not a check that could not run", n)
			}
			if got := w.tolerated(); got != tc.wantTolerated {
				t.Fatalf("tolerated %q, want %q", got, tc.wantTolerated)
			}
		})
	}
}

// A line whose posting key cannot be read, or a file over its bound, could
// hide the owner's work on any posting: every posting is protected and the
// note names the store, never quoting it, so it cannot carry a posting key.
// (The cases that need a file mode the owner cannot read are in
// neardupworked_unix_test.go.)
func TestWorkedOnUnreadableStoreProtectsEverything(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, state string)
		want   string
	}{
		{"a label line with no readable key", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			appendStoreFile(t, filepath.Join(state, "eval", "labels", "labels.jsonl"), "{\"key\":\"gh:acme:1\",torn\n")
		}, "demoted: labels: 1 line(s) without a readable posting key"},
		{"a marks line with no key", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{\"key\":\"gh:acme:1\"}\n{}\n")
		}, "demoted: marks: 1 line(s) without a readable posting key"},
		{"a key that is no posting key", func(t *testing.T, state string) {
			writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"key\":\"not a key\",\"op\":\"x\"}\n")
		}, "demoted: manual triage: 1 line(s) without a readable posting key"},
		{"labels over their bound", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			if err := os.Truncate(filepath.Join(state, "eval", "labels", "labels.jsonl"), maxLabelsFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}, "demoted: labels"},
		{"marks over their bound, read by key", func(t *testing.T, state string) {
			p := filepath.Join(marks.Dir(state), "marks.jsonl")
			writeStoreFile(t, p, "")
			if err := os.Truncate(p, marks.MaxFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}, "demoted: marks"},
		{"more lines than the bound", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), strings.Repeat("\n", maxKeyedLines+1))
		}, "demoted: marks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.break_(t, state)
			w := readWorkedOn(state)
			if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
				t.Fatal("an unreadable store let a posting through")
			}
			n := w.note()
			if !strings.Contains(n, "no digested job-board posting demoted") || !strings.Contains(n, tc.want) {
				t.Fatalf("note %q, want it to name %q", n, tc.want)
			}
			if strings.Contains(n, "acme:1") {
				t.Fatalf("note %q quotes a posting key", n)
			}
		})
	}
}

func writeStoreFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendStoreFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// The summary carries the stage's new counters and the unread note, and the
// run report treats an owner's-work check that could not run as needing
// attention.
func TestNearDupSummaryCarriesDigestedBoardCounts(t *testing.T) {
	s := summarizeNearDup(pipeline.NearDupReport{Records: 9, Subjects: 7, Examined: 7, DigestedBoardSubjects: 2,
		DigestedEmployerSubjects: 3, DigestedEmployerDuplicates: 2, DigestedEmployerKept: 1, DigestedEmployerWaiting: 4,
		Duplicates: 5, DigestedBoardDuplicates: 1, DigestedBoardKept: 1, DigestedBoardWaiting: 3, PlaceWidened: 2,
		PlaceFitWidened: 1, CompanyWidened: 2, TextWidened: 1, TitleWidened: 1, AgencyFolds: 6, ExcerptFolds: 7, ExactRoleRescued: 8,
		RelatedCapped: 4, RelatedSkipped: 5, WrongWayRepaired: 9}, nil)
	if s.Subjects != 7 || s.DigestedBoardSubjects != 2 || s.DigestedBoardDuplicates != 1 || s.DigestedBoardKept != 1 || s.DigestedBoardWaiting != 3 || s.PlaceWidened != 2 {
		t.Fatalf("summary %+v", s)
	}
	if s.DigestedEmployerSubjects != 3 || s.DigestedEmployerDuplicates != 2 || s.DigestedEmployerKept != 1 || s.DigestedEmployerWaiting != 4 {
		t.Fatalf("digested employer counts %+v", s)
	}
	if s.PlaceFitWidened != 1 || s.CompanyWidened != 2 || s.TextWidened != 1 || s.TitleWidened != 1 || s.AgencyFolds != 6 || s.ExcerptFolds != 7 || s.ExactRoleRescued != 8 || s.RelatedCapped != 4 || s.RelatedSkipped != 5 || s.WrongWayRepaired != 9 {
		t.Fatalf("widened counts %+v", s)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"place_fit_widened":1`, `"company_widened":2`, `"text_widened":1`, `"title_widened":1`, `"agency_folds":6`, `"excerpt_folds":7`, `"exact_role_rescued":8`, `"related_capped":4`, `"related_skipped":5`, `"wrong_way_repaired":9`,
		`"digested_employer_subjects":3`, `"digested_employer_duplicates":2`, `"digested_employer_kept":1`, `"digested_employer_waiting":4`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing from %s", k, b)
		}
	}
	rec := histRec(1, outcomeOK)
	rec.NearDup = s
	text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true)
	if text.HasFailures {
		t.Fatalf("a clean stage needs attention:\n%s", text.Text)
	}
	rec.NearDup.WorkedOnTolerated = "labels: 2 line(s) read by key"
	if text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true); text.HasFailures {
		t.Fatalf("a tolerated line needs attention:\n%s", text.Text)
	}
	s.WorkedOnUnread = "owner's work unreadable, no digested job-board posting demoted: marks"
	text = (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true)
	if !text.HasFailures || !strings.Contains(text.Text, "owner's work unreadable") {
		t.Fatalf("an unread check passed:\n%s", text.Text)
	}
}

// noSurvivor is a survivor no store names, for the checks that do not depend
// on the survivor.
const noSurvivor posting.Key = "gh:acme:survivor"

// The owner's work on a copy is weighed against the survivor it would fold
// onto. A re-triage reading on the copy alone keeps it (folding would drop the
// reading that ranks the job); one the survivor also carries, in a reading
// or a mark, lets it fold. A mark, a label, a resume or a letter on the copy
// keeps it whatever the survivor has.
func TestWorkedOnWeighsTheCopyAgainstItsSurvivor(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const copyK, surv posting.Key = "dc:dice:copy", "gh:acme:own"
	reading := func(t *testing.T, state string, k posting.Key) { rtSetReading(t, state, string(k), "Engineer") }
	mark := func(t *testing.T, state string, k posting.Key) {
		if _, err := marks.SetMark(marks.Dir(state), k, marks.Applied, at); err != nil {
			t.Fatal(err)
		}
	}
	label := func(t *testing.T, state string, k posting.Key) {
		putEntry(t, state, eval.Entry{Key: k, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	}
	resume := func(t *testing.T, state string, k posting.Key) { rvSave(t, state, string(k), nil) }
	letter := func(t *testing.T, state string, k posting.Key) {
		st, err := letterstore.Open(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Save(context.Background(), string(k), "Letter for Acme.", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	note := func(t *testing.T, state string, k posting.Key) {
		if _, err := marks.SetNote(marks.Dir(state), k, "a note", at); err != nil {
			t.Fatal(err)
		}
	}
	type put func(t *testing.T, state string, k posting.Key)
	for _, tc := range []struct {
		name       string
		onCopy     []put
		onSurvivor []put
		kept       bool
	}{
		{"nothing on either", nil, nil, false},
		{"reading on the copy only", []put{reading}, nil, true},
		{"reading on both", []put{reading}, []put{reading}, false},
		{"reading on the copy, mark on the survivor", []put{reading}, []put{mark}, false},
		{"reading on the copy, label on the survivor", []put{reading}, []put{label}, true},
		// A note is not the owner's decision: only a mark on the survivor
		// carries one over.
		{"reading on the copy, note only on the survivor", []put{reading}, []put{note}, true},
		{"reading on the copy, note and mark on the survivor", []put{reading}, []put{note, mark}, false},
		{"note on the copy, reading and mark on the survivor", []put{note}, []put{reading, mark}, true},
		{"mark on the copy, reading on the survivor", []put{mark}, []put{reading}, true},
		{"label on the copy, reading and mark on the survivor", []put{label}, []put{reading, mark}, true},
		{"resume on the copy, reading and mark on the survivor", []put{resume}, []put{reading, mark}, true},
		{"letter on the copy, reading and mark on the survivor", []put{letter}, []put{reading, mark}, true},
		{"reading and resume on the copy, reading on the survivor", []put{reading, resume}, []put{reading}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			for _, p := range tc.onCopy {
				p(t, state, copyK)
			}
			for _, p := range tc.onSurvivor {
				p(t, state, surv)
			}
			w := readWorkedOn(state)
			if got := w.protects(copyK, surv); got != tc.kept {
				t.Fatalf("protects = %v, want %v", got, tc.kept)
			}
			if n := w.note(); n != "" {
				t.Fatalf("note %q", n)
			}
		})
	}
	// A store that could not be read keeps every copy and is named, whatever
	// the survivor carries.
	t.Run("a store unread", func(t *testing.T) {
		state := t.TempDir()
		reading(t, state, copyK)
		reading(t, state, surv)
		appendStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"key\":\"not a key\"}\n")
		w := readWorkedOn(state)
		if !w.protects(copyK, surv) || !w.protects("dc:dice:other", surv) {
			t.Fatal("an unreadable store let a copy through")
		}
		if n := w.note(); !strings.Contains(n, "no digested job-board posting demoted: manual triage") {
			t.Fatalf("note %q", n)
		}
	})
	// A store read by key protects the copies it names, as before, but its
	// keys release no copy: a line the store's own reader refused is not
	// evidence that the survivor carries the work.
	t.Run("a reading read by key releases nothing", func(t *testing.T) {
		state := t.TempDir()
		writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)),
			"{\"v\":1,\"key\":\""+string(copyK)+"\",\"op\":\"unknown\"}\n{\"v\":1,\"key\":\""+string(surv)+"\",\"op\":\"unknown\"}\n")
		w := readWorkedOn(state)
		if !w.protects(copyK, surv) {
			t.Fatal("a survivor known only by key released the copy")
		}
		if w.tolerated() != "manual triage: read by key" || w.note() != "" {
			t.Fatalf("tolerated %q, note %q", w.tolerated(), w.note())
		}
	})
}

// Exactly the line bound is within it, with or without a trailing newline;
// one more line is over it.
func TestKeysByLineLineBound(t *testing.T) {
	const bound = 3
	line := "{\"key\":\"gh:acme:1\"}\n"
	dir := t.TempDir()
	for _, tc := range []struct {
		name    string
		content string
		wantErr bool
	}{
		{"bound lines", strings.Repeat(line, bound-1) + strings.TrimSuffix(line, "\n"), false},
		{"bound lines, trailing newline", strings.Repeat(line, bound), false},
		{"bound+1 lines", strings.Repeat(line, bound+1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_"))
			writeStoreFile(t, p, tc.content)
			keys, unreadable, err := keysByLine(p, int64(len(tc.content))+1, bound)
			if tc.wantErr {
				if !errors.Is(err, errOverBound) {
					t.Fatalf("err %v, want errOverBound", err)
				}
				return
			}
			if err != nil || unreadable != 0 || len(keys) != bound {
				t.Fatalf("keys %d, unreadable %d, err %v", len(keys), unreadable, err)
			}
		})
	}
}

// A line longer than max keeps no byte past where it went over, even when a
// later chunk of it would fit again; a last line without a newline is read.
// A line over maxKeyedLineBytes is unreadable even when the part kept is
// blank: a key past the cut is not protected, so it must be counted.
func TestKeysByLineOversizedBlankPrefixIsUnreadable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keys.jsonl")
	content := strings.Repeat(" ", maxKeyedLineBytes+10) + `{"key":"gh:acme:1"}` + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, unreadable, err := keysByLine(p, int64(len(content))+1, 10)
	if err != nil || len(keys) != 0 || unreadable != 1 {
		t.Fatalf("keys %d, unreadable %d, err %v: want the line unreadable", len(keys), unreadable, err)
	}
}

func TestReadBoundedLineDropsPastMax(t *testing.T) {
	long := strings.Repeat("a", 16) + strings.Repeat("b", 16) + "cccc" // read in chunks of 16, 16, 4
	r := bufio.NewReaderSize(strings.NewReader(long+"\nlast"), 16)
	line, tooLong, err := readBoundedLine(r, 20)
	if err != nil || !tooLong || len(line) > 20 || !strings.HasPrefix(long, line) {
		t.Fatalf("line %q tooLong %v err %v: want a prefix of at most 20 bytes", line, tooLong, err)
	}
	line, tooLong, err = readBoundedLine(r, 20)
	if line != "last" || tooLong || err != nil {
		t.Fatalf("last line %q tooLong %v err %v", line, tooLong, err)
	}
	if _, _, err := readBoundedLine(r, 20); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last line: %v", err)
	}
}

// readWorkedOn protects digested employer postings with any owner work (mark,
// note, eval label, resume, cover letter, sole manual triage reading) and
// fails closed when any owner-work store is unreadable.
func TestWorkedOnProtectsDigestedEmployerPostings(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := strings.Repeat("engineering ", 60)
	const surv, copyK posting.Key = "gh:acme:9a", "gh:acme:9b"

	for _, tc := range []struct {
		name     string
		setup    func(t *testing.T, state string)
		wantKept bool
	}{
		{"untouched folds", func(t *testing.T, state string) {}, false},
		{"mark keeps", func(t *testing.T, state string) {
			if _, err := marks.SetMark(marks.Dir(state), copyK, marks.Saved, t1); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"note keeps", func(t *testing.T, state string) {
			if _, err := marks.SetNote(marks.Dir(state), copyK, "worth a look", t1); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"eval label keeps", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: copyK, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
		}, true},
		{"resume keeps", func(t *testing.T, state string) {
			rvSave(t, state, string(copyK), nil)
		}, true},
		{"cover letter keeps", func(t *testing.T, state string) {
			st, err := letterstore.Open(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Save(context.Background(), string(copyK), "Letter for Acme.", "", nil); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"sole manual triage reading keeps", func(t *testing.T, state string) {
			rtSetReading(t, state, string(copyK), "Engineer")
		}, true},
		{"shared manual triage reading folds", func(t *testing.T, state string) {
			rtSetReading(t, state, string(copyK), "Engineer")
			rtSetReading(t, state, string(surv), "Engineer")
		}, false},
		{"unreadable store fails closed and keeps", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{}\n")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.setup(t, state)
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []struct {
				k  posting.Key
				at time.Time
			}{{surv, t0}, {copyK, t1}} {
				post := posting.Posting{Key: p.k, ATS: posting.Greenhouse, Company: "Acme", Title: "Software Engineer", Location: "Austin, TX", Description: jd}
				if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: p.at, Key: p.k, Status: posting.Digested, Posting: &post}); err != nil {
					t.Fatal(err)
				}
			}
			w := readWorkedOn(state)
			rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1, pipeline.NearDupOptions{WorkedOn: w.protects})
			if err != nil {
				t.Fatal(err)
			}
			got, ok := led.Get(copyK)
			if !ok {
				t.Fatalf("missing %s", copyK)
			}
			if tc.wantKept {
				if rep.DigestedEmployerKept != 1 || rep.DigestedEmployerDuplicates != 0 || got.Status != posting.Digested {
					t.Fatalf("report %+v, status %s", rep, got.Status)
				}
			} else {
				if rep.DigestedEmployerKept != 0 || rep.DigestedEmployerDuplicates != 1 || got.Status != posting.Duplicate {
					t.Fatalf("report %+v, status %s", rep, got.Status)
				}
			}
		})
	}
}
