package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRetriageCommandOnAnEmptyLedger(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	out, _ := mustCode(t, 0, "retriage", "--dry-run")
	if !strings.Contains(out, "0 posting(s) would return to live") {
		t.Errorf("dry run = %q", out)
	}
	out, _ = mustCode(t, 0, "retriage")
	if !strings.Contains(out, "0 posting(s) returned to live") {
		t.Errorf("run = %q", out)
	}
	if code, _, _ := do(t, "retriage", "extra"); code != 2 {
		t.Errorf("a stray argument exited %d, want 2", code)
	}
}

func TestRetriagePartialOutageAndIncludeDigested(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(id string, st posting.Status, ann map[string]string) posting.Key {
		p := posting.Posting{Key: posting.Key("gh:p:" + id), ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: p.Key, Status: st, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
		return p.Key
	}
	partial := map[string]string{
		"triage.role_fit.reading": "answered",
		"triage.role_fit":         "strong_fit",
		"triage.remote.reading":   "unavailable",
		ledger.AnnLCA:             "certified H-1B history",
	}
	kUnsure := add("unsure", posting.Unsure, partial)
	kDigested := add("digested", posting.Digested, partial)
	kAnswered := add("answered", posting.Digested, map[string]string{
		"triage.role_fit.reading": "answered",
		"triage.remote.reading":   "answered",
	})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Invalid flag combinations exit 2.
	for _, flag := range []string{"--title-drops", "--policy-drops", "--silver-drops"} {
		if code, _, _ := do(t, "retriage", "--include-digested", flag); code != 2 {
			t.Errorf("--include-digested %s exited %d, want 2", flag, code)
		}
	}

	// Default dry-run reports only the non-digested partial-outage record.
	out, _ := mustCode(t, 0, "retriage", "--dry-run", "--json")
	var rep retriageRunReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal dry-run: %v (%q)", err, out)
	}
	if !rep.DryRun || rep.IncludeDigested || rep.Returned != 1 || len(rep.Keys) != 1 || rep.Keys[0] != kUnsure {
		t.Fatalf("default dry-run reply = %+v, want [%s]", rep, kUnsure)
	}

	// --include-digested --dry-run reports both without mutating the ledger.
	out, _ = mustCode(t, 0, "retriage", "--include-digested", "--dry-run", "--json")
	rep = retriageRunReply{}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal include-digested dry-run: %v (%q)", err, out)
	}
	if !rep.DryRun || !rep.IncludeDigested || rep.Returned != 2 {
		t.Fatalf("include-digested dry-run reply = %+v, want 2 returned", rep)
	}

	// Real run with --include-digested reopens both kUnsure and kDigested, leaving kAnswered Digested.
	out, _ = mustCode(t, 0, "retriage", "--include-digested")
	if !strings.Contains(out, "2 posting(s) returned to live") || !strings.Contains(out, "including digested") {
		t.Fatalf("stdout = %q", out)
	}
	snap, err := ledger.ReadSnapshot(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	if byKey[kUnsure].Status != posting.Live || byKey[kDigested].Status != posting.Live {
		t.Fatalf("expected both partial-outage records Live, got unsure=%s digested=%s", byKey[kUnsure].Status, byKey[kDigested].Status)
	}
	if byKey[kDigested].Annotations[ledger.AnnLCA] == "" {
		t.Errorf("reopened digested record lost LCA badge")
	}
	if byKey[kAnswered].Status != posting.Digested {
		t.Fatalf("fully answered digested record status = %s, want digested", byKey[kAnswered].Status)
	}
}
