//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fitTestEnv sets up a temporary config, HTML input, and fake Chrome + pdftotext
// scripts driven by a density threshold tMax:
//   - for t <= tMax, pdftotext reports fitPages pages with last-page fill fitLastFill
//   - for t >  tMax, pdftotext reports fitPages+1 pages
//
// Each Chrome invocation appends one line ("print:<t>" or "measure") to logFile.
type fitTestEnv struct {
	htmlPath string
	pdfOut   string
	logFile  string
}

func setupFitTestEnv(t *testing.T, tMax float64, fitPages int, fitLastFill float64, ranges map[string][3]any) fitTestEnv {
	t.Helper()
	oldCfg := cfg
	t.Cleanup(func() { cfg = oldCfg })

	if _, err := loadConfigFrom(""); err != nil {
		t.Fatal(err)
	}
	if ranges != nil {
		cfg.Layout.DensityRanges = ranges
	}

	dir := t.TempDir()
	logFile := filepath.Join(dir, "chrome.log")
	htmlPath := filepath.Join(dir, "resume.html")
	pdfOut := filepath.Join(dir, "resume.pdf")

	htmlDoc := `<!doctype html><html><head><meta name="rkb-paper" content="letter"></head><body><li data-id="b1">Bullet</li></body></html>`
	if err := os.WriteFile(htmlPath, []byte(htmlDoc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake Chrome:
	// - on --dump-dom, logs "measure" and outputs a valid #rkb-measure payload
	// - on --print-to-pdf=<path>, extracts the HTML filename (p<t>.html), logs "print:<t>",
	//   and writes "<t>" into the PDF file so fake pdftotext knows which t was rendered.
	chromePath := filepath.Join(dir, "fake-chrome")
	chromeScript := fmt.Sprintf(`#!/bin/sh
set -eu
pdf=""
url=""
dump=0
for arg in "$@"; do
  case "$arg" in
    --dump-dom) dump=1 ;;
    --print-to-pdf=*) pdf="${arg#--print-to-pdf=}" ;;
    file://*) url="${arg#file://}" ;;
  esac
done
if [ "$dump" -eq 1 ]; then
  echo "measure" >> %q
  printf '<html><pre id="rkb-measure">[{"id":"b1","text":"Bullet","lines":1,"last_line_fill":0.9}]</pre></html>\n'
  exit 0
fi
base="$(basename "$url")"
tval="${base#p}"
tval="${tval%%.html}"
echo "print:${tval}" >> %q
{ echo "%%PDF-1.4"; echo "%%t=${tval}"; } > "$pdf"
`, logFile, logFile)
	if err := os.WriteFile(chromePath, []byte(chromeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RKB_CHROME", chromePath)

	// Fake pdftotext: reads "%t=<val>" from the PDF and emits XML bbox pages.
	// Printable height for letter with 0.5in margins is 720pt (top=36, bottom=756).
	pdftotextPath := filepath.Join(dir, "pdftotext")
	pdftotextScript := fmt.Sprintf(`#!/bin/sh
set -eu
pdf="$2"
tval="$(sed -n 's/^%%t=//p' "$pdf")"
awk -v t="$tval" -v tmax="%f" -v fpages="%d" -v lfill="%f" 'BEGIN {
  n = (t + 0 <= tmax + 0) ? fpages : (fpages + 1)
  print "<doc>"
  for (i = 1; i <= n; i++) {
    fill = (i < n) ? 0.98 : ((t + 0 <= tmax + 0) ? lfill : 0.25)
    ymax = 36.0 + fill * 720.0
    printf "<page width=\"612\" height=\"792\"><word xMin=\"36\" yMin=\"40\" xMax=\"200\" yMax=\"%%.2f\">word</word></page>\n", ymax
  }
  print "</doc>"
}'
`, tMax, fitPages, fitLastFill)
	if err := os.WriteFile(pdftotextPath, []byte(pdftotextScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return fitTestEnv{htmlPath: htmlPath, pdfOut: pdfOut, logFile: logFile}
}

func readChromeLog(t *testing.T, logFile string) (prints []string, measures int) {
	t.Helper()
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		if line == "measure" {
			measures++
		} else if after, ok := strings.CutPrefix(line, "print:"); ok {
			prints = append(prints, after)
		}
	}
	return prints, measures
}

func TestChromeArgsNoVirtualTimeBudget(t *testing.T) {
	args := chromeArgs("--dump-dom")
	for _, a := range args {
		if strings.HasPrefix(a, "--virtual-time-budget") {
			t.Errorf("chromeArgs must not include --virtual-time-budget, got %v", args)
		}
	}
	if !slices.Contains(args, "--run-all-compositor-stages-before-draw") {
		t.Errorf("chromeArgs must preserve --run-all-compositor-stages-before-draw, got %v", args)
	}
}

func TestDensityMinStepAndClampFitWorkers(t *testing.T) {
	if got := densityMinStep(map[string][3]any{"--sec-gap": {4.0, 9.0, "pt"}}); got < 0.00019 || got > 0.00021 {
		t.Errorf("densityMinStep(span=5) = %f, want ~0.0002", got)
	}
	if got := densityMinStep(map[string][3]any{"--fs": {10.0, 10.0, "pt"}}); got != 1.0 {
		t.Errorf("densityMinStep(span=0) = %f, want 1.0", got)
	}
	if got := clampFitWorkers(0); got < 1 || got > maxFitWorkers || got > runtime.NumCPU() {
		t.Errorf("clampFitWorkers(0) = %d out of bounds", got)
	}
	if got := clampFitWorkers(99); got > maxFitWorkers || got > runtime.NumCPU() {
		t.Errorf("clampFitWorkers(99) = %d exceeded bound", got)
	}
	if got := clampFitWorkers(1); got != 1 {
		t.Errorf("clampFitWorkers(1) = %d, want 1", got)
	}
}

func TestFitEarlyExitOverflow(t *testing.T) {
	// tMax = -1 means even t=0 overflows to 3 pages.
	env := setupFitTestEnv(t, -1.0, 2, 0.98, nil)
	rep, err := fitRun(env.htmlPath, env.pdfOut, 2, true, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != 2 || !strings.Contains(rep.Advice, "OVERFLOW") {
		t.Fatalf("got status=%d advice=%q, want OVERFLOW (2)", rep.Status, rep.Advice)
	}
	if rep.Pages != 3 {
		t.Errorf("pages = %d, want 3", rep.Pages)
	}
	prints, measures := readChromeLog(t, env.logFile)
	if len(prints) != 1 || prints[0] != "0.0000" {
		t.Errorf("OVERFLOW must render only t=0 and skip t=1 and search; prints=%v", prints)
	}
	if measures != 1 {
		t.Errorf("measures = %d, want 1", measures)
	}
}

func TestFitEarlyExitT1Fits(t *testing.T) {
	// tMax = 1.0 means both t=0 and t=1 fit on 2 pages with 98% fill (>= minLast 95%).
	env := setupFitTestEnv(t, 1.0, 2, 0.98, nil)
	rep, err := fitRun(env.htmlPath, env.pdfOut, 2, true, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != 0 || rep.Density != 1.0 || rep.Pages != 2 {
		t.Fatalf("got status=%d density=%f pages=%d, want status=0 density=1 pages=2", rep.Status, rep.Density, rep.Pages)
	}
	if len(rep.Bullets) != 1 {
		t.Errorf("bullets = %d, want 1", len(rep.Bullets))
	}
	prints, measures := readChromeLog(t, env.logFile)
	if len(prints) != 2 || prints[0] != "0.0000" || prints[1] != "1.0000" {
		t.Errorf("fitting t=1 must skip search loop; prints=%v", prints)
	}
	if measures != 1 {
		t.Errorf("measures = %d, want 1", measures)
	}
}

func TestFitPrecisionBoundedStopping(t *testing.T) {
	// Narrow density range: maxSpan = 0.008 -> minStep = 0.001 / 0.008 = 0.125.
	// With K=2, wave 1 narrows to 1/3 (0.333), wave 2 narrows to 1/9 (0.111 < 0.125) -> stops after 2 waves (4 search probes)!
	narrow := map[string][3]any{
		"--fs": {10.0, 10.008, "pt"},
		"--lh": {1.2, 1.2, ""},
	}
	env := setupFitTestEnv(t, 0.55, 2, 0.97, narrow)
	rep, err := fitRun(env.htmlPath, env.pdfOut, 2, false, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != 0 || rep.Pages != 2 {
		t.Fatalf("got status=%d pages=%d, want status=0 pages=2", rep.Status, rep.Pages)
	}
	prints, measures := readChromeLog(t, env.logFile)
	// t=0, t=1, plus at most 2 waves * 2 probes = 6 prints total.
	if len(prints) > 6 {
		t.Errorf("precision-bounded search ran too many prints (%d): %v", len(prints), prints)
	}
	if measures != 1 {
		t.Errorf("measures = %d, want 1", measures)
	}

	// Sequential (K=1) with narrow range also stops well before 7 iterations (1/8 = 0.125 -> 4 iters).
	env1 := setupFitTestEnv(t, 0.55, 2, 0.97, narrow)
	if _, err := fitRun(env1.htmlPath, env1.pdfOut, 2, false, false, 1); err != nil {
		t.Fatal(err)
	}
	prints1, _ := readChromeLog(t, env1.logFile)
	if len(prints1) > 2+4 {
		t.Errorf("K=1 precision-bounded search ran too many prints (%d): %v", len(prints1), prints1)
	}
}

func TestFitParallelWaveConvergence(t *testing.T) {
	for _, tMax := range []float64{0.21, 0.62, 0.88} {
		t.Run(fmt.Sprintf("tMax=%.2f", tMax), func(t *testing.T) {
			env1 := setupFitTestEnv(t, tMax, 2, 0.97, nil)
			rep1, err := fitRun(env1.htmlPath, env1.pdfOut, 2, true, false, 1)
			if err != nil {
				t.Fatal(err)
			}
			prints1, _ := readChromeLog(t, env1.logFile)
			if len(prints1) > 2+maxFitBinaryIters {
				t.Errorf("K=1 exceeded %d iterations: prints=%d", maxFitBinaryIters, len(prints1))
			}

			env2 := setupFitTestEnv(t, tMax, 2, 0.97, nil)
			rep2, err := fitRun(env2.htmlPath, env2.pdfOut, 2, true, false, 2)
			if err != nil {
				t.Fatal(err)
			}
			prints2, measures2 := readChromeLog(t, env2.logFile)
			if rep2.Status != rep1.Status || rep2.Pages != rep1.Pages {
				t.Errorf("K=2 status/pages (%d/%d) != K=1 (%d/%d)", rep2.Status, rep2.Pages, rep1.Status, rep1.Pages)
			}
			if rep2.Density > tMax {
				t.Errorf("K=2 picked overflowing density %f > %f", rep2.Density, tMax)
			}
			if len(prints2) > 2+maxFitParallelWaves*2 {
				t.Errorf("K=2 exceeded %d parallel waves: prints=%d", maxFitParallelWaves, len(prints2))
			}
			if measures2 != 1 {
				t.Errorf("measures = %d, want 1", measures2)
			}
		})
	}
}

func TestFitParallelWorkerFailureCancelsSiblings(t *testing.T) {
	if runtime.NumCPU() < 2 {
		t.Skip("needs at least 2 CPUs to run 2 parallel workers")
	}
	oldCfg := cfg
	t.Cleanup(func() { cfg = oldCfg })
	if _, err := loadConfigFrom(""); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	htmlPath := filepath.Join(dir, "resume.html")
	pdfOut := filepath.Join(dir, "resume.pdf")
	pidFile := filepath.Join(dir, "sibling.pid")
	if err := os.WriteFile(htmlPath, []byte(`<!doctype html><html><head><meta name="rkb-paper" content="letter"></head><body></body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake Chrome:
	// - t=0.0000 and t=1.0000 succeed immediately (t=0 fits, t=1 overflows -> enters wave 1).
	// - wave 1 probes are 0.3333 and 0.6667:
	//   - 0.3333 spawns a grandchild `sleep 300`, writes its PID to pidFile, and waits.
	//   - 0.6667 waits until pidFile appears (so the sibling is definitely running), then exits 1.
	chromePath := filepath.Join(dir, "fake-chrome-cancel")
	chromeScript := fmt.Sprintf(`#!/bin/sh
set -eu
pdf=""
url=""
for arg in "$@"; do
  case "$arg" in
    --print-to-pdf=*) pdf="${arg#--print-to-pdf=}" ;;
    file://*) url="${arg#file://}" ;;
  esac
done
base="$(basename "$url")"
tval="${base#p}"
tval="${tval%%.html}"
if [ "$tval" = "0.0000" ] || [ "$tval" = "1.0000" ]; then
  { echo "%%PDF-1.4"; echo "%%t=${tval}"; } > "$pdf"
  exit 0
fi
if [ "$tval" = "0.3333" ]; then
  sleep 300 &
  echo $! > %q
  wait
  exit 0
fi
# Sibling probe: wait briefly for pidFile so the sleeper is definitely live, then fail.
i=0
while [ ! -s %q ] && [ "$i" -lt 100 ]; do
  sleep 0.05
  i=$((i + 1))
done
echo "simulated chrome crash" >&2
exit 1
`, pidFile, pidFile)
	if err := os.WriteFile(chromePath, []byte(chromeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RKB_CHROME", chromePath)

	pdftotextPath := filepath.Join(dir, "pdftotext")
	pdftotextScript := `#!/bin/sh
set -eu
pdf="$2"
tval="$(sed -n 's/^%t=//p' "$pdf")"
if [ "$tval" = "0.0000" ]; then
  echo '<doc><page width="612" height="792"><word xMin="36" yMin="40" xMax="200" yMax="740">a</word></page><page width="612" height="792"><word xMin="36" yMin="40" xMax="200" yMax="740">b</word></page></doc>'
else
  echo '<doc><page width="612" height="792"><word xMin="36" yMin="40" xMax="200" yMax="740">a</word></page><page width="612" height="792"><word xMin="36" yMin="40" xMax="200" yMax="740">b</word></page><page width="612" height="792"><word xMin="36" yMin="40" xMax="200" yMax="200">c</word></page></doc>'
fi
`
	if err := os.WriteFile(pdftotextPath, []byte(pdftotextScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	t.Cleanup(func() {
		if pid := w3aPid(pidFile); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	var runErr error
	elapsed := w3aWithin(t, 15*time.Second, func() {
		_, runErr = fitRun(htmlPath, pdfOut, 2, false, false, 2)
	})
	if runErr == nil {
		t.Fatal("expected error when a parallel worker fails, got nil")
	}
	if elapsed > 10*time.Second {
		t.Errorf("fitRun took %s after sibling failure; cancellation did not interrupt promptly", elapsed)
	}
	w3aGone(t, pidFile)
}
