package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestEvalExportRankingSnapshot(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	fixedNow := time.Date(2026, 11, 10, 15, 42, 9, 0, time.UTC)
	prevNow := now
	now = func() time.Time { return fixedNow }
	t.Cleanup(func() { now = prevNow })

	// Populate ledger with postings containing canary PII.
	lg, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer lg.Close()

	p1 := posting.Posting{
		Key:         posting.Key("gh:secretcorp:101"),
		ATS:         posting.Greenhouse,
		Company:     "SecretCorp",
		Title:       "Staff Systems Engineer SECRET_TITLE_1",
		Location:    "Seattle, WA",
		URL:         "https://secretcorp.invalid/jobs/101",
		Description: "Confidential JD text for john.doe@example.com",
		PostedAt:    fixedNow.Add(-48 * time.Hour),
		SeenAt:      fixedNow.Add(-24 * time.Hour),
	}
	p2 := posting.Posting{
		Key:         posting.Key("gh:othercorp:202"),
		ATS:         posting.Greenhouse,
		Company:     "OtherCorp",
		Title:       "Frontend Designer SECRET_TITLE_2",
		Location:    "Austin, TX",
		URL:         "https://othercorp.invalid/jobs/202",
		Description: "Unrelated JD text",
		PostedAt:    fixedNow.Add(-20 * 24 * time.Hour),
		SeenAt:      fixedNow.Add(-10 * 24 * time.Hour),
	}
	ann1 := map[string]string{
		ledger.AnnTriagePrefix + "role_fit":                                 "strong_fit",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:       "0.93",
		ledger.AnnCoverage: "88",
	}
	ann2 := map[string]string{
		ledger.AnnTriagePrefix + "role_fit":                                 "mismatch_domain",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:       "0.90",
		ledger.AnnCoverage: "20",
	}
	for _, ev := range []ledger.Event{
		{V: 1, At: p1.SeenAt, Key: p1.Key, Status: posting.Scored, Posting: &p1, Annotations: ann1},
		{V: 1, At: p2.SeenAt, Key: p2.Key, Status: posting.Scored, Posting: &p2, Annotations: ann2},
	} {
		if err := lg.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}

	// Write would_apply labels: 2 judged, 1 skip, 1 disagree-selected, 1 unmatched.
	store, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []eval.Entry{
		{Key: p1.Key, Labels: map[string]string{eval.WouldApply: "yes"}, Source: "decile:10", PSelect: 0.25},
		{Key: p2.Key, Labels: map[string]string{eval.WouldApply: "no"}, Source: "decile:1", PSelect: 0.25},
		{Key: posting.Key("gh:skip:303"), Labels: map[string]string{eval.WouldApply: eval.Skip}, Source: eval.SourceManual},
		{Key: posting.Key("gh:disagree:404"), Labels: map[string]string{eval.WouldApply: "yes"}, Source: "disagree:wants", PSelect: 0.5},
		{Key: posting.Key("gh:missing:505"), Labels: map[string]string{eval.WouldApply: "maybe"}, Source: eval.SourceManual},
	} {
		if err := store.Put(entry); err != nil {
			t.Fatal(err)
		}
	}

	out1 := filepath.Join(t.TempDir(), "snap1.json")
	stdout, _ := mustCode(t, 0, "eval", "export-ranking-snapshot", "--out", out1, "--json")
	var reply rankingSnapshotReply
	decodeOne(t, stdout, &reply)
	if reply.Path != out1 || reply.QuantizedDate != "2026-11-10" || reply.Exported != 2 || reply.SkippedUnjudged != 2 || reply.SkippedUnmatched != 1 {
		t.Fatalf("unexpected reply: %+v", reply)
	}

	raw1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := eval.ValidateRankingSnapshot(raw1)
	if err != nil {
		t.Fatalf("exported snapshot failed validation: %v", err)
	}
	if len(snap.Entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(snap.Entries))
	}
	for _, canary := range []string{"SecretCorp", "OtherCorp", "SECRET_TITLE_1", "SECRET_TITLE_2", "secretcorp.invalid", "john.doe@example.com", "Seattle", "gh:secretcorp:101"} {
		if strings.Contains(string(raw1), canary) {
			t.Errorf("exported snapshot leaked %q", canary)
		}
	}

	// Second export later the same UTC day must be byte-for-byte identical.
	fixedNow = time.Date(2026, 11, 10, 23, 59, 59, 0, time.UTC)
	out2 := filepath.Join(t.TempDir(), "snap2.json")
	textOut, _ := mustCode(t, 0, "eval", "export-ranking-snapshot", "--out", out2)
	if !strings.Contains(textOut, "exported 2 anonymized ranking snapshot row(s)") {
		t.Errorf("unexpected text output: %q", textOut)
	}
	raw2, err := os.ReadFile(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Errorf("snapshot export is not deterministic within the same UTC day")
	}

	// Malformed labels.jsonl must be refused.
	badLabels := filepath.Join(t.TempDir(), "badlabels")
	if err := os.MkdirAll(badLabels, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badLabels, eval.LabelsFile), []byte("{not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustCode(t, 1, "eval", "export-ranking-snapshot", "--labels", badLabels, "--out", filepath.Join(t.TempDir(), "refused.json"))
}
