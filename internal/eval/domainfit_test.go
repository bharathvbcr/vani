package eval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestBuildRelevanceGatesDomainFitAndSplitsRows(t *testing.T) {
	labels := map[posting.Key]Entry{
		"gh:a:1": {Source: "decile:10", Labels: map[string]string{WouldApply: "yes"}},
		"gh:a:2": {Source: "decile:5", Labels: map[string]string{WouldApply: "no"}},
		"gh:a:3": {Source: "decile:8", Labels: map[string]string{WouldApply: "yes"}},
	}
	recsWithDF := []ledger.Record{
		{
			// Has both role_fit (mismatch_seniority) and domain_fit (strong_fit).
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
	recsNoDF := make([]ledger.Record, len(recsWithDF))
	for i, r := range recsWithDF {
		cp := r
		cp.Annotations = map[string]string{}
		for k, v := range r.Annotations {
			if !strings.HasPrefix(k, "triage.domain_fit") {
				cp.Annotations[k] = v
			}
		}
		recsNoDF[i] = cp
	}

	// Shadow collection (UseDomainFit=false): domain_fit annotations are ignored completely
	// and output is bit-for-bit identical to records without domain_fit.
	repOff := BuildRelevance(labels, recsWithDF, nil, nil, Names{UseDomainFit: false})
	repBase := BuildRelevance(labels, recsNoDF, nil, nil, Names{UseDomainFit: false})
	if !reflect.DeepEqual(repOff, repBase) {
		t.Fatalf("UseDomainFit=false differed from no-domain_fit baseline:\noff =%+v\nbase=%+v", repOff, repBase)
	}
	if repOff.Markdown() != repBase.Markdown() {
		t.Fatalf("UseDomainFit=false Markdown differed from baseline")
	}
	if len(repOff.Backends) != 1 || repOff.Backends[0].Slot != "role_fit" || repOff.Backends[0].Positive != 2 || repOff.Backends[0].MismatchSeniority != 1 {
		t.Fatalf("UseDomainFit=false backends = %+v", repOff.Backends)
	}

	// Promoted (UseDomainFit=true): domain_fit and fallback role_fit emit separate rows
	// so their Brier scores and bins never mix.
	repOn := BuildRelevance(labels, recsWithDF, nil, nil, Names{UseDomainFit: true})
	if len(repOn.Backends) != 2 {
		t.Fatalf("UseDomainFit=true backends = %+v, want 2 separate slot rows", repOn.Backends)
	}
	dfRow, rfRow := repOn.Backends[0], repOn.Backends[1]
	if dfRow.Backend != "d1.3-ultra" || dfRow.Slot != jdtriage.SlotDomainFit || dfRow.Judged != 1 || dfRow.Positive != 1 || dfRow.Scored != 1 || dfRow.Wanted != 1 {
		t.Fatalf("unexpected domain_fit row: %+v", dfRow)
	}
	if !near(dfRow.SumP, 0.85) || !near(dfRow.SumSq, 0.15*0.15) {
		t.Errorf("domain_fit row calibration math wrong: %+v", dfRow)
	}
	if rfRow.Backend != "d1.3-ultra" || rfRow.Slot != "role_fit" || rfRow.Judged != 2 || rfRow.Positive != 2 || rfRow.Scored != 2 || rfRow.Wanted != 1 {
		t.Fatalf("unexpected fallback role_fit row: %+v", rfRow)
	}
	if !near(rfRow.SumP, 1.50) || !near(rfRow.SumSq, 0.60*0.60+0.10*0.10) {
		t.Errorf("fallback role_fit row calibration math wrong: %+v", rfRow)
	}
	md := repOn.Markdown()
	if !strings.Contains(md, "d1.3-ultra (domain_fit)") || !strings.Contains(md, "d1.3-ultra (role_fit)") {
		t.Errorf("Markdown should distinguish domain_fit and role_fit rows:\n%s", md)
	}
}

func TestTeacherViewForAndSummarizeTeacherViewsFor(t *testing.T) {
	ans := string(decide.Answered)
	cases := []struct {
		name    string
		row     TeacherRow
		wantOff TeacherView
		wantOn  TeacherView
	}{
		{
			name: "domain_fit strong_fit recovers TeacherWants only when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "strong_fit"},
			}},
			wantOff: TeacherRejects,
			wantOn:  TeacherWants,
		},
		{
			name: "domain_fit adjacent is TeacherUnread when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
				"domain_fit": {Reading: ans, Value: "adjacent"},
			}},
			wantOff: TeacherRejects,
			wantOn:  TeacherUnread,
		},
		{
			name: "domain_fit mismatch_domain is TeacherRejects when UseDomainFit=true",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			wantOff: TeacherWants,
			wantOn:  TeacherRejects,
		},
		{
			name: "unanswered domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "partial_fit"},
				"domain_fit": {Reading: string(decide.Unavailable), Value: "mismatch_domain"},
			}},
			wantOff: TeacherWants,
			wantOn:  TeacherWants,
		},
		{
			name: "malformed domain_fit falls back to role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: ans, Value: "strong_fit"},
				"domain_fit": {Reading: ans, Value: "mismatch_seniority"},
			}},
			wantOff: TeacherWants,
			wantOn:  TeacherWants,
		},
		{
			name: "missing domain_fit uses role_fit",
			row: TeacherRow{Slots: map[string]TeacherSlot{
				"role_fit": {Reading: ans, Value: "mismatch_domain"},
			}},
			wantOff: TeacherRejects,
			wantOn:  TeacherRejects,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TeacherViewOf(tc.row); got != tc.wantOff {
				t.Errorf("TeacherViewOf = %v, want %v", got, tc.wantOff)
			}
			if got := TeacherViewFor(tc.row, false); got != tc.wantOff {
				t.Errorf("TeacherViewFor(false) = %v, want %v", got, tc.wantOff)
			}
			if got := TeacherViewFor(tc.row, true); got != tc.wantOn {
				t.Errorf("TeacherViewFor(true) = %v, want %v", got, tc.wantOn)
			}
		})
	}

	// SummarizeTeacherViewsFor: when UseDomainFit=true, domain_fit == "mismatch_domain"
	// must always count as MismatchDomain, even when role_fit on the same row is a spared
	// mismatch_seniority or strong_fit.
	rows := []TeacherRow{
		{Slots: map[string]TeacherSlot{
			"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
			"seniority":  {Reading: ans, Value: "senior"},
			"domain_fit": {Reading: ans, Value: "mismatch_domain"},
		}},
		{Slots: map[string]TeacherSlot{
			"role_fit":   {Reading: ans, Value: "strong_fit"},
			"seniority":  {Reading: ans, Value: "mid"},
			"domain_fit": {Reading: ans, Value: "mismatch_domain"},
		}},
		{Slots: map[string]TeacherSlot{
			"role_fit":   {Reading: ans, Value: "mismatch_seniority"},
			"seniority":  {Reading: ans, Value: "senior"},
			"domain_fit": {Reading: ans, Value: "strong_fit"},
		}},
		{Slots: map[string]TeacherSlot{
			// Legacy row without domain_fit falls back to role_fit (spared seniority).
			"role_fit":  {Reading: ans, Value: "mismatch_seniority"},
			"seniority": {Reading: ans, Value: "senior"},
		}},
	}
	spared := []string{"senior"}

	// With UseDomainFit=false, domain_fit is ignored completely.
	gotOff := SummarizeTeacherViews(rows, spared)
	wantOff := TeacherViewSummary{Wants: 1, SparedSeniority: 3}
	if gotOff != wantOff {
		t.Fatalf("SummarizeTeacherViews(off) = %+v, want %+v", gotOff, wantOff)
	}
	if gotOffFor := SummarizeTeacherViewsFor(rows, spared, false); gotOffFor != wantOff {
		t.Fatalf("SummarizeTeacherViewsFor(false) = %+v, want %+v", gotOffFor, wantOff)
	}

	// With UseDomainFit=true: 2 domain_fit mismatch_domain -> MismatchDomain,
	// 1 domain_fit strong_fit -> Wants, 1 fallback role_fit spared -> SparedSeniority.
	gotOn := SummarizeTeacherViewsFor(rows, spared, true)
	wantOn := TeacherViewSummary{Wants: 1, SparedSeniority: 1, MismatchDomain: 2}
	if gotOn != wantOn {
		t.Fatalf("SummarizeTeacherViewsFor(true) = %+v, want %+v", gotOn, wantOn)
	}
}

func TestStoreLabelAndReportAcceptDomainFit(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	// Store accepts valid domain_fit values and rejects invalid ones.
	if err := s.Put(Entry{
		Key:    "gh:a:1",
		Labels: map[string]string{jdtriage.SlotDomainFit: "strong_fit"},
	}); err != nil {
		t.Fatalf("Store.Put valid domain_fit failed: %v", err)
	}
	if err := s.Put(Entry{
		Key:    "gh:a:bad",
		Labels: map[string]string{jdtriage.SlotDomainFit: "mismatch_seniority"},
	}); err == nil {
		t.Fatal("Store.Put must reject mismatch_seniority for domain_fit")
	}

	// BuildReport scores domain_fit labels against triage.domain_fit annotations.
	recs := []ledger.Record{
		{
			Key: "gh:a:1",
			Posting: posting.Posting{
				Key: "gh:a:1", Title: "Staff ML Engineer", Company: "Acme", Location: "Remote",
				Description: "Build inference runtimes.",
			},
			Annotations: map[string]string{
				"triage.role_fit":           "mismatch_seniority",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.92",
			},
		},
	}
	rep := BuildReport(recs, s, Names{OpenRouter: "d1.3-ultra"})
	found := false
	for _, c := range rep.Cells {
		if c.Slot == jdtriage.SlotDomainFit && c.Backend == "d1.3-ultra" {
			found = true
			if c.Labeled != 1 || c.Answered != 1 || c.Correct != 1 {
				t.Errorf("domain_fit cell = %+v, want 1/1/1", c)
			}
		}
	}
	if !found {
		t.Fatalf("BuildReport missing domain_fit cell: %+v", rep.Cells)
	}

	// eval.Label displays domain_fit and prompts for it when the record carries
	// a domain_fit annotation (even if UseDomainFit is false).
	s2, err := NewStore(filepath.Join(dir, "labels2"), filepath.Join(dir, "text2"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	// 4 fixture slots + 1 domain_fit slot = 5 answers.
	written, err := Label(strings.NewReader("1\n1\n1\n1\n1\n"), &out, recs, s2, Names{})
	if err != nil || written != 1 {
		t.Fatalf("Label with domain_fit annotation = (%d, %v), out:\n%s", written, err, out.String())
	}
	if !strings.Contains(out.String(), "domain_fit: strong_fit") || !strings.Contains(out.String(), "Slot domain_fit:") {
		t.Errorf("Label output missing domain_fit display/prompt:\n%s", out.String())
	}
	gotLabels, _, err := s2.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if gotLabels["gh:a:1"].Labels[jdtriage.SlotDomainFit] != "strong_fit" {
		t.Errorf("saved domain_fit label = %q, want strong_fit", gotLabels["gh:a:1"].Labels[jdtriage.SlotDomainFit])
	}

	// Without domain_fit annotation and UseDomainFit=false, Label prompts only the 4 fixture slots.
	noDFRec := []ledger.Record{{
		Key:     "gh:a:2",
		Posting: posting.Posting{Key: "gh:a:2", Title: "SWE", Description: "Code."},
		Annotations: map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered",
		},
	}}
	out.Reset()
	written, err = Label(strings.NewReader("1\n1\n1\n1\n"), &out, noDFRec, s2, Names{UseDomainFit: false})
	if err != nil || written != 1 {
		t.Fatalf("Label without domain_fit = (%d, %v)", written, err)
	}
	if strings.Contains(out.String(), "Slot domain_fit:") {
		t.Errorf("Label should not prompt domain_fit when unannotated and UseDomainFit=false")
	}

	// With UseDomainFit=true, Label prompts domain_fit even without a domain_fit annotation.
	out.Reset()
	written, err = Label(strings.NewReader("1\n1\n1\n1\n2\n"), &out, noDFRec, s2, Names{UseDomainFit: true})
	if err != nil || written != 1 {
		t.Fatalf("Label with UseDomainFit=true = (%d, %v)", written, err)
	}
	if !strings.Contains(out.String(), "Slot domain_fit:") {
		t.Errorf("Label should prompt domain_fit when UseDomainFit=true")
	}
}

func TestBuildReaderAgreementGatesDomainFit(t *testing.T) {
	labels := map[posting.Key]Entry{
		"gh:a:1": judged("yes", "decile:9"),
		"gh:a:2": judged("no", "decile:2"),
	}
	recsWithDF := []ledger.Record{
		{
			Key: "gh:a:1",
			Annotations: map[string]string{
				"triage.role_fit":           "mismatch_seniority",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.seniority":          "senior",
				"triage.seniority.reading":  "answered",
				"triage.seniority.backend":  "d1.3-ultra",
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
			},
		},
		{
			Key: "gh:a:2",
			Annotations: map[string]string{
				"triage.role_fit":           "strong_fit",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.seniority":          "mid",
				"triage.seniority.reading":  "answered",
				"triage.seniority.backend":  "d1.3-ultra",
				"triage.domain_fit":         "mismatch_domain",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
			},
		},
	}
	recsNoDF := make([]ledger.Record, len(recsWithDF))
	for i, r := range recsWithDF {
		cp := r
		cp.Annotations = map[string]string{}
		for k, v := range r.Annotations {
			if !strings.HasPrefix(k, "triage.domain_fit") {
				cp.Annotations[k] = v
			}
		}
		recsNoDF[i] = cp
	}

	ts, err := OpenTeacherStore(filepath.Join(t.TempDir(), TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	for _, row := range []TeacherRow{
		{
			V: TeacherSchema, Key: "gh:a:1", TextSHA256: "t", Model: "sonnet", FixtureSHA: "f", PromptHash: "p1", At: t0,
			Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: "answered", Value: "mismatch_seniority"},
				"seniority":  {Reading: "answered", Value: "senior"},
				"domain_fit": {Reading: "answered", Value: "strong_fit"},
			},
		},
		{
			V: TeacherSchema, Key: "gh:a:2", TextSHA256: "t", Model: "sonnet", FixtureSHA: "f", PromptHash: "p1", At: t0,
			Slots: map[string]TeacherSlot{
				"role_fit":   {Reading: "answered", Value: "strong_fit"},
				"seniority":  {Reading: "answered", Value: "mid"},
				"domain_fit": {Reading: "answered", Value: "mismatch_domain"},
			},
		},
		{
			// Legacy teacher with no domain_fit readings at all.
			V: TeacherSchema, Key: "gh:a:1", TextSHA256: "t", Model: "legacy-haiku", FixtureSHA: "f", PromptHash: "p0", At: t0,
			Slots: map[string]TeacherSlot{
				"role_fit": {Reading: "answered", Value: "strong_fit"},
			},
		},
	} {
		if err := ts.Append(row); err != nil {
			t.Fatal(err)
		}
	}

	// With UseDomainFit=false, domain_fit annotations are ignored completely.
	offWithDF := BuildReaderAgreement(labels, recsWithDF, nil, TeacherProxyMissing, Names{UseDomainFit: false})
	offNoDF := BuildReaderAgreement(labels, recsNoDF, nil, TeacherProxyMissing, Names{UseDomainFit: false})
	if !reflect.DeepEqual(offWithDF, offNoDF) {
		t.Fatalf("UseDomainFit=false reader agreement differed from no-domain_fit baseline:\nwith=%+v\nno  =%+v", offWithDF, offNoDF)
	}
	if offWithDF.Readers[0].Sensitivity != (Count{Wanted: 0, N: 1}) || offWithDF.Readers[0].Specificity != (Count{Wanted: 0, N: 1}) {
		t.Fatalf("UseDomainFit=false should evaluate role_fit: %+v", offWithDF.Readers[0])
	}
	for _, s := range offWithDF.Readers[0].Slots {
		if s.Slot == jdtriage.SlotDomainFit {
			t.Fatalf("UseDomainFit=false must not include domain_fit slot table")
		}
	}

	// With UseDomainFit=true, sensitivity/specificity/mismatch breakdown evaluate domain_fit
	// and domain_fit slot tables are included for readers with domain_fit readings.
	on := BuildReaderAgreement(labels, recsWithDF, ts, TeacherProxyAvailable, Names{UseDomainFit: true})
	byName := map[string]ReaderRow{}
	for _, r := range on.Readers {
		byName[r.Kind+"/"+r.Reader] = r
	}
	for _, key := range []string{ReaderEngine + "/d1.3-ultra", ReaderTeacher + "/sonnet"} {
		r, ok := byName[key]
		if !ok {
			t.Fatalf("missing reader %s in %+v", key, on.Readers)
		}
		if r.Sensitivity != (Count{Wanted: 1, N: 1}) || r.Specificity != (Count{Wanted: 1, N: 1}) {
			t.Errorf("%s sensitivity/specificity on domain_fit = %+v / %+v, want 1/1 and 1/1", key, r.Sensitivity, r.Specificity)
		}
		if r.MismatchDomain == nil || r.MismatchDomain.No != 1 {
			t.Errorf("%s MismatchDomain = %+v, want No=1", key, r.MismatchDomain)
		}
		if len(r.SeniorityOfMismatch) != 0 {
			t.Errorf("%s SeniorityOfMismatch = %+v, want empty under domain_fit", key, r.SeniorityOfMismatch)
		}
		if got := cell(r, jdtriage.SlotDomainFit, "strong_fit"); got != (ReaderCell{Value: "strong_fit", Yes: 1}) {
			t.Errorf("%s domain_fit strong_fit cell = %+v", key, got)
		}
	}
	// Legacy teacher with no domain_fit readings omits the domain_fit slot table.
	leg := byName[ReaderTeacher+"/legacy-haiku"]
	for _, s := range leg.Slots {
		if s.Slot == jdtriage.SlotDomainFit {
			t.Errorf("legacy reader without domain_fit readings should omit domain_fit table")
		}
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

	// PromptHashWithExtraSlots must equal the exact SHA-256 of llmbackend.Messages(q)
	// (with context cleared) + summary, with no unsent text appended.
	sentQ := cd.q
	sentQ.Context = nil
	sys, user := llmbackend.Messages(sentQ)
	h := sha256.New()
	for _, s := range []string{sys, user, summary} {
		fmt.Fprintf(h, "%d:", len(s))
		io.WriteString(h, s)
	}
	wantExact := hex.EncodeToString(h.Sum(nil))
	if dfHash != wantExact {
		t.Fatalf("PromptHashWithExtraSlots = %q, want exact hash of rendered Messages(q)+summary %q", dfHash, wantExact)
	}
	if !strings.Contains(user, jdtriage.DomainFitPrompt) {
		t.Fatalf("rendered 5-slot user message missing DomainFitPrompt:\n%s", user)
	}
	for _, opt := range jdtriage.DomainFitOptions {
		if !strings.Contains(user, opt.Description) {
			t.Errorf("rendered 5-slot user message missing option %q description", opt.Value)
		}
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
	if store.Current("claude-haiku", summary).Len() != 1 {
		t.Fatal("Current(4-slot) should match the 4-slot row")
	}
	if store.Current("claude-haiku", summary, jdtriage.DomainFitSlot()).Len() != 0 {
		t.Fatal("Current(5-slot) must not match a 4-slot row")
	}

	if err := store.Append(TeacherRow{
		V: TeacherSchema, Key: p.Key, TextSHA256: HashText(p.Description), Model: "claude-haiku",
		FixtureSHA: task.Fixture, PromptHash: task.Prompt,
		Slots: map[string]TeacherSlot{
			"role_fit":   {Reading: string(decide.Answered), Value: "mismatch_seniority"},
			"domain_fit": {Reading: string(decide.Answered), Value: "strong_fit"},
		},
		At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if cur5 := store.Current("claude-haiku", summary, jdtriage.DomainFitSlot()); cur5.Len() != 1 {
		t.Fatalf("Current(5-slot).Len() = %d, want 1", cur5.Len())
	} else if rd, ok := cur5.Reading(string(p.Key)); !ok || rd["domain_fit"] != "strong_fit" {
		t.Fatalf("Current(5-slot).Reading = (%v, %v), want domain_fit=strong_fit", rd, ok)
	}
}
