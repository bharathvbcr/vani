package jobview

import (
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type stubSlotRanker struct {
	slots  map[posting.Key]map[string]string
	unsure map[posting.Key]bool
}

func (s *stubSlotRanker) Enrich(j *Job, r ledger.Record, kwLimit int) []jobinsight.Hit {
	return EnrichWith(s, j, r, kwLimit)
}

func (s *stubSlotRanker) Rank(rk *Ranked, _ int, r ledger.Record, withPay bool) {
	if withPay {
		rk.PayRead = true
	}
	rk.Priority, rk.Relevance = 70, 70
}

func (s *stubSlotRanker) Hits(ledger.Record) []jobinsight.Hit { return nil }

func (s *stubSlotRanker) Finish(j *Job, r ledger.Record, _ int, _ bool) []jobinsight.Hit {
	j.RankedFit, _ = s.RankedSlot(-1, r, "role_fit")
	j.RankedWorkMode, _ = s.RankedSlot(-1, r, "work_mode")
	j.RankedSponsorship, _ = s.RankedSlot(-1, r, "sponsorship")
	j.RankedSeniority, _ = s.RankedSlot(-1, r, "seniority")
	if !s.IsUnsure(r) {
		j.Unsure = ""
	}
	return nil
}

func (s *stubSlotRanker) RankedSlot(_ int, r ledger.Record, slot string) (string, bool) {
	if m, ok := s.slots[r.Key]; ok {
		v, ok := m[slot]
		return v, ok
	}
	return "", false
}

func (s *stubSlotRanker) IsUnsure(r ledger.Record) bool {
	if u, ok := s.unsure[r.Key]; ok {
		return u
	}
	return jobinsight.IsUnsure(r)
}

func TestSlotRankerFiltersAndStats(t *testing.T) {
	now := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	r1 := ledger.Record{
		Key:       "gh:acme:1",
		Status:    posting.Unsure,
		FirstSeen: now,
		Posting:   posting.Posting{Key: "gh:acme:1", Company: "Acme", Title: "Systems Engineer"},
		Annotations: map[string]string{
			"triage.unsure":      "work_mode abstained",
			"triage.role_fit":    "adjacent",
			"triage.work_mode":   "onsite",
			"triage.sponsorship": "no_sponsorship",
			"triage.seniority":   "mid",
		},
	}
	r2 := ledger.Record{
		Key:       "gh:acme:2",
		Status:    posting.Digested,
		FirstSeen: now,
		Posting:   posting.Posting{Key: "gh:acme:2", Company: "Acme", Title: "Backend Engineer"},
		Annotations: map[string]string{
			"triage.role_fit":    "partial_fit",
			"triage.work_mode":   "hybrid",
			"triage.sponsorship": "not_stated",
			"triage.seniority":   "senior",
		},
	}

	snap := ledger.Snapshot{Records: []ledger.Record{r1, r2}}
	rk := &stubSlotRanker{
		slots: map[posting.Key]map[string]string{
			r1.Key: {
				"role_fit":    "strong_fit",
				"work_mode":   "remote",
				"sponsorship": "sponsors_visa",
				"seniority":   "senior",
			},
		},
		unsure: map[posting.Key]bool{r1.Key: false},
	}

	// Filtering on effective work_mode, sponsorship, seniority, and role_fit matches r1.
	for name, o := range map[string]Opts{
		"fit":         {View: "all", Fits: map[string]bool{"strong_fit": true}},
		"work_mode":   {View: "all", WorkModes: map[string]bool{"remote": true}},
		"sponsorship": {View: "all", Sponsors: map[string]bool{"sponsors_visa": true}},
		"seniority":   {View: "all", More: Filter{Seniorities: map[string]bool{"senior": true}}},
	} {
		opts := o
		l := BuildList(snap, nil, &opts, rk, InsightInfo{}, 0, 10)
		var keys []posting.Key
		for _, j := range l.Jobs {
			keys = append(keys, j.Key)
			if j.Key == r1.Key {
				if j.Unsure != "" {
					t.Errorf("%s: resolved r1 should have empty Unsure, got %q", name, j.Unsure)
				}
				if j.Triage["work_mode"] != "onsite" {
					t.Errorf("%s: r1 Triage must keep primary reading, got %q", name, j.Triage["work_mode"])
				}
			}
		}
		if !slices.Contains(keys, r1.Key) {
			t.Errorf("%s filter: expected %s in %v", name, r1.Key, keys)
		}
	}

	// Primary values overridden by SlotRanker should no longer match r1.
	o := Opts{View: "all", WorkModes: map[string]bool{"onsite": true}}
	if l := BuildList(snap, nil, &o, rk, InsightInfo{}, 0, 10); l.Total != 0 {
		t.Errorf("onsite filter matched %d jobs, want 0 (overridden to remote)", l.Total)
	}

	// StatsFor and Select+StatsOf both count effective slot values.
	all := Opts{View: "all"}
	st := StatsFor(snap, nil, &all, rk, InsightInfo{}, nil, "USD")
	if st.Fit["strong_fit"] != 1 || st.WorkMode["remote"] != 1 || st.Sponsorship["sponsors_visa"] != 1 || st.Seniority["senior"] != 2 {
		t.Fatalf("StatsFor counts = fit:%v wm:%v sp:%v sen:%v", st.Fit, st.WorkMode, st.Sponsorship, st.Seniority)
	}
	sel, _ := Select(snap, nil, &all, rk, 0)
	st2 := StatsOf(sel, InsightInfo{}, nil)
	if st2.Fit["strong_fit"] != 1 || st2.WorkMode["remote"] != 1 || st2.Sponsorship["sponsors_visa"] != 1 || st2.Seniority["senior"] != 2 {
		t.Fatalf("StatsOf counts = fit:%v wm:%v sp:%v sen:%v", st2.Fit, st2.WorkMode, st2.Sponsorship, st2.Seniority)
	}
}
