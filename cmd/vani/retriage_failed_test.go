package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRetriageFailedCommand(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	add := func(id string, st posting.Status, ann map[string]string) posting.Key {
		k := posting.Key("gh:acme:" + id)
		p := posting.Posting{Key: k, Company: "Acme", Title: "Engineer " + id, Description: "desc " + id}
		if err := l.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: k, Status: st, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		return k
	}
	kFailed := add("1", posting.Explained, map[string]string{
		"triage.remote.reading":   "answered",
		"triage.role_fit.reading": "failed",
	})
	kTwin := add("2", posting.Explained, map[string]string{
		"triage.remote.reading":       "answered",
		"triage.role_fit.reading":     "refused",
		ledger.AnnTriageInheritedFrom: string(kFailed),
	})
	kDigested := add("3", posting.Digested, map[string]string{
		"triage.role_fit.reading": "failed",
	})
	add("4", posting.Explained, map[string]string{
		"triage.remote.reading":          "answered",
		"triage.role_fit.reading":        "answered",
		"triage.role_fit.shadow_reading": "failed",
	})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Flag validation: --failed is mutually exclusive with --partial, --title-drops, --policy-drops, --silver-drops.
	for _, flag := range []string{"--partial", "--title-drops", "--policy-drops", "--silver-drops"} {
		if code, _, _ := do(t, "retriage", "--failed", flag); code != 2 {
			t.Errorf("--failed %s exited %d, want 2", flag, code)
		}
	}

	// Dry-run in text mode reports matching keys without modifying the ledger.
	out, _ := mustCode(t, 0, "retriage", "--failed", "--dry-run")
	if !strings.Contains(out, "2 posting(s) would return to live (failed or refused triage reading)") {
		t.Fatalf("dry-run text output = %q", out)
	}
	if !strings.Contains(out, string(kFailed)) || !strings.Contains(out, string(kTwin)) {
		t.Fatalf("dry-run text output missing keys (%s, %s):\n%s", kFailed, kTwin, out)
	}

	// Dry-run in JSON mode reports matching keys without modifying the ledger.
	out, _ = mustCode(t, 0, "--json", "retriage", "--failed", "--dry-run")
	var reply retriageRunReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("unmarshal dry-run: %v\n%s", err, out)
	}
	if !reply.DryRun || !reply.Failed || reply.Returned != 2 || len(reply.Keys) != 2 || reply.Keys[0] != kFailed || reply.Keys[1] != kTwin {
		t.Fatalf("dry-run reply = %+v, want 2 keys (%s, %s)", reply, kFailed, kTwin)
	}

	// Real run reopens kFailed and kTwin to Live and leaves kDigested untouched.
	out, _ = mustCode(t, 0, "retriage", "--failed")
	if !strings.Contains(out, "2 posting(s) returned to live (failed or refused triage reading)") {
		t.Fatalf("retriage --failed output = %q", out)
	}

	snap, err := ledger.ReadSnapshot(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	for _, k := range []posting.Key{kFailed, kTwin} {
		if byKey[k].Status != posting.Live || byKey[k].Annotations["triage.role_fit.reading"] != "" {
			t.Fatalf("%s not reopened cleanly: %+v", k, byKey[k])
		}
	}
	if byKey[kDigested].Status != posting.Digested {
		t.Fatalf("kDigested should stay digested without --include-digested: %+v", byKey[kDigested])
	}

	// With --include-digested, kDigested is also reopened.
	out, _ = mustCode(t, 0, "--json", "retriage", "--failed", "--include-digested")
	reply = retriageRunReply{}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("unmarshal include-digested: %v\n%s", err, out)
	}
	if !reply.Failed || !reply.IncludeDigested || reply.Returned != 1 || len(reply.Keys) != 1 || reply.Keys[0] != kDigested {
		t.Fatalf("include-digested reply = %+v, want 1 key (%s)", reply, kDigested)
	}
}
