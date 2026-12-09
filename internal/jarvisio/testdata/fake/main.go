// Command fake speaks one JSON object per line, the way jarvis serve does,
// so the client can be tested without the Jarvis module. The mode file
// <root>/fake-mode, where root is --root, selects the script.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// Replies the attack modes write without reading a request: the client's
// hello has id "h" and its call id "c".
const (
	helloReply = `{"id":"h","ok":true}` + "\n"
	replies    = helloReply + `{"id":"c","ok":true}` + "\n"
)

// canned is what a "canned <name>" serve writes before it exits unread.
var canned = map[string]string{
	"no-output":      "",
	"hello-only":     helloReply,
	"garbage":        "not json\n",
	"wrong-call-id":  helloReply + `{"id":"x","ok":true}` + "\n",
	"truncated-call": helloReply + `{"id":"c","ok":tr`,
	"refusal":        helloReply + `{"id":"c","ok":false,"error":{"code":"E_JARVIS","message":"refused"}}` + "\n",
}

func main() {
	if len(os.Args) > 2 && os.Args[1] == "--grandchild" {
		grandchild(os.Args[2])
		return
	}
	root := "."
	for i := 1; i < len(os.Args)-1; i++ {
		if os.Args[i] == "--root" {
			root = os.Args[i+1]
		}
	}
	mode, _ := atomicfile.ReadFile(filepath.Join(root, "fake-mode"))
	if f, err := os.OpenFile(filepath.Join(root, "spawns"), os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = f.WriteString("1\n")
		_ = f.Close()
	}
	script := strings.TrimSpace(string(mode))
	if attack(strings.Fields(script)) {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 1<<20)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req struct {
			ID     string          `json:"id"`
			Op     string          `json:"op"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(in.Bytes(), &req); err != nil {
			_ = out.Encode(map[string]any{"id": "", "ok": false, "error": map[string]string{"code": "E_BAD_REQUEST", "message": "bad json"}})
			continue
		}
		switch script {
		case "down":
			fmt.Fprintln(os.Stderr, "jarvis: down")
			os.Exit(1)
		case "silent":
			return
		case "sleep":
			time.Sleep(time.Hour)
			return
		case "bad-request":
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "E_BAD_REQUEST", "message": "unknown field"}})
		case "bank-missing":
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			if req.Op == "jarvis.inputs.put" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"stored": true}})
				continue
			}
			_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{
				"code": "E_JARVIS", "message": "inputs read failed: bank executable is missing",
			}})
		case "echo-secret":
			// A misbehaving serve that puts the submitted text into the error.
			var p struct {
				Value struct {
					Text string `json:"text"`
				} `json:"value"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{
				"code": "E_JARVIS", "message": "refused " + p.Value.Text,
			}})
		case "empty":
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			if req.Op == "jarvis.inputs.list-keys" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"keys": []string{}}})
				continue
			}
			_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "E_JARVIS", "message": "inputs value is not stored"}})
		case "multi":
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			switch req.Op {
			case "jarvis.inputs.put":
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"stored": true}})
			case "jarvis.inputs.list-keys":
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{
					"keys": []string{"given_name", "family_name", "email", "phone", "city", "country", "linkedin", "github", "website"},
				}})
			case "jarvis.inputs.get":
				var p struct {
					Key string `json:"key"`
				}
				_ = json.Unmarshal(req.Params, &p)
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{
					"key": p.Key, "value": map[string]string{"type": "string", "text": "val-" + p.Key},
				}})
			default:
				_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "E_JARVIS", "message": "unknown op"}})
			}
		case "partial-put":
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			if req.Op == "jarvis.inputs.put" {
				var p struct {
					Key   string `json:"key"`
					Value struct {
						Text string `json:"text"`
					} `json:"value"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.Key == "phone" {
					_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{
						"code": "E_JARVIS", "message": "refused " + p.Value.Text,
					}})
					continue
				}
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"stored": true}})
				continue
			}
			_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "E_JARVIS", "message": "unknown op"}})
		default:
			if req.Op == "hello" {
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"protocol": 1}})
				continue
			}
			switch req.Op {
			case "jarvis.inputs.put":
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"stored": true}})
			case "jarvis.inputs.list-keys":
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"keys": []string{"email"}}})
			case "jarvis.inputs.get":
				_ = out.Encode(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{
					"key": "email", "value": map[string]string{"type": "string", "text": "stored-example"},
				}})
			default:
				_ = out.Encode(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "E_JARVIS", "message": "unknown op"}})
			}
		}
	}
}

// attack plays the serves the client's attack tests need, which answer
// without parsing requests, and reports whether script was one of them.
func attack(f []string) bool {
	if len(f) == 0 {
		return false
	}
	arg := func(i int) string {
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	n, _ := strconv.Atoi(arg(1))
	switch f[0] {
	case "canned": // write a fixed reply set, exit without reading stdin
		text, ok := canned[arg(1)]
		if !ok {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString(text)
	case "replies-exit": // both replies, exit without reading stdin
		_, _ = os.Stdout.WriteString(replies)
	case "bigget": // a get reply whose text is n bytes, then exit unread
		_, _ = os.Stdout.WriteString(helloReply + `{"id":"c","ok":true,"result":{"key":"k","value":{"type":"string","text":"`)
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), n))
		_, _ = os.Stdout.WriteString("\"}}}\n")
		if arg(2) == "stderr" {
			_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), 200000))
		}
	case "flood": // n bytes to stderr before ("first") or after the replies
		if arg(2) == "first" {
			_, _ = os.Stderr.Write(bytes.Repeat([]byte("x"), n))
		}
		_, _ = os.Stdout.WriteString(replies)
		if arg(2) != "first" {
			_, _ = os.Stderr.Write(bytes.Repeat([]byte("x"), n))
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "stderr-forever": // no reply, stderr without end
		floodStderr()
	case "replies-then-flood": // replies, then stderr without end, and never exits
		_, _ = os.Stdout.WriteString(replies)
		go floodStderr()
		_, _ = io.Copy(io.Discard, os.Stdin)
		select {}
	case "partial-sleep": // hello and half a call reply, then hang
		_, _ = os.Stdout.WriteString(helloReply + `{"id":"c","ok":tr`)
		time.Sleep(6 * time.Second)
	case "close-stdout-sleep": // stdout closed at once, the process lives on
		_ = os.Stdout.Close()
		time.Sleep(6 * time.Second)
	case "close-stderr-replies": // stderr closed at once, replies still written
		_ = os.Stderr.Close()
		_, _ = os.Stdout.WriteString(replies)
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "close-stdin": // stdin closed unread; "stored" writes a not-stored reply
		_ = os.Stdin.Close()
		if arg(1) == "stored" {
			_, _ = os.Stdout.WriteString(helloReply + `{"id":"c","ok":true,"result":{"stored":false}}` + "\n")
		}
	case "grandchild": // a grandchild that outlives this process holds a pipe
		g := exec.Command(os.Args[0], "--grandchild", arg(1))
		g.Stderr = os.Stderr
		if arg(1) == "sleep-stdout" {
			g.Stdout = os.Stdout
		}
		if err := g.Start(); err != nil {
			os.Exit(3)
		}
		_, _ = os.Stdout.WriteString(replies)
		if arg(1) != "sleep-stdout" {
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
	default:
		return false
	}
	return true
}

// grandchild is the process an attack serve leaves behind holding its pipes.
func grandchild(role string) {
	switch role {
	case "sleep", "sleep-stdout":
		time.Sleep(8 * time.Second)
	case "chatty": // 1000 bytes to stderr every 100 ms for 8 s
		line := bytes.Repeat([]byte("0"), 1000)
		for range 80 {
			_, _ = os.Stderr.Write(line)
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func floodStderr() {
	line := []byte(strings.Repeat("x", 4096))
	for {
		if _, err := os.Stderr.Write(line); err != nil {
			os.Exit(1)
		}
	}
}
