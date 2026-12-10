package main

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultWorkerIdleTimeout = 5 * time.Minute
	defaultWorkerMaxTabs     = 3
)

type workerRequest struct {
	Op        string   `json:"op"` // "ping" | "fit" | "shutdown"
	Spec      *fitSpec `json:"spec,omitempty"`
	TimeoutMS int64    `json:"timeout_ms,omitempty"`
}

type workerResponse struct {
	OK               bool       `json:"ok"`
	Error            string     `json:"error,omitempty"`
	WorkerPID        int        `json:"worker_pid,omitempty"`
	ChromePID        int        `json:"chrome_pid,omitempty"`
	ProfileDir       string     `json:"profile_dir,omitempty"`
	BrowserContextID string     `json:"browser_context_id,omitempty"`
	Report           *FitReport `json:"report,omitempty"`
	PDFBase64        string     `json:"pdf_base64,omitempty"`
	FinalHTML        string     `json:"final_html,omitempty"`
}

func defaultWorkerDir() string {
	if d := strings.TrimSpace(os.Getenv("RKB_CHROME_WORKER_DIR")); d != "" {
		return d
	}
	return os.TempDir()
}

func defaultIdleTimeout() time.Duration {
	if v := strings.TrimSpace(os.Getenv("RKB_CHROME_IDLE_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultWorkerIdleTimeout
}

func defaultMaxTabs() int {
	if v := strings.TrimSpace(os.Getenv("RKB_CHROME_MAX_TABS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 16 {
			return n
		}
	}
	return defaultWorkerMaxTabs
}
