package mcphttp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestClientConcurrentCalls(t *testing.T) {
	const endpoint = "https://mcp.example.com/mcp"
	var mu sync.Mutex
	seenIDs := map[string]bool{}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.URL != endpoint {
			return srctest.Reply{}, false
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Arguments struct {
					N int `json:"n"`
				} `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(r.Body, &msg); err != nil {
			return srctest.Reply{}, false
		}
		switch msg.Method {
		case "initialize":
			return srctest.Reply{
				Status: http.StatusOK,
				Header: http.Header{sessionHeader: {"sess-1"}},
				Body:   []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q}}`, msg.ID, ProtocolVersion)),
			}, true
		case "notifications/initialized":
			return srctest.Reply{Status: http.StatusAccepted}, true
		case "tools/call":
			mu.Lock()
			idStr := string(msg.ID)
			if seenIDs[idStr] {
				mu.Unlock()
				t.Errorf("duplicate JSON-RPC id %s", idStr)
				return srctest.Reply{Status: http.StatusInternalServerError}, true
			}
			seenIDs[idStr] = true
			mu.Unlock()
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"structuredContent":{"n":%d}}}`, msg.ID, msg.Params.Arguments.N)
			return srctest.Reply{Status: http.StatusOK, Body: []byte(body)}, true
		}
		return srctest.Reply{}, false
	})

	c, err := New(d, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Open(context.Background()); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			var out struct {
				N int `json:"n"`
			}
			if err := c.Call(context.Background(), "echo", map[string]any{"n": n}, &out); err != nil {
				t.Errorf("Call(%d): %v", n, err)
				return
			}
			if out.N != n {
				t.Errorf("Call(%d) got %d", n, out.N)
			}
		}(i)
	}
	wg.Wait()
	if len(seenIDs) != 24 {
		t.Fatalf("seen %d unique call IDs, want 24", len(seenIDs))
	}
}
