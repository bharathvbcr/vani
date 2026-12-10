package main

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// fitSpec holds every parameter needed to fit one HTML resume without reading
// global cfg, so the worker can serve concurrent requests safely.
type fitSpec struct {
	HTML          string                    `json:"html"`
	Paper         string                    `json:"paper"`
	Pages         int                       `json:"pages"`
	Margin        map[string]float64        `json:"margin"`
	MinLastFill   float64                   `json:"min_last_fill"`
	MinInnerFill  float64                   `json:"min_inner_fill"`
	DensityRanges map[string][3]interface{} `json:"density_ranges"`
	Strict        bool                      `json:"strict"`
	OrphanRatio   float64                   `json:"orphan_ratio"`
	MaxLines      int                       `json:"max_lines"`
}

type cdpFitResult struct {
	Report           FitReport
	PDF              []byte
	FinalHTML        string
	ChromePID        int
	BrowserContextID string
}

const measureBulletsJS = `(() => {
  const out = [];
  for (const li of document.querySelectorAll('li')) {
    const r = document.createRange(); r.selectNodeContents(li);
    const rects = Array.from(r.getClientRects()).filter(x => x.width > 0.5).sort((a, b) => a.top - b.top);
    const lines = [];
    for (const x of rects) {
      const l = lines[lines.length - 1];
      if (l && Math.abs(l.top - x.top) < 3) { l.left = Math.min(l.left, x.left); l.right = Math.max(l.right, x.right); }
      else lines.push({top: x.top, left: x.left, right: x.right});
    }
    const box = li.getBoundingClientRect(), last = lines[lines.length - 1];
    out.push({id: li.dataset.id || '', text: li.innerText.slice(0, 70), lines: lines.length,
              last_line_fill: last ? +((last.right - box.left) / (box.right - box.left)).toFixed(3) : 0});
  }
  return JSON.stringify(out);
})()`

func densityVarsFrom(ranges map[string][3]interface{}, t float64) map[string]string {
	out := map[string]string{}
	for k, r := range ranges {
		lo, loOK := r[0].(float64)
		hi, hiOK := r[1].(float64)
		if !loOK || !hiOK {
			continue
		}
		unit, _ := r[2].(string)
		out[k] = fmt.Sprintf("%.3f%s", lo+(hi-lo)*t, unit)
	}
	return out
}

func sameVars(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func pageFillsWithMargin(pdf, paper string, margin map[string]float64) ([]float64, float64, error) {
	words, pages, err := pdfWords(pdf)
	if err != nil {
		return nil, 0, err
	}
	_, hIn := paperIn(paper)
	top := margin["top"] * ptPerIn
	printable := (hIn - margin["top"] - margin["bottom"]) * ptPerIn
	bottom := make([]float64, len(pages))
	for i := range bottom {
		bottom[i] = top
	}
	for _, w := range words {
		if strings.TrimSpace(w.Text) != "" && w.YMax > bottom[w.Page] {
			bottom[w.Page] = w.YMax
		}
	}
	fills := make([]float64, len(pages))
	for i, b := range bottom {
		fills[i] = math.Max(0, math.Min(1, (b-top)/printable))
	}
	return fills, printable, nil
}

func judgeBulletsWithRules(rep *FitReport, bm []bulletMetric, merr error, strict bool, orphanRatio float64, maxLines int) {
	rep.Bullets = bm
	for _, m := range rep.Bullets {
		if m.Lines > 1 && m.LastLineFill < orphanRatio {
			rep.Orphans = append(rep.Orphans, m)
		}
		if m.Lines > maxLines {
			rep.OverLineLimit = append(rep.OverLineLimit, m)
		}
	}
	if merr != nil {
		rep.Advice += " (bullet line metrics unavailable: " + merr.Error() + ")"
		if rep.Status == 0 && strict {
			rep.Status = 6
			rep.Advice += " UNMEASURED: the orphan and line-length checks did not run; re-run fit."
		}
		return
	}
	if rep.Status == 0 && strict && (len(rep.Orphans) > 0 || len(rep.OverLineLimit) > 0) {
		rep.Status = 5
		rep.Advice += fmt.Sprintf(" STRICT: %d orphan last line(s), %d over-long bullet(s); rewrite and re-run.", len(rep.Orphans), len(rep.OverLineLimit))
	}
}

func densityCSSRule(vars map[string]string) string {
	var b strings.Builder
	b.WriteString("/* set by rkb fit */ :root {")
	for _, k := range sortedKeys(vars) {
		b.WriteString(" " + k + ": " + vars[k] + ";")
	}
	b.WriteString(" }")
	return b.String()
}

// fitWithCDP runs a complete resume fit inside an isolated CDP BrowserContext
// on b, loading the HTML once, tuning CSS density variables in-place, printing
// candidate PDFs via Page.printToPDF, and measuring bullets via Runtime.evaluate.
func fitWithCDP(ctx context.Context, b *cdpBrowser, spec fitSpec) (cdpFitResult, error) {
	if b == nil || !b.alive() {
		return cdpFitResult{}, errChromeDead
	}

	work, err := os.MkdirTemp("", "rkb-cdp-fit-")
	if err != nil {
		return cdpFitResult{}, fmt.Errorf("cdp fit work dir: %v", err)
	}
	_ = os.Chmod(work, 0o700)
	defer func() { _ = os.RemoveAll(work) }()

	// Create an isolated BrowserContext so concurrent fits never share DOM,
	// fonts, caches, or storage, and dispose it immediately when done.
	var bcRes struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := b.call(ctx, "", "Target.createBrowserContext", map[string]any{
		"disposeOnDetach": true,
	}, &bcRes); err != nil {
		return cdpFitResult{}, fmt.Errorf("create browser context: %w", err)
	}
	bcID := bcRes.BrowserContextID
	defer func() {
		if !b.alive() {
			return
		}
		dCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = b.call(dCtx, "", "Target.disposeBrowserContext", map[string]any{
			"browserContextId": bcID,
		}, nil)
	}()

	var targetRes struct {
		TargetID string `json:"targetId"`
	}
	if err := b.call(ctx, "", "Target.createTarget", map[string]any{
		"url":              "about:blank",
		"browserContextId": bcID,
		"width":            1100,
		"height":           1600,
	}, &targetRes); err != nil {
		return cdpFitResult{}, fmt.Errorf("create target: %w", err)
	}

	var attachRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := b.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": targetRes.TargetID,
		"flatten":  true,
	}, &attachRes); err != nil {
		return cdpFitResult{}, fmt.Errorf("attach target: %w", err)
	}
	sid := attachRes.SessionID

	if err := b.call(ctx, sid, "Page.enable", nil, nil); err != nil {
		return cdpFitResult{}, fmt.Errorf("Page.enable: %w", err)
	}
	if err := b.call(ctx, sid, "Runtime.enable", nil, nil); err != nil {
		return cdpFitResult{}, fmt.Errorf("Runtime.enable: %w", err)
	}
	if err := b.call(ctx, sid, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             1100,
		"height":            1600,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, nil); err != nil {
		return cdpFitResult{}, fmt.Errorf("Emulation.setDeviceMetricsOverride: %w", err)
	}

	// Write base HTML (without any prior <style id="fit">) and load it once.
	cleanHTML := reFitStyle.ReplaceAllString(spec.HTML, "")
	baseHTMLPath := filepath.Join(work, "base.html")
	if err := os.WriteFile(baseHTMLPath, []byte(cleanHTML), 0o600); err != nil {
		return cdpFitResult{}, fmt.Errorf("write base html: %v", err)
	}

	evCh, unsub := b.subscribe(sid)
	defer unsub()

	if err := b.call(ctx, sid, "Page.navigate", map[string]any{
		"url": "file://" + baseHTMLPath,
	}, nil); err != nil {
		return cdpFitResult{}, fmt.Errorf("Page.navigate: %w", err)
	}

	// Wait for Page.loadEventFired.
	loaded := false
	for !loaded {
		select {
		case ev := <-evCh:
			if ev.method == "Page.loadEventFired" {
				loaded = true
			}
		case <-b.done:
			return cdpFitResult{}, b.deadError()
		case <-ctx.Done():
			return cdpFitResult{}, ctx.Err()
		}
	}

	// Wait for web/system fonts to finish loading so layout measurements are stable.
	_ = b.call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression":    `document.fonts ? document.fonts.ready.then(() => true) : true`,
		"awaitPromise":  true,
		"returnByValue": true,
	}, nil)

	wIn, hIn := paperIn(spec.Paper)
	applyDensity := func(vars map[string]string) error {
		cssJSON, _ := json.Marshal(densityCSSRule(vars), writeOpts)
		expr := fmt.Sprintf(`(() => {
			let s = document.getElementById('fit');
			if (!s) {
				s = document.createElement('style');
				s.id = 'fit';
				(document.head || document.documentElement).appendChild(s);
			}
			s.textContent = %s;
			return document.body ? document.body.offsetHeight : 0;
		})()`, string(cssJSON))
		return b.call(ctx, sid, "Runtime.evaluate", map[string]any{
			"expression":    expr,
			"returnByValue": true,
		}, nil)
	}

	type res struct {
		fills     []float64
		printable float64
		pdfBytes  []byte
	}
	cache := map[string]res{}
	var lastAppliedVars map[string]string

	render := func(t float64) (res, error) {
		key := fmt.Sprintf("%.4f", t)
		if r, ok := cache[key]; ok {
			return r, nil
		}
		vars := densityVarsFrom(spec.DensityRanges, t)
		if err := applyDensity(vars); err != nil {
			return res{}, fmt.Errorf("apply density t=%.4f: %w", t, err)
		}
		lastAppliedVars = vars

		var pdfRes struct {
			Data string `json:"data"`
		}
		if err := b.call(ctx, sid, "Page.printToPDF", map[string]any{
			"displayHeaderFooter": false,
			"printBackground":     true,
			"preferCSSPageSize":   true,
			"paperWidth":          wIn,
			"paperHeight":         hIn,
			"marginTop":           spec.Margin["top"],
			"marginBottom":        spec.Margin["bottom"],
			"marginLeft":          spec.Margin["left"],
			"marginRight":         spec.Margin["right"],
		}, &pdfRes); err != nil {
			return res{}, fmt.Errorf("Page.printToPDF t=%.4f: %w", t, err)
		}
		pdfBytes, err := base64.StdEncoding.DecodeString(pdfRes.Data)
		if err != nil || len(pdfBytes) == 0 {
			return res{}, fmt.Errorf("decode pdf t=%.4f: %v", t, err)
		}
		p := filepath.Join(work, "p"+key+".pdf")
		if err := os.WriteFile(p, pdfBytes, 0o600); err != nil {
			return res{}, fmt.Errorf("write candidate pdf: %v", err)
		}
		f, pr, err := pageFillsWithMargin(p, spec.Paper, spec.Margin)
		if err != nil {
			return res{}, err
		}
		r := res{fills: f, printable: pr, pdfBytes: pdfBytes}
		cache[key] = r
		return r, nil
	}

	lineAt := func(t float64) float64 {
		v := densityVarsFrom(spec.DensityRanges, t)
		fs, _ := strconv.ParseFloat(strings.TrimSuffix(v["--fs"], "pt"), 64)
		lh, _ := strconv.ParseFloat(v["--lh"], 64)
		return fs * lh
	}

	rep := FitReport{}
	tBest := 0.0

	// Early exit 1: check t=0 first; if tightest setting overflows, skip t=1 and search.
	r0, err := render(0)
	if err != nil {
		return cdpFitResult{}, err
	}
	if len(r0.fills) > spec.Pages {
		over := (float64(len(r0.fills)-spec.Pages-1) + r0.fills[len(r0.fills)-1]) * r0.printable
		rep.Status = 2
		rep.Advice = fmt.Sprintf("OVERFLOW: the tightest setting needs %d pages; cut about %d line(s) — the weakest bullet for this posting first.", len(r0.fills), int(math.Max(1, math.Round(over/lineAt(0)))))
	} else {
		// Early exit 2: check t=1; if short or already fits cleanly at t=1, skip binary search.
		r1, err := render(1)
		if err != nil {
			return cdpFitResult{}, err
		}
		switch {
		case len(r1.fills) < spec.Pages || (len(r1.fills) == spec.Pages && r1.fills[spec.Pages-1] < spec.MinLastFill):
			short := float64(spec.Pages-len(r1.fills))*r1.printable + (1-r1.fills[len(r1.fills)-1])*r1.printable
			rep.Status = 3
			tBest = 1
			rep.Advice = fmt.Sprintf("SHORT: the loosest setting fills %d page(s), last page %.0f%%; add about %d line(s) of real content (the next-best evidenced bullet from the bank).", len(r1.fills), 100*r1.fills[len(r1.fills)-1], int(math.Max(1, math.Round(short/lineAt(1)))))
		case len(r1.fills) == spec.Pages:
			tBest = 1
			rep.Advice = fmt.Sprintf("OK: %d page(s), last page %.0f%% full.", len(r1.fills), 100*r1.fills[len(r1.fills)-1])
		default:
			// Precision-bounded binary search.
			lo, hi := 0.0, 1.0
			for i := 0; i < 10 && (hi-lo) > 1e-3; i++ {
				if sameVars(densityVarsFrom(spec.DensityRanges, lo), densityVarsFrom(spec.DensityRanges, hi)) {
					break
				}
				mid := (lo + hi) / 2
				rm, err := render(mid)
				if err != nil {
					return cdpFitResult{}, err
				}
				if len(rm.fills) <= spec.Pages {
					lo = mid
				} else {
					hi = mid
				}
			}
			tBest = lo
			r, err := render(tBest)
			if err != nil {
				return cdpFitResult{}, err
			}
			last := r.fills[len(r.fills)-1]
			switch {
			case len(r.fills) < spec.Pages:
				rep.Status, rep.Advice = 3, fmt.Sprintf("SHORT: content ends on page %d of %d; add content.", len(r.fills), spec.Pages)
			case last < spec.MinLastFill:
				rep.Status = 3
				rep.Advice = fmt.Sprintf("SHORT: last page %.0f%% full at the loosest setting that fits; add about %d line(s).", 100*last, int(math.Max(1, math.Round((1-last)*r.printable/lineAt(tBest)))))
			default:
				rep.Advice = fmt.Sprintf("OK: %d page(s), last page %.0f%% full.", len(r.fills), 100*last)
			}
		}
	}

	best, err := render(tBest)
	if err != nil {
		return cdpFitResult{}, err
	}
	if rep.Status == 0 {
		var gaps []string
		for i, f := range best.fills[:len(best.fills)-1] {
			if f < spec.MinInnerFill {
				gaps = append(gaps, fmt.Sprintf("p%d %.0f%%", i+1, 100*f))
			}
		}
		if len(gaps) > 0 {
			rep.Status = 4
			rep.Advice = "GAP: inner page(s) end early (" + strings.Join(gaps, ", ") + "). An unsplittable block moved down: shorten the bullet that opens the next page, or move a shorter bullet up."
		}
	}

	vars := densityVarsFrom(spec.DensityRanges, tBest)
	if !sameVars(lastAppliedVars, vars) {
		if err := applyDensity(vars); err != nil {
			return cdpFitResult{}, fmt.Errorf("apply final density: %w", err)
		}
	}

	// Measure bullets in-place via Runtime.evaluate.
	var evalRes struct {
		Result struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	var bm []bulletMetric
	var merr error
	if err := b.call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression":    measureBulletsJS,
		"returnByValue": true,
	}, &evalRes); err != nil {
		// If Chrome died, return the fatal error so the caller can recover/fallback.
		if errors.Is(err, errChromeDead) || ctx.Err() != nil {
			return cdpFitResult{}, err
		}
		merr = fmt.Errorf("Runtime.evaluate failed: %v", err)
	} else if evalRes.ExceptionDetails != nil {
		merr = fmt.Errorf("bullet measurement exception: %s", evalRes.ExceptionDetails.Text)
	} else if evalRes.Result.Type != "string" {
		merr = errors.New("no measurement returned by Chrome Runtime.evaluate")
	} else if err := json.Unmarshal([]byte(evalRes.Result.Value), &bm, jsontext.AllowInvalidUTF8(true)); err != nil {
		merr = fmt.Errorf("the measurement did not parse: %v", err)
	}

	judgeBulletsWithRules(&rep, bm, merr, spec.Strict, spec.OrphanRatio, spec.MaxLines)
	rep.Density, rep.Vars, rep.Pages, rep.PageFill = tBest, vars, len(best.fills), best.fills

	return cdpFitResult{
		Report:           rep,
		PDF:              best.pdfBytes,
		FinalHTML:        withDensity(spec.HTML, vars),
		ChromePID:        b.pid(),
		BrowserContextID: bcID,
	}, nil
}
