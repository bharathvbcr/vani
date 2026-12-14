package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const (
	brokerAgentName   = "vani-apply-agent"
	brokerMaxOutBytes = 16 * 1024
)

type brokerRequest struct {
	Op      string `json:"op"`
	Service string `json:"service"`
	Account string `json:"account"`
	Value   string `json:"value,omitempty"`
}

type brokerResponse struct {
	OK     bool   `json:"ok"`
	Value  string `json:"value,omitempty"`
	Exists *bool  `json:"exists,omitempty"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// locateBroker returns the path to the signed Keychain broker binary when
// available as a sibling vani-apply-agent beside the running vani executable
// (inside Vani Apply.app/Contents/Helpers/). Returns "" when no broker is
// present (standalone CLI). Never reads a binary path from environment variables.
func locateBroker() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	cand := filepath.Join(filepath.Dir(exe), brokerAgentName)
	if filepath.IsAbs(cand) && isExecutableFile(cand) {
		return cand
	}
	return ""
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode().Perm()&0o111 != 0
}

// runBroker invokes `<bin> --keychain-broker` passing req on stdin (never in
// argv) and parsing the bounded JSON reply from stdout.
func runBroker(ctx context.Context, bin string, req brokerRequest) (brokerResponse, error) {
	if os.Getenv("VANI_NO_KEYCHAIN") == "1" {
		return brokerResponse{OK: false, Code: "disabled", Error: "Keychain disabled by VANI_NO_KEYCHAIN=1"}, nil
	}
	if !filepath.IsAbs(bin) || !isExecutableFile(bin) {
		return brokerResponse{}, errors.New("invalid broker path")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return brokerResponse{}, errors.New("broker request encode failed")
	}
	// bin is either the sibling vani-apply-agent resolved next to os.Executable()
	// or an explicit test seam from NewWithBroker; never user or env input.
	cmd := exec.CommandContext(ctx, bin, "--keychain-broker") // nosemgrep: go.lang.security.audit.dangerous-exec-command
	cmd.Stdin = bytes.NewReader(payload)
	var stdout bytes.Buffer
	cmd.Stdout = &limitedBuffer{buf: &stdout, max: brokerMaxOutBytes}
	// Discard stderr so no attribute or secret can leak into errors.
	if err := cmd.Run(); err != nil {
		return brokerResponse{}, err
	}
	var resp brokerResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return brokerResponse{}, errors.New("malformed broker reply")
	}
	return resp, nil
}

type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, fmt.Errorf("broker output exceeds %d bytes", l.max)
	}
	return l.buf.Write(p)
}
