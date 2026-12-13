package eval

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestBuildRelevanceBackendRowsGatedAndSlotIsolated(t *testing.T) {
	labels := map[posting.Key]Entry{
		"gh:a:1": {Source: "decile:10", Labels: map[string]string{WouldApply: "yes"}},
		"gh:a:2": {Source: "decile:5", Labels: map[string]string{WouldApply: "no"}},
		"gh:a:3": {Source: "decile:8", Labels: map[string]string{WouldApply: "yes"}},
	}
	recs := []ledger.Record{
		{
			// Has both role_fit (mismatch_seniority) and domain_fit (strong_fit):
			// only recovered via domain_fit when UseDomainFit is true.
			Key: "gh:a:1",
			Annotations: map[string]string{
				"triage.role_fit":           "mismatch_seniority",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.role_fit.p":         "0.95",
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.85",
			},
		},
		{
			// Partial outage on domain_fit: falls back to role_fit when UseDomainFit is true.
			Key: "gh:a:2",
			Annotations: map[string]string{
				"triage.role_fit":           "partial_fit",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.role_fit.p":         "0.60",
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "unavailable",
				"triage.domain_fit.backend": "d1.3-ultra",
			},
		},
		{
			// Malformed domain_fit value: falls back to role_fit when UseDomainFit is true.
			Key: "gh:a:3",
			Annotations: map[string]string{
				"triage.role_fit":           "strong_fit",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.role_fit.p":         "0.90",
				"triage.domain_fit":         "mismatch_seniority",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.99",
			},
		},
	}

	// UseDomainFit=false: reads only role_fit, preserves empty Slot (omitempty) and bit-for-bit Markdown.
	off := BuildRelevance(labels, recs, nil, nil, Names{})
	if len(off.Backends) != 1 {
		t.Fatalf("UseDomainFit=false backends = %+v, want 1 row", off.Backends)
	}
	offRow := off.Backends[0]
	if offRow.Slot != "" || offRow.Judged != 3 || offRow.Positive != 2 || offRow.MismatchSeniority != 1 || offRow.Scored != 2 || offRow.Wanted != 1 {
		t.Fatalf("UseDomainFit=false unexpected backend row: %+v", offRow)
	}
	if math.Abs(offRow.SumP-1.50) > 1e-9 {
		t.Fatalf("UseDomainFit=false SumP = %v, want 1.50", offRow.SumP)
	}
	rawOff, err := json.Marshal(offRow)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOff), `"slot"`) {
		t.Fatalf("UseDomainFit=false JSON must omit slot field, got %s", rawOff)
	}
	if md := off.Markdown(); !strings.Contains(md, "| d1.3-ultra | 3 | 2 | 2 |") {
		t.Fatalf("UseDomainFit=false markdown changed:\n%s", md)
	}

	// UseDomainFit=true: keeps domain_fit row isolated from legacy role_fit fallback rows.
	on := BuildRelevance(labels, recs, nil, nil, Names{UseDomainFit: true})
	if len(on.Backends) != 2 {
		t.Fatalf("UseDomainFit=true backends = %+v, want 2 isolated rows (domain_fit, role_fit)", on.Backends)
	}
	dfRow, rfRow := on.Backends[0], on.Backends[1]
	if dfRow.Backend != "d1.3-ultra" || dfRow.Slot != jdtriage.SlotDomainFit {
		t.Fatalf("expected first row to be domain_fit, got %+v", dfRow)
	}
	if dfRow.Judged != 1 || dfRow.Positive != 1 || dfRow.Scored != 1 || dfRow.Wanted != 1 || math.Abs(dfRow.SumP-0.85) > 1e-9 {
		t.Fatalf("unexpected domain_fit row: %+v", dfRow)
	}
	if dfRow.Bins[4].N != 1 || dfRow.Bins[3].N != 0 {
		t.Fatalf("domain_fit bins mixed with role_fit: %+v", dfRow.Bins)
	}
	if rfRow.Backend != "d1.3-ultra" || rfRow.Slot != "role_fit" {
		t.Fatalf("expected second row to be role_fit fallback, got %+v", rfRow)
	}
	if rfRow.Judged != 2 || rfRow.Positive != 2 || rfRow.Scored != 2 || rfRow.Wanted != 1 || math.Abs(rfRow.SumP-1.50) > 1e-9 {
		t.Fatalf("unexpected role_fit fallback row: %+v", rfRow)
	}
	if rfRow.Bins[3].N != 1 || rfRow.Bins[4].N != 1 {
		t.Fatalf("role_fit fallback bins unexpected: %+v", rfRow.Bins)
	}
	mdOn := on.Markdown()
	for _, want := range []string{"| d1.3-ultra (domain_fit) | 1 | 1 | 1 |", "| d1.3-ultra (role_fit) | 2 | 2 | 2 |"} {
		if !strings.Contains(mdOn, want) {
			t.Errorf("UseDomainFit=true markdown missing %q:\n%s", want, mdOn)
		}
	}
}

func TestTeacherViewGatedOnUseDomainFit(t *testing.T) {
	ans := string(decide.Answered)
	cases := []struct {
		name    string
		row     TeacherRow
		wantOn  TeacherView
		wantOff TeacherView
	}{
		{
			name: "domain_fit strong_fit recovers TeacherWants only when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "strong_fit"},
			}},
			wantOn:  TeacherWants,
			wantOff: TeacherRejects,
		},
		{
			name: "domain_fit adjacent is TeacherUnread only when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "adjacent"},
			}},
			wantOn:  TeacherUnread,
			wantOff: TeacherRejects,
		},
		{
			name: "domain_fit mismatch_domain is TeacherRejects only when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			wantOn:  TeacherRejects,
			wantOff: TeacherWants,
		},
		{
			name: "unanswered domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "partial_fit"},
				"domain_fit": {Reading: string(decide.Unavailable), Value: "mismatch_domain"},
			}},
			wantOn:  TeacherWants,
			wantOff: TeacherWants,
		},
		{
			name: "malformed domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_seniority"},
			}},
			wantOn:  TeacherWants,
			wantOff: TeacherWants,
		},
		{
			name: "missing domain_fit uses role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			wantOn:  TeacherRejects,
			wantOff: TeacherRejects,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TeacherViewFor(tc.row, true); got != tc.wantOn {
				t.Errorf("TeacherViewFor(true) = %v, want %v", got, tc.wantOn)
			}
			if got := TeacherViewFor(tc.row, false); got != tc.wantOff {
				t.Errorf("TeacherViewFor(false) = %v, want %v", got, tc.wantOff)
			}
			if got := TeacherViewOf(tc.row); got != tc.wantOff {
				t.Errorf("TeacherViewOf = %v, want %v", got, tc.wantOff)
			}
		})
	}
}

type captureDecider struct {
	q decide.Question
}

func (c *captureDecider) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	c.q = q
	slots := make(map[string]decide.SlotReading, len(q.Slots))
	for _, s := range q.Slots {
		slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: s.Options[0]}
	}
	return decide.Answer{Backend: "fake", Slots: slots}, nil
}

func TestPromptHashAndTeacherTaskIsolateDomainFit(t *testing.T) {
	const summary = "ML systems and inference engineering"
	baseHash := PromptHash(summary)
	if got := PromptHashWithExtraSlots(summary); got != baseHash {
		t.Fatalf("PromptHashWithExtraSlots(summary) = %q, want %q", got, baseHash)
	}
	dfHash := PromptHashWithExtraSlots(summary, jdtriage.DomainFitSlot())
	if dfHash == baseHash {
		t.Fatal("PromptHashWithExtraSlots with domain_fit must differ from base PromptHash")
	}

	task := JDTriageTaskWithExtraSlots(summary, jdtriage.DomainFitSlot())
	if task.Prompt != dfHash {
		t.Fatalf("task.Prompt = %q, want %q", task.Prompt, dfHash)
	}
	cd := &captureDecider{}
	p := posting.Posting{Key: "gh:acme:t1", Title: "Staff ML Engineer", Description: "Inference."}
	if _, err := task.Ask(context.Background(), cd, p); err != nil {
		t.Fatalf("task.Ask failed: %v", err)
	}
	if len(cd.q.Slots) != len(jdtriage.Slots)+1 || cd.q.Slots[len(cd.q.Slots)-1].Name != jdtriage.SlotDomainFit {
		t.Fatalf("expected domain_fit appended in teacher task question, got %+v", cd.q.Slots)
	}

	// TeacherStore isolates rows by PromptHash so a base-task row does not satisfy a domain_fit task.
	store, err := OpenTeacherStore(filepath.Join(t.TempDir(), TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	baseTask := JDTriageTask(summary)
	if err := store.Append(TeacherRow{
		V: TeacherSchema, Key: p.Key, TextSHA256: HashText(p.Description), Model: "claude-haiku",
		FixtureSHA: baseTask.Fixture, PromptHash: baseTask.Prompt,
		Slots: map[string]TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: "mismatch_seniority"}},
		At:    time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if !store.Has(p.Key, baseTask.Ident(p, "claude-haiku")) {
		t.Fatal("expected base task ident to match stored row")
	}
	if store.Has(p.Key, task.Ident(p, "claude-haiku")) {
		t.Fatal("domain_fit task ident must not match a stored row from base task")
	}
}
