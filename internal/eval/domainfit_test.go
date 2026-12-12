package eval

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestBuildRelevanceBackendRowsPrefersDomainFitWithFallback(t *testing.T) {
	labels := map[posting.Key]Entry{
		"gh:a:1": {Source: "decile:10", Labels: map[string]string{WouldApply: "yes"}},
		"gh:a:2": {Source: "decile:5", Labels: map[string]string{WouldApply: "no"}},
		"gh:a:3": {Source: "decile:8", Labels: map[string]string{WouldApply: "yes"}},
	}
	recs := []ledger.Record{
		{
			// Has both role_fit (mismatch_seniority) and domain_fit (strong_fit):
			// backendRows should recover this calibration row via domain_fit.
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
			// Partial outage on domain_fit: falls back to role_fit.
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
			// Malformed domain_fit value: falls back to role_fit.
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
	rep := BuildRelevance(labels, recs, nil, nil, Names{})
	if len(rep.Backends) != 1 {
		t.Fatalf("backends = %+v, want 1 row", rep.Backends)
	}
	row := rep.Backends[0]
	if row.Judged != 3 || row.Positive != 3 || row.Scored != 3 || row.Wanted != 2 {
		t.Fatalf("unexpected backend row: %+v", row)
	}
}

func TestTeacherViewOfPrefersDomainFitWithFallback(t *testing.T) {
	ans := string(decide.Answered)
	cases := []struct {
		name string
		row  TeacherRow
		want TeacherView
	}{
		{
			name: "domain_fit strong_fit recovers TeacherWants despite role_fit mismatch_seniority",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "strong_fit"},
			}},
			want: TeacherWants,
		},
		{
			name: "domain_fit adjacent is TeacherUnread",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "adjacent"},
			}},
			want: TeacherUnread,
		},
		{
			name: "domain_fit mismatch_domain is TeacherRejects",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			want: TeacherRejects,
		},
		{
			name: "unanswered domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "partial_fit"},
				"domain_fit": {Reading: string(decide.Unavailable), Value: "mismatch_domain"},
			}},
			want: TeacherWants,
		},
		{
			name: "malformed domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_seniority"},
			}},
			want: TeacherWants,
		},
		{
			name: "missing domain_fit uses role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			want: TeacherRejects,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TeacherViewOf(tc.row); got != tc.want {
				t.Errorf("TeacherViewOf = %v, want %v", got, tc.want)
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
