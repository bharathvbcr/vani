package localserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// signalScript is a llama-server that kills itself with a signal: a Unix shell
// script, since Windows has no signals to die by.
func signalScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no signals to die by")
	}
	p := filepath.Join(t.TempDir(), "llama-server")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAttackExitedBeforeReadyVariants(t *testing.T) {
	// A child killed by a signal is a shell script: a Go program catches
	// SIGSEGV and exits with status 2 instead of dying by it.
	for name, tc := range map[string]struct{ mode, script, want string }{
		"exit 0":            {mode: "exit0", want: "exit status 0"},
		"exit 0 with noise": {mode: "noise-exit0", want: "boom"},
		"killed by SIGTERM": {script: "kill -TERM $$; sleep 30", want: "signal: terminated"},
		"killed by SIGSEGV": {script: "kill -SEGV $$; sleep 30", want: "signal: segmentation fault"},
		"exit 255":          {mode: "exit255", want: "exit status 255"},
	} {
		t.Run(name, func(t *testing.T) {
			bin := ""
			if tc.script != "" {
				bin = signalScript(t, tc.script)
			} else {
				bin = fakeBinary(t, tc.mode)
			}
			start := time.Now()
			_, err := Start(context.Background(), Config{Binary: bin, Model: model(t), StartTimeout: time.Minute})
			if err == nil || !strings.Contains(err.Error(), "exited before it was ready") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("took %s", time.Since(start))
			}
		})
	}
}

// A dead child is never taken for ready because something else answers its
// port: waitHealthy checks the exit before it probes.
func TestAttackSquatterOnThePortOfADeadChild(t *testing.T) {
	squat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer squat.Close()
	cmd := exec.Command(fakeBinary(t, "exit0"))
	s := &Server{cmd: cmd, exited: make(chan struct{}), stderr: &capped{limit: 100}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.waitErr = cmd.Wait(); close(s.exited) }()
	<-s.exited
	err := s.waitHealthy(context.Background(), squat.URL+"/health", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited before it was ready") {
		t.Fatalf("a dead child was reported ready (err %v)", err)
	}
}

// Stop and Exited race waitHealthy and waitErr's write under -race.
func TestAttackStopRacesWaitHealthy(t *testing.T) {
	sleeper := fakeBinary(t, "sleep")
	for i := 0; i < 20; i++ {
		cmd := exec.Command(sleeper)
		s := &Server{cmd: cmd, exited: make(chan struct{}), stderr: &capped{limit: 100}}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { s.waitErr = cmd.Wait(); close(s.exited) }()
		var wg sync.WaitGroup
		var herr error
		wg.Add(3)
		go func() {
			defer wg.Done()
			herr = s.waitHealthy(context.Background(), "http://127.0.0.1:1/health", 10*time.Second)
		}()
		go func() { defer wg.Done(); time.Sleep(time.Duration(i) * 20 * time.Millisecond); s.Stop() }()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = s.Exited()
				time.Sleep(time.Millisecond)
			}
		}()
		wg.Wait()
		if herr == nil || !strings.Contains(herr.Error(), "exited before it was ready") {
			t.Fatalf("iteration %d: %v", i, herr)
		}
	}
}
