package pipeline

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestDropPolicyEmptyWithFailedSlots(t *testing.T) {
	empty := DropPolicy{}
	for _, rd := range []decide.Reading{decide.Failed, decide.Refused, decide.Reading("mystery")} {
		st, reason, semantic := empty.evaluate(decide.Answer{
			Backend: "d1-ultra",
			Slots: map[string]decide.SlotReading{
				"role_fit": {Reading: rd},
			},
		}, "")
		if st != posting.Unsure || !semantic {
			t.Errorf("empty policy with %s slot: got (%s, %q, semantic=%v), want (Unsure, semantic=true)", rd, st, reason, semantic)
		}
	}
}

func TestFailedUnruledSlotMarksUnsureAndSkipsReadCache(t *testing.T) {
	for _, rd := range []decide.Reading{decide.Failed, decide.Refused} {
		t.Run(string(rd), func(t *testing.T) {
			l := openLedger(t)
			p1 := ghPost(t, "c1", "identical job description for failed slot test")
			p2 := ghPost(t, "c2", "identical job description for failed slot test")
			for _, p := range []posting.Posting{p1, p2} {
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
					t.Fatal(err)
				}
			}
			ft := &fakeTriager{ans: decide.Answer{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"remote":   jev("remote", 0.99),
					"role_fit": {Reading: rd},
				},
			}}
			r := &Runner{
				Ledger: l, Triager: ft, Policy: policy,
				SkipScoring: true, SkipExplain: true,
				Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
				Now:    func() time.Time { return t0.Add(time.Minute) },
			}
			if err := r.Advance(ctx, p1.Key); err != nil {
				t.Fatal(err)
			}
			got1 := rec(t, l, p1.Key)
			if got1.Annotations[ledger.AnnTriageUnsure] == "" {
				t.Fatalf("p1 missing triage.unsure for %s unruled slot: %v", rd, got1.Annotations)
			}
			if err := r.Advance(ctx, p2.Key); err != nil {
				t.Fatal(err)
			}
			if ft.calls != 2 {
				t.Fatalf("triager calls = %d, want 2 (%s slot must not be cached)", ft.calls, rd)
			}
			got2 := rec(t, l, p2.Key)
			if got2.Annotations[AnnTriageInheritedFrom] != "" {
				t.Fatalf("p2 inherited failed reading from %q", got2.Annotations[AnnTriageInheritedFrom])
			}
		})
	}
}

func TestReadCacheRejectsFailedLedgerSeedAndDirectFinish(t *testing.T) {
	t.Run("inheritable rejects legacy records with failed or refused primary slot", func(t *testing.T) {
		for _, rd := range []decide.Reading{decide.Failed, decide.Refused} {
			for _, st := range []posting.Status{posting.Triaged, posting.Explained, posting.Dropped} {
				rec := ledger.Record{
					Key:    "gh:acme:1",
					Status: st,
					Annotations: map[string]string{
						AnnTriageModel:                     "m1",
						ledger.AnnTriagePrefix + "backend": "d1-ultra",
						"triage.remote":                    "remote",
						"triage.remote.reading":            "answered",
						"triage.role_fit.reading":          string(rd),
					},
				}
				if inheritable(rec, "m1") {
					t.Errorf("inheritable(%s, %s) = true, want false", st, rd)
				}
			}
		}
	})

	t.Run("ReadCache.finish rejects ok=true answer with failed or refused primary slot", func(t *testing.T) {
		for _, rd := range []decide.Reading{decide.Failed, decide.Refused} {
			c := NewReadCache()
			l := openLedger(t)
			_, _, hit, leader, err := c.lookup(context.Background(), l, "gh:acme:1", "k1", "m1")
			if err != nil || hit || !leader {
				t.Fatalf("leader lookup: hit=%v leader=%v err=%v", hit, leader, err)
			}
			c.finish("k1", "gh:acme:1", decide.Answer{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"remote":   jev("remote", 0.99),
					"role_fit": {Reading: rd},
				},
			}, true)
			_, _, hit, leader, err = c.lookup(context.Background(), l, "gh:acme:2", "k1", "m1")
			if err != nil || hit || !leader {
				t.Fatalf("after finish(%s): hit=%v leader=%v err=%v, want cache miss + leader", rd, hit, leader, err)
			}
		}
	})
}

func TestFailedReadingPredicate(t *testing.T) {
	cases := []struct {
		name string
		ann  map[string]string
		want bool
	}{
		{"failed primary", map[string]string{"triage.role_fit.reading": "failed"}, true},
		{"refused primary", map[string]string{"triage.role_fit.reading": "refused"}, true},
		{"answered primary", map[string]string{"triage.role_fit.reading": "answered"}, false},
		{"abstained primary", map[string]string{"triage.role_fit.reading": "abstained"}, false},
		{"unavailable primary", map[string]string{"triage.role_fit.reading": "unavailable"}, false},
		{"not_asked primary", map[string]string{"triage.role_fit.reading": "not_asked"}, false},
		{"failed shadow ignored", map[string]string{
			"triage.role_fit.reading":        "answered",
			"triage.role_fit.shadow_reading": "failed",
		}, false},
		{"refused shadow ignored", map[string]string{
			"triage.role_fit.reading":        "answered",
			"triage.role_fit.shadow_reading": "refused",
		}, false},
		{"nested dotted key ignored", map[string]string{"triage.role_fit.extra.reading": "failed"}, false},
	}
	for _, tc := range cases {
		if got := FailedReading(ledger.Record{Annotations: tc.ann}); got != tc.want {
			t.Errorf("%s: FailedReading = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRetriageFailed(t *testing.T) {
	l := openLedger(t)
	add := func(id string, st posting.Status, ann map[string]string) posting.Key {
		p := ghPost(t, id, "desc "+id)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: st, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		return p.Key
	}

	kFailed := add("failed", posting.Explained, map[string]string{
		"triage.remote":           "remote",
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "failed",
		ledger.AnnRank:            "75",
		ledger.AnnCoverage:        "75",
		ledger.AnnExplanation:     "looks good",
		ledger.AnnLCA:             "H-1B sponsor",
		ledger.AnnDescHash:        "hash1",
	})
	kTwin := add("twin", posting.Explained, map[string]string{
		"triage.remote":           "remote",
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "failed",
		AnnTriageInheritedFrom:    string(kFailed),
		ledger.AnnRank:            "75",
	})
	kRefused := add("refused", posting.Scored, map[string]string{
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "refused",
		ledger.AnnRank:            "60",
	})
	kDigested := add("digested", posting.Digested, map[string]string{
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "failed",
		ledger.AnnRank:            "80",
	})
	kDropped := add("dropped", posting.Dropped, map[string]string{
		"triage.remote":           "onsite",
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "failed",
	})
	kOutage := add("outage", posting.Explained, map[string]string{
		ledger.AnnTriagePartialOutage: "role_fit",
		"triage.remote.reading":       "answered",
		"triage.role_fit.reading":     "unavailable",
	})
	kHealthy := add("healthy", posting.Explained, map[string]string{
		"triage.remote.reading":          "answered",
		"triage.role_fit.reading":        "answered",
		"triage.role_fit.shadow_reading": "failed",
	})

	// Failed/refused records are not selected by Unread or PartialOutage/RetriagePartial.
	if Unread(rec(t, l, kFailed)) || PartialOutage(rec(t, l, kFailed)) {
		t.Fatalf("kFailed should not match Unread or PartialOutage")
	}
	partialKeys, err := RetriagePartial(ctx, l, t0.Add(time.Minute), true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(partialKeys, []posting.Key{kOutage}) {
		t.Fatalf("RetriagePartial dry-run = %v, want [%s]", partialKeys, kOutage)
	}

	// Dry-run reports undigested failed/refused records (including inherited twin) without modifying ledger.
	wantUndigested := []posting.Key{kFailed, kRefused, kTwin}
	dryKeys, err := RetriageFailed(ctx, l, t0.Add(time.Minute), false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dryKeys, wantUndigested) {
		t.Fatalf("RetriageFailed dry-run = %v, want %v", dryKeys, wantUndigested)
	}
	if rec(t, l, kFailed).Status != posting.Explained {
		t.Fatalf("dry-run modified kFailed status to %s", rec(t, l, kFailed).Status)
	}

	// Real run reopens undigested failed/refused records and forgets triage/scoring/explanation annotations.
	got, err := RetriageFailed(ctx, l, t0.Add(time.Minute), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wantUndigested) {
		t.Fatalf("RetriageFailed = %v, want %v", got, wantUndigested)
	}
	rFailed := rec(t, l, kFailed)
	if rFailed.Status != posting.Live {
		t.Fatalf("kFailed status = %s, want Live", rFailed.Status)
	}
	for _, k := range []string{"triage.role_fit.reading", "triage.remote", ledger.AnnRank, ledger.AnnCoverage, ledger.AnnExplanation} {
		if rFailed.Annotations[k] != "" {
			t.Errorf("kFailed kept annotation %s=%q", k, rFailed.Annotations[k])
		}
	}
	if rFailed.Annotations[ledger.AnnLCA] != "H-1B sponsor" || rFailed.Annotations[ledger.AnnDescHash] != "hash1" {
		t.Errorf("kFailed lost preserved annotations: %v", rFailed.Annotations)
	}
	if rec(t, l, kTwin).Status != posting.Live || rec(t, l, kTwin).Annotations[AnnTriageInheritedFrom] != "" {
		t.Fatalf("kTwin not reopened cleanly: %+v", rec(t, l, kTwin))
	}
	if rec(t, l, kDigested).Status != posting.Digested {
		t.Fatalf("kDigested reopened without includeDigested: %s", rec(t, l, kDigested).Status)
	}
	if rec(t, l, kDropped).Status != posting.Dropped || rec(t, l, kOutage).Status != posting.Explained || rec(t, l, kHealthy).Status != posting.Explained {
		t.Fatalf("non-target records unexpectedly changed")
	}

	// With includeDigested=true, kDigested is reopened.
	gotDig, err := RetriageFailed(ctx, l, t0.Add(2*time.Minute), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotDig, []posting.Key{kDigested}) {
		t.Fatalf("RetriageFailed(includeDigested=true) = %v, want [%s]", gotDig, kDigested)
	}
	if rec(t, l, kDigested).Status != posting.Live {
		t.Fatalf("kDigested status = %s, want Live", rec(t, l, kDigested).Status)
	}
}
