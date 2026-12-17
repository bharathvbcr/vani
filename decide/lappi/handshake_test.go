package lappi

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/decide"
)

func TestClientHandshakeSuccessAndFallbacks(t *testing.T) {
	t.Run("ok reply with checkpoint_version", func(t *testing.T) {
		agent := startAgent(t, reply(`{"status":"ok","schema_version":1,"checkpoint_version":"ckpt-2026-12-16","backend":"qd-metal/test"}`))
		c, err := NewClient(agent.path, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		ver, ok := c.Handshake(context.Background())
		if !ok || ver != "ckpt-2026-12-16" {
			t.Fatalf("Handshake = (%q, %v), want (ckpt-2026-12-16, true)", ver, ok)
		}
		var req HandshakeRequest
		if err := json.Unmarshal(<-agent.lines, &req); err != nil {
			t.Fatal(err)
		}
		if req.SchemaVersion != 1 || req.Op != "handshake" {
			t.Fatalf("handshake request = %+v", req)
		}
	})

	for name, body := range map[string]string{
		"older daemon refused":     `{"status":"refused","schema_version":1,"refusal":{"kind":"unknown_op"},"message":"unsupported"}`,
		"older daemon error":       `{"status":"error","schema_version":1,"error":{"kind":"internal"},"message":"err"}`,
		"empty checkpoint_version": `{"status":"ok","schema_version":1,"checkpoint_version":""}`,
		"missing version field":    `{"status":"ok","schema_version":1}`,
		"whitespace in version":    `{"status":"ok","schema_version":1,"checkpoint_version":"ckpt bad"}`,
		"wrong schema version":     `{"status":"ok","schema_version":2,"checkpoint_version":"ckpt-v2"}`,
		"unknown extra field":      `{"status":"ok","schema_version":1,"checkpoint_version":"ckpt-v2","extra":1}`,
		"malformed json":           `not-json`,
	} {
		t.Run(name, func(t *testing.T) {
			agent := startAgent(t, reply(body))
			c, err := NewClient(agent.path, 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if ver, ok := c.Handshake(context.Background()); ok || ver != "" {
				t.Fatalf("Handshake(%s) = (%q, %v), want (\"\", false)", name, ver, ok)
			}
		})
	}

	t.Run("unreachable socket", func(t *testing.T) {
		c, err := NewClient(filepath.Join(shortDir(t), "missing.sock"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if ver, ok := c.Handshake(context.Background()); ok || ver != "" {
			t.Fatalf("Handshake(missing) = (%q, %v), want (\"\", false)", ver, ok)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c, err := NewClient(filepath.Join(shortDir(t), "missing.sock"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if ver, ok := c.Handshake(ctx); ok || ver != "" {
			t.Fatalf("Handshake(cancelled) = (%q, %v), want (\"\", false)", ver, ok)
		}
	})
}

func TestBackendAndRouterPropagateCheckpointVersion(t *testing.T) {
	path := filepath.Join(shortDir(t), "ver.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				if strings.Contains(string(line), `"op":"handshake"`) {
					_, _ = c.Write([]byte(`{"status":"ok","schema_version":1,"checkpoint_version":"ckpt-2026-12-16"}` + "\n"))
					return
				}
				_, _ = c.Write([]byte(okReply("remote", "senior", false) + "\n"))
			}(conn)
		}
	}()

	b := newTestBackend(t, path)
	if ver := b.CheckpointVersion(context.Background()); ver != "ckpt-2026-12-16" {
		t.Fatalf("CheckpointVersion = %q, want ckpt-2026-12-16", ver)
	}
	if got := b.ReportedVersion(); got != "ckpt-2026-12-16" {
		t.Fatalf("ReportedVersion = %q, want ckpt-2026-12-16", got)
	}

	router := decide.NewRouter(b)
	ans, err := router.Decide(context.Background(), triageQuestion())
	if err != nil {
		t.Fatal(err)
	}
	if ans.CheckpointVersion != "ckpt-2026-12-16" {
		t.Fatalf("Answer.CheckpointVersion = %q, want ckpt-2026-12-16", ans.CheckpointVersion)
	}
	wm := ans.Slots["work_mode"]
	if wm.Lappi == nil || wm.Lappi.CheckpointVersion != "ckpt-2026-12-16" {
		t.Fatalf("work_mode LappiCalib = %+v, want CheckpointVersion ckpt-2026-12-16", wm.Lappi)
	}
}

func TestBackendAnswerUsesReplyBackendWhenNoHandshake(t *testing.T) {
	agent := startAgent(t, reply(okReply("remote", "senior", false)))
	b := newTestBackend(t, agent.path)
	ans, err := b.Decide(context.Background(), triageQuestion())
	if err != nil {
		t.Fatal(err)
	}
	if ans.CheckpointVersion != "qd-metal/test" {
		t.Fatalf("Answer.CheckpointVersion = %q, want qd-metal/test", ans.CheckpointVersion)
	}
	if wm := ans.Slots["work_mode"]; wm.Lappi == nil || wm.Lappi.CheckpointVersion != "qd-metal/test" {
		t.Fatalf("work_mode LappiCalib = %+v, want CheckpointVersion qd-metal/test", wm.Lappi)
	}
}
