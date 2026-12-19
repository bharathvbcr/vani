package fillissues

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vectorLine is the one line of extension/test/vectors/fill-report.json, the exact shape the Mac app writes.
func vectorLine(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "fill-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Line struct {
			Value map[string]any `json:"value"`
		} `json:"line"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Line.Value == nil {
		t.Fatalf("vector line: %v", err)
	}
	return v.Line.Value
}

// variant is a copy of the vector line with edit applied; at, build and host are the stamp.
func variant(t *testing.T, at, build, host string, edit func(line, report map[string]any)) string {
	t.Helper()
	raw, _ := json.Marshal(vectorLine(t))
	var line map[string]any
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatal(err)
	}
	line["at"], line["build"], line["host"] = at, build, host
	if build != "" {
		line["version"] = "0.1.0"
	}
	if edit != nil {
		edit(line, line["report"].(map[string]any))
	}
	out, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func writeLog(t *testing.T, name string, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func onlyHost(t *testing.T, r Result) Host {
	t.Helper()
	if len(r.Portals) != 1 || len(r.Portals[0].Hosts) != 1 {
		t.Fatalf("want one portal with one host, got %+v", r.Portals)
	}
	return r.Portals[0].Hosts[0]
}

func TestVectorLineParsesAndGroups(t *testing.T) {
	line := variant(t, "2026-12-03T20:00:00.000Z", "20261203-a3cfb9c8", "boards.greenhouse.io", nil)
	l, err := Read([]string{writeLog(t, "fill-reports.jsonl", line, line)})
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != 2 || l.Skipped != 0 || len(l.Lines) != 2 {
		t.Fatalf("total %d skipped %d lines %d", l.Total, l.Skipped, len(l.Lines))
	}
	r := Aggregate(l, Options{Limit: 50})
	if r.FirstAt != "2026-12-03T20:00:00.000Z" || r.LastAt != r.FirstAt || r.Reports != 2 || r.Matched != 2 {
		t.Errorf("window/counts: %+v", r)
	}
	if r.Portals[0].Portal != "workday" {
		t.Errorf("portal = %q", r.Portals[0].Portal)
	}
	h := onlyHost(t, r)
	if h.Host != "boards.greenhouse.io" || h.Reports != 2 || h.Exits["threw"] != 2 || h.Triggers["fill"] != 2 {
		t.Errorf("host: %+v", h)
	}
	if h.RowsDropped != 6 || h.Dropped != 0 || h.LastVersion != "0.1.0" || h.LastBuild != "20261203-a3cfb9c8" {
		t.Errorf("sums/last: %+v", h)
	}
	if h.IssuesTotal != 2 || len(h.Issues) != 2 || h.Issues[0].Count != 2 || h.Issues[0].PossiblyFixed {
		t.Fatalf("issues: %+v", h.Issues)
	}
	if h.Issues[0].Label != "How did you hear about us?" || h.Issues[0].AutomationID != "sourceDropdown" || h.Issues[0].Reason != "no_option" {
		t.Errorf("first issue: %+v", h.Issues[0])
	}
	if h.Timing == nil || h.Timing.N != 2 || h.Timing.MedianMs != 9400 || h.Timing.P90Ms != 9400 || h.Timing.MaxMs != 9400 ||
		h.Timing.MeaningMedianMs != 5900 || h.Timing.ContactsMedianMs != 800 || h.Timing.FirstWriteMedianMs != 6100 {
		t.Errorf("timing: %+v", h.Timing)
	}
	if len(h.Errors) != 1 || h.Errors[0].Count != 2 || h.Errors[0].Name != "Error" || h.Errors[0].At != "content.js:12:5" {
		t.Errorf("errors: %+v", h.Errors)
	}
}

func TestTimingStatsAndScanProblems(t *testing.T) {
	var lines []string
	for i, ms := range []int{100, 200, 300, 400, 5000} {
		at := "2026-12-03T20:00:0" + string(rune('0'+i)) + "Z"
		lines = append(lines, variant(t, at, "b1", "h.example", func(_, rep map[string]any) {
			rep["ms"].(map[string]any)["total"] = ms
			if i == 0 {
				rep["scan"].(map[string]any)["fields"] = 0
			}
		}))
	}
	// A scan of zero fields on a step is not a scan problem; only Fill's is.
	lines = append(lines, variant(t, "2026-12-03T20:00:09Z", "b1", "h.example", func(_, rep map[string]any) {
		rep["trigger"] = "step"
		rep["scan"].(map[string]any)["fields"] = 0
		delete(rep, "ms")
	}))
	l, err := Read([]string{writeLog(t, "a.jsonl", lines...)})
	if err != nil {
		t.Fatal(err)
	}
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	if h.Timing == nil || h.Timing.N != 5 || h.Timing.MedianMs != 300 || h.Timing.P90Ms != 5000 || h.Timing.MaxMs != 5000 {
		t.Errorf("timing: %+v", h.Timing)
	}
	if h.ScanProblems != 1 || len(h.ScanSamples) != 1 || h.ScanSamples[0].Build != "b1" {
		t.Errorf("scan problems: %d %+v", h.ScanProblems, h.ScanSamples)
	}
	if h.Triggers["step"] != 1 {
		t.Errorf("triggers: %v", h.Triggers)
	}
}

func TestScanSamplesCappedCountWhole(t *testing.T) {
	var lines []string
	for i := 0; i < 25; i++ {
		lines = append(lines, variant(t, "2026-12-03T20:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
			rep["scan"].(map[string]any)["fields"] = 0
		}))
	}
	l, _ := Read([]string{writeLog(t, "a.jsonl", lines...)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	if h.ScanProblems != 25 || len(h.ScanSamples) != maxScanSamples {
		t.Errorf("problems %d samples %d", h.ScanProblems, len(h.ScanSamples))
	}
}

func TestPossiblyFixedAcrossBuilds(t *testing.T) {
	drop := func(_, rep map[string]any) { // the newer build no longer leaves the first row
		rep["rows"] = rep["rows"].([]any)[1:]
	}
	old := variant(t, "2026-12-01T10:00:00Z", "20261201-aaaaaaaa", "h.example", nil)
	newer := variant(t, "2026-12-03T10:00:00Z", "20261203-bbbbbbbb", "h.example", drop)
	otherHost := variant(t, "2026-12-03T10:00:00Z", "20261203-bbbbbbbb", "other.example", drop)
	l, err := Read([]string{writeLog(t, "a.jsonl", old, newer, otherHost)})
	if err != nil {
		t.Fatal(err)
	}
	r := Aggregate(l, Options{Host: "h.example", Limit: 50})
	h := onlyHost(t, r)
	byLabel := map[string]Issue{}
	for _, is := range h.Issues {
		byLabel[is.Label] = is
	}
	gone, kept := byLabel["How did you hear about us?"], byLabel["Preferred name"]
	if !gone.PossiblyFixed || gone.Count != 1 || gone.LastBuild != "20261201-aaaaaaaa" {
		t.Errorf("dropped row: %+v", gone)
	}
	if kept.PossiblyFixed || kept.Count != 2 || kept.FirstBuild != "20261201-aaaaaaaa" || kept.LastBuild != "20261203-bbbbbbbb" {
		t.Errorf("kept row: %+v", kept)
	}
	if r.Matched != 2 || r.Reports != 3 {
		t.Errorf("filter changed totals wrongly: matched %d reports %d", r.Matched, r.Reports)
	}
}

func TestNotFixedWithoutALaterReportOfTheSameTrigger(t *testing.T) {
	old := variant(t, "2026-12-01T10:00:00Z", "20261201-aaaaaaaa", "h.example", nil)
	// The newer build only saw a Submit: it says nothing about Fill's rows.
	newer := variant(t, "2026-12-03T10:00:00Z", "20261203-bbbbbbbb", "h.example", func(_, rep map[string]any) {
		rep["trigger"], rep["rows"] = "submit", []any{}
	})
	// The same build is not a later build.
	same := variant(t, "2026-12-01T11:00:00Z", "20261201-aaaaaaaa", "h.example", func(_, rep map[string]any) { rep["rows"] = []any{} })
	l, _ := Read([]string{writeLog(t, "a.jsonl", old, newer, same)})
	for _, is := range onlyHost(t, Aggregate(l, Options{Limit: 50})).Issues {
		if is.PossiblyFixed {
			t.Errorf("row marked fixed without a later same-trigger report: %+v", is)
		}
	}
}

func TestPossiblyFixedByVersionWhenBuildEmpty(t *testing.T) {
	old := variant(t, "2026-12-01T10:00:00Z", "", "h.example", func(line, _ map[string]any) { line["version"] = "0.9.0" })
	newer := variant(t, "2026-12-03T10:00:00Z", "", "h.example", func(line, rep map[string]any) {
		line["version"], rep["rows"] = "0.10.0", []any{}
	})
	l, _ := Read([]string{writeLog(t, "a.jsonl", old, newer)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	for _, is := range h.Issues {
		if !is.PossiblyFixed {
			t.Errorf("0.10.0 is later than 0.9.0 (numeric, not text): %+v", is)
		}
	}
}

func TestMalformedAndOverlongLinesAreCounted(t *testing.T) {
	good := variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", nil)
	bad := []string{
		"{not json",
		"[]",
		`{"at":"yesterday","host":"h.example","report":{"v":1,"trigger":"fill"}}`,
		`{"at":"2026-12-03T10:00:00Z","host":"","report":{"v":1,"trigger":"fill"}}`,
		`{"at":"2026-12-03T10:00:00Z","host":"h.example","report":{"v":3,"trigger":"fill"}}`,
		strings.Repeat("x", MaxLineBytes+1),
		good[:len(good)/2], // a torn write
	}
	l, err := Read([]string{writeLog(t, "a.jsonl", append(append([]string{good, ""}, bad...), good)...)})
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != 2+len(bad) || l.Skipped != len(bad) || len(l.Lines) != 2 {
		t.Errorf("total %d skipped %d parsed %d, want %d, %d, 2", l.Total, l.Skipped, len(l.Lines), 2+len(bad), len(bad))
	}
	if r := Aggregate(l, Options{Limit: 5}); r.Skipped != len(bad) || r.Lines != l.Total {
		t.Errorf("result lost the skipped count: %+v", r)
	}
}

func TestOversizeFileRefusedWholeNotRead(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "fill-reports.jsonl")
	if err := os.WriteFile(big, []byte(strings.Repeat("a\n", MaxFileBytes/2+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Read([]string{big})
	if err == nil || errors.Is(err, ErrNoFiles) || !strings.Contains(err.Error(), "limit") {
		t.Errorf("oversize file: err = %v", err)
	}
	ok := writeLog(t, "fill-reports.1.jsonl", variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", nil))
	if _, err := Read([]string{big, ok}); err == nil {
		t.Error("an oversize current file with a fine rotated one must still fail, not read the rotated one alone")
	}
}

func TestMissingEmptyAndPresent(t *testing.T) {
	dir := t.TempDir()
	cur, old := filepath.Join(dir, "fill-reports.jsonl"), filepath.Join(dir, "fill-reports.1.jsonl")
	if _, err := Read([]string{cur, old}); !errors.Is(err, ErrNoFiles) {
		t.Errorf("no files: err = %v, want ErrNoFiles", err)
	}
	if err := os.WriteFile(cur, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Read([]string{cur, old})
	if err != nil || len(l.Lines) != 0 || l.Total != 0 {
		t.Fatalf("empty file: %+v %v", l, err)
	}
	r := Aggregate(l, Options{Limit: 5})
	if r.Reports != 0 || r.FirstAt != "" || len(r.Portals) != 0 {
		t.Errorf("empty aggregate: %+v", r)
	}
}

func TestNonRegularFileIsAnError(t *testing.T) {
	_, err := Read([]string{t.TempDir()})
	if err == nil || errors.Is(err, ErrNoFiles) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory as log: err = %v", err)
	}
}

func TestRotatedGenerationIsReadFirst(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "fill-reports.jsonl")
	old := filepath.Join(dir, "fill-reports.1.jsonl")
	os.WriteFile(old, []byte(variant(t, "2026-12-01T10:00:00Z", "b0", "old.example", nil)+"\n"), 0o600)
	os.WriteFile(cur, []byte(variant(t, "2026-12-03T10:00:00Z", "b1", "new.example", nil)+"\n"), 0o600)
	l, err := Read([]string{cur, old})
	if err != nil || len(l.Lines) != 2 || l.Lines[0].Host != "old.example" || l.Lines[1].Host != "new.example" {
		t.Fatalf("order: %+v %v", l, err)
	}
	if _, err := Read([]string{cur, old, cur}); err == nil {
		t.Error("more than two paths must be refused")
	}
}

func TestFiltersAndLimit(t *testing.T) {
	var lines []string
	for i := 0; i < 6; i++ {
		lbl := "Question " + string(rune('A'+i))
		lines = append(lines, variant(t, "2026-12-03T10:00:00Z", "b1", "a.example", func(_, rep map[string]any) {
			rep["rows"].([]any)[0].(map[string]any)["label"] = lbl
		}))
	}
	lines = append(lines, variant(t, "2026-12-03T10:00:00Z", "b1", "b.example", func(_, rep map[string]any) { rep["portal"] = "lever" }))
	l, _ := Read([]string{writeLog(t, "a.jsonl", lines...)})

	r := Aggregate(l, Options{Portal: "lever", Limit: 50})
	if r.Matched != 1 || len(r.Portals) != 1 || r.Portals[0].Hosts[0].Host != "b.example" {
		t.Errorf("portal filter: %+v", r)
	}
	if r := Aggregate(l, Options{Host: "nope.example", Limit: 50}); r.Matched != 0 || len(r.Portals) != 0 || r.Reports != 7 {
		t.Errorf("host filter with no match: %+v", r)
	}
	r = Aggregate(l, Options{Host: "a.example", Limit: 3})
	h := onlyHost(t, r)
	// 6 distinct first rows plus the shared second row.
	if h.IssuesTotal != 7 || len(h.Issues) != 3 || h.IssuesHidden != 4 {
		t.Errorf("limit: total %d shown %d hidden %d", h.IssuesTotal, len(h.Issues), h.IssuesHidden)
	}
	if h.Issues[0].Label != "Preferred name" || h.Issues[0].Count != 6 {
		t.Errorf("count desc order: %+v", h.Issues[0])
	}
}

func TestErrorsGroupByNameMessageAndFirstFrame(t *testing.T) {
	mk := func(msg, frame string) string {
		return variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
			rep["error"] = map[string]any{"name": "Error", "message": msg, "at": []any{frame}}
		})
	}
	l, _ := Read([]string{writeLog(t, "a.jsonl", mk("boom", "a.js:1:1"), mk("boom", "a.js:1:1"), mk("boom", "b.js:2:2"), mk("bang", "a.js:1:1"))})
	h := onlyHost(t, Aggregate(l, Options{Limit: 2}))
	if h.ErrorsTotal != 3 || len(h.Errors) != 2 || h.ErrorsHidden != 1 || h.Errors[0].Count != 2 {
		t.Errorf("errors: %+v", h)
	}
}

func TestCompareRelease(t *testing.T) {
	for _, c := range []struct {
		ab, av, bb, bv string
		want           int
	}{
		{"20261203-a", "", "20261201-b", "", 1},
		{"20261201-a", "", "20261203-b", "", -1},
		{"", "0.10.0", "", "0.9.0", 1},
		{"", "1.2", "", "1.2.0", 0},
		{"", "1.0", "x", "0.9", 1}, // one side has no build: versions decide
		{"", "garbage", "", "0", 0},
	} {
		got := compareRelease(c.ab, c.av, c.bb, c.bv)
		if (got > 0) != (c.want > 0) || (got < 0) != (c.want < 0) {
			t.Errorf("compareRelease(%q,%q,%q,%q) = %d, want sign %d", c.ab, c.av, c.bb, c.bv, got, c.want)
		}
	}
}

func TestDetailViaAndRowMsAreCountedNotKeyed(t *testing.T) {
	mk := func(detail, via, band string, ms any) string {
		return variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
			row := rep["rows"].([]any)[0].(map[string]any)
			for k, v := range map[string]any{"detail": detail, "via": via, "band": band, "ms": ms} {
				if v == "" || v == nil {
					delete(row, k)
				} else {
					row[k] = v
				}
			}
		})
	}
	lines := []string{
		mk("type_to_search", "fuzzy", "mid", 1800),
		mk("type_to_search", "fuzzy", "mid", 200),
		mk("type_to_search", "label", "high", 100),
		mk("none_chosen", "fuzzy", "low", nil),
		mk("", "", "", nil),
	}
	l, _ := Read([]string{writeLog(t, "a.jsonl", lines...)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	var is Issue
	for _, c := range h.Issues {
		if c.Label == "How did you hear about us?" {
			is = c
		}
	}
	if is.Count != 5 {
		t.Fatalf("detail, via and ms must not split the issue: count %d in %+v", is.Count, h.Issues)
	}
	if len(is.Details) != 2 || is.Details[0] != (Tally{"type_to_search", 3}) || is.Details[1] != (Tally{"none_chosen", 1}) {
		t.Errorf("details: %+v", is.Details)
	}
	if len(is.Vias) != 3 || is.Vias[0] != (Tally{"fuzzy/mid", 2}) || is.Vias[1] != (Tally{"fuzzy/low", 1}) || is.Vias[2] != (Tally{"label/high", 1}) {
		t.Errorf("vias: %+v", is.Vias)
	}
	if is.MedianMs == nil || *is.MedianMs != 200 {
		t.Errorf("median ms: %v", is.MedianMs)
	}
	// A row with no ms at all has no median, and its tallies are [] in JSON, never null.
	l2, _ := Read([]string{writeLog(t, "b.jsonl", mk("", "", "", nil))})
	is2 := onlyHost(t, Aggregate(l2, Options{Limit: 50})).Issues[0]
	raw, _ := json.Marshal(is2)
	if is2.MedianMs != nil || !strings.Contains(string(raw), `"details":[]`) || !strings.Contains(string(raw), `"vias":[]`) || strings.Contains(string(raw), "median_ms") {
		t.Errorf("empty case json: %s", raw)
	}
}

func TestCallsMeaningStatesAndSlowestFields(t *testing.T) {
	var lines []string
	for i, c := range []int{1, 3, 9} {
		lines = append(lines, variant(t, "2026-12-03T10:00:0"+string(rune('0'+i))+"Z", "b1", "h.example", func(_, rep map[string]any) {
			rep["calls"] = map[string]any{"contacts": c, "choose": c * 2, "similar": 0}
			rep["meaning"] = map[string]any{"state": []string{"ran", "ran", "down"}[i], "omitted": 0}
			var slow []any
			for j := 0; j < 6; j++ { // six widget/kind groups; only five are kept
				slow = append(slow, map[string]any{"widget": "native", "kind": "k" + string(rune('a'+j)), "ms": (j + 1) * 100 * (i + 1), "reason": "filled"})
			}
			rep["slow"] = slow[:5]
			if i == 2 {
				rep["slow"] = slow[1:]
			}
		}))
	}
	// A step report with calls and slow entries is not Fill's and is left out.
	lines = append(lines, variant(t, "2026-12-03T10:00:09Z", "b1", "h.example", func(_, rep map[string]any) {
		rep["trigger"] = "step"
		rep["calls"] = map[string]any{"contacts": 99, "choose": 99, "similar": 99}
	}))
	l, _ := Read([]string{writeLog(t, "a.jsonl", lines...)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	if h.Calls == nil || h.Calls.N != 3 || h.Calls.ContactsMedian != 3 || h.Calls.ChooseMedian != 6 || h.Calls.SimilarMedian != 0 {
		t.Errorf("calls: %+v", h.Calls)
	}
	if h.MeaningStates["ran"] != 2 || h.MeaningStates["down"] != 1 || len(h.MeaningStates) != 2 {
		t.Errorf("meaning states: %v", h.MeaningStates)
	}
	if len(h.Slowest) != maxSlowGroups {
		t.Fatalf("slowest: %+v", h.Slowest)
	}
	for i := 1; i < len(h.Slowest); i++ {
		if h.Slowest[i-1].MedianMs < h.Slowest[i].MedianMs {
			t.Errorf("slowest not sorted by median: %+v", h.Slowest)
		}
	}
	if top := h.Slowest[0]; top.Widget != "native" || top.Kind != "kf" || top.N != 1 || top.MaxMs != 1800 {
		t.Errorf("top slow group: %+v", top)
	}
}

func TestNoCallsNoMeaningNoSlowLeavesThemOut(t *testing.T) {
	l, _ := Read([]string{writeLog(t, "a.jsonl", variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
		delete(rep, "calls")
		delete(rep, "meaning")
		delete(rep, "slow")
	}))})
	h := onlyHost(t, Aggregate(l, Options{Limit: 5}))
	raw, _ := json.Marshal(h)
	if h.Calls != nil || h.MeaningStates != nil || h.Slowest != nil || strings.Contains(string(raw), "slowest") || strings.Contains(string(raw), "meaning_states") {
		t.Errorf("absent data must not read as zeros: %s", raw)
	}
}

func TestJSONV2DuplicateKeysAreSkippedNotFatal(t *testing.T) {
	good := variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", nil)
	dupTop := strings.Replace(good, `"host":"h.example"`, `"host":"h.example","host":"other.example"`, 1)
	dupNested := strings.Replace(good, `"trigger":"fill"`, `"trigger":"fill","trigger":"step"`, 1)
	if dupTop == good || dupNested == good {
		t.Fatal("the duplicate-key fixtures were not built")
	}
	l, err := Read([]string{writeLog(t, "a.jsonl", good, dupTop, dupNested, good)})
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != 4 || l.Skipped != 2 || len(l.Lines) != 2 {
		t.Errorf("total %d skipped %d parsed %d, want 4, 2, 2", l.Total, l.Skipped, len(l.Lines))
	}
}

func TestJSONV2UnknownMembersToleratedNamesCaseSensitive(t *testing.T) {
	extra := variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", func(line, rep map[string]any) {
		line["futureLineField"] = map[string]any{"a": 1}
		rep["futureReportField"] = []any{1, 2}
		rep["rows"].([]any)[0].(map[string]any)["futureRowField"] = "x"
	})
	wrongCase := strings.Replace(variant(t, "2026-12-03T10:00:00Z", "b1", "h.example", nil), `"host":`, `"Host":`, 1)
	l, err := Read([]string{writeLog(t, "a.jsonl", extra, wrongCase)})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Lines) != 1 || l.Skipped != 1 || len(l.Lines[0].Report.Rows) != 2 {
		t.Errorf("parsed %d skipped %d: unknown members must be tolerated and a wrong-case name must not match host", len(l.Lines), l.Skipped)
	}
}

// rowsLine is a report line of trigger with exactly these rows, each a [reason, label, name, kind] (cls standard).
func rowsLine(t *testing.T, at, host, trigger string, rows ...[4]string) string {
	t.Helper()
	return variant(t, at, "b1", host, func(_, rep map[string]any) {
		rep["trigger"] = trigger
		out := []any{}
		for _, r := range rows {
			out = append(out, map[string]any{"reason": r[0], "label": r[1], "name": r[2], "kind": r[3], "widget": "native", "cls": "standard", "automationId": "", "autocomplete": "", "required": false, "options": 0})
		}
		rep["rows"] = out
	})
}

func hostOf(t *testing.T, opt Options, lines ...string) Host {
	t.Helper()
	l, err := Read([]string{writeLog(t, "a.jsonl", lines...)})
	if err != nil {
		t.Fatal(err)
	}
	return onlyHost(t, Aggregate(l, opt))
}

func TestAnsweredSinceHidesEarlierRowsOfTheSameField(t *testing.T) {
	const host = "jobs.example"
	for _, reason := range []string{"no_match", "not_run", "manual"} {
		miss := rowsLine(t, "2026-12-03T20:00:00Z", host, "fill", [4]string{reason, "Notice period", "notice", "text"}, [4]string{"no_match", "Still open", "other", "text"})
		learned := rowsLine(t, "2026-12-03T21:00:00Z", host, "capture", [4]string{"learned", "Notice period", "notice", "text"})
		h := hostOf(t, Options{Limit: 50}, miss, learned)
		if h.IssuesTotal != 1 || len(h.Issues) != 1 || h.Issues[0].Label != "Still open" || h.IssuesAnswered != 1 {
			t.Errorf("%s: default view: total %d issues %+v answered %d", reason, h.IssuesTotal, h.Issues, h.IssuesAnswered)
		}
		all := hostOf(t, Options{Limit: 50, All: true}, miss, learned)
		if all.IssuesTotal != 2 || all.IssuesAnswered != 0 {
			t.Fatalf("%s: --all: total %d answered %d", reason, all.IssuesTotal, all.IssuesAnswered)
		}
		for _, is := range all.Issues {
			want := ""
			if is.Label == "Notice period" {
				want = "2026-12-03T21:00:00Z"
			}
			if is.AnsweredSince != want {
				t.Errorf("%s: %q answered since %q, want %q", reason, is.Label, is.AnsweredSince, want)
			}
		}
	}
}

func TestLearnedRowsAreNeverListedAsIssues(t *testing.T) {
	learned := rowsLine(t, "2026-12-03T21:00:00Z", "jobs.example", "capture", [4]string{"learned", "Notice period", "notice", "text"})
	h := hostOf(t, Options{Limit: 50, All: true}, learned)
	if h.IssuesTotal != 0 || len(h.Issues) != 0 || h.Triggers["capture"] != 1 {
		t.Errorf("issues %+v triggers %v", h.Issues, h.Triggers)
	}
}

func TestAnsweredOnlyByALaterCaptureOnTheSameHostAndField(t *testing.T) {
	const host = "jobs.example"
	miss := func(at string) string {
		return rowsLine(t, at, host, "fill", [4]string{"no_match", "Notice period", "notice", "text"})
	}
	learn := func(at, h, label, name, kind string) string {
		return rowsLine(t, at, h, "capture", [4]string{"learned", label, name, kind})
	}
	open := func(name string, want bool, lines ...string) {
		t.Helper()
		h := hostOf(t, Options{Limit: 50}, lines...)
		if got := len(h.Issues) == 1; got != want {
			t.Errorf("%s: still open = %v, want %v (answered %d)", name, got, want, h.IssuesAnswered)
		}
	}
	// A report is one host's: the same field on another host does not answer this one.
	l, _ := Read([]string{writeLog(t, "o.jsonl", miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", "other.example", "Notice period", "notice", "text"))})
	for _, p := range Aggregate(l, Options{Limit: 50}).Portals {
		for _, h := range p.Hosts {
			if h.Host == host && (len(h.Issues) != 1 || h.IssuesAnswered != 0) {
				t.Errorf("another host's capture answered %s: %+v", host, h)
			}
		}
	}
	open("learned before the miss", true, learn("2026-12-03T19:00:00Z", host, "Notice period", "notice", "text"), miss("2026-12-03T20:00:00Z"))
	open("learned, then it was missed again", true, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", host, "Notice period", "notice", "text"), miss("2026-12-03T22:00:00Z"))
	open("same instant is not later", true, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T20:00:00Z", host, "Notice period", "notice", "text"))
	open("another label", true, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", host, "Start date", "notice", "text"))
	open("another name", true, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", host, "Notice period", "start", "text"))
	open("another kind", true, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", host, "Notice period", "notice", "select"))
	open("answered", false, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T21:00:00Z", host, "Notice period", "notice", "text"))
	// Of several captures the first one after the last miss is the time reported.
	h := hostOf(t, Options{Limit: 50, All: true}, miss("2026-12-03T20:00:00Z"), learn("2026-12-03T23:00:00Z", host, "Notice period", "notice", "text"), learn("2026-12-03T21:00:00Z", host, "Notice period", "notice", "text"))
	if len(h.Issues) != 1 || h.Issues[0].AnsweredSince != "2026-12-03T21:00:00Z" {
		t.Errorf("first capture after the miss: %+v", h.Issues)
	}
}

func TestOnlyNoMatchNotRunAndManualCanBeAnswered(t *testing.T) {
	for _, reason := range []string{"no_option", "untouchable", "empty_required", "invalid", "check", "corrected"} {
		miss := rowsLine(t, "2026-12-03T20:00:00Z", "jobs.example", "fill", [4]string{reason, "Notice period", "notice", "text"})
		learned := rowsLine(t, "2026-12-03T21:00:00Z", "jobs.example", "capture", [4]string{"learned", "Notice period", "notice", "text"})
		h := hostOf(t, Options{Limit: 50}, miss, learned)
		if len(h.Issues) != 1 || h.IssuesAnswered != 0 || h.Issues[0].AnsweredSince != "" {
			t.Errorf("%s was answered: %+v", reason, h)
		}
	}
}

func TestAFieldWithNoLabelAndNoNameIsNeverAnswered(t *testing.T) {
	anon := func(at, trigger, reason string) string {
		return variant(t, at, "b1", "jobs.example", func(_, rep map[string]any) {
			rep["trigger"] = trigger
			rep["rows"] = []any{map[string]any{"reason": reason, "label": "", "name": "", "kind": "select", "widget": "native", "cls": "self_id", "automationId": "", "autocomplete": "", "required": false, "options": 0}}
		})
	}
	h := hostOf(t, Options{Limit: 50}, anon("2026-12-03T20:00:00Z", "fill", "no_match"), anon("2026-12-03T21:00:00Z", "capture", "learned"))
	if len(h.Issues) != 1 || h.IssuesAnswered != 0 {
		t.Errorf("an unnamed self-ID field was answered by another unnamed one: %+v", h)
	}
}

func TestBankReadTimingSplitsNativeFromQueue(t *testing.T) {
	timed := func(at string, bank int, native, chunks *int) string {
		return variant(t, at, "b1", "jobs.example", func(_, rep map[string]any) {
			ms := rep["ms"].(map[string]any)
			ms["bank"] = bank
			if native != nil {
				ms["bankNative"], ms["bankChunks"] = *native, *chunks
			}
		})
	}
	n := func(v int) *int { return &v }
	h := hostOf(t, Options{Limit: 50},
		timed("2026-12-03T20:00:01Z", 3200, n(300), n(3)),
		timed("2026-12-03T20:00:02Z", 900, n(100), n(1)),
		timed("2026-12-03T20:00:03Z", 40, n(30), n(1)),
		timed("2026-12-03T20:00:04Z", 700, nil, nil),   // an older build: counted in the bank wait, not in the native split
		timed("2026-12-03T20:00:05Z", 10, n(50), n(2)), // native over the wait: overhead is never negative
	)
	tm := h.Timing
	if tm == nil || tm.N != 5 || tm.BankMedianMs != 700 || tm.BankMaxMs != 3200 || tm.BankSlow != 3 {
		t.Fatalf("bank wait: %+v", tm)
	}
	b := tm.BankNative
	if b == nil || b.N != 4 || b.NativeMedianMs != 50 || b.NativeMaxMs != 300 || b.OverheadMedianMs != 10 || b.ChunksMedian != 1 {
		t.Fatalf("native split: %+v", b)
	}
	none := hostOf(t, Options{Limit: 50}, timed("2026-12-03T20:00:01Z", 900, nil, nil))
	if none.Timing == nil || none.Timing.BankNative != nil || none.Timing.BankMedianMs != 900 {
		t.Errorf("untimed reads must not read as a zero-time native split: %+v", none.Timing)
	}
}

// The meaning check's calls (ms.similar): how long vani took inside the Mac app, what the hops around it cost, and how many
// were answered by the resident process. A cached, untimed or unanswered call is counted as such, never as a 0 ms native call.
func TestMeaningCheckTimingSplitsNativeFromOverhead(t *testing.T) {
	sim := func(at string, made int, calls ...map[string]any) string {
		return variant(t, at, "b1", "jobs.example", func(_, rep map[string]any) {
			list := make([]any, len(calls))
			for i, c := range calls {
				list[i] = c
			}
			rep["ms"].(map[string]any)["similar"] = list
			rep["calls"].(map[string]any)["similar"] = made
		})
	}
	call := func(via string, wall int, native int, warm ...bool) map[string]any {
		c := map[string]any{"via": via, "wall": wall}
		if native >= 0 {
			c["native"] = native
		}
		if len(warm) > 0 {
			c["warm"] = warm[0]
		}
		return c
	}
	h := hostOf(t, Options{Limit: 50},
		sim("2026-12-05T10:00:01Z", 3, call("oneshot", 2100, 980), call("cache", 4, -1), call("resident", 300, 90, true)),
		sim("2026-12-05T10:00:02Z", 3, call("resident", 1400, 1010, false), call("fallback", 2500, 1900), call("untimed", 20, -1)),
		sim("2026-12-05T10:00:03Z", 2, call("pending", 4000, -1)),     // one of two calls timed at all
		sim("2026-12-05T10:00:04Z", 1, call("oneshot", 100, 300)),     // native over the wall: overhead never negative
		variant(t, "2026-12-05T10:00:05Z", "b1", "jobs.example", nil), // an older build: no ms.similar
	)
	s := h.Timing.Similar
	if s == nil {
		t.Fatalf("no meaning-check split: %+v", h.Timing)
	}
	want := SimilarNative{Reports: 4, Made: 9, Entries: 8, N: 5, NativeMedianMs: 980, NativeMaxMs: 1900, OverheadMedianMs: 390,
		Resident: 2, ResidentWarm: 1, Oneshot: 2, Fallback: 1, Cached: 1, Untimed: 1, Pending: 1}
	if *s != want {
		t.Errorf("split:\n got %+v\nwant %+v", *s, want)
	}
	none := hostOf(t, Options{Limit: 50}, variant(t, "2026-12-05T10:00:01Z", "b1", "jobs.example", nil))
	if none.Timing == nil || none.Timing.Similar != nil {
		t.Errorf("a log with no timed call must not read as a zero-time split: %+v", none.Timing)
	}
	// Only untimed entries: counted, with no native figures to show.
	untimed := hostOf(t, Options{Limit: 50}, sim("2026-12-05T10:00:01Z", 1, call("untimed", 30, -1)))
	if u := untimed.Timing.Similar; u == nil || u.N != 0 || u.Untimed != 1 || u.NativeMedianMs != 0 {
		t.Errorf("untimed only: %+v", u)
	}
}

// A damaged or hostile entry (a native time on a cached call, a negative wall, an unknown via) is not a timed call.
func TestMeaningCheckTimingIgnoresMalformedEntries(t *testing.T) {
	line := variant(t, "2026-12-05T10:00:01Z", "b1", "jobs.example", func(_, rep map[string]any) {
		rep["ms"].(map[string]any)["similar"] = []any{
			map[string]any{"via": "cache", "wall": 3, "native": 1},
			map[string]any{"via": "oneshot", "wall": -5, "native": 1},
			map[string]any{"via": "resident", "wall": 10, "native": 5},
			map[string]any{"via": "warp", "wall": 10, "native": 5},
			"not an object",
		}
	})
	h := hostOf(t, Options{Limit: 50}, line)
	if s := h.Timing.Similar; s == nil || s.N != 0 || s.Untimed != 5 {
		t.Errorf("malformed entries must count as untimed, not as native calls: %+v", s)
	}
}

func TestBankNativeFieldsMustComeTogether(t *testing.T) {
	// A hostile or damaged log: native time without a chunk count is not a timed read.
	line := variant(t, "2026-12-03T20:00:01Z", "b1", "jobs.example", func(_, rep map[string]any) {
		rep["ms"].(map[string]any)["bankNative"] = 500
	})
	h := hostOf(t, Options{Limit: 50}, line)
	if h.Timing == nil || h.Timing.BankNative != nil {
		t.Errorf("half a timing was used: %+v", h.Timing)
	}
}

// The prompt details the extension names (fillreportwire.ts DETAILS) are read and tallied like the older ones: this reader
// holds no list of its own, so a name the extension adds needs no change here, and this keeps it that way.
func TestWorkdayPromptDetailsAreTallied(t *testing.T) {
	details := []string{"no_option_matched", "only_categories", "prompt_slow", "prompt_stuck", "prompt_gone", "list_empty", "fill_error", "search_slow"}
	var lines []string
	for _, d := range details {
		lines = append(lines, variant(t, "2026-12-04T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
			rep["rows"].([]any)[0].(map[string]any)["detail"] = d
		}))
	}
	l, _ := Read([]string{writeLog(t, "p.jsonl", lines...)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	var is Issue
	for _, c := range h.Issues {
		if c.Label == "How did you hear about us?" {
			is = c
		}
	}
	if is.Count != len(details) || len(is.Details) != len(details) {
		t.Fatalf("each prompt detail is one row of one issue: count %d, details %+v", is.Count, is.Details)
	}
	seen := map[string]int{}
	for _, tl := range is.Details {
		seen[tl.Value] = tl.Count
	}
	for _, d := range details {
		if seen[d] != 1 {
			t.Errorf("detail %q: tallied %d times, want 1 (%+v)", d, seen[d], is.Details)
		}
	}
}

// Guards existing behaviour (it passes on the code before the fill report grew list_empty and fill_error): a detail this reader
// has never heard of (a newer extension's) keeps the row, counted as an issue with its detail, never dropped for it.
func TestUnknownDetailGuardKeepsTheRow(t *testing.T) {
	line := variant(t, "2026-12-04T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
		rep["rows"].([]any)[0].(map[string]any)["detail"] = "a_detail_from_a_newer_build"
	})
	l, _ := Read([]string{writeLog(t, "u.jsonl", line)})
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	var is Issue
	for _, c := range h.Issues {
		if c.Label == "How did you hear about us?" {
			is = c
		}
	}
	if is.Count != 1 || len(is.Details) != 1 || is.Details[0].Value != "a_detail_from_a_newer_build" {
		t.Fatalf("the row must survive with its detail: count %d, details %+v", is.Count, is.Details)
	}
}

func TestSensitiveRowAttributesDefensivelyBlanked(t *testing.T) {
	line := variant(t, "2026-12-04T10:00:00Z", "b1", "h.example", func(_, rep map[string]any) {
		rep["rows"] = []any{
			map[string]any{"reason": "manual", "kind": "select", "widget": "combobox", "cls": "self_id", "label": "Gender", "name": "gender_field", "automationId": "genderDD", "autocomplete": "sex", "required": false, "options": 3},
			map[string]any{"reason": "untouchable", "kind": "password", "widget": "native", "cls": "secret", "label": "Password", "name": "pw_field", "automationId": "pwInput", "autocomplete": "current-password", "required": true, "options": 0},
		}
	})
	l, err := Read([]string{writeLog(t, "s.jsonl", line)})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range l.Lines[0].Report.Rows {
		if row.Label != "" || row.Name != "" || row.AutomationID != "" || row.Autocomplete != "" {
			t.Errorf("Read must blank sensitive row fields, got %+v", row)
		}
	}
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	if len(h.Issues) != 2 {
		t.Fatalf("want 2 issues, got %+v", h.Issues)
	}
	for _, is := range h.Issues {
		if is.Label != "" || is.Name != "" || is.AutomationID != "" {
			t.Errorf("Aggregate must blank sensitive issue fields, got %+v", is)
		}
	}
}

func TestSubmitStatsAggregationAndBackwardCompat(t *testing.T) {
	// Older report without submit block must decode cleanly and leave h.Submit nil when alone.
	legacy := variant(t, "2026-12-03T19:00:00Z", "b0", "legacy.example", func(_, rep map[string]any) {
		rep["trigger"] = "submit"
		rep["rows"] = []any{}
	})
	l0, err := Read([]string{writeLog(t, "legacy.jsonl", legacy)})
	if err != nil {
		t.Fatal(err)
	}
	h0 := onlyHost(t, Aggregate(l0, Options{Limit: 50}))
	if h0.Submit != nil {
		t.Fatalf("legacy host without submit blocks should have nil Submit, got %+v", h0.Submit)
	}

	// Host with mixed submit outcomes, gates, confirmVias, confirmMs, and postClickMissed.
	mk := func(at string, sub map[string]any) string {
		return variant(t, at, "b1", "sub.example", func(_, rep map[string]any) {
			rep["trigger"] = "submit"
			rep["rows"] = []any{}
			rep["submit"] = sub
		})
	}
	lines := []string{
		mk("2026-12-03T20:00:01Z", map[string]any{"outcome": "confirmed", "controls": 1, "confirmVia": "mutation", "confirmMs": 200}),
		mk("2026-12-03T20:00:02Z", map[string]any{"outcome": "confirmed", "controls": 1, "confirmVia": "redirect", "confirmMs": 1400}),
		mk("2026-12-03T20:00:03Z", map[string]any{"outcome": "confirmed", "controls": 1, "confirmVia": "mutation", "confirmMs": 400}),
		mk("2026-12-03T20:00:04Z", map[string]any{"outcome": "blocked", "gate": "audit"}),
		mk("2026-12-03T20:00:05Z", map[string]any{"outcome": "blocked", "gate": "audit"}),
		mk("2026-12-03T20:00:06Z", map[string]any{"outcome": "blocked", "gate": "controls", "controls": 2}),
		mk("2026-12-03T20:00:07Z", map[string]any{"outcome": "unconfirmed", "controls": 1, "confirmVia": "none", "confirmMs": 10000, "postClickMissed": 3}),
		mk("2026-12-03T20:00:08Z", map[string]any{"outcome": "aborted", "gate": "controls", "controls": 0}),
	}
	l, err := Read([]string{writeLog(t, "submit.jsonl", lines...)})
	if err != nil {
		t.Fatal(err)
	}
	h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
	if h.Submit == nil {
		t.Fatal("want non-nil Submit stats")
	}
	s := h.Submit
	if s.Reports != 8 {
		t.Errorf("Reports = %d, want 8", s.Reports)
	}
	if s.Outcomes["confirmed"] != 3 || s.Outcomes["blocked"] != 3 || s.Outcomes["unconfirmed"] != 1 || s.Outcomes["aborted"] != 1 {
		t.Errorf("Outcomes = %+v", s.Outcomes)
	}
	if s.Gates["audit"] != 2 || s.Gates["controls"] != 2 {
		t.Errorf("Gates = %+v", s.Gates)
	}
	if s.ConfirmVias["mutation"] != 2 || s.ConfirmVias["redirect"] != 1 || s.ConfirmVias["none"] != 1 {
		t.Errorf("ConfirmVias = %+v", s.ConfirmVias)
	}
	// confirmMs sorted: [200, 400, 1400, 10000] -> percentile(0.5) index = int(0.5*(4-1)) = 1 -> 400; max = 10000.
	if s.ConfirmMedianMs == nil || *s.ConfirmMedianMs != 400 || s.ConfirmMaxMs == nil || *s.ConfirmMaxMs != 10000 {
		t.Errorf("ConfirmMs: median=%v max=%v", s.ConfirmMedianMs, s.ConfirmMaxMs)
	}
	if s.PostClickMissed != 3 {
		t.Errorf("PostClickMissed = %d, want 3", s.PostClickMissed)
	}
}

// TestSubmitReportThatDidNotExamineTheFormIsNotEvidenceOfAFix: a later build's
// submit report with no rows says an earlier submit row is gone only when that
// report looked at the form. A refusal before the audit (Submit off, a submit
// already pending, no control) or a background report (no form read, scan
// fields 0) leaves no rows by design; a submit that passed the audit and
// clicked did look, and its silence still counts.
func TestSubmitReportThatDidNotExamineTheFormIsNotEvidenceOfAFix(t *testing.T) {
	asSubmit := func(_, rep map[string]any) { rep["trigger"] = "submit" }
	old := variant(t, "2026-12-01T10:00:00Z", "20261201-aaaaaaaa", "h.example", asSubmit)
	later := func(submit map[string]any, fields int) string {
		return variant(t, "2026-12-03T10:00:00Z", "20261203-bbbbbbbb", "h.example", func(_, rep map[string]any) {
			rep["trigger"], rep["rows"], rep["submit"] = "submit", []any{}, submit
			rep["scan"].(map[string]any)["fields"] = fields
		})
	}
	cases := []struct {
		name  string
		line  string
		fixed bool
	}{
		{"submit off", later(map[string]any{"outcome": "blocked", "gate": "off"}, 0), false},
		{"submit already pending, earlier scan", later(map[string]any{"outcome": "blocked", "gate": "pending"}, 7), false},
		{"no submit control", later(map[string]any{"outcome": "aborted", "gate": "controls", "controls": 0}, 7), false},
		{"background error", later(map[string]any{"outcome": "error"}, 0), false},
		{"background redirect confirm", later(map[string]any{"outcome": "confirmed", "confirmVia": "redirect", "confirmMs": 40}, 0), false},
		{"audited and confirmed", later(map[string]any{"outcome": "confirmed", "controls": 1, "confirmVia": "mutation", "confirmMs": 40}, 7), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, err := Read([]string{writeLog(t, "a.jsonl", old, c.line)})
			if err != nil {
				t.Fatal(err)
			}
			if l.Skipped != 0 || len(l.Lines) != 2 {
				t.Fatalf("fixture lines: read %d skipped %d", len(l.Lines), l.Skipped)
			}
			h := onlyHost(t, Aggregate(l, Options{Limit: 50}))
			if len(h.Issues) == 0 {
				t.Fatal("fixture has no submit rows")
			}
			for _, is := range h.Issues {
				if is.PossiblyFixed != c.fixed {
					t.Errorf("possibly fixed = %v, want %v: %+v", is.PossiblyFixed, c.fixed, is)
				}
			}
		})
	}
}

func TestClassifyHostMatchesSharedVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "portal-hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []struct {
			Host   string  `json:"host"`
			Portal *string `json:"portal"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Cases) == 0 {
		t.Fatal("portal-hosts.json has no cases")
	}
	for _, c := range vectors.Cases {
		want := ""
		if c.Portal != nil {
			want = *c.Portal
		}
		if got := classifyHost(c.Host); got != want {
			t.Errorf("classifyHost(%q) = %q, want %q", c.Host, got, want)
		}
	}

	// Verify full parity with the 4 classified job boards in aggregator-hosts.json and that
	// all other aggregators stay unclassified (matching extension/src/jobsites.ts classifyHost).
	aggRaw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "aggregator-hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Sites []struct {
			ID      string   `json:"id"`
			Domains []string `json:"domains"`
		} `json:"sites"`
		Reject []string `json:"reject"`
	}
	if err := json.Unmarshal(aggRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	classifiedBoards := map[string]bool{"linkedin": true, "glassdoor": true, "naukri": true, "indeed": true}
	for _, site := range manifest.Sites {
		want := ""
		if classifiedBoards[site.ID] {
			want = site.ID
		}
		for _, domain := range site.Domains {
			for _, candidate := range []string{domain, "www." + domain, "JOBS." + strings.ToUpper(domain) + "."} {
				if got := classifyHost(candidate); got != want {
					t.Errorf("classifyHost(%q) for site %q = %q, want %q", candidate, site.ID, got, want)
				}
			}
		}
	}
}

func TestEffectivePortalIndeedDoubleDotFallsBackToTopHost(t *testing.T) {
	// extension/src/background.ts picks classifyHost(host) ?? classifyHost(topHost); in
	// TypeScript "indeed.com.." is not Indeed, so the report belongs to the top host.
	for _, tc := range []struct{ host, want string }{
		{"indeed.com..", "greenhouse"},
		{"indeed.com.", "indeed"},
		{"indeed.com", "indeed"},
	} {
		ln := &Line{Host: tc.host, TopHost: "boards.greenhouse.io", Report: Report{Portal: "other"}}
		if got := effectivePortal(ln); got != tc.want {
			t.Errorf("effectivePortal(host=%q, top=greenhouse) = %q, want %q", tc.host, got, tc.want)
		}
	}
}

func TestEffectivePortalHistoricalGreenhouseRepro(t *testing.T) {
	// Reproduces the 3-report boards.greenhouse.io log:
	// 1 content-script fill report stamped "greenhouse" + 2 historical background reports stamped "other".
	fillLine := variant(t, "2026-12-03T20:00:00Z", "20261203-a3cfb9c8", "boards.greenhouse.io", func(line, rep map[string]any) {
		line["topHost"] = "boards.greenhouse.io"
		rep["portal"] = "greenhouse"
		rep["trigger"] = "fill"
	})
	framesLine := variant(t, "2026-12-03T20:00:01Z", "20261203-a3cfb9c8", "boards.greenhouse.io", func(line, rep map[string]any) {
		line["topHost"] = "boards.greenhouse.io"
		rep["portal"] = "other"
		rep["trigger"] = "frames"
		rep["exit"] = "timeout"
		rep["scan"].(map[string]any)["fields"] = 0
		rep["rows"] = []any{map[string]any{
			"reason": "frame_no_answer", "kind": "", "widget": "", "cls": "standard",
			"label": "", "name": "", "automationId": "", "autocomplete": "", "required": false, "options": 0,
		}}
		delete(rep, "ms")
		delete(rep, "err")
	})
	submitLine := variant(t, "2026-12-03T20:00:05Z", "20261203-a3cfb9c8", "boards.greenhouse.io", func(line, rep map[string]any) {
		line["topHost"] = "boards.greenhouse.io"
		rep["portal"] = "other"
		rep["trigger"] = "submit"
		rep["exit"] = "done"
		rep["scan"].(map[string]any)["fields"] = 0
		rep["rows"] = []any{}
		rep["submit"] = map[string]any{"outcome": "confirmed", "confirmVia": "redirect", "confirmMs": 250}
		delete(rep, "ms")
		delete(rep, "err")
	})

	path := writeLog(t, "fill-reports.jsonl", fillLine, framesLine, submitLine)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Read([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	// Unfiltered query merges all 3 reports into a single "greenhouse" portal bucket.
	unfiltered := Aggregate(l, Options{Limit: 50})
	if unfiltered.Matched != 3 || len(unfiltered.Portals) != 1 || unfiltered.Portals[0].Portal != "greenhouse" {
		t.Fatalf("unfiltered = %+v, want 1 portal 'greenhouse' with 3 matched", unfiltered)
	}
	h := onlyHost(t, unfiltered)
	if h.Host != "boards.greenhouse.io" || h.Reports != 3 || h.Triggers["fill"] != 1 || h.Triggers["frames"] != 1 || h.Triggers["submit"] != 1 {
		t.Errorf("unfiltered host = %+v", h)
	}
	if h.Submit == nil || h.Submit.Reports != 1 || h.Submit.Outcomes["confirmed"] != 1 {
		t.Errorf("unfiltered submit = %+v", h.Submit)
	}

	// Filtered --portal greenhouse matches all 3 reports.
	filtered := Aggregate(l, Options{Portal: "greenhouse", Limit: 50})
	if filtered.Matched != 3 || len(filtered.Portals) != 1 || filtered.Portals[0].Portal != "greenhouse" || filtered.Portals[0].Reports != 3 {
		t.Fatalf("filtered greenhouse = %+v, want 3 reports under greenhouse", filtered)
	}

	// Filtered --portal other matches 0 reports since both historical rows resolved to greenhouse.
	otherOnly := Aggregate(l, Options{Portal: "other", Limit: 50})
	if otherOnly.Matched != 0 || len(otherOnly.Portals) != 0 {
		t.Errorf("filtered other = %+v, want 0 matches", otherOnly)
	}

	// Read-time fallback must not mutate in-memory Line structs or the file on disk.
	if l.Lines[1].Report.Portal != "other" || l.Lines[2].Report.Portal != "other" {
		t.Errorf("in-memory Report.Portal mutated: %q, %q", l.Lines[1].Report.Portal, l.Lines[2].Report.Portal)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Errorf("log file on disk was mutated")
	}
}

func TestEffectivePortalFallbackPrecedenceAndPreservation(t *testing.T) {
	lines := []string{
		// Historical "other" with custom host and Greenhouse topHost -> resolves via topHost to "greenhouse".
		variant(t, "2026-12-03T20:00:00Z", "b1", "apply.acme.com", func(line, rep map[string]any) {
			line["topHost"] = "boards.greenhouse.io"
			rep["portal"] = "other"
		}),
		// Historical "other" with Lever host and Greenhouse topHost -> host wins ("lever").
		variant(t, "2026-12-03T20:00:01Z", "b1", "jobs.lever.co", func(line, rep map[string]any) {
			line["topHost"] = "boards.greenhouse.io"
			rep["portal"] = "other"
		}),
		// Historical "other" with unknown host and unknown topHost -> stays "other".
		variant(t, "2026-12-03T20:00:02Z", "b1", "careers.acme.com", func(line, rep map[string]any) {
			line["topHost"] = "acme.com"
			rep["portal"] = "other"
		}),
		// Content-script non-"other" portal "generic_ats" on Greenhouse host -> preserved verbatim.
		variant(t, "2026-12-03T20:00:03Z", "b1", "boards.greenhouse.io", func(line, rep map[string]any) {
			line["topHost"] = "boards.greenhouse.io"
			rep["portal"] = "generic_ats"
		}),
		// Content-script non-"other" portal "general" on Ashby host -> preserved verbatim.
		variant(t, "2026-12-03T20:00:04Z", "b1", "jobs.ashbyhq.com", func(line, rep map[string]any) {
			line["topHost"] = "jobs.ashbyhq.com"
			rep["portal"] = "general"
		}),
		// Historical "other" on Workday shared host -> resolves to "workday".
		variant(t, "2026-12-03T20:00:05Z", "b1", "wd5.myworkdaysite.com", func(line, rep map[string]any) {
			line["topHost"] = "wd5.myworkdaysite.com"
			rep["portal"] = "other"
		}),
	}

	l, err := Read([]string{writeLog(t, "fill-reports.jsonl", lines...)})
	if err != nil {
		t.Fatal(err)
	}
	res := Aggregate(l, Options{Limit: 50})
	got := map[string][]string{}
	for _, p := range res.Portals {
		for _, h := range p.Hosts {
			got[p.Portal] = append(got[p.Portal], h.Host)
		}
	}
	want := map[string][]string{
		"greenhouse":  {"apply.acme.com"},
		"lever":       {"jobs.lever.co"},
		"other":       {"careers.acme.com"},
		"generic_ats": {"boards.greenhouse.io"},
		"general":     {"jobs.ashbyhq.com"},
		"workday":     {"wd5.myworkdaysite.com"},
	}
	if len(got) != len(want) {
		t.Fatalf("portals = %v, want %v", got, want)
	}
	for portal, wantHosts := range want {
		if len(got[portal]) != len(wantHosts) || got[portal][0] != wantHosts[0] {
			t.Errorf("portal %q hosts = %v, want %v", portal, got[portal], wantHosts)
		}
	}
}

func TestV2MixedLogKeepsDefaultIssuesAndSupportsInventoryAndAttempt(t *testing.T) {
	v1Line := variant(t, "2026-12-03T10:00:00Z", "b1", "jobs.example", func(_, rep map[string]any) {
		rep["v"] = 1
		rep["portal"] = "greenhouse"
		rep["rows"] = []any{
			map[string]any{"reason": "no_option", "kind": "select", "widget": "combobox", "cls": "standard", "label": "Country", "name": "country", "automationId": "country", "autocomplete": "", "required": true, "options": 10},
		}
	})
	v2Fill := variant(t, "2026-12-03T10:05:00Z", "b2", "jobs.example", func(_, rep map[string]any) {
		rep["v"] = 2
		rep["portal"] = "greenhouse"
		rep["attemptId"] = "att-workday-42"
		rep["roundsDetail"] = []any{
			map[string]any{"scanned": 3, "untried": 3, "filled": 1, "mutated": true, "fillMs": 120, "settleMs": 40},
			map[string]any{"scanned": 3, "untried": 1, "filled": 0, "mutated": false, "stop": "quiet", "fillMs": 30, "settleMs": 0},
		}
		rep["frameTopology"] = map[string]any{"frames": 2, "crossOrigin": 1, "shadowRoots": 3}
		rep["rows"] = []any{
			map[string]any{"reason": "filled", "kind": "text", "widget": "native", "cls": "standard", "label": "Company", "name": "company", "automationId": "", "autocomplete": "", "required": true, "options": 0, "round": 1, "section": "Work Experience", "entryIndex": 1, "fieldIndex": 0},
			map[string]any{"reason": "has_value", "kind": "text", "widget": "native", "cls": "standard", "label": "Title", "name": "title", "automationId": "", "autocomplete": "", "required": false, "options": 0, "round": 1, "section": "Work Experience", "entryIndex": 1, "fieldIndex": 1},
			map[string]any{"reason": "no_option", "kind": "select", "widget": "combobox", "cls": "standard", "label": "Country", "name": "country", "automationId": "country", "autocomplete": "", "required": true, "options": 10, "round": 1, "section": "Work Experience", "entryIndex": 2, "fieldIndex": 2},
			map[string]any{"reason": "filled", "kind": "radio", "widget": "native", "cls": "self_id", "label": "ShouldBeBlanked", "name": "gender", "automationId": "g1", "autocomplete": "", "required": false, "options": 3, "section": "SecretSection"},
		}
	})
	v2Submit := variant(t, "2026-12-03T10:06:00Z", "b2", "jobs.example", func(_, rep map[string]any) {
		rep["v"] = 2
		rep["portal"] = "greenhouse"
		rep["trigger"] = "submit"
		rep["attemptId"] = "att-workday-42"
		rep["rows"] = []any{}
		rep["submit"] = map[string]any{"outcome": "confirmed", "controls": 1, "confirmVia": "url", "confirmMs": 200}
	})

	l, err := Read([]string{writeLog(t, "fill-reports.jsonl", v1Line, v2Fill, v2Submit)})
	if err != nil {
		t.Fatal(err)
	}
	if l.Skipped != 0 || len(l.Lines) != 3 {
		t.Fatalf("total=%d skipped=%d lines=%d, want 3/0/3", l.Total, l.Skipped, len(l.Lines))
	}

	// Default aggregation ignores filled and has_value rows, keeping failure aggregation unchanged.
	defRes := Aggregate(l, Options{Limit: 50})
	h := onlyHost(t, defRes)
	if h.IssuesTotal != 1 || h.Issues[0].Reason != "no_option" || h.Issues[0].Count != 2 {
		t.Fatalf("default issues = %+v, want 1 no_option issue with count 2", h.Issues)
	}
	if len(h.Inventory) != 0 || h.InventoryTotal != 0 {
		t.Fatalf("default aggregation must not populate Inventory: %+v", h.Inventory)
	}

	// Inventory mode includes filled, has_value, and failure rows, with self_id section/label blanked.
	invRes := Aggregate(l, Options{Limit: 50, Inventory: true})
	ih := onlyHost(t, invRes)
	if ih.InventoryTotal != 5 {
		t.Fatalf("inventory total = %d, want 5: %+v", ih.InventoryTotal, ih.Inventory)
	}
	for _, ie := range ih.Inventory {
		if ie.Cls == "self_id" && (ie.Label != "" || ie.Name != "" || ie.Section != "") {
			t.Fatalf("self_id inventory entry leaked metadata: %+v", ie)
		}
	}

	// InspectAttempt groups fill and submit events chronologically with roundsDetail and frameTopology.
	att := InspectAttempt(l, "att-workday-42", Options{})
	if att.Matched != 2 || len(att.Events) != 2 {
		t.Fatalf("attempt matched = %d, want 2", att.Matched)
	}
	if att.Events[0].Trigger != "fill" || att.Events[1].Trigger != "submit" {
		t.Fatalf("attempt event triggers = [%s, %s], want [fill, submit]", att.Events[0].Trigger, att.Events[1].Trigger)
	}
	if len(att.Events[0].RoundsDetail) != 2 || att.Events[0].RoundsDetail[1].Stop != "quiet" {
		t.Fatalf("roundsDetail = %+v", att.Events[0].RoundsDetail)
	}
	if att.Events[0].FrameTopology == nil || att.Events[0].FrameTopology.CrossOrigin != 1 || att.Events[0].FrameTopology.ShadowRoots != 3 {
		t.Fatalf("frameTopology = %+v", att.Events[0].FrameTopology)
	}
	for _, row := range att.Events[0].Rows {
		if row.Cls == "self_id" && (row.Label != "" || row.Section != "") {
			t.Fatalf("self_id attempt row leaked metadata: %+v", row)
		}
	}
}
