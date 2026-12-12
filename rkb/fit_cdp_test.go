//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCDPStubHelper acts as a fake Chrome binary speaking NUL-delimited CDP over
// fd 3 (read) and fd 4 (write) when RKB_CDP_STUB=1.
func TestCDPStubHelper(t *testing.T) {
	if os.Getenv("RKB_CDP_STUB") != "1" {
		return
	}
	if logPath := os.Getenv("RKB_CDP_SPAWN_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
		}
	}
	mode := os.Getenv("RKB_CDP_MODE")
	if mode == "hang" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}

	in := os.NewFile(3, "cdp-in")
	out := os.NewFile(4, "cdp-out")
	r := bufio.NewReader(in)

	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			os.Exit(2)
		}
		_, _ = out.Write(append(b, 0))
	}

	reFS := regexp.MustCompile(`"--fs"\s*:\s*"([0-9.]+)pt"`)
	currentFS := "10.000"

	for {
		frame, err := readNullFrame(r, maxCDPFrameBytes)
		if err != nil {
			if err == io.EOF {
				os.Exit(0)
			}
			os.Exit(1)
		}
		var req struct {
			ID        int64          `json:"id"`
			Method    string         `json:"method"`
			Params    jsontext.Value `json:"params"`
			SessionID string         `json:"sessionId"`
		}
		if err := json.Unmarshal(frame, &req); err != nil {
			continue
		}
		switch req.Method {
		case "Target.createTarget":
			send(map[string]any{"id": req.ID, "result": map[string]any{"targetId": "stub-target-1"}})
		case "Target.attachToTarget":
			send(map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "stub-session-1"}})
		case "Page.enable", "Page.setLifecycleEventsEnabled":
			send(map[string]any{"id": req.ID, "result": map[string]any{}})
		case "Page.navigate":
			if mode == "stale_load" {
				// Emit a stale about:blank load event first; Navigate must ignore it
				// and wait for loader-resume-1.
				send(map[string]any{
					"method":    "Page.lifecycleEvent",
					"sessionId": req.SessionID,
					"params":    map[string]any{"frameId": "frame-1", "loaderId": "loader-about-blank", "name": "load"},
				})
				send(map[string]any{"method": "Page.loadEventFired", "sessionId": req.SessionID, "params": map[string]any{"timestamp": 0.5}})
				send(map[string]any{"id": req.ID, "result": map[string]any{"frameId": "frame-1", "loaderId": "loader-resume-1"}})
				time.Sleep(150 * time.Millisecond)
				send(map[string]any{
					"method":    "Page.lifecycleEvent",
					"sessionId": req.SessionID,
					"params":    map[string]any{"frameId": "frame-1", "loaderId": "loader-resume-1", "name": "load"},
				})
			} else {
				send(map[string]any{
					"method":    "Page.lifecycleEvent",
					"sessionId": req.SessionID,
					"params":    map[string]any{"frameId": "frame-1", "loaderId": "loader-resume-1", "name": "load"},
				})
				send(map[string]any{"method": "Page.loadEventFired", "sessionId": req.SessionID, "params": map[string]any{"timestamp": 1.0}})
				send(map[string]any{"id": req.ID, "result": map[string]any{"frameId": "frame-1", "loaderId": "loader-resume-1"}})
			}
		case "Runtime.evaluate":
			var p struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(req.Params, &p)
			switch {
			case strings.Contains(p.Expression, "document.fonts"):
				send(map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"type": "boolean", "value": true}}})
			case strings.Contains(p.Expression, "setProperty"):
				if m := reFS.FindStringSubmatch(p.Expression); m != nil {
					currentFS = m[1]
				}
				send(map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"type": "boolean", "value": true}}})
			case strings.Contains(p.Expression, "querySelectorAll('li')"):
				if mode == "measure_fail" {
					send(map[string]any{
						"id": req.ID,
						"result": map[string]any{
							"exceptionDetails": map[string]any{"text": "simulated measure error"},
						},
					})
				} else {
					metrics := `[{"id":"b1","text":"Sample bullet","lines":2,"last_line_fill":0.85}]`
					send(map[string]any{
						"id": req.ID,
						"result": map[string]any{
							"result": map[string]any{"type": "string", "value": metrics},
						},
					})
				}
			default:
				send(map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"type": "undefined"}}})
			}
		case "Page.printToPDF":
			if mode == "crash_on_pdf" {
				_, _ = fmt.Fprintln(os.Stderr, "simulated renderer crash")
				os.Exit(1)
			}
			// Encode the active --fs into the fake PDF payload so fake pdftotext can compute page count/fill.
			pdfPayload := "%PDF-1.4\n%FS=" + currentFS + "\n%%EOF\n"
			send(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"data": base64.StdEncoding.EncodeToString([]byte(pdfPayload)),
				},
			})
		case "Browser.close":
			send(map[string]any{"id": req.ID, "result": map[string]any{}})
			os.Exit(0)
		default:
			send(map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	}
}

type cdpHarness struct {
	dir          string
	htmlPath     string
	pdfOut       string
	chromeLog    string
	pdftotextLog string
}

func setupCDPHarness(t *testing.T, mode string) cdpHarness {
	t.Helper()
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	chromeLog := filepath.Join(dir, "chrome.log")
	pdfLog := filepath.Join(dir, "pdftotext.log")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	chromeStub := filepath.Join(binDir, "fake-chrome")
	chromeScript := fmt.Sprintf("#!/bin/sh\nexport RKB_CDP_STUB=1\nexport RKB_CDP_MODE=%q\nexport RKB_CDP_SPAWN_LOG=%q\nexec %q -test.run='^TestCDPStubHelper$'\n",
		mode, chromeLog, self)
	if err := os.WriteFile(chromeStub, []byte(chromeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake pdftotext parses %FS=<val> from the fake PDF and emits bbox XML matching the mode.
	pdfStub := filepath.Join(binDir, "pdftotext")
	pdfScript := fmt.Sprintf(`#!/bin/sh
echo "$2" >> %q
fs=$(grep -o 'FS=[0-9.]*' "$2" | head -n1 | cut -d= -f2)
mode=%q
emit_page() {
  echo '<page width="612.0" height="792.0"><word xMin="36.0" yMin="36.0" xMax="100.0" yMax="'"$1"'">word</word></page>'
}
case "$mode" in
  overflow)
    emit_page 750.0
    emit_page 750.0
    emit_page 200.0
    ;;
  fit_at_1|measure_fail)
    emit_page 745.0
    emit_page 742.0
    ;;
  *)
    # Fits on 2 pages when fs <= 10.050, overflows to 3 pages above that.
    awk -v fs="${fs:-10.0}" 'BEGIN {
      if (fs <= 10.050) {
        print "<page width=\"612.0\" height=\"792.0\"><word xMin=\"36.0\" yMin=\"36.0\" xMax=\"100.0\" yMax=\"745.0\">w1</word></page>"
        print "<page width=\"612.0\" height=\"792.0\"><word xMin=\"36.0\" yMin=\"36.0\" xMax=\"100.0\" yMax=\"742.0\">w2</word></page>"
      } else {
        print "<page width=\"612.0\" height=\"792.0\"><word xMin=\"36.0\" yMin=\"36.0\" xMax=\"100.0\" yMax=\"750.0\">w1</word></page>"
        print "<page width=\"612.0\" height=\"792.0\"><word xMin=\"36.0\" yMin=\"36.0\" xMax=\"100.0\" yMax=\"750.0\">w2</word></page>"
        print "<page width=\"612.0\" height=\"792.0\"><word xMin=\"36.0\" yMin=\"36.0\" xMax=\"100.0\" yMax=\"200.0\">w3</word></page>"
      }
    }'
    ;;
esac
`, pdfLog, mode)
	if err := os.WriteFile(pdfStub, []byte(pdfScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("RKB_CHROME", chromeStub)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	htmlPath := filepath.Join(dir, "resume.html")
	htmlSrc := `<!doctype html><html><head><meta name="rkb-paper" content="letter"></head><body><ul><li data-id="b1">Sample bullet</li></ul></body></html>`
	if err := os.WriteFile(htmlPath, []byte(htmlSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	return cdpHarness{
		dir:          dir,
		htmlPath:     htmlPath,
		pdfOut:       filepath.Join(dir, "out.pdf"),
		chromeLog:    chromeLog,
		pdftotextLog: pdfLog,
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

func TestFitCDPSingleSessionBinarySearch(t *testing.T) {
	h := setupCDPHarness(t, "normal")
	rep := fit(h.htmlPath, h.pdfOut, 2, true, false)
	if rep.Status != 0 {
		t.Fatalf("expected status 0, got %d (%s)", rep.Status, rep.Advice)
	}
	if got := countLines(t, h.chromeLog); got != 1 {
		t.Errorf("expected exactly 1 Chrome spawn, got %d", got)
	}
	if got := countLines(t, h.pdftotextLog); got < 3 || got > 12 {
		t.Errorf("expected 3..12 pdftotext calls during binary search, got %d", got)
	}
	if rep.Density <= 0 {
		t.Errorf("expected positive converged density tBest, got %v", rep.Density)
	}
	fs, err := strconv.ParseFloat(strings.TrimSuffix(rep.Vars["--fs"], "pt"), 64)
	if err != nil {
		t.Fatalf("parse --fs %q: %v", rep.Vars["--fs"], err)
	}
	if fs < 10.045 || fs > 10.050 {
		t.Errorf("expected --fs near max fitting threshold (10.045..10.050pt), got %.3fpt (t=%.4f)", fs, rep.Density)
	}
	if len(rep.Bullets) != 1 || rep.Bullets[0].ID != "b1" {
		t.Errorf("expected in-session bullet metrics, got %+v", rep.Bullets)
	}
	finalHTML, err := os.ReadFile(rep.HTML)
	if err != nil {
		t.Fatalf("read final HTML: %v", err)
	}
	if !strings.Contains(string(finalHTML), `<style id="fit">`) {
		t.Errorf("final HTML missing <style id=\"fit\"> block")
	}
	if !fileExists(h.pdfOut) {
		t.Errorf("expected output PDF at %s", h.pdfOut)
	}
}

func TestFitCDPOverflowExitsEarly(t *testing.T) {
	h := setupCDPHarness(t, "overflow")
	rep := fit(h.htmlPath, h.pdfOut, 2, true, false)
	if rep.Status != 2 {
		t.Fatalf("expected OVERFLOW status 2, got %d (%s)", rep.Status, rep.Advice)
	}
	if got := countLines(t, h.chromeLog); got != 1 {
		t.Errorf("expected 1 Chrome spawn on OVERFLOW, got %d", got)
	}
	if got := countLines(t, h.pdftotextLog); got != 1 {
		t.Errorf("expected 1 pdftotext call on OVERFLOW (t=1 must not be rendered), got %d", got)
	}
}

func TestFitCDPFittingT1SkipsBinarySearch(t *testing.T) {
	h := setupCDPHarness(t, "fit_at_1")
	rep := fit(h.htmlPath, h.pdfOut, 2, true, false)
	if rep.Status != 0 {
		t.Fatalf("expected status 0 when t=1 fits, got %d (%s)", rep.Status, rep.Advice)
	}
	if rep.Density != 1.0 {
		t.Errorf("expected density 1.0 when t=1 fits, got %v", rep.Density)
	}
	if got := countLines(t, h.chromeLog); got != 1 {
		t.Errorf("expected 1 Chrome spawn, got %d", got)
	}
	if got := countLines(t, h.pdftotextLog); got != 2 {
		t.Errorf("expected 2 pdftotext calls (t=0 and t=1, 0 binary search steps), got %d", got)
	}
}

func TestFitCDPEarlyStopOnDuplicateDensityVars(t *testing.T) {
	h := setupCDPHarness(t, "normal")
	origRanges := cfg.Layout.DensityRanges
	cfg.Layout.DensityRanges = map[string][3]interface{}{
		// Narrow range: 10.049 -> 10.052 has only 4 distinct %.3f values, so binary search
		// must stop well before 10 iterations once mid formats identically to lo or hi.
		"--fs": {10.049, 10.052, "pt"},
		"--lh": {1.200, 1.200, ""},
	}
	t.Cleanup(func() { cfg.Layout.DensityRanges = origRanges })

	// Verify binarySearchDensity itself terminates early on duplicate formatted
	// densityVars rather than running all 10 iterations against the render cache.
	_, steps := binarySearchDensity(0.0, 1.0, 10, func(mid float64) bool {
		fs, _ := strconv.ParseFloat(strings.TrimSuffix(densityVars(mid)["--fs"], "pt"), 64)
		return fs <= 10.050
	})
	if steps >= 5 {
		t.Errorf("expected binarySearchDensity to break early on narrow range, ran %d steps", steps)
	}

	rep := fit(h.htmlPath, h.pdfOut, 2, true, false)
	if rep.Status != 0 {
		t.Fatalf("expected status 0, got %d (%s)", rep.Status, rep.Advice)
	}
	if got := countLines(t, h.chromeLog); got != 1 {
		t.Errorf("expected 1 Chrome spawn, got %d", got)
	}
	// t=0, t=1, plus at most 2-3 unique midpoints before colliding with lo/hi.
	if got := countLines(t, h.pdftotextLog); got >= 8 {
		t.Errorf("expected binary search to stop early on duplicate densityVars, got %d pdftotext calls", got)
	}
}

func TestFitCDPMeasureFailureUnderStrictReturnsUnmeasured(t *testing.T) {
	h := setupCDPHarness(t, "measure_fail")
	rep := fit(h.htmlPath, h.pdfOut, 2, true, false)
	if rep.Status != 6 {
		t.Fatalf("expected UNMEASURED status 6 under --strict, got %d (%s)", rep.Status, rep.Advice)
	}
	if !strings.Contains(rep.Advice, "UNMEASURED") {
		t.Errorf("expected UNMEASURED in advice, got %q", rep.Advice)
	}
	if got := countLines(t, h.chromeLog); got != 1 {
		t.Errorf("expected 1 Chrome spawn, got %d", got)
	}
}

func TestCDPSessionTimeoutAndCrash(t *testing.T) {
	t.Run("hang is bounded by timeoutChrome", func(t *testing.T) {
		orig := timeoutChrome
		timeoutChrome = 400 * time.Millisecond
		t.Cleanup(func() { timeoutChrome = orig })

		setupCDPHarness(t, "hang")
		start := time.Now()
		_, err := startCDPSession()
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected timeout error from hung CDP Chrome")
		}
		if !strings.Contains(err.Error(), "did not finish within") {
			t.Errorf("expected timeout message, got %v", err)
		}
		if elapsed > 5*time.Second {
			t.Errorf("hung CDP Chrome took too long to abort: %s", elapsed)
		}
	})

	t.Run("mid-fit crash fails cleanly without hanging", func(t *testing.T) {
		h := setupCDPHarness(t, "crash_on_pdf")
		sess, err := startCDPSession()
		if err != nil {
			t.Fatalf("startCDPSession: %v", err)
		}
		defer func() { _ = sess.Close() }()
		if err := sess.Navigate(h.htmlPath); err != nil {
			t.Fatalf("Navigate: %v", err)
		}
		start := time.Now()
		err = sess.PrintToPDF(h.pdfOut)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected error when Chrome crashes on printToPDF")
		}
		if elapsed > 5*time.Second {
			t.Errorf("crashed Chrome took too long to return error: %s", elapsed)
		}
		if !strings.Contains(err.Error(), "pipe closed") && !strings.Contains(err.Error(), "simulated renderer crash") {
			t.Errorf("expected clear pipe/crash error, got %v", err)
		}
	})
}

func TestDensityKeyDeterministic(t *testing.T) {
	a := map[string]string{"--lh": "1.200", "--fs": "10.000pt"}
	b := map[string]string{"--fs": "10.000pt", "--lh": "1.200"}
	if densityKey(a) != densityKey(b) {
		t.Fatalf("densityKey not deterministic: %q vs %q", densityKey(a), densityKey(b))
	}
	c := map[string]string{"--fs": strconv.FormatFloat(10.001, 'f', 3, 64) + "pt", "--lh": "1.200"}
	if densityKey(a) == densityKey(c) {
		t.Fatalf("distinct vars produced same key: %q", densityKey(a))
	}
}

func TestCDPStaleLoadEventIgnored(t *testing.T) {
	h := setupCDPHarness(t, "stale_load")
	sess, err := startCDPSession()
	if err != nil {
		t.Fatalf("startCDPSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	start := time.Now()
	if err := sess.Navigate(h.htmlPath); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 120*time.Millisecond {
		t.Errorf("Navigate returned too quickly (%s); stale about:blank load event was not ignored", elapsed)
	}
}

func TestCDPMalformedAndOversizedFrames(t *testing.T) {
	t.Run("readNullFrame rejects oversized frame", func(t *testing.T) {
		r := bufio.NewReader(bytes.NewReader(append(bytes.Repeat([]byte("a"), 64), 0)))
		if _, err := readNullFrame(r, 32); err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected oversized frame error, got %v", err)
		}
	})

	t.Run("readLoop ignores malformed JSON then fails pending calls on oversized frame", func(t *testing.T) {
		inR, inW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			_ = inR.Close()
			_ = inW.Close()
			t.Fatal(err)
		}
		defer func() {
			_ = inR.Close()
			_ = inW.Close()
			_ = outR.Close()
			_ = outW.Close()
		}()

		s := &cdpSession{
			writePipe:     outW,
			readPipe:      inR,
			stderr:        &cappedBuffer{max: maxCDPStderrBytes},
			pending:       make(map[int64]chan cdpResponse),
			loadEvents:    make(chan struct{}, 1),
			loadedLoaders: make(map[string]struct{}),
			loadSignal:    make(chan struct{}, 1),
			readDone:      make(chan struct{}),
		}
		go s.readLoop()

		// Drain outgoing requests on outR and reply: first send malformed JSON followed
		// by a valid response for call 1; for call 2 send an oversized frame.
		go func() {
			rr := bufio.NewReader(outR)
			for i := 0; i < 2; i++ {
				frame, err := readNullFrame(rr, 1<<20)
				if err != nil {
					return
				}
				var req struct {
					ID int64 `json:"id"`
				}
				_ = json.Unmarshal(frame, &req)
				if i == 0 {
					_, _ = inW.Write([]byte("{not valid json\x00"))
					resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
					_, _ = inW.Write(append(resp, 0))
				} else {
					// Exceed maxCDPFrameBytes without NUL so readNullFrame fails the session.
					chunk := bytes.Repeat([]byte("x"), 1<<20)
					for written := 0; written <= maxCDPFrameBytes; written += len(chunk) {
						if _, err := inW.Write(chunk); err != nil {
							return
						}
					}
					_, _ = inW.Write([]byte{0})
				}
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		var okRes struct {
			OK bool `json:"ok"`
		}
		if err := s.call(ctx, "", "Test.ping", nil, &okRes); err != nil {
			t.Fatalf("expected malformed frame to be skipped and valid response to succeed, got %v", err)
		}
		if !okRes.OK {
			t.Fatalf("expected ok=true, got %+v", okRes)
		}

		err = s.call(ctx, "", "Test.oversized", nil, nil)
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected oversized frame error on pending call, got %v", err)
		}
		<-s.readDone
	})
}

func TestCDPRealChromeSetDensityVarsAndNavigate(t *testing.T) {
	if _, err := chromePath(); err != nil {
		t.Skipf("real Chrome unavailable: %v", err)
	}
	dir := t.TempDir()
	htmlPath := filepath.Join(dir, "resume.html")
	htmlSrc := `<!doctype html><html><head><meta name="rkb-paper" content="letter"><style id="fit">:root { --fs: 9.000pt; }</style><style>:root { --fs: 10.000pt; } body { font-size: var(--fs); }</style></head><body><ul><li data-id="b1">Sample bullet for real Chrome CDP verification</li></ul></body></html>`
	if err := os.WriteFile(htmlPath, []byte(htmlSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := startCDPSession()
	if err != nil {
		// Ubuntu 23.10+ (the hosted Linux runner) restricts unprivileged user namespaces, so a
		// non-root Chrome aborts with "No usable sandbox". rkb keeps the sandbox on for non-root
		// users by design (chromeCDPArgs), so this host cannot run the check at all: skip, never pass.
		if strings.Contains(err.Error(), "No usable sandbox") {
			t.Skipf("real Chrome cannot start its sandbox on this host: %v", err)
		}
		t.Fatalf("startCDPSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if err := sess.Navigate(htmlPath); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if err := sess.SetDensityVars(map[string]string{"--fs": "11.250pt", "--lh": "1.300"}); err != nil {
		t.Fatalf("SetDensityVars: %v", err)
	}

	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()
	var evalRes struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := sess.call(ctx, sess.sessionID, "Runtime.evaluate", map[string]any{
		"expression":    `getComputedStyle(document.documentElement).getPropertyValue('--fs').trim() + '|' + (document.getElementById('fit') ? 'present' : 'removed')`,
		"returnByValue": true,
	}, &evalRes); err != nil {
		t.Fatalf("verify computed style: %v", err)
	}
	if evalRes.Result.Value != "11.250pt|removed" {
		t.Errorf("expected SetDensityVars to mutate --fs to 11.250pt and remove #fit, got %q", evalRes.Result.Value)
	}

	pdfPath := filepath.Join(dir, "out.pdf")
	if err := sess.PrintToPDF(pdfPath); err != nil {
		t.Fatalf("PrintToPDF: %v", err)
	}
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Errorf("expected valid PDF output, err=%v len=%d", err, len(pdfBytes))
	}

	bm, err := sess.MeasureBullets()
	if err != nil {
		t.Fatalf("MeasureBullets: %v", err)
	}
	if len(bm) != 1 || bm[0].ID != "b1" || bm[0].Lines < 1 {
		t.Errorf("unexpected real Chrome bullet metrics: %+v", bm)
	}
}
