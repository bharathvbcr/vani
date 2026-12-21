package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func reanchorTestJD(tail string) string {
	return strings.Join([]string{
		"We are building distributed inference infrastructure and high-throughput serving pipelines for production models.",
		"You will design low-latency services in Go and Python, collaborate across research and platform engineering, and own reliability.",
		"The team values clear observability, deterministic testing, incremental rollouts, and thoughtful documentation across services.",
		"You will partner with product engineers to profile bottlenecks, improve throughput, and maintain clean deployment workflows.",
		tail,
	}, " ")
}

func TestProtectReconcilerReanchorsManualReadings(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	newReading := func(k posting.Key, p posting.Posting) manualtriage.Reading {
		return manualtriage.Reading{
			Key:        k,
			Model:      rtSonnet,
			At:         t0.Add(2 * time.Minute),
			Slots:      map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:       manualtriage.TextSHA256(p),
			Prompt:     manualtriage.PromptSHA256("p"),
			TextSHA256: strings.Repeat("1", 64),
			FixtureSHA: strings.Repeat("2", 64),
			PromptHash: strings.Repeat("3", 64),
		}
	}

	cases := []struct {
		name               string
		initial            posting.Posting
		updated            posting.Posting
		wantCurrent        bool
		wantProvenanceKept bool
	}{
		{
			name: "keepAcrossEdit",
			initial: posting.Posting{
				Key: "gh:acme:10", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: reanchorTestJD("Benefits include health coverage and commuter stipends."),
			},
			updated: posting.Posting{
				Key: "gh:acme:10", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: reanchorTestJD("Benefits include health coverage and generous commuter stipends."),
			},
			wantCurrent:        true,
			wantProvenanceKept: false,
		},
		{
			name: "rendered",
			initial: posting.Posting{
				Key: "gh:acme:11", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: "Pay range: USD 180000 – 210000 per year\n\n" + reanchorTestJD("Platform team."),
			},
			updated: posting.Posting{
				Key: "gh:acme:11", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: "Pay range: USD 195000 – 225000 per year\n\n" + reanchorTestJD("Platform team."),
			},
			wantCurrent:        true,
			wantProvenanceKept: false,
		},
		{
			name: "refreshFields",
			initial: posting.Posting{
				Key: "gh:acme:12", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "San Francisco, CA",
				Description: reanchorTestJD("Platform team."),
			},
			updated: posting.Posting{
				Key: "gh:acme:12", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "San Francisco, CA; New York, NY",
				Description: reanchorTestJD("Platform team."),
			},
			wantCurrent:        true,
			wantProvenanceKept: true,
		},
		{
			name: "substantive_changed_marks_text_changed",
			initial: posting.Posting{
				Key: "gh:acme:13", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: reanchorTestJD("This is a remote role and we sponsor visa transfers."),
			},
			updated: posting.Posting{
				Key: "gh:acme:13", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				Description: reanchorTestJD("This is an onsite role and we do not sponsor visa transfers."),
			},
			wantCurrent:        false,
			wantProvenanceKept: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = led.Close() })

			if _, err := pipeline.Reconcile(ctx, led, board, []posting.Posting{tc.initial}, t0); err != nil {
				t.Fatal(err)
			}
			if err := led.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: tc.initial.Key, Status: posting.Digested,
				Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "partial_fit"},
			}); err != nil {
				t.Fatal(err)
			}
			orig := newReading(tc.initial.Key, tc.initial)
			if err := manualtriage.Set(manualtriage.Dir(state), orig); err != nil {
				t.Fatal(err)
			}

			rec := pipeline.NewReconciler(led)
			workedNote := protectReconciler(rec, led, state, nil, func(posting.Key) bool { return false })
			if _, err := rec.Reconcile(ctx, board, []posting.Posting{tc.updated}, t0.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if note := workedNote(); note != "" {
				t.Fatalf("workedNote() = %q, want empty", note)
			}

			gotRec, ok := led.Get(tc.initial.Key)
			if !ok {
				t.Fatalf("missing ledger record %s", tc.initial.Key)
			}
			set, valFn, warn := manualReadings(state)
			if warn != "" || set == nil || valFn == nil {
				t.Fatalf("manualReadings = (set=%v, valFn=%v, warn=%q), want non-nil and no warn", set != nil, valFn != nil, warn)
			}
			rd := rtStored(t, state)[tc.initial.Key]
			st := rd.StateWith(gotRec.Posting, gotRec.BodyEvicted, nil)
			val, hasVal := valFn(gotRec, "role_fit")
			if tc.wantCurrent {
				if st != manualtriage.Current {
					t.Fatalf("StateWith = %q, want %q", st, manualtriage.Current)
				}
				if !hasVal || val != "strong_fit" {
					t.Fatalf("manualReadingSet.value = (%q, %v), want (strong_fit, true)", val, hasVal)
				}
				if rd.Model != orig.Model || !rd.At.Equal(orig.At) || rd.Prompt != orig.Prompt {
					t.Fatalf("reading metadata changed: got=%+v orig=%+v", rd, orig)
				}
			} else {
				if st != manualtriage.TextChanged {
					t.Fatalf("StateWith = %q, want %q", st, manualtriage.TextChanged)
				}
				if hasVal {
					t.Fatalf("manualReadingSet.value = (%q, true), want false on TextChanged", val)
				}
			}
			hasProv := rd.TextSHA256 != "" || rd.FixtureSHA != "" || rd.PromptHash != ""
			if hasProv != tc.wantProvenanceKept {
				t.Fatalf("provenance present=%v, want %v (%+v)", hasProv, tc.wantProvenanceKept, rd)
			}
		})
	}
}

func TestProtectReconcilerReanchorSameRunNearDupProtectionAndCarryOver(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)

	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })

	const sharedURL = "https://boards.greenhouse.io/acme/jobs/9012345"
	jbKey := posting.Key("dc:dice:901")
	empKey := posting.Key("gh:acme:9012345")

	jb1 := posting.Posting{
		Key: jbKey, ATS: posting.Dice, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote",
		URL: sharedURL, Description: reanchorTestJD("Benefits include health coverage and commuter stipends."),
	}
	jb2 := jb1
	jb2.Description = reanchorTestJD("Benefits include health coverage and generous commuter stipends.")

	emp := posting.Posting{
		Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote",
		URL: sharedURL, Description: jb2.Description,
	}

	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	ghBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	if _, err := pipeline.Reconcile(ctx, led, diceBoard, []posting.Posting{jb1}, t0); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested,
		Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "partial_fit"},
	}); err != nil {
		t.Fatal(err)
	}
	rd := manualtriage.Reading{
		Key: jbKey, Model: rtSonnet, At: t0.Add(2 * time.Minute),
		Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
		Text:   manualtriage.TextSHA256(jb1),
		Prompt: manualtriage.PromptSHA256("p"),
	}
	if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
		t.Fatal(err)
	}

	// Single run: Dice board keeps the minor edit and re-anchors; then Greenhouse board arrives.
	rec := pipeline.NewReconciler(led)
	workedNote := protectReconciler(rec, led, state, nil, func(posting.Key) bool { return false })

	sumDice, err := rec.Reconcile(ctx, diceBoard, []posting.Posting{jb2}, t1)
	if err != nil {
		t.Fatal(err)
	}
	if sumDice.Kept != 1 {
		t.Fatalf("sumDice = %+v, want Kept=1", sumDice)
	}
	sumGH, err := rec.Reconcile(ctx, ghBoard, []posting.Posting{emp}, t1)
	if err != nil {
		t.Fatal(err)
	}
	if note := workedNote(); note != "" {
		t.Fatalf("workedNote() = %q, want empty", note)
	}
	if sumGH.New != 1 || sumGH.Duplicate != 0 {
		t.Fatalf("sumGH = %+v, want New=1 Duplicate=0 (worked-on copy protected for handoff)", sumGH)
	}
	if got, ok := led.Get(jbKey); !ok || got.Status != posting.Digested {
		t.Fatalf("jbKey = %v (%v), want Digested", got.Status, ok)
	}
	if got, ok := led.Get(empKey); !ok || got.Status != posting.Live {
		t.Fatalf("empKey = %v (%v), want Live", got.Status, ok)
	}

	// Employer reaches Digested, then annotateNearDups carries over the re-anchored reading.
	if err := led.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: empKey, Status: posting.Digested}); err != nil {
		t.Fatal(err)
	}
	w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
	rep, err := w.annotateNearDups(ctx, nil, t2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 1 {
		t.Fatalf("report = %+v, want DigestedBoardCarriedOver=1 DigestedBoardDuplicates=1", rep)
	}
	empRd, has := rtStored(t, state)[empKey]
	if !has || empRd.Text != manualtriage.TextSHA256(emp) {
		t.Fatalf("empKey reading = (%+v, %v), want Current reading matching emp", empRd, has)
	}
}

func TestWorkedOnReanchorConcurrentClearAndStoreFailure(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	t.Run("concurrent_clear_writes_nothing_and_no_warning", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		k := posting.Key("gh:acme:20")
		p1 := posting.Posting{
			Key: k, ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorTestJD("Concurrent clear test."),
		}
		p2 := p1
		p2.Location = "San Francisco, CA; Remote"

		if _, err := pipeline.Reconcile(ctx, led, board, []posting.Posting{p1}, t0); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: k, Status: posting.Digested,
			Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "partial_fit"},
		}); err != nil {
			t.Fatal(err)
		}
		rd := manualtriage.Reading{
			Key: k, Model: rtSonnet, At: t0.Add(2 * time.Minute),
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(p1),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		rec := pipeline.NewReconciler(led)
		workedNote := protectReconciler(rec, led, state, nil, func(posting.Key) bool { return false })

		// Owner clears reading before reconcile finishes and re-anchor runs.
		if _, err := manualtriage.Clear(manualtriage.Dir(state), k, t0.Add(3*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if note := workedNote(); note != "" {
			t.Fatalf("workedNote() = %q, want empty", note)
		}
		if _, has := rtStored(t, state)[k]; has {
			t.Fatalf("cleared reading was resurrected")
		}
	})

	t.Run("store_failure_warns_and_fails_closed", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		jbKey := posting.Key("dc:dice:21")
		empKey := posting.Key("gh:acme:21")
		jb1 := posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorTestJD("Store failure test."),
		}
		jb2 := jb1
		jb2.Location = "San Francisco, CA; Remote"

		diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
		if _, err := pipeline.Reconcile(ctx, led, diceBoard, []posting.Posting{jb1}, t0); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested,
			Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "partial_fit"},
		}); err != nil {
			t.Fatal(err)
		}
		rd := manualtriage.Reading{
			Key: jbKey, Model: rtSonnet, At: t0.Add(2 * time.Minute),
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(jb1),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		worked := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
		worked.reanchorReading = func(string, posting.Key, string, string, bool) (manualtriage.Reading, bool, error) {
			return manualtriage.Reading{}, false, errors.Join(manualtriage.ErrBusy, errors.New("lock held"))
		}
		rec := pipeline.NewReconciler(led)
		rec.WorkedOn(worked.protects)
		rec.CanCarryOver(worked.canCarryOver)
		rec.CarryOver(worked.carryOver)
		rec.Reanchor(worked.reanchor)

		sum, err := rec.Reconcile(ctx, diceBoard, []posting.Posting{jb2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatalf("Reconcile aborted on reanchor store error: %v", err)
		}
		if sum.Refreshed != 1 {
			t.Fatalf("sum = %+v, want Refreshed=1", sum)
		}
		if note := worked.note(); !strings.Contains(note, "manual triage re-anchor failed") {
			t.Fatalf("worked.note() = %q, want re-anchor failure warning", note)
		}
		// Copy remains protected fail-closed.
		if !worked.protects(jbKey, empKey) {
			t.Fatalf("jbKey lost protection after reanchor store failure")
		}
		// And jbKey is no longer trusted in survTriage to release another copy.
		if worked.survTriage[jbKey] {
			t.Fatalf("jbKey remained in survTriage despite reanchor failure")
		}
	})
}
