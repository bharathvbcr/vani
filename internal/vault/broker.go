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
	"strings"
)

const (
	brokerEnvVar      = "VANI_KEYCHAIN_BROKER"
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
// available: first VANI_KEYCHAIN_BROKER (test/deployment seam), then a sibling
// vani-apply-agent beside the running vani executable (inside Vani Apply.app/
// Contents/Helpers/). Returns "" when no broker is present (standalone CLI).
func locateBroker() string {
	if env := strings.TrimSpace(os.Getenv(brokerEnvVar)); env != "" {
		if isExecutableFile(env) {
			return env
		}
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	cand := filepath.Join(filepath.Dir(exe), brokerAgentName)
	if isExecutableFile(cand) {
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
	payload, err := json.Marshal(req)
	if err != nil {
		return brokerResponse{}, errors.New("broker request encode failed")
	}
	cmd := exec.CommandContext(ctx, bin, "--keychain-broker")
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
