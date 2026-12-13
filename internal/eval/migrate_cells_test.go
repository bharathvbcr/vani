package eval

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestMigrateLegacyDropCellsRewritesMatchingEntriesAndPreservesFields(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	fixedAt := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return fixedAt }

	hash := HashText("some job description text")
	rules := []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}},
	}

	recs := []ledger.Record{
		// Exclusion dropped at triage -> legacy dropped:model:other, canonical dropped:exclude:company.
		{
			Key:    "gh:ex:1",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":  ExcludeBackend,
				AnnExcludeMatched: `company is "Initech"`,
			},
		},
		// Exclusion applied over model drop reading -> legacy dropped:model:role_fit, canonical dropped:exclude:title.
		{
			Key:    "gh:ex:2",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":          "d1-ultra",
				"triage.role_fit":         "mismatch_domain",
				"triage.role_fit.backend": "d1-ultra",
				AnnExcludeMatched:         `excluded: title matches "sales"`,
			},
		},
		// Already has OriginalSource set; must not be overwritten.
		{
			Key:    "gh:ex:3",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":  ExcludeBackend,
				AnnExcludeMatched: `location matches "London"`,
			},
		},
		// Regular model drop (no exclusion) -> LegacyDropCell is "", must remain untouched.
		{
			Key:    "gh:mod:1",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":          "d1-ultra",
				"triage.role_fit":         "mismatch_domain",
				"triage.role_fit.backend": "d1-ultra",
			},
		},
		// Reopened / no longer Dropped -> must remain untouched even with exclusion annotation.
		{
			Key:    "gh:kept:1",
			Status: posting.Digested,
			Annotations: map[string]string{
				"triage.backend":  ExcludeBackend,
				AnnExcludeMatched: `company is "Initech"`,
			},
		},
		// Exclusion dropped, but entry was drawn from decile:5 (moved, not legacy) -> untouched.
		{
			Key:    "gh:moved:1",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":  ExcludeBackend,
				AnnExcludeMatched: `company is "Initech"`,
			},
		},
	}

	entries := []Entry{
		{
			Key:        "gh:ex:1",
			Labels:     map[string]string{WouldApply: "no", WouldApplyReason: "employer_type"},
			TextSHA256: hash,
			LabeledAt:  fixedAt,
			Source:     "dropped:model:other",
			PSelect:    0.125,
		},
		{
			Key:        "gh:ex:2",
			Labels:     map[string]string{WouldApply: "maybe", WouldApplyReason: "domain"},
			TextSHA256: hash,
			LabeledAt:  fixedAt.Add(time.Hour),
			Source:     "dropped:model:role_fit",
			PSelect:    0.25,
		},
		{
			Key:            "gh:ex:3",
			Labels:         map[string]string{WouldApply: "no"},
			LabeledAt:      fixedAt.Add(2 * time.Hour),
			Source:         "dropped:model:other",
			OriginalSource: "dropped:title:other",
			PSelect:        0.5,
		},
		{
			Key:       "gh:mod:1",
			Labels:    map[string]string{WouldApply: "no"},
			LabeledAt: fixedAt,
			Source:    "dropped:model:role_fit",
			PSelect:   0.1,
		},
		{
			Key:       "gh:kept:1",
			Labels:    map[string]string{WouldApply: "yes"},
			LabeledAt: fixedAt,
			Source:    "dropped:model:other",
			PSelect:   0.1,
		},
		{
			Key:       "gh:moved:1",
			Labels:    map[string]string{WouldApply: "no"},
			LabeledAt: fixedAt,
			Source:    "decile:5",
			PSelect:   0.1,
		},
		// Absent from ledger -> must remain untouched.
		{
			Key:       "gh:absent:1",
			Labels:    map[string]string{WouldApply: "no"},
			LabeledAt: fixedAt,
			Source:    "dropped:model:other",
			PSelect:   0.1,
		},
		// Triage-slot-only entry -> untouched.
		{
			Key:       "gh:slot:1",
			Labels:    map[string]string{"work_mode": "remote"},
			LabeledAt: fixedAt,
		},
	}
	for _, e := range entries {
		if err := s.Put(e); err != nil {
			t.Fatalf("Put(%s): %v", e.Key, err)
		}
	}

	beforeLabels, _, err := s.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if got := LegacyDropCellCount(beforeLabels, recs, rules); got != 3 {
		t.Fatalf("LegacyDropCellCount before = %d, want 3", got)
	}

	res, err := s.MigrateLegacyDropCells(recs, rules, false)
	if err != nil {
		t.Fatalf("MigrateLegacyDropCells: %v", err)
	}
	if res.DryRun || res.Total != len(entries) || res.Migrated != 3 || res.Unchanged != len(entries)-3 {
		t.Fatalf("unexpected result: %+v", res)
	}
	wantChanges := []CellMigrationChange{
		{Key: "gh:ex:1", From: "dropped:model:other", To: "dropped:exclude:company", OriginalSource: "dropped:model:other"},
		{Key: "gh:ex:2", From: "dropped:model:role_fit", To: "dropped:exclude:title", OriginalSource: "dropped:model:role_fit"},
		{Key: "gh:ex:3", From: "dropped:model:other", To: "dropped:exclude:location", OriginalSource: "dropped:title:other"},
	}
	if !reflect.DeepEqual(res.Changes, wantChanges) {
		t.Fatalf("changes = %+v, want %+v", res.Changes, wantChanges)
	}

	after, bad, err := s.Labels()
	if err != nil || bad != 0 {
		t.Fatalf("Labels after: bad=%d err=%v", bad, err)
	}
	if got := LegacyDropCellCount(after, recs, rules); got != 0 {
		t.Fatalf("LegacyDropCellCount after = %d, want 0", got)
	}

	// Verify migrated entries kept PSelect, LabeledAt, Labels, TextSHA256 intact.
	ex1 := after["gh:ex:1"]
	if ex1.Source != "dropped:exclude:company" || ex1.OriginalSource != "dropped:model:other" {
		t.Errorf("gh:ex:1 source=%q orig=%q", ex1.Source, ex1.OriginalSource)
	}
	if ex1.PSelect != 0.125 || !ex1.LabeledAt.Equal(fixedAt) || ex1.TextSHA256 != hash ||
		!reflect.DeepEqual(ex1.Labels, map[string]string{WouldApply: "no", WouldApplyReason: "employer_type"}) {
		t.Errorf("gh:ex:1 non-source fields altered: %+v", ex1)
	}

	ex2 := after["gh:ex:2"]
	if ex2.Source != "dropped:exclude:title" || ex2.OriginalSource != "dropped:model:role_fit" ||
		ex2.PSelect != 0.25 || !ex2.LabeledAt.Equal(fixedAt.Add(time.Hour)) || ex2.TextSHA256 != hash {
		t.Errorf("gh:ex:2 mismatch: %+v", ex2)
	}

	// Existing OriginalSource must never be overwritten.
	ex3 := after["gh:ex:3"]
	if ex3.Source != "dropped:exclude:location" || ex3.OriginalSource != "dropped:title:other" {
		t.Errorf("gh:ex:3 overwrote OriginalSource: %+v", ex3)
	}

	// Non-matching, non-dropped, moved, absent, and slot-only entries must remain untouched.
	for _, k := range []posting.Key{"gh:mod:1", "gh:kept:1", "gh:moved:1", "gh:absent:1", "gh:slot:1"} {
		if !reflect.DeepEqual(after[k], beforeLabels[k]) {
			t.Errorf("%s altered: got %+v, want %+v", k, after[k], beforeLabels[k])
		}
	}
}

func TestMigrateLegacyDropCellsIdempotentAndDryRun(t *testing.T) {
	dir := t.TempDir()
	labelDir := filepath.Join(dir, "labels")
	s, err := NewStore(labelDir, filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	rules := []DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}}}
	recs := []ledger.Record{
		{
			Key:    "gh:ex:1",
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":  ExcludeBackend,
				AnnExcludeMatched: `title matches "sales"`,
			},
		},
	}
	if err := s.Put(Entry{
		Key:     "gh:ex:1",
		Labels:  map[string]string{WouldApply: "no"},
		Source:  "dropped:model:other",
		PSelect: 0.2,
	}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(labelDir, LabelsFile)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Dry run must report changes without touching disk.
	dryRes, err := s.MigrateLegacyDropCells(recs, rules, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !dryRes.DryRun || dryRes.Migrated != 1 || len(dryRes.Changes) != 1 {
		t.Fatalf("dry run result = %+v", dryRes)
	}
	afterDryBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterDryInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterDryBytes) || !beforeInfo.ModTime().Equal(afterDryInfo.ModTime()) {
		t.Fatalf("dry run modified %s", path)
	}

	// Real migration pass.
	res1, err := s.MigrateLegacyDropCells(recs, rules, false)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if res1.Migrated != 1 {
		t.Fatalf("first run migrated = %d, want 1", res1.Migrated)
	}
	afterFirstBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterFirstInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Second pass must be a strict no-op with zero writes.
	res2, err := s.MigrateLegacyDropCells(recs, rules, false)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if res2.Migrated != 0 || len(res2.Changes) != 0 || res2.Unchanged != 1 {
		t.Fatalf("second run result = %+v, want 0 migrated", res2)
	}
	afterSecondBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterSecondInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterFirstBytes, afterSecondBytes) || !afterFirstInfo.ModTime().Equal(afterSecondInfo.ModTime()) {
		t.Fatalf("second pass wrote to %s", path)
	}
}

func TestMigrateLegacyDropCellsPreservesBuildDropRecallAndRenamed(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	rules := []DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}}}

	var recs []ledger.Record
	var members []RecallMember
	// Kept pool (20 postings, 4 judged).
	for i := range 20 {
		k := posting.Key("gh:k:" + string(rune('a'+i)))
		recs = append(recs, ledger.Record{Key: k, Status: posting.Explained})
		members = append(members, RecallMember{Key: k, Cell: CellKept})
		if i < 4 {
			v := "no"
			if i < 2 {
				v = "yes"
			}
			if err := s.Put(Entry{Key: k, Labels: map[string]string{WouldApply: v}, Source: "decile:5", PSelect: 0.1}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Exclusion-dropped pool (10 postings, 4 judged under legacy cell name).
	for i := range 10 {
		k := posting.Key("gh:x:" + string(rune('a'+i)))
		r := ledger.Record{
			Key:    k,
			Status: posting.Dropped,
			Annotations: map[string]string{
				"triage.backend":          "d1-ultra",
				"triage.role_fit":         "mismatch_domain",
				"triage.role_fit.backend": "d1-ultra",
				AnnExcludeMatched:         `company is "Initech"`,
			},
		}
		recs = append(recs, r)
		cell := AuditCell(AuditCandidate{Key: k, Dropped: true, Class: DropClass(r, rules)})
		legacy := LegacyDropCell(r, rules)
		members = append(members, RecallMember{Key: k, Cell: cell, LegacyCell: legacy})
		if i < 4 {
			v := "no"
			if i == 0 {
				v = "maybe"
			}
			if err := s.Put(Entry{Key: k, Labels: map[string]string{WouldApply: v}, Source: legacy, PSelect: 0.2}); err != nil {
				t.Fatal(err)
			}
		}
	}

	beforeLabels, _, err := s.Labels()
	if err != nil {
		t.Fatal(err)
	}
	beforeRecall := BuildDropRecall(beforeLabels, members)
	if beforeRecall.Status != RecallEstimated || beforeRecall.Renamed != 4 {
		t.Fatalf("before recall: status=%s renamed=%d reason=%s", beforeRecall.Status, beforeRecall.Renamed, beforeRecall.Reason)
	}

	res, err := s.MigrateLegacyDropCells(recs, rules, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Migrated != 4 {
		t.Fatalf("migrated = %d, want 4", res.Migrated)
	}

	afterLabels, _, err := s.Labels()
	if err != nil {
		t.Fatal(err)
	}
	afterRecall := BuildDropRecall(afterLabels, members)
	if !reflect.DeepEqual(beforeRecall, afterRecall) {
		t.Fatalf("BuildDropRecall changed after migration:\nbefore: %+v\nafter:  %+v", beforeRecall, afterRecall)
	}
	if afterRecall.Renamed != 4 {
		t.Errorf("afterRecall.Renamed = %d, want 4", afterRecall.Renamed)
	}
}

func TestMergePreservesOriginalSource(t *testing.T) {
	prev := Entry{
		Key:            "gh:ex:1",
		Labels:         map[string]string{WouldApply: "no"},
		Source:         "dropped:exclude:company",
		OriginalSource: "dropped:model:other",
		PSelect:        0.2,
	}
	// Adding a triage slot label keeps the would_apply label and its OriginalSource.
	merged := Merge(prev, Entry{
		Key:    "gh:ex:1",
		Labels: map[string]string{"work_mode": "remote"},
	})
	if merged.Source != "dropped:exclude:company" || merged.OriginalSource != "dropped:model:other" || merged.PSelect != 0.2 {
		t.Fatalf("Merge lost OriginalSource: %+v", merged)
	}
	// A new would_apply answer replaces Source and OriginalSource.
	replaced := Merge(prev, Entry{
		Key:     "gh:ex:1",
		Labels:  map[string]string{WouldApply: "yes"},
		Source:  SourceManual,
		PSelect: 0,
	})
	if replaced.Source != SourceManual || replaced.OriginalSource != "" {
		t.Fatalf("Merge kept stale OriginalSource on new would_apply: %+v", replaced)
	}
}

func TestMigrateLegacyDropCellsAdversarial(t *testing.T) {
	// Nil store.
	var nilStore *Store
	if _, err := nilStore.MigrateLegacyDropCells(nil, nil, false); err == nil {
		t.Error("nil store: expected error")
	}

	// Missing labels.jsonl returns empty result and creates no file.
	dir := t.TempDir()
	missingDir := filepath.Join(dir, "missing")
	res, err := StoreAt(missingDir).MigrateLegacyDropCells(nil, nil, true)
	if err != nil || res.Total != 0 || res.Migrated != 0 {
		t.Fatalf("missing dry-run: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run StoreAt created directory %s", missingDir)
	}

	// Torn/malformed line preserved + multiple lines per key (latest wins).
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	// Write two lines for gh:ex:1 (first would_apply, then triage slot merged on top).
	if err := s.Put(Entry{Key: "gh:ex:1", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:model:other", PSelect: 0.2}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:ex:1", Labels: map[string]string{"work_mode": "remote"}}); err != nil {
		t.Fatal(err)
	}
	// Append a malformed line.
	f, err := os.OpenFile(s.labelsPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{malformed\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	recs := []ledger.Record{{
		Key:         "gh:ex:1",
		Status:      posting.Dropped,
		Annotations: map[string]string{"triage.backend": ExcludeBackend, AnnExcludeMatched: `company is "Acme"`},
	}}
	res, err = s.MigrateLegacyDropCells(recs, nil, false)
	if err != nil {
		t.Fatalf("migrate with bad line: %v", err)
	}
	if res.Migrated != 1 || res.BadLines != 1 {
		t.Fatalf("res = %+v, want Migrated=1 BadLines=1", res)
	}
	got, bad, err := s.Labels()
	if err != nil || bad != 1 {
		t.Fatalf("Labels after: bad=%d err=%v", bad, err)
	}
	e := got["gh:ex:1"]
	if e.Source != "dropped:exclude:company" || e.OriginalSource != "dropped:model:other" || e.Labels["work_mode"] != "remote" {
		t.Fatalf("migrated merged entry = %+v", e)
	}

	// Lock contention returns ErrBusy.
	oldWait := lockWait
	lockWait = 25 * time.Millisecond
	t.Cleanup(func() { lockWait = oldWait })
	unlock, err := s.lockLabels()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := s.MigrateLegacyDropCells(recs, nil, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("locked store: err = %v, want ErrBusy", err)
	}
}
