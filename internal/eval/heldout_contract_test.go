package eval

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestOwnerLabelsContractGolden verifies that Vani's append-only labels.jsonl
// and folded owner_labels.jsonl outputs match the golden fixtures shared with
// Lappi-decision (crates/qd-prep/tests/fixtures/vani_*_contract.jsonl).
//
// Run with UPDATE_OWNER_LABELS_GOLDEN=1 to regenerate the golden files.
func TestOwnerLabelsContractGolden(t *testing.T) {
	s := exportStore(t)
	tPre := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	tLate := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	tUpd1 := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	tUpd2 := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)

	now := tPre
	s.Now = func() time.Time { return now }

	ledgerTexts := map[posting.Key]string{}

	// 28 pre-freeze owner-labelled keys (gh:owner:00 .. gh:owner:27).
	// gh:owner:01 is seeded as a legacy v1 row (no first_labeled_at) to cover
	// backward-compatible backfill on subsequent updates.
	for i := range 28 {
		k := posting.Key(fmt.Sprintf("gh:owner:%02d", i))
		desc := fmt.Sprintf("Owner posting %02d  initial\ndescription text", i)
		h, err := s.PutText(desc)
		if err != nil {
			t.Fatal(err)
		}
		ledgerTexts[k] = desc
		if i == 1 {
			legacy := fmt.Sprintf(
				`{"v":1,"key":%q,"labels":{"role_fit":"strong_fit"},"text_sha256":%q,"labeled_at":%q}`+"\n",
				k, h, tPre.Format(time.RFC3339),
			)
			f, err := os.OpenFile(s.labelsPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(legacy); err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := s.Put(Entry{
			Key:        k,
			Labels:     map[string]string{"role_fit": "strong_fit"},
			TextSHA256: h,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// One post-freeze key (after 2026-11-09T20:53:47Z).
	now = tLate
	lateDesc := "Post freeze posting description text"
	lateHash, err := s.PutText(lateDesc)
	if err != nil {
		t.Fatal(err)
	}
	ledgerTexts["gh:late:00"] = lateDesc
	if err := s.Put(Entry{
		Key:        "gh:late:00",
		Labels:     map[string]string{WouldApply: "yes"},
		TextSHA256: lateHash,
		Source:     "decile:10",
		PSelect:    0.5,
	}); err != nil {
		t.Fatal(err)
	}

	// Post-freeze re-label of gh:owner:00 on an edited description (second hash).
	now = tUpd1
	v2Desc := "Owner posting 00 revised description text"
	v2Hash, err := s.PutText(v2Desc)
	if err != nil {
		t.Fatal(err)
	}
	ledgerTexts["gh:owner:00"] = v2Desc
	if err := s.Put(Entry{
		Key:        "gh:owner:00",
		Labels:     map[string]string{"role_fit": "partial_fit"},
		TextSHA256: v2Hash,
	}); err != nil {
		t.Fatal(err)
	}

	// Post-freeze audit answer on legacy gh:owner:01 (backfills first_labeled_at).
	now = tUpd2
	if err := s.Update("gh:owner:01", func(prev Entry, _ bool) (Entry, error) {
		return Merge(prev, Entry{
			Key:    "gh:owner:01",
			Labels: map[string]string{WouldApply: "no"},
			Source: SourceManual,
		}), nil
	}); err != nil {
		t.Fatal(err)
	}

	labelsBytes, err := os.ReadFile(s.labelsPath())
	if err != nil {
		t.Fatal(err)
	}
	exported, err := BuildHeldoutExport(s, func(k posting.Key) (string, bool) {
		v, ok := ledgerTexts[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if exported.Rows != 29 || len(exported.Missing) != 0 {
		t.Fatalf("exported rows=%d missing=%v", exported.Rows, exported.Missing)
	}

	checkGolden := func(name string, got []byte) {
		t.Helper()
		path := filepath.Join("testdata", name)
		if os.Getenv("UPDATE_OWNER_LABELS_GOLDEN") == "1" {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read golden %s: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s drifted from golden fixture (set UPDATE_OWNER_LABELS_GOLDEN=1 to update)", path)
		}
	}

	checkGolden("owner_labels_contract_labels.jsonl", labelsBytes)
	checkGolden("owner_labels_contract_export.jsonl", exported.Data)
}
