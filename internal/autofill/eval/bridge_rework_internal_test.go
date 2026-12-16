package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

func writeBridgeFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"eval-rework-replay.json":  `{"version":1,"portals":{"workday":{"fields":[]}}}`,
		"eval-similar-replay.json": `{"version":1,"pairs":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func stubPortalAsker(string) (autofill.Asker, error) {
	return func(context.Context, string, string, json.RawMessage) (string, error) { return `{"fields":[]}`, nil }, nil
}

// A live rework turn can take minutes (agentcli's default is 150 s) and the /autofill reply is
// written only when it ends, so the server's write deadline must outlast the turn; at the
// default 60 s the reply was cut off and the extension read the bridge as unreachable.
func TestBridgeWriteTimeoutCoversLiveReworkTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn := 150 * time.Second
	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   stubPortalAsker,
		ReworkTimeout: turn,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.srv.WriteTimeout <= turn {
		t.Fatalf("WriteTimeout=%s, want more than the %s rework turn", b.srv.WriteTimeout, turn)
	}
}

// A live asker without a bounded turn, or outside live mode, is refused rather than silently
// served by the replay or left without a write deadline that covers it.
func TestBridgeRefusesUnboundedOrNonLiveReworkAsker(t *testing.T) {
	dir := writeBridgeFixtures(t)
	for name, opts := range map[string]BridgeOptions{
		"no timeout":  {FixturesDir: dir, Mode: ModeLive, ReworkAsker: stubPortalAsker},
		"too long":    {FixturesDir: dir, Mode: ModeLive, ReworkAsker: stubPortalAsker, ReworkTimeout: maxReworkTimeout + time.Second},
		"replay mode": {FixturesDir: dir, Mode: ModeReplay, ReworkAsker: stubPortalAsker, ReworkTimeout: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := StartEvalBridgeServer(context.Background(), opts)
			if err == nil {
				b.Close()
				t.Fatal("bridge started, want an error")
			}
			if !strings.Contains(err.Error(), "live rework") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}
