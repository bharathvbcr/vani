package eval

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestBuildFeatureSnapshotDeterministicAndTextFree(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "labels"), filepath.Join(dir, "text"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }

	entries := []Entry{
		{
			Key:    "gh:secretcorp:101",
			Labels: map[string]string{WouldApply: "yes"},
			Source: "decile:10", PSelect: 0.05,
		},
		{
			Key:    "lv:privateinc:202",
			Labels: map[string]string{WouldApply: "maybe", WouldApplyReason: "level"},
			Source: "decile:7", PSelect: 0.04,
		},
		{
			Key:    "wd:hiddenorg:303",
			Labels: map[string]string{WouldApply: "no"},
			Source: "dropped:title:role_fit", PSelect: 0.02,
		},
		{
			Key:    "gh:secretcorp:404",
			Labels: map[string]string{WouldApply: Skip},
			Source: "decile:5", PSelect: 0.03,
		},
		{
			Key:    "gh:missing:505",
			Labels: map[string]string{WouldApply: "no"},
			Source: SourceManual,
		},
	}
	for _, e := range entries {
		if err := s.Put(e); err != nil {
			t.Fatal(err)
		}
	}

	recs := []ledger.Record{
		{
			Key:    "gh:secretcorp:101",
			Status: posting.Explained,
			Posting: posting.Posting{
				Key:         "gh:secretcorp:101",
				Company:     "SecretCorp LLC",
				Title:       "Staff Distributed Systems Engineer — Jane Doe's Team",
				Description: "Contact hiring@secretcorp.com or https://secretcorp.com/jobs/101. Requires H1B sponsorship.",
				URL:         "https://boards.greenhouse.io/secretcorp/jobs/101",
			},
			Annotations: map[string]string{ledger.AnnRank: "87.3", ledger.AnnCoverage: "82.3"},
		},
		{
			Key:    "lv:privateinc:202",
			Status: posting.Digested,
			Posting: posting.Posting{
				Key:         "lv:privateinc:202",
				Company:     "PrivateInc",
				Title:       "Senior Platform Engineer",
				Description: "Private description text with PII alice@privateinc.example",
				URL:         "https://jobs.lever.co/privateinc/202",
			},
			Annotations: map[string]string{ledger.AnnRank: "64.2"},
		},
		{
			Key:    "wd:hiddenorg:303",
			Status: posting.Dropped,
			Posting: posting.Posting{
				Key:         "wd:hiddenorg:303",
				Company:     "HiddenOrg",
				Title:       "Sales Manager",
				Description: "Must be US citizen",
				URL:         "https://hiddenorg.wd5.myworkdayjobs.com/303",
			},
		},
	}

	inputsFn := func(r ledger.Record) jobinsight.Inputs {
		switch r.Key {
		case "gh:secretcorp:101":
			return jobinsight.Inputs{
				RoleFit:           jobinsight.Slot{Value: "strong_fit", Answered: true, P: 0.92, HasP: true},
				Seniority:         jobinsight.Slot{Value: "senior", Answered: true, P: 0.88, HasP: true},
				Coverage:          82.3,
				HasCoverage:       true,
				PreferredEmployer: true,
				TitleSignals:      true,
				TitleRank:         2,
				Target:            true,
				TitleHits:         2,
				BodyHits:          5,
				Semantic:          0.83,
				HasSemantic:       true,
				AgeKnown:          true,
				AgeDays:           4,
				Company:           jobinsight.CompanyMarks{Liked: 5, Hidden: 2}, // must NOT appear in snapshot
				Penalties: []jobinsight.Penalty{
					{Name: "sponsorship", Slot: jobinsight.Slot{Value: "no_sponsorship", Answered: true, P: 0.61, HasP: true}},
				},
			}
		case "lv:privateinc:202":
			return jobinsight.Inputs{
				RoleFit:     jobinsight.Slot{Value: "partial_fit", Answered: true, P: 0.74, HasP: true},
				Coverage:    64.2,
				HasCoverage: true,
				AgeKnown:    true,
				AgeDays:     19,
			}
		default:
			return jobinsight.Inputs{
				RoleFit:   jobinsight.Slot{Value: "mismatch_domain", Answered: true, P: 0.96, HasP: true},
				SeenKnown: true,
				SeenDays:  12,
			}
		}
	}

	exp1, err := BuildFeatureSnapshot(s, recs, inputsFn, nil)
	if err != nil {
		t.Fatal(err)
	}
	exp2, err := BuildFeatureSnapshot(s, recs, inputsFn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(exp1.Data, exp2.Data) {
		t.Fatalf("export is not deterministic:\n%s\nvs\n%s", exp1.Data, exp2.Data)
	}
	if exp1.Rows != 3 {
		t.Fatalf("rows = %d, want 3 (skip and missing excluded)", exp1.Rows)
	}
	if len(exp1.Missing) != 1 || exp1.Missing[0] != "gh:missing:505" {
		t.Fatalf("missing = %v, want [gh:missing:505]", exp1.Missing)
	}
	if exp1.Redaction.SkippedVerdictsExcluded != 1 || exp1.Redaction.PenaltiesValuesStripped != 1 {
		t.Fatalf("unexpected redaction summary: %+v", exp1.Redaction)
	}

	// Ensure zero forbidden substrings leaked into the serialized snapshot.
	text := string(exp1.Data)
	for _, forbidden := range []string{
		"SecretCorp", "PrivateInc", "HiddenOrg", "Jane Doe", "hiring@", "alice@",
		"http://", "https://", "gh:secretcorp", "lv:privateinc", "wd:hiddenorg",
		"no_sponsorship", "H1B", "US citizen", "Sales Manager", "Staff Distributed",
		"Liked", "Hidden", "company_marks",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("snapshot leaked forbidden substring %q:\n%s", forbidden, text)
		}
	}

	rows, err := ParseFeatureSnapshot(exp1.Data)
	if err != nil {
		t.Fatalf("ParseFeatureSnapshot failed: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("parsed rows = %d, want 3", len(rows))
	}
	// Verify deterministic sorting by key_sha256.
	for i := 1; i < len(rows); i++ {
		if !(rows[i-1].KeySHA256 < rows[i].KeySHA256) {
			t.Errorf("rows not sorted by key_sha256 at %d", i)
		}
	}
	// Verify ToInputs zeroes owner marks and preserves bucketed signals.
	for _, r := range rows {
		in := r.ToInputs()
		if in.Company.Liked != 0 || in.Company.Hidden != 0 {
			t.Errorf("ToInputs must not carry owner marks: %+v", in.Company)
		}
	}
}

func TestValidateFeatureSnapshotLineRejectsPIIAndUnknownFields(t *testing.T) {
	valid := FeatureSnapshotRow{
		V:          SnapshotSchemaVersion,
		KeySHA256:  HashPostingKey("gh:acme:1"),
		CompanyID:  HashCompanyID("acme"),
		Status:     string(posting.Explained),
		HasRank:    true,
		AgeKnown:   true,
		AgeDays:    7,
		RoleFit:    SnapshotSlot{Value: "strong_fit", Answered: true, PBucket: 0.9, HasP: true},
		WouldApply: "yes",
		Source:     "decile:10",
		PSelect:    0.1,
	}
	validBytes, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateFeatureSnapshotLine(validBytes); err != nil {
		t.Fatalf("valid row rejected: %v", err)
	}

	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "unknown free-text field",
			raw:  strings.TrimSuffix(string(validBytes), "}") + `,"title":"Staff Engineer"}`,
		},
		{
			name: "unknown URL field",
			raw:  strings.TrimSuffix(string(validBytes), "}") + `,"url":"https://example.com/job/1"}`,
		},
		{
			name: "unknown owner marks field",
			raw:  strings.TrimSuffix(string(validBytes), "}") + `,"mark":"saved"}`,
		},
		{
			name: "unhashed posting key",
			raw:  strings.Replace(string(validBytes), valid.KeySHA256, "gh:acme:1", 1),
		},
		{
			name: "employer name in company_id",
			raw:  strings.Replace(string(validBytes), valid.CompanyID, "AcmeCorp", 1),
		},
		{
			name: "email in source",
			raw:  strings.Replace(string(validBytes), "decile:10", "user@example.com", 1),
		},
		{
			name: "url in source",
			raw:  strings.Replace(string(validBytes), "decile:10", "https://evil.test", 1),
		},
		{
			name: "free text with spaces in source",
			raw:  strings.Replace(string(validBytes), "decile:10", "great role at acme", 1),
		},
		{
			name: "oversized string token",
			raw:  strings.Replace(string(validBytes), "decile:10", strings.Repeat("a", 65), 1),
		},
		{
			name: "work authorization value in penalty_slots",
			raw:  strings.TrimSuffix(string(validBytes), "}") + `,"penalty_slots":[{"slot":"sponsorship","value":"no_sponsorship"}]}`,
		},
		{
			name: "skip verdict not allowed in snapshot",
			raw:  strings.Replace(string(validBytes), `"would_apply":"yes"`, `"would_apply":"skip"`, 1),
		},
		{
			name: "invalid schema version",
			raw:  strings.Replace(string(validBytes), `"v":1`, `"v":2`, 1),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateFeatureSnapshotLine([]byte(tc.raw)); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

// TestCommittedDigestSnapshotsArePrivacySafe validates every committed JSONL
// file under eval/digest_snapshots/ against strict schema and zero-PII rules.
func TestCommittedDigestSnapshotsArePrivacySafe(t *testing.T) {
	dir := filepath.Join("..", "..", "eval", "digest_snapshots")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	found := 0
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		found++
		path := filepath.Join(dir, ent.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		rows, err := ParseFeatureSnapshot(data)
		if err != nil {
			t.Fatalf("privacy/schema check failed for %s: %v", path, err)
		}
		if len(rows) == 0 {
			t.Errorf("%s has 0 rows", path)
		}
		for i := 1; i < len(rows); i++ {
			if !(rows[i-1].KeySHA256 < rows[i].KeySHA256) {
				t.Errorf("%s is not deterministically sorted by key_sha256 at row %d", path, i)
			}
		}
	}
	if found == 0 {
		t.Fatalf("no committed .jsonl snapshot found in %s", dir)
	}
}
