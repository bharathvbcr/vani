//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func requireChromeAndPoppler(t *testing.T) {
	t.Helper()
	if !hasChrome() {
		t.Skip("Chrome/Chromium not available")
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext (poppler) not available")
	}
	loadConfig()
}

func testSampleResumeHTML(title string, bulletCount int) string {
	b, err := assets.ReadFile("assets/resume_template.html")
	if err != nil {
		panic(err)
	}
	tmpl := string(b)
	tmpl = strings.ReplaceAll(tmpl, "__PAPER__", "letter")
	tmpl = strings.ReplaceAll(tmpl, "__TITLE__", title)
	tmpl = strings.ReplaceAll(tmpl, "__STYLE_VARS__", "")
	tmpl = strings.ReplaceAll(tmpl, "__MARGIN_TOP__", "0.5")
	tmpl = strings.ReplaceAll(tmpl, "__MARGIN_RIGHT__", "0.5")
	tmpl = strings.ReplaceAll(tmpl, "__MARGIN_BOTTOM__", "0.5")
	tmpl = strings.ReplaceAll(tmpl, "__MARGIN_LEFT__", "0.5")
	tmpl = strings.ReplaceAll(tmpl, "__PAPER_W__", "8.5")

	var body strings.Builder
	body.WriteString(`<header class="top"><h1>` + title + `</h1><div class="namerule"></div><div class="contact"><span>City, ST</span><span>test@example.com</span><span>example.com</span></div></header>`)
	body.WriteString(`<section><h2>EXPERIENCE</h2><div class="entry"><div class="eh"><div class="t"><span class="ttl">Engineer</span>, Example Corp</div><div class="d">2020 -- 2025</div></div><ul>`)
	for i := 0; i < bulletCount; i++ {
		fmt.Fprintf(&body, `<li data-id="%s-b%d"><b>%s Bullet %d:</b> Built distributed systems pipelines across 64 clusters, reducing tail latency by 42%% and saving $1.2M annually across production inference workloads.</li>`, title, i, title, i)
	}
	body.WriteString(`</ul></div></section>`)
	return strings.Replace(tmpl, "__BODY__", body.String(), 1)
}

func testFitSpec(html string, pages int, strict bool) fitSpec {
	return fitSpec{
		HTML:          html,
		Paper:         "letter",
		Pages:         pages,
		Margin:        cfg.Layout.Margin,
		MinLastFill:   cfg.Layout.MinLastFill,
		MinInnerFill:  cfg.Layout.MinInnerFill,
		DensityRanges: cfg.Layout.DensityRanges,
		Strict:        strict,
		OrphanRatio:   cfg.Rules.OrphanRatio,
		MaxLines:      cfg.Rules.MaxLines,
	}
}

func TestWorkerSocketAndDirPermissions(t *testing.T) {
	baseDir := t.TempDir()
	srv, err := startChromeWorkerServer(baseDir, 5*time.Second, 2)
	if err != nil {
		t.Fatalf("startChromeWorkerServer: %v", err)
	}
	defer srv.shutdown()

	dirInfo, err := os.Lstat(filepath.Dir(srv.sockPath))
	if err != nil {
		t.Fatalf("stat worker dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("worker dir perm = %04o, want 0700", got)
	}
	sockInfo, err := os.Lstat(srv.sockPath)
	if err != nil {
		t.Fatalf("stat worker socket: %v", err)
	}
	if got := sockInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("worker socket perm = %04o, want 0600", got)
	}
	if sockInfo.Mode()&os.ModeSocket == 0 {
		t.Fatalf("%s is not a Unix domain socket", srv.sockPath)
	}
}

func TestWorkerSequentialReuseSameChromePID(t *testing.T) {
	requireChromeAndPoppler(t)

	baseDir := t.TempDir()
	srv, err := startChromeWorkerServer(baseDir, 10*time.Second, 3)
	if err != nil {
		t.Fatalf("startChromeWorkerServer: %v", err)
	}
	defer srv.shutdown()

	html := testSampleResumeHTML("SEQ", 12)
	spec := testFitSpec(html, 1, true)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	r1, err := fitViaWorker(ctx, baseDir, spec)
	if err != nil {
		t.Fatalf("first fitViaWorker: %v", err)
	}
	r2, err := fitViaWorker(ctx, baseDir, spec)
	if err != nil {
		t.Fatalf("second fitViaWorker: %v", err)
	}
	if r1.ChromePID == 0 || r1.ChromePID != r2.ChromePID {
		t.Fatalf("expected same Chrome PID across sequential fits, got %d then %d", r1.ChromePID, r2.ChromePID)
	}
	if r1.BrowserContextID == "" || r2.BrowserContextID == "" || r1.BrowserContextID == r2.BrowserContextID {
		t.Fatalf("expected distinct disposable BrowserContext IDs, got %q and %q", r1.BrowserContextID, r2.BrowserContextID)
	}
	if r1.Report.Status != r2.Report.Status || r1.Report.Pages != r2.Report.Pages {
		t.Fatalf("reports differed: %+v vs %+v", r1.Report, r2.Report)
	}

	// Verify temporary Chrome profile directory uses 0700 permissions.
	_, profDir := srv.currentBrowserInfo()
	if profDir == "" {
		t.Fatal("expected non-empty Chrome profile dir")
	}
	pi, err := os.Stat(profDir)
	if err != nil {
		t.Fatalf("stat profile dir: %v", err)
	}
	if got := pi.Mode().Perm(); got != 0o700 {
		t.Fatalf("Chrome profile dir perm = %04o, want 0700", got)
	}
}

func TestWorkerConcurrentFitsIsolatedBrowserContexts(t *testing.T) {
	requireChromeAndPoppler(t)

	baseDir := t.TempDir()
	srv, err := startChromeWorkerServer(baseDir, 15*time.Second, 3)
	if err != nil {
		t.Fatalf("startChromeWorkerServer: %v", err)
	}
	defer srv.shutdown()

	specA := testFitSpec(testSampleResumeHTML("ALICE", 10), 1, true)
	specB := testFitSpec(testSampleResumeHTML("BOB", 45), 1, true) // overflows 1 page (status 2)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var resA, resB cdpFitResult
	var errA, errB error

	wg.Add(2)
	go func() {
		defer wg.Done()
		resA, errA = fitViaWorker(ctx, baseDir, specA)
	}()
	go func() {
		defer wg.Done()
		resB, errB = fitViaWorker(ctx, baseDir, specB)
	}()
	wg.Wait()

	if errA != nil {
		t.Fatalf("concurrent fit A failed: %v", errA)
	}
	if errB != nil {
		t.Fatalf("concurrent fit B failed: %v", errB)
	}
	if resA.ChromePID == 0 || resA.ChromePID != resB.ChromePID {
		t.Fatalf("expected shared Chrome PID, got A=%d B=%d", resA.ChromePID, resB.ChromePID)
	}
	if resA.BrowserContextID == "" || resB.BrowserContextID == "" || resA.BrowserContextID == resB.BrowserContextID {
		t.Fatalf("expected distinct BrowserContext IDs, got A=%q B=%q", resA.BrowserContextID, resB.BrowserContextID)
	}
	// Verify no cross-request contamination in verdicts or bullet IDs.
	if resB.Report.Status != 2 {
		t.Fatalf("expected OVERFLOW (2) for BOB, got status=%d advice=%q", resB.Report.Status, resB.Report.Advice)
	}
	if len(resA.Report.Bullets) != 10 {
		t.Fatalf("ALICE bullets = %d, want 10", len(resA.Report.Bullets))
	}
	for _, b := range resA.Report.Bullets {
		if !strings.HasPrefix(b.ID, "ALICE-") {
			t.Fatalf("cross-request contamination in ALICE bullets: %+v", b)
		}
	}
	if len(resB.Report.Bullets) != 45 {
		t.Fatalf("BOB bullets = %d, want 45", len(resB.Report.Bullets))
	}
	for _, b := range resB.Report.Bullets {
		if !strings.HasPrefix(b.ID, "BOB-") {
			t.Fatalf("cross-request contamination in BOB bullets: %+v", b)
		}
	}
}

func TestWorkerCrashRecoveryWhenChromeKilled(t *testing.T) {
	requireChromeAndPoppler(t)

	baseDir := t.TempDir()
	srv, err := startChromeWorkerServer(baseDir, 15*time.Second, 2)
	if err != nil {
		t.Fatalf("startChromeWorkerServer: %v", err)
	}
	defer srv.shutdown()

	spec := testFitSpec(testSampleResumeHTML("CRASH", 12), 1, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Warm up Chrome first.
	r1, err := fitViaWorker(ctx, baseDir, spec)
	if err != nil {
		t.Fatalf("warmup fit: %v", err)
	}
	oldPID := r1.ChromePID
	if oldPID == 0 {
		t.Fatal("expected non-zero Chrome PID")
	}

	// Kill Chrome's process group abruptly (simulating mid-session crash),
	// then immediately issue another fit; the worker must recover cleanly
	// without hanging.
	_ = syscall.Kill(-oldPID, syscall.SIGKILL)
	time.Sleep(100 * time.Millisecond)

	r2, err := fitViaWorker(ctx, baseDir, spec)
	if err != nil {
		t.Fatalf("fit after Chrome crash failed: %v", err)
	}
	if r2.ChromePID == 0 || r2.ChromePID == oldPID {
		t.Fatalf("expected new Chrome PID after crash recovery, got %d (old %d)", r2.ChromePID, oldPID)
	}
	if len(r2.PDF) == 0 || r2.Report.Pages == 0 {
		t.Fatalf("invalid result after crash recovery: %+v", r2.Report)
	}
}

func TestWorkerIdleShutdownCleansUpChromeAndProfile(t *testing.T) {
	requireChromeAndPoppler(t)

	baseDir := t.TempDir()
	srv, err := startChromeWorkerServer(baseDir, 400*time.Millisecond, 2)
	if err != nil {
		t.Fatalf("startChromeWorkerServer: %v", err)
	}

	spec := testFitSpec(testSampleResumeHTML("IDLE", 8), 1, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := fitViaWorker(ctx, baseDir, spec)
	if err != nil {
		t.Fatalf("fitViaWorker: %v", err)
	}
	chromePID := res.ChromePID
	_, profDir := srv.currentBrowserInfo()
	if chromePID == 0 || profDir == "" {
		t.Fatalf("expected chromePID and profDir, got pid=%d prof=%q", chromePID, profDir)
	}

	// Wait for idle timeout to trigger clean shutdown.
	select {
	case <-srv.doneCh:
	case <-time.After(10 * time.Second):
		srv.shutdown()
		t.Fatal("worker did not exit after idle timeout")
	}
	srv.wait()

	// Socket file must be removed.
	if _, err := os.Stat(srv.sockPath); !os.IsNotExist(err) {
		t.Errorf("socket %s still exists after idle shutdown: %v", srv.sockPath, err)
	}
	// Temporary Chrome profile directory must be deleted.
	if _, err := os.Stat(profDir); !os.IsNotExist(err) {
		t.Errorf("profile dir %s still exists after idle shutdown: %v", profDir, err)
	}
	// Chrome process group must be gone (ESRCH).
	if err := syscall.Kill(-chromePID, 0); err != syscall.ESRCH {
		t.Errorf("Chrome process group %d still alive after idle shutdown: err=%v", chromePID, err)
	}
}

func TestDetachedWorkerSpawnAndCLIFitFallback(t *testing.T) {
	requireChromeAndPoppler(t)

	// Build a real rkb binary to test detached worker spawning via `rkb fit`.
	binDir := t.TempDir()
	rkbBin := filepath.Join(binDir, "rkb")
	buildCmd := exec.Command("go", "build", "-o", rkbBin, ".")
	buildCmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build rkb: %v\n%s", err, out)
	}

	workDir := t.TempDir()
	htmlPath := filepath.Join(workDir, "resume.html")
	if err := os.WriteFile(htmlPath, []byte(testSampleResumeHTML("CLI", 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	workerDir := t.TempDir()
	pdf1 := filepath.Join(workDir, "out1.pdf")
	rep1 := filepath.Join(workDir, "rep1.json")
	pdf2 := filepath.Join(workDir, "out2.pdf")
	rep2 := filepath.Join(workDir, "rep2.json")

	env := append(os.Environ(), "RKB_CHROME_IDLE_TIMEOUT=2s")

	runFit := func(outPDF, outRep, wDir string) FitReport {
		cmd := exec.Command(rkbBin, "fit", htmlPath, "--pages", "1", "--strict", "--out", outPDF, "--report", outRep, "--worker-dir", wDir)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() > 6 {
				t.Fatalf("rkb fit failed: %v\n%s", err, out)
			}
		}
		raw, rerr := os.ReadFile(outRep)
		if rerr != nil {
			t.Fatalf("read report %s: %v\noutput: %s", outRep, rerr, out)
		}
		var rep FitReport
		if uerr := json.Unmarshal(raw, &rep); uerr != nil {
			t.Fatalf("unmarshal report: %v", uerr)
		}
		return rep
	}

	// First call spawns detached worker; ping to capture Chrome PID.
	r1 := runFit(pdf1, rep1, workerDir)
	_, sockPath, _, err := resolveWorkerPaths(workerDir)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := pingWorker(sockPath)
	if err != nil || !p1.OK || p1.ChromePID == 0 {
		t.Fatalf("expected warm worker after first CLI fit: resp=%+v err=%v", p1, err)
	}

	// Second call reuses the exact same Chrome PID.
	r2 := runFit(pdf2, rep2, workerDir)
	p2, err := pingWorker(sockPath)
	if err != nil || !p2.OK || p2.ChromePID != p1.ChromePID {
		t.Fatalf("expected same Chrome PID on second CLI fit: p1=%+v p2=%+v err=%v", p1, p2, err)
	}
	if r1.Status != r2.Status || r1.Pages != r2.Pages {
		t.Fatalf("CLI reports differed: %+v vs %+v", r1, r2)
	}

	// Fallback test: pass an unwritable path as --worker-dir; rkb fit must
	// still succeed via one-shot CDP fallback.
	badWorkerDir := filepath.Join(workDir, "not-a-dir")
	if err := os.WriteFile(badWorkerDir, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	pdf3 := filepath.Join(workDir, "out3.pdf")
	rep3 := filepath.Join(workDir, "rep3.json")
	r3 := runFit(pdf3, rep3, badWorkerDir)
	if r3.Pages != r1.Pages || r3.Status != r1.Status {
		t.Fatalf("fallback report differed: %+v vs %+v", r3, r1)
	}

	// Shut down the detached worker cleanly so it doesn't linger.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = callWorker(ctx, sockPath, workerRequest{Op: "shutdown"})
}
