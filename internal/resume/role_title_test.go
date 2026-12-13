package resume

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleTitleWireArgsAndNeutralPersonaOmission(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "rpc.log")
	c := startFake(t, fakeConfig(t, "VANI_FAKE_LOG="+logPath))

	ctx := WithRoleTitle(context.Background(), "Staff Backend Engineer")
	if _, err := c.Gap(ctx, "About the role\nBuild Go services.", ""); err != nil {
		t.Fatalf("Gap: %v", err)
	}
	if _, err := c.Score(ctx, "staff backend engineer\nBuild Go services.", ""); err != nil {
		t.Fatalf("Score: %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	type rpcCall struct {
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	var calls []rpcCall
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var r rpcCall
		if err := json.Unmarshal([]byte(line), &r); err == nil && r.Method == "tools/call" {
			calls = append(calls, r)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("got %d tools/call entries, want 2", len(calls))
	}

	gapArgs := calls[0].Params.Arguments
	if calls[0].Params.Name != "resume_gap_analysis" {
		t.Fatalf("first call = %q, want resume_gap_analysis", calls[0].Params.Name)
	}
	if got := gapArgs["role_title"]; got != "Staff Backend Engineer" {
		t.Fatalf("gap role_title = %v, want Staff Backend Engineer", got)
	}
	if got := gapArgs["jd_text"]; got != "Staff Backend Engineer\n\nAbout the role\nBuild Go services." {
		t.Fatalf("gap jd_text = %q, want prepended title", got)
	}
	if _, hasPersona := gapArgs["persona_id"]; hasPersona {
		t.Fatalf("neutral gap call must omit persona_id, got %v", gapArgs["persona_id"])
	}

	scoreArgs := calls[1].Params.Arguments
	if calls[1].Params.Name != "resume_score_and_select" {
		t.Fatalf("second call = %q, want resume_score_and_select", calls[1].Params.Name)
	}
	if got := scoreArgs["role_title"]; got != "Staff Backend Engineer" {
		t.Fatalf("score role_title = %v, want Staff Backend Engineer", got)
	}
	// Description already started with the title (case-insensitive), so it must not be duplicated.
	if got := scoreArgs["jd_text"]; got != "staff backend engineer\nBuild Go services." {
		t.Fatalf("score jd_text = %q, want un-duplicated description", got)
	}
	if _, hasPersona := scoreArgs["persona_id"]; hasPersona {
		t.Fatalf("neutral score call must omit persona_id, got %v", scoreArgs["persona_id"])
	}
}
