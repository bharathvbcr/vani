package submitissues

import (
	"encoding/json/v2"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLog(t *testing.T, dir, name string, lines ...string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadMissingAndValidation(t *testing.T) {
	dir := t.TempDir()
	_, err := Read([]string{filepath.Join(dir, "submit-reports.jsonl"), filepath.Join(dir, "submit-reports.1.jsonl")})
	if !errors.Is(err, ErrNoFiles) {
		t.Fatalf("expected ErrNoFiles, got %v", err)
	}

	// Too many paths refused.
	if _, err := Read([]string{"a", "b", "c"}); err == nil {
		t.Fatal("expected error for >2 paths")
	}

	// Non-regular file (directory) refused.
	subDir := filepath.Join(dir, "not-a-file")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Read([]string{subDir}); err == nil {
		t.Fatal("expected error for directory path")
	}

	// Symlink refused via lstat.
	target := writeLog(t, dir, "real.jsonl", `{"at":"2026-10-01T00:00:00Z","host":"a.example","topHost":"a.example","version":"1.0","build":"","dropped":0,"source":"extension","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":"0123456789abcdef"}}`)
	link := filepath.Join(dir, "submit-reports.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Read([]string{link}); err == nil {
		t.Fatal("expected symlink to be refused")
	}
}

func TestReadRotationAndSkippedLines(t *testing.T) {
	dir := t.TempDir()
	older := writeLog(t, dir, "submit-reports.1.jsonl",
		`{"at":"2026-10-01T00:00:00Z","host":"boards.greenhouse.io","topHost":"boards.greenhouse.io","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":"aaaaaaaaaaaaaaaa"}}`,
		`not-json`,
		`{"at":"2026-10-01T00:00:01Z","host":"boards.greenhouse.io","report":{"v":2,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":""}}`,
		`{"at":"bad-time","host":"boards.greenhouse.io","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":""}}`,
	)
	newer := writeLog(t, dir, "submit-reports.jsonl",
		`{"at":"2026-10-01T00:00:02Z","host":"boards.greenhouse.io","topHost":"boards.greenhouse.io","version":"1.0","build":"b1","dropped":2,"source":"extension","report":{"v":1,"stage":"redirect","outcome":"confirmed","portal":"greenhouse","attemptHash":"aaaaaaaaaaaaaaaa","confirmVia":"dom","confirmMs":120}}`,
		strings.Repeat("x", MaxLineBytes+10),
	)

	log, err := Read([]string{newer, older})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if log.Total != 6 || log.Skipped != 4 || len(log.Lines) != 2 {
		t.Fatalf("got total=%d skipped=%d lines=%d, want 6/4/2", log.Total, log.Skipped, len(log.Lines))
	}
	// Older generation read first.
	if log.Lines[0].Report.Stage != "click" || log.Lines[1].Report.Stage != "redirect" {
		t.Fatalf("unexpected order: %+v", log.Lines)
	}
}

func TestAggregateCorrelatesFunnelRatesGatesAndSanitizesPII(t *testing.T) {
	dir := t.TempDir()
	p := writeLog(t, dir, "submit-reports.jsonl",
		// Standalone pre-attempt gate block with standard + self_id audit rows (self_id label must be blanked defensively).
		`{"at":"2026-10-01T01:00:00Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"gate","outcome":"blocked","portal":"greenhouse","attemptHash":"","gate":"audit","auditRowsDropped":1,"auditRows":[{"reason":"empty_required","kind":"text","widget":"native","cls":"standard","label":"Work authorization","name":"work_auth","automationId":"qa-1","autocomplete":""},{"reason":"empty_required","kind":"text","widget":"native","cls":"self_id","label":"LEAKED_SELF_ID","name":"race","automationId":"sec","autocomplete":"off"}]}}`,
		// Attempt A: click -> confirm (in-page mutation, 300ms).
		`{"at":"2026-10-01T01:01:00Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":"aaaaaaaaaaaaaaaa"}}`,
		`{"at":"2026-10-01T01:01:01Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"confirm","outcome":"confirmed","portal":"greenhouse","attemptHash":"aaaaaaaaaaaaaaaa","confirmVia":"mutation","confirmMs":300}}`,
		// Attempt B: click -> redirect confirmed (dom, 900ms).
		`{"at":"2026-10-01T01:02:00Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":"bbbbbbbbbbbbbbbb"}}`,
		`{"at":"2026-10-01T01:02:02Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":1,"source":"extension","report":{"v":1,"stage":"redirect","outcome":"confirmed","portal":"greenhouse","attemptHash":"bbbbbbbbbbbbbbbb","confirmVia":"dom","confirmMs":900}}`,
		// Attempt C: click -> redirect unconfirmed (drop-off, none, 5000ms) + later unconfirmed gate block on same attemptHash.
		`{"at":"2026-10-01T01:03:00Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"click","outcome":"clicked","portal":"greenhouse","attemptHash":"cccccccccccccccc"}}`,
		`{"at":"2026-10-01T01:03:05Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"redirect","outcome":"unconfirmed","portal":"greenhouse","attemptHash":"cccccccccccccccc","confirmVia":"none","confirmMs":5000}}`,
		`{"at":"2026-10-01T01:03:10Z","host":"boards.greenhouse.io","topHost":"careers.acme.example","version":"1.0","build":"b1","dropped":0,"source":"extension","report":{"v":1,"stage":"gate","outcome":"blocked","portal":"greenhouse","attemptHash":"cccccccccccccccc","gate":"unconfirmed"}}`,
		// Attempt D on another portal (workday): abort with error.
		`{"at":"2026-10-01T01:04:00Z","host":"acme.wd1.myworkdayjobs.com","topHost":"acme.wd1.myworkdayjobs.com","version":"1.1","build":"b2","dropped":0,"source":"extension","report":{"v":1,"stage":"abort","outcome":"aborted","portal":"workday","attemptHash":"dddddddddddddddd","gate":"controls","error":{"name":"Error","message":"detached button","at":["content.js:10:2"]}}}`,
	)

	log, err := Read([]string{p})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}

	// Full aggregation.
	res := Aggregate(log, Options{Limit: 10})
	if res.Reports != 9 || res.Matched != 9 || len(res.Portals) != 2 {
		t.Fatalf("unexpected result summary: %+v", res)
	}
	// Greenhouse has 8 reports (sorted first).
	gh := res.Portals[0]
	if gh.Portal != "greenhouse" || gh.Reports != 8 || gh.Attempts != 4 {
		t.Fatalf("unexpected greenhouse portal: %+v", gh)
	}
	h := gh.Hosts[0]
	if h.Blocked != 1 || h.Clicked != 3 || h.Confirmed != 2 || h.Unconfirmed != 1 || h.Redirected != 2 || h.RedirectConfirmed != 1 || h.RedirectUnconfirmed != 1 {
		t.Fatalf("unexpected funnel counts: %+v", h)
	}
	if h.ClickConfirmRate == nil || math.Abs(*h.ClickConfirmRate-2.0/3.0) > 1e-9 {
		t.Fatalf("unexpected ClickConfirmRate: %v", h.ClickConfirmRate)
	}
	if h.RedirectConfirmRate == nil || math.Abs(*h.RedirectConfirmRate-0.5) > 1e-9 {
		t.Fatalf("unexpected RedirectConfirmRate: %v", h.RedirectConfirmRate)
	}
	if h.RedirectDropOffRate == nil || math.Abs(*h.RedirectDropOffRate-0.5) > 1e-9 {
		t.Fatalf("unexpected RedirectDropOffRate: %v", h.RedirectDropOffRate)
	}
	if h.Gates["audit"] != 1 || h.Gates["unconfirmed"] != 1 {
		t.Fatalf("unexpected gates: %+v", h.Gates)
	}
	if h.ConfirmVias["mutation"] != 1 || h.ConfirmVias["dom"] != 1 || h.ConfirmVias["none"] != 1 {
		t.Fatalf("unexpected confirmVias: %+v", h.ConfirmVias)
	}
	if h.ConfirmTiming == nil || h.ConfirmTiming.N != 3 || h.ConfirmTiming.MedianMs != 900 || h.ConfirmTiming.MaxMs != 5000 {
		t.Fatalf("unexpected confirmTiming: %+v", h.ConfirmTiming)
	}
	if h.AuditRowsDropped != 1 || h.Dropped != 1 {
		t.Fatalf("unexpected dropped counts: audit=%d dropped=%d", h.AuditRowsDropped, h.Dropped)
	}
	// Defensive PII scrubbing on self_id audit row (both on parsed Log and aggregated AuditIssue).
	if got := log.Lines[0].Report.AuditRows[1]; got.Label != "" || got.Name != "" || got.AutomationID != "" || got.Autocomplete != "" {
		t.Fatalf("self_id audit row in Log leaked metadata: %+v", got)
	}
	for _, ar := range h.AuditRows {
		if ar.Cls == "self_id" && (ar.Label != "" || ar.Name != "" || ar.AutomationID != "") {
			t.Fatalf("self_id audit row leaked metadata: %+v", ar)
		}
	}

	// Host filter matches topHost too.
	filtered := Aggregate(log, Options{Host: "careers.acme.example", Limit: 1})
	if filtered.Matched != 8 || len(filtered.Portals) != 1 || filtered.Portals[0].Hosts[0].AuditRowsHidden != 1 {
		t.Fatalf("unexpected filtered result: %+v", filtered)
	}

	// Portal filter keeps only workday + error group.
	wd := Aggregate(log, Options{Portal: "workday", Limit: 10})
	if wd.Matched != 1 || len(wd.Portals) != 1 || wd.Portals[0].Hosts[0].Aborted != 1 || len(wd.Portals[0].Hosts[0].Errors) != 1 {
		t.Fatalf("unexpected workday result: %+v", wd)
	}
}

func TestVectorLineParsesAndGroups(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "submit-report.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var vec struct {
		Line struct {
			Value map[string]any `json:"value"`
		} `json:"line"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil || vec.Line.Value == nil {
		t.Fatalf("parse vectors line: %v", err)
	}
	lineBytes, err := json.Marshal(vec.Line.Value)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := writeLog(t, dir, "submit-reports.jsonl", string(lineBytes))
	log, err := Read([]string{p})
	if err != nil {
		t.Fatalf("Read vector line: %v", err)
	}
	if len(log.Lines) != 1 || log.Skipped != 0 {
		t.Fatalf("expected 1 parsed line and 0 skipped, got %d / %d", len(log.Lines), log.Skipped)
	}
	res := Aggregate(log, Options{Limit: 10})
	if res.Matched != 1 || len(res.Portals) != 1 || res.Portals[0].Hosts[0].Blocked != 1 || res.Portals[0].Hosts[0].Gates["audit"] != 1 {
		t.Fatalf("unexpected aggregation of vector line: %+v", res)
	}
}
