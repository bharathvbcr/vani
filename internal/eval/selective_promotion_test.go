package eval

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestSelectiveAccuracyPromotionWithCalibratedAbstentions(t *testing.T) {
	// 1. Shadow with calibrated noul abstentions above MinSelectiveCoverage whose
	// selective accuracy beats the primary reaches "promotable".
	s, _, _ := newStore(t)
	var recs []ledger.Record
	for i := 0; i < 60; i++ {
		key := fmt.Sprintf("SEL%03d", i)
		if i < 10 {
			// Calibrated abstention on hard postings where primary was wrong.
			recs = append(recs, shadowRec(t, s, key, "remote", "onsite", "lappi", "abstained", ""))
		} else if i < 22 {
			// 12 discordant pairs where shadow beats primary.
			recs = append(recs, shadowRec(t, s, key, "remote", "onsite", "lappi", "answered", "remote"))
		} else {
			recs = append(recs, shadowRec(t, s, key, "remote", "remote", "lappi", "answered", "remote"))
		}
	}
	rep := BuildReport(recs, s, Names{})
	if len(rep.Promotions) != 1 {
		t.Fatalf("promotions: %+v", rep.Promotions)
	}
	p := rep.Promotions[0]
	if p.Asked != 60 || p.ShadowAbstained != 10 || p.ShadowAnswered != 50 || p.ShadowUnavailable != 0 ||
		p.ShadowCorrect != 50 || p.PrimaryAnswered != 60 || p.PrimaryCorrect != 38 || p.ShadowOnly != 12 {
		t.Fatalf("unexpected promotion row: %+v", p)
	}
	if v := p.Verdict(); v != "promotable" {
		t.Fatalf("expected promotable for calibrated abstaining shadow, got %q", v)
	}

	// 2. Calibrated abstentions below MinSelectiveCoverage (e.g. 60% < 70%) are rejected.
	lowCov := Promotion{
		Slot:            "work_mode",
		Shadow:          "lappi",
		Primary:         "d1-ultra",
		Asked:           100,
		PrimaryAnswered: 100,
		PrimaryCorrect:  85,
		ShadowAnswered:  60,
		ShadowCorrect:   60,
		ShadowAbstained: 40,
		Paired:          60,
		ShadowOnly:      12,
	}
	if v := lowCov.Verdict(); !strings.HasPrefix(v, "not promotable: selective coverage") {
		t.Fatalf("expected selective coverage rejection, got %q", v)
	}

	// 3. Calibrated abstentions whose selective accuracy is worse than primary are rejected.
	lowAcc := Promotion{
		Slot:            "work_mode",
		Shadow:          "lappi",
		Primary:         "d1-ultra",
		Asked:           100,
		PrimaryAnswered: 100,
		PrimaryCorrect:  90,
		ShadowAnswered:  85,
		ShadowCorrect:   70,
		ShadowAbstained: 15,
		Paired:          85,
		ShadowOnly:      12,
	}
	if v := lowAcc.Verdict(); !strings.HasPrefix(v, "not promotable: selective accuracy") {
		t.Fatalf("expected selective accuracy rejection, got %q", v)
	}

	// 4. Runtime failures (ShadowUnavailable / ShadowFailed) still block promotion on coverage.
	s2, _, _ := newStore(t)
	var recs2 []ledger.Record
	for i := 0; i < 60; i++ {
		key := fmt.Sprintf("FAIL%03d", i)
		switch {
		case i < 5:
			recs2 = append(recs2, shadowRec(t, s2, key, "remote", "onsite", "lappi", "unavailable", ""))
		case i < 10:
			recs2 = append(recs2, shadowRec(t, s2, key, "remote", "onsite", "lappi", "abstained", ""))
		case i < 22:
			recs2 = append(recs2, shadowRec(t, s2, key, "remote", "onsite", "lappi", "answered", "remote"))
		default:
			recs2 = append(recs2, shadowRec(t, s2, key, "remote", "remote", "lappi", "answered", "remote"))
		}
	}
	rep2 := BuildReport(recs2, s2, Names{})
	p2 := rep2.Promotions[0]
	if p2.ShadowUnavailable != 5 || p2.ShadowAbstained != 5 {
		t.Fatalf("expected 5 unavailable and 5 abstained, got %+v", p2)
	}
	if v := p2.Verdict(); !strings.HasPrefix(v, "not promotable: coverage") {
		t.Fatalf("runtime failures must still block promotion on coverage, got %q", v)
	}
}

func TestHighAgreementSponsorshipWindowResolvesViaWilsonGate(t *testing.T) {
	s, _, _ := newStore(t)
	tick(s)

	makeWindow := func(prefix string, shadowOnly, primaryOnly int) []ledger.Record {
		var recs []ledger.Record
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("%s%03d", prefix, i)
			if err := s.Put(Entry{Key: posting.Key(key), Labels: map[string]string{"sponsorship": "no_sponsorship"}}); err != nil {
				t.Fatal(err)
			}
			r := jevRec(key, "sponsorship", "no_sponsorship", "0.9500", "", true)
			r.Annotations["triage.sponsorship.shadow_reading"] = "answered"
			r.Annotations["triage.sponsorship.shadow_backend"] = "lappi"
			r.Annotations["triage.sponsorship.shadow"] = "no_sponsorship"
			switch {
			case i < shadowOnly:
				r.Annotations["triage.sponsorship"] = "sponsors_visa"
			case i < shadowOnly+primaryOnly:
				r.Annotations["triage.sponsorship.shadow"] = "sponsors_visa"
			}
			recs = append(recs, r)
		}
		return recs
	}

	// Both 100-posting windows have high agreement on sponsorship:
	// window-1: 3 discordant (shadow 99/100, primary 97/100)
	// window-2: 4 discordant (shadow 98/100, primary 96/100)
	recs := makeWindow("sp1_", 2, 1)
	recs = append(recs, makeWindow("sp2_", 3, 1)...)
	if _, err := s.SyncWindows(recs); err != nil {
		t.Fatal(err)
	}
	rep, err := BuildWindows(recs, s, Names{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.SlotVerdicts) != 1 {
		t.Fatalf("slot verdicts: %+v", rep.SlotVerdicts)
	}
	sv := rep.SlotVerdicts[0]
	if sv.Slot != "sponsorship" || !sv.Promotable || sv.Why != "promotable in every window" {
		t.Fatalf("expected high-agreement sponsorship windows to resolve as promotable, got %+v", sv)
	}
	for _, wv := range sv.Windows {
		if !wv.Closed || wv.Verdict != "promotable" {
			t.Fatalf("expected closed promotable window, got %+v", wv)
		}
	}
}
