package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestStorePutAndUpdateFailClosedOnCorruptLog(t *testing.T) {
	cases := []struct {
		name    string
		corrupt string
		wantBad string
	}{
		{
			name:    "torn_tail",
			corrupt: `{"v":1,"key":"gh:a:0","labels":{"work_mode":"rem`,
			wantBad: "1",
		},
		{
			name:    "malformed_json_line",
			corrupt: "not-json\n",
			wantBad: "1",
		},
		{
			name:    "unknown_schema_version",
			corrupt: "{\"v\":99,\"key\":\"gh:a:0\",\"labels\":{\"work_mode\":\"remote\"}}\n",
			wantBad: "1",
		},
		{
			name:    "two_bad_lines",
			corrupt: "bad-1\nbad-2\n",
			wantBad: "2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, labelDir, _ := newStore(t)
			afterCalled := false
			s.AfterWrite = func() { afterCalled = true }

			// Seed one valid line before planting corruption.
			if err := s.Put(Entry{Key: "gh:a:seed", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
				t.Fatalf("seed Put: %v", err)
			}
			afterCalled = false

			path := filepath.Join(labelDir, LabelsFile)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			corrupted := append(before, []byte(tc.corrupt)...)
			if err := os.WriteFile(path, corrupted, 0o644); err != nil {
				t.Fatal(err)
			}

			// Store.Put must fail closed and append nothing.
			err = s.Put(Entry{Key: "gh:a:new", Labels: map[string]string{"work_mode": "hybrid"}})
			if err == nil {
				t.Fatal("Put succeeded over corrupt log, want error")
			}
			if !strings.Contains(err.Error(), tc.wantBad) {
				t.Errorf("Put error = %q, want corrupt count %q", err.Error(), tc.wantBad)
			}
			if afterCalled {
				t.Error("AfterWrite ran after failed Put")
			}

			// Store.Update must fail closed without invoking fn or appending.
			fnCalled := false
			err = s.Update("gh:a:seed", func(prev Entry, exists bool) (Entry, error) {
				fnCalled = true
				return prev, nil
			})
			if err == nil {
				t.Fatal("Update succeeded over corrupt log, want error")
			}
			if !strings.Contains(err.Error(), tc.wantBad) {
				t.Errorf("Update error = %q, want corrupt count %q", err.Error(), tc.wantBad)
			}
			if fnCalled {
				t.Error("Update invoked fn on corrupt log")
			}
			if afterCalled {
				t.Error("AfterWrite ran after failed Update")
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(corrupted) {
				t.Fatalf("corrupt log was modified by failed writes")
			}
		})
	}
}

func TestMergePreservesPerFieldProvenance(t *testing.T) {
	h1, h2, h3 := HashText("text v1"), HashText("text v2"), HashText("text v3")
	tri := func(h string) Entry {
		return Entry{Key: "gh:a:1", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h}
	}
	aud := func(h string) Entry {
		e := wouldApplyEntry("gh:a:1", "yes")
		e.TextSHA256 = h
		return e
	}

	// 1. would_apply written first on h1, then triage slots on h2:
	// would_apply keeps h1; triage gets h2.
	m := Merge(aud(h1), tri(h2))
	if m.WouldApplyHash() != h1 || m.WouldApplyTextSHA256 != h1 {
		t.Errorf("audit->triage rebound would_apply hash: got (%q, %q), want %q", m.WouldApplyHash(), m.WouldApplyTextSHA256, h1)
	}
	if m.TriageHash() != h2 || m.TriageTextSHA256 != h2 || m.TextSHA256 != h2 {
		t.Errorf("audit->triage triage hash: got (%q, %q, %q), want %q", m.TriageHash(), m.TriageTextSHA256, m.TextSHA256, h2)
	}

	// 2. triage slots written first on h1, then would_apply on h2:
	// triage keeps h1; would_apply gets h2.
	m = Merge(tri(h1), aud(h2))
	if m.TriageHash() != h1 || m.TriageTextSHA256 != h1 || m.TextSHA256 != h1 {
		t.Errorf("triage->audit moved triage hash: got (%q, %q, %q), want %q", m.TriageHash(), m.TriageTextSHA256, m.TextSHA256, h1)
	}
	if m.WouldApplyHash() != h2 || m.WouldApplyTextSHA256 != h2 {
		t.Errorf("triage->audit lost would_apply hash: got (%q, %q), want %q", m.WouldApplyHash(), m.WouldApplyTextSHA256, h2)
	}

	// 3. triage(h1) -> audit(h2) -> triage(h3): triage moves to h3, would_apply stays h2.
	m = Merge(m, tri(h3))
	if m.TriageHash() != h3 || m.WouldApplyHash() != h2 {
		t.Errorf("triage->audit->triage: triage=%q (want %q) would_apply=%q (want %q)", m.TriageHash(), h3, m.WouldApplyHash(), h2)
	}

	// 4. Hashless would_apply followed by hashed triage must not invent a would_apply hash.
	m = Merge(aud(""), tri(h2))
	if m.TriageHash() != h2 {
		t.Errorf("hashless audit->triage: triage=%q, want %q", m.TriageHash(), h2)
	}
	if m.WouldApplyHash() != "" || m.WouldApplyTextSHA256 != "" {
		t.Errorf("hashless audit->triage invented would_apply hash: (%q, %q)", m.WouldApplyHash(), m.WouldApplyTextSHA256)
	}

	// 5. Hashless triage followed by hashed would_apply must not invent a triage hash.
	m = Merge(tri(""), aud(h2))
	if m.TriageHash() != "" || m.TriageTextSHA256 != "" || m.TextSHA256 != "" {
		t.Errorf("hashless triage->audit invented triage hash: (%q, %q, %q)", m.TriageHash(), m.TriageTextSHA256, m.TextSHA256)
	}
	if m.WouldApplyHash() != h2 || m.WouldApplyTextSHA256 != h2 {
		t.Errorf("hashless triage->audit lost would_apply hash: (%q, %q)", m.WouldApplyHash(), m.WouldApplyTextSHA256)
	}

	// 6. Store round-trip preserves both hashes independently.
	s, labelDir, _ := newStore(t)
	if err := s.Put(aud(h1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(tri(h2)); err != nil {
		t.Fatal(err)
	}
	got := mustLabels(t, s)["gh:a:1"]
	if got.WouldApplyHash() != h1 || got.TriageHash() != h2 {
		t.Fatalf("store round-trip: triage=%q (want %q) would_apply=%q (want %q)", got.TriageHash(), h2, got.WouldApplyHash(), h1)
	}

	// 7. Backward-compatible fallback for legacy v:1 line carrying only text_sha256.
	legacyLine := fmt.Sprintf(`{"v":1,"key":"gh:legacy:1","labels":{"role_fit":"strong_fit","would_apply":"yes"},"text_sha256":%q,"source":"decile:3","p_select":0.5,"labeled_at":"2026-01-01T00:00:00Z"}`+"\n", h1)
	if err := os.WriteFile(filepath.Join(labelDir, LabelsFile), []byte(legacyLine), 0o644); err != nil {
		t.Fatal(err)
	}
	leg := mustLabels(t, s)["gh:legacy:1"]
	if leg.TriageHash() != h1 || leg.WouldApplyHash() != h1 {
		t.Fatalf("legacy v:1 fallback: triage=%q would_apply=%q, want both %q", leg.TriageHash(), leg.WouldApplyHash(), h1)
	}

	// 8. Validate rejects malformed or mismatched per-kind hashes.
	badEntries := []Entry{
		{Key: "gh:a:1", Labels: map[string]string{"role_fit": "strong_fit"}, TriageTextSHA256: "not-a-hash"},
		{Key: "gh:a:1", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:3", PSelect: 0.5, WouldApplyTextSHA256: "not-a-hash"},
		{Key: "gh:a:1", Labels: map[string]string{"role_fit": "strong_fit"}, WouldApplyTextSHA256: h1},
		{Key: "gh:a:1", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:3", PSelect: 0.5, TriageTextSHA256: h1},
	}
	for i, be := range badEntries {
		if err := be.Validate(); err == nil {
			t.Errorf("badEntries[%d] accepted by Validate: %+v", i, be)
		}
	}
}

func TestBuildReportAndHeldOutExcludeStaleLabels(t *testing.T) {
	s, _, _ := newStore(t)
	sp := Split{Name: "stale-test", Salt: "stale-test-salt", Size: 2}

	freshRec := func(key, desc, got, shadow string) ledger.Record {
		r := mkRec(key, posting.Triaged, map[string]string{
			"triage.role_fit":                got,
			"triage.role_fit.reading":        "answered",
			"triage.role_fit.backend":        "d1-ultra",
			"triage.role_fit.p":              "0.92",
			"triage.role_fit.shadow":         shadow,
			"triage.role_fit.shadow_reading": "answered",
			"triage.role_fit.shadow_backend": "lappi-local",
		})
		r.Posting.Description = desc
		return r
	}

	// Three postings: k1 and k2 match their labels; k3's description changed after labeling.
	recsFresh := []ledger.Record{
		freshRec("gh:a:1", "desc 1", "strong_fit", "strong_fit"),
		freshRec("gh:a:2", "desc 2", "strong_fit", "strong_fit"),
		freshRec("gh:a:3", "desc 3", "strong_fit", "strong_fit"),
	}
	for _, r := range recsFresh {
		if err := s.Put(Entry{
			Key:        r.Key,
			Labels:     map[string]string{"role_fit": "strong_fit"},
			TextSHA256: HashText(r.Posting.Description),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Baseline: all 3 fresh.
	names := Names{OpenRouter: "d1-ultra"}
	baseAll, baseHeld, err := BuildHeldOut(recsFresh, s, names, sp)
	if err != nil {
		t.Fatalf("BuildHeldOut baseline: %v", err)
	}
	if baseAll.StaleLabels != 0 || baseHeld.StaleLabels != 0 {
		t.Fatalf("baseline stale counts = (%d, %d), want (0, 0)", baseAll.StaleLabels, baseHeld.StaleLabels)
	}
	if len(baseAll.Cells) != 1 || baseAll.Cells[0].Labeled != 3 {
		t.Fatalf("baseline cells = %+v, want 1 cell with Labeled=3", baseAll.Cells)
	}

	// Now edit one of the held-out postings so its description no longer matches Entry.TextSHA256.
	staleKey := baseHeld.HeldOut[0]
	recsEdited := slices.Clone(recsFresh)
	for i := range recsEdited {
		if recsEdited[i].Key == staleKey {
			recsEdited[i].Posting.Description = "completely different edited description"
		}
	}

	// BuildReport must exclude the stale posting from cells, thresholds, shadow, and promotions.
	rep := BuildReport(recsEdited, s, names)
	if rep.StaleLabels != 1 {
		t.Fatalf("BuildReport StaleLabels = %d, want 1", rep.StaleLabels)
	}
	if rep.Matched != 3 {
		t.Fatalf("BuildReport Matched = %d, want 3", rep.Matched)
	}
	if len(rep.Cells) != 1 || rep.Cells[0].Labeled != 2 || rep.Cells[0].Correct != 2 {
		t.Fatalf("BuildReport Cells = %+v, want Labeled=2 Correct=2", rep.Cells)
	}
	if len(rep.Thresholds) != 1 || rep.Thresholds[0].Rows[0].Labeled != 2 {
		t.Fatalf("BuildReport Thresholds = %+v, want Labeled=2", rep.Thresholds)
	}
	if len(rep.Shadow) != 1 || rep.Shadow[0].Labeled != 2 {
		t.Fatalf("BuildReport Shadow = %+v, want Labeled=2", rep.Shadow)
	}
	if len(rep.Promotions) != 1 || rep.Promotions[0].Asked != 2 {
		t.Fatalf("BuildReport Promotions = %+v, want Asked=2", rep.Promotions)
	}
	if md := rep.Markdown(); !strings.Contains(md, "skipped as stale") || !strings.Contains(md, ": 1\n") {
		t.Errorf("Report.Markdown missing stale count:\n%s", md)
	}

	// BuildHeldOut must keep exact split membership while excluding the stale held-out key from scoring.
	all, held, err := BuildHeldOut(recsEdited, s, names, sp)
	if err != nil {
		t.Fatalf("BuildHeldOut edited: %v", err)
	}
	if !slices.Equal(held.HeldOut, baseHeld.HeldOut) {
		t.Fatalf("held-out split keys shifted: got %v, want %v", held.HeldOut, baseHeld.HeldOut)
	}
	if all.StaleLabels != 1 || held.StaleLabels != 1 {
		t.Fatalf("edited stale counts = (%d, %d), want (1, 1)", all.StaleLabels, held.StaleLabels)
	}
	if len(held.Promotions) != 1 || held.Promotions[0].Asked != 1 {
		t.Fatalf("held-out Promotions = %+v, want Asked=1 (1 of 2 held-out is stale)", held.Promotions)
	}
	if md := held.Markdown(); !strings.Contains(md, "skipped as stale") {
		t.Errorf("HeldOut.Markdown missing stale count:\n%s", md)
	}
}
