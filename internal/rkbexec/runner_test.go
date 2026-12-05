package rkbexec

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExecRunnerReportsExitCodeAndBothStreams(t *testing.T) {
	out, err := ExecRunner{}.Run(context.Background(), Command{Path: fake(t, "streams"), Env: []string{}}, 5*time.Second)
	if err != nil || out.Exit != 3 || strings.TrimSpace(out.Stdout) != "out" || strings.TrimSpace(out.Stderr) != "err" {
		t.Fatalf("out = %+v err = %v", out, err)
	}
	out, err = ExecRunner{}.Run(context.Background(), Command{Path: fake(t, "exit0"), Env: []string{}}, 5*time.Second)
	if err != nil || out.Exit != 0 {
		t.Fatalf("out = %+v err = %v", out, err)
	}
}

func TestExecRunnerPassesOnlyTheEnvironmentItIsGiven(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "secret-value")
	out, err := ExecRunner{}.Run(context.Background(), Command{Path: fake(t, "env"), Env: []string{"ONLY=this"}}, 5*time.Second)
	want := "ONLY=this"
	if runtime.GOOS == "windows" {
		// os/exec adds SYSTEMROOT to a child's environment on Windows.
		want += "\nSYSTEMROOT=" + os.Getenv("SYSTEMROOT")
	}
	if err != nil || strings.TrimSpace(strings.ReplaceAll(out.Stdout, "\r", "")) != want {
		t.Fatalf("env = %q err = %v", out.Stdout, err)
	}
}

func TestExecRunnerBoundsTimeAndOutput(t *testing.T) {
	start := time.Now()
	_, err := ExecRunner{}.Run(context.Background(), Command{Path: fake(t, "sleep"), Env: []string{}}, 150*time.Millisecond)
	if !errors.Is(err, ErrStepTimeout) || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
	out, err := ExecRunner{}.Run(context.Background(), Command{Path: fake(t, "yes"), Env: []string{}}, 300*time.Millisecond)
	if !errors.Is(err, ErrStepTimeout) {
		t.Fatalf("err = %v", err)
	}
	if len(out.Stdout) > MaxOutput {
		t.Fatalf("captured %d bytes, cap %d", len(out.Stdout), MaxOutput)
	}
}

func TestExecRunnerPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := ExecRunner{}.Run(ctx, Command{Path: fake(t, "sleep"), Env: []string{}}, time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExecRunnerMissingBinaryIsAnErrorNotAnExitCode(t *testing.T) {
	_, err := ExecRunner{}.Run(context.Background(), Command{Path: "/no/such/rkb", Env: []string{}}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "/no/such/rkb") {
		t.Fatalf("err = %v", err)
	}
}
