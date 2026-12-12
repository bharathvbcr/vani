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

func TestRetriagePartialCommand(t *testing.T) {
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
	kPartial := add("1", posting.Explained, map[string]string{
		ledger.AnnTriagePartialOutage: "role_fit",
		"triage.level.reading":        "answered",
		"triage.role_fit.reading":     "unavailable",
	})
	kDigested := add("2", posting.Digested, map[string]string{
		ledger.AnnTriagePartialOutage: "remote",
		"triage.remote.reading":       "unavailable",
	})
	add("3", posting.Explained, map[string]string{
		"triage.remote.reading": "answered",
	})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Flag validation.
	if code, _, _ := do(t, "retriage", "--include-digested"); code != 2 {
		t.Errorf("--include-digested without --partial exited %d, want 2", code)
	}
	if code, _, _ := do(t, "retriage", "--partial", "--title-drops"); code != 2 {
		t.Errorf("--partial --title-drops exited %d, want 2", code)
	}

	// Dry-run lists affected undigested records without modifying the ledger.
	out, _ := mustCode(t, 0, "--json", "retriage", "--partial", "--dry-run")
	var reply retriageRunReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("unmarshal dry-run: %v\n%s", err, out)
	}
	if !reply.DryRun || !reply.Partial || reply.Returned != 1 || len(reply.Keys) != 1 || reply.Keys[0] != kPartial {
		t.Fatalf("dry-run reply = %+v, want 1 key (%s)", reply, kPartial)
	}

	// Real run reopens kPartial to Live and clears triage.partial_outage.
	out, _ = mustCode(t, 0, "retriage", "--partial")
	if !strings.Contains(out, "1 posting(s) returned to live (triaged with a partial backend outage)") {
		t.Fatalf("retriage --partial output = %q", out)
	}

	snap, err := ledger.ReadSnapshot(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	if byKey[kPartial].Status != posting.Live || byKey[kPartial].Annotations[ledger.AnnTriagePartialOutage] != "" {
		t.Fatalf("kPartial not reopened cleanly: %+v", byKey[kPartial])
	}
	if byKey[kDigested].Status != posting.Digested {
		t.Fatalf("kDigested should stay digested without --include-digested: %+v", byKey[kDigested])
	}

	// With --include-digested, kDigested is also reopened.
	out, _ = mustCode(t, 0, "--json", "retriage", "--partial", "--include-digested")
	reply = retriageRunReply{}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("unmarshal include-digested: %v\n%s", err, out)
	}
	if !reply.Partial || !reply.IncludeDigested || reply.Returned != 1 || len(reply.Keys) != 1 || reply.Keys[0] != kDigested {
		t.Fatalf("include-digested reply = %+v, want 1 key (%s)", reply, kDigested)
	}
}
