package eval

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestTeacherDropProxyCountsCandidateMisses(t *testing.T) {
	rec := func(k string, st posting.Status, ann map[string]string) ledger.Record {
		return ledger.Record{Key: posting.Key(k), Status: st, Annotations: ann}
	}
	model := map[string]string{"triage.backend": "d1-ultra", "triage.role_fit": "mismatch_domain"}
	recs := []ledger.Record{
		rec("gh:a:1", posting.Dropped, model),
		rec("gh:a:2", posting.Dropped, model),
		rec("gh:a:3", posting.Dropped, model),
		rec("gh:a:3", posting.Dropped, model), // listed twice: once
		rec("gh:a:4", posting.Dropped, map[string]string{"triage.backend": "title", "triage.seniority": "manager"}),
		rec("gh:a:5", posting.Digested, model), // kept: not a drop
		rec("gh:a:6", posting.Dropped, map[string]string{"triage.backend": "exclude", AnnExcludeMatched: `company is "x"`}),
	}
	teacher := fakeTeacher{
		"gh:a:1": {"role_fit": "partial_fit"},
		"gh:a:2": {"role_fit": "mismatch_domain"},
		"gh:a:3": {"seniority": "mid"}, // read, but not role_fit: says nothing
		"gh:a:5": {"role_fit": "strong_fit"},
	}
	p := BuildTeacherDropProxy(recs, classRules, TeacherSource{Readings: teacher, Status: TeacherProxyAvailable})
	want := map[string]TeacherDropRow{
		"dropped:model:role_fit":  {Class: "dropped:model:role_fit", Dropped: 3, Read: 2, Positive: 1},
		"dropped:title:seniority": {Class: "dropped:title:seniority", Dropped: 1},
		"dropped:exclude:company": {Class: "dropped:exclude:company", Dropped: 1},
	}
	if len(p.Rows) != len(want) || !p.Available {
		t.Fatalf("rows %+v", p.Rows)
	}
	for _, r := range p.Rows {
		if r != want[r.Class] {
			t.Errorf("%s: %+v, want %+v", r.Class, r, want[r.Class])
		}
	}
	md := p.Markdown()
	if !strings.Contains(md, "1/2 = 50%") || !strings.Contains(md, "| dropped:title:seniority | 1 | 0 | no readings |") || !strings.Contains(md, "not recall") {
		t.Errorf("markdown:\n%s", md)
	}
	// No teacher: not available, never a table of zeros.
	none := BuildTeacherDropProxy(recs, classRules, TeacherSource{})
	if none.Available || none.Status != TeacherProxyMissing || len(none.Rows) != 0 || !strings.Contains(none.Markdown(), "not available") {
		t.Errorf("no teacher: %+v", none)
	}
	if empty := BuildTeacherDropProxy(nil, nil, TeacherSource{Readings: teacher, Status: TeacherProxyAvailable}); !strings.Contains(empty.Markdown(), "no dropped postings") {
		t.Errorf("no drops: %s", empty.Markdown())
	}
	// A reason other than available never yields rows, even with readings
	// handed in; and "available" with nothing to read is not available.
	for _, src := range []TeacherSource{
		{Readings: teacher, Status: TeacherProxyNoCurrent},
		{Readings: teacher, Status: TeacherProxyUnreadable, Detail: "boom"},
		{Status: TeacherProxyAvailable},
	} {
		got := BuildTeacherDropProxy(recs, classRules, src)
		if got.Available || len(got.Rows) != 0 {
			t.Errorf("%+v: %+v", src, got)
		}
	}
	if md := BuildTeacherDropProxy(recs, classRules, TeacherSource{Status: TeacherProxyUnreadable, Detail: "boom"}).Markdown(); !strings.Contains(md, "unreadable: boom") {
		t.Errorf("unreadable markdown: %s", md)
	}
}

func TestTeacherDropProxyGatedOnUseDomainFit(t *testing.T) {
	model := map[string]string{"triage.backend": "d1-ultra", "triage.role_fit": "mismatch_domain"}
	recs := []ledger.Record{
		{Key: "gh:a:1", Status: posting.Dropped, Annotations: model},
		{Key: "gh:a:2", Status: posting.Dropped, Annotations: model},
		{Key: "gh:a:3", Status: posting.Dropped, Annotations: model},
		{Key: "gh:a:4", Status: posting.Dropped, Annotations: model},
	}
	teacher := fakeTeacher{
		"gh:a:1": {"role_fit": "mismatch_seniority", "domain_fit": "strong_fit"},
		"gh:a:2": {"role_fit": "strong_fit", "domain_fit": "mismatch_domain"},
		"gh:a:3": {"role_fit": "partial_fit", "domain_fit": "mismatch_seniority"}, // malformed domain_fit
		"gh:a:4": {"role_fit": "partial_fit"},                                     // legacy role_fit-only
	}

	off := BuildTeacherDropProxy(recs, classRules, TeacherSource{Readings: teacher, Status: TeacherProxyAvailable, UseDomainFit: false})
	if len(off.Rows) != 1 || off.Rows[0] != (TeacherDropRow{Class: "dropped:model:role_fit", Dropped: 4, Read: 4, Positive: 3}) {
		t.Fatalf("UseDomainFit=false rows = %+v, want Read=4 Positive=3", off.Rows)
	}

	on := BuildTeacherDropProxy(recs, classRules, TeacherSource{Readings: teacher, Status: TeacherProxyAvailable, UseDomainFit: true})
	if len(on.Rows) != 1 || on.Rows[0] != (TeacherDropRow{Class: "dropped:model:role_fit", Dropped: 4, Read: 2, Positive: 1}) {
		t.Fatalf("UseDomainFit=true rows = %+v, want Read=2 Positive=1", on.Rows)
	}
}
