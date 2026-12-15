package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestExportDedupReplayEndToEndAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	outPath := filepath.Join(dir, "archive.json")

	// Seed a local ledger with PII, private annotations, and a multi-day duplicate.
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	kEmp, _ := posting.GreenhouseKey("secretco", "112233")
	kBoard, _ := posting.DiceKey("dice", "secret-dice-99")
	var words strings.Builder
	for i := range 110 {
		words.WriteString("tok")
		words.WriteString(string(rune('a' + (i % 26))))
		words.WriteString("val")
		words.WriteString(string(rune('0' + (i % 10))))
		words.WriteString(" ")
	}
	jd := "Email private.owner@secretco.com or 206-555-0144. File /Users/alice/resume.pdf " + words.String()
	empP := posting.Posting{
		Key: kEmp, ATS: posting.Greenhouse, Company: "SecretCo LLC", Title: "Staff Backend Engineer",
		Location: "Seattle, WA", URL: "https://boards.greenhouse.io/secretco/jobs/112233?token=xyz",
		Description: jd, SeenAt: t0,
	}
	boardP := posting.Posting{
		Key: kBoard, ATS: posting.Dice, Company: "SecretCo LLC", Title: "Staff Backend Engineer",
		Location: "Seattle, WA", URL: "https://www.dice.com/job-detail/secret-dice-99",
		ApplyURL:    "https://boards.greenhouse.io/secretco/jobs/112233?src=dice",
		Description: jd, SeenAt: t0.Add(25 * time.Hour),
	}
	if err := led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: t0, Key: kEmp, Status: posting.Live, Posting: &empP,
		Annotations: map[string]string{ledger.AnnExplanation: "Personal note: great manager"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(25 * time.Hour), Key: kBoard, Status: posting.Live, Posting: &boardP,
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(26 * time.Hour), Key: kBoard, Status: posting.Duplicate,
		Annotations: map[string]string{pipeline.DuplicateOfKey: string(kEmp), pipeline.AnnDupMethod: pipeline.DupMethodShingle},
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}

	// Add a mark with a personal note to verify mark text never leaks.
	if _, err := marks.SetNote(filepath.Join(stateDir, "marks"), kEmp, "My super private note about salary", t0); err != nil {
		t.Fatal(err)
	}

	// Refuse --out inside stateDir.
	var stdout, stderr strings.Builder
	e := &env{stateDir: stateDir, stdout: &stdout, stderr: &stderr}
	if err := e.cmdExport([]string{"dedup-replay", "--out", filepath.Join(stateDir, "leak.json")}); err == nil {
		t.Fatal("expected refusal when --out is inside stateDir")
	}

	// Export with --json.
	stdout.Reset()
	stderr.Reset()
	if err := e.cmdExport([]string{"dedup-replay", "--json", "--out", outPath}); err != nil {
		t.Fatalf("export dedup-replay failed: %v (stderr=%s)", err, stderr.String())
	}
	var reply dedupReplayExportReply
	if err := json.Unmarshal([]byte(stdout.String()), &reply); err != nil {
		t.Fatalf("decode JSON reply %q: %v", stdout.String(), err)
	}
	if reply.Days != 2 || reply.Postings != 2 {
		t.Fatalf("unexpected reply counts: %+v", reply)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{
		"private.owner@secretco.com",
		"206-555-0144",
		"/Users/alice",
		"Personal note",
		"My super private note",
		"SecretCo",
		"secretco",
		"112233",
		"secret-dice-99",
	} {
		if strings.Contains(text, secret) {
			t.Errorf("exported archive leaked %q", secret)
		}
	}

	// Round-trip through ReplayDedupArchive.
	arch, err := pipeline.LoadDedupReplayArchive(outPath)
	if err != nil {
		t.Fatalf("LoadDedupReplayArchive: %v", err)
	}
	res, err := pipeline.ReplayDedupArchive(context.Background(), arch)
	if err != nil {
		t.Fatalf("ReplayDedupArchive: %v", err)
	}
	if res.Metrics.Overall.TP != 1 || res.Metrics.Overall.FP != 0 {
		t.Errorf("unexpected round-trip replay metrics: %+v", res.Metrics.Overall)
	}
}
