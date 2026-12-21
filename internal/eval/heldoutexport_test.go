package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestNormalizeTextTable(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"ascii runs", "a  b\t\nc", "a b c"},
		{"trim", "  \n a b \r\n", "a b"},
		{"nbsp", "a  b", "a b"},
		{"line separator", "a b c", "a b c"},
		{"ideographic space", "a　　b", "a b"},
		{"narrow nbsp and em space", "a  b", "a b"},
		{"next line", "a\u0085b", "a b"},
		{"python-only separators", "a\x1c\x1d\x1e\x1fb", "a b"},
		{"case kept", "Go  GO go", "Go GO go"},
		{"punctuation kept", "a, b.", "a, b."},
		{"invalid utf8 is dropped, as Python's errors=ignore", "a\xffb", "ab"},
	}
	for _, c := range cases {
		got, err := NormalizeText(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: NormalizeText(%q) = %q, %v; want %q", c.name, c.in, got, err, c.want)
		}
	}
}

func TestNormalizeTextEmptyRefused(t *testing.T) {
	for _, in := range []string{"", "   ", "  　\n"} {
		if _, err := NormalizeText(in); !errors.Is(err, ErrEmptyText) {
			t.Errorf("NormalizeText(%q) error = %v, want ErrEmptyText", in, err)
		}
		if _, err := NormalizedTextSHA256(in); !errors.Is(err, ErrEmptyText) {
			t.Errorf("NormalizedTextSHA256(%q) error = %v, want ErrEmptyText", in, err)
		}
	}
}

func TestNormalizeTextCutsOnRuneBoundary(t *testing.T) {
	// Exactly at the cap: kept whole.
	at := strings.Repeat("a", MaxNormalizedBytes)
	if got, _ := NormalizeText(at); len(got) != MaxNormalizedBytes {
		t.Fatalf("text at the cap: %d bytes, want %d", len(got), MaxNormalizedBytes)
	}
	// One byte over: cut to the cap.
	if got, _ := NormalizeText(at + "a"); len(got) != MaxNormalizedBytes {
		t.Fatalf("one over: %d bytes, want %d", len(got), MaxNormalizedBytes)
	}
	// A 3-byte rune straddling the cap is dropped whole, not split.
	for pad := 0; pad < 3; pad++ {
		in := strings.Repeat("a", MaxNormalizedBytes-3+pad) + "あtail"
		got, err := NormalizeText(in)
		if err != nil {
			t.Fatal(err)
		}
		// pad 0: the rune ends exactly at the cap and is kept; otherwise it
		// straddles the cap and is dropped whole.
		wantLen := MaxNormalizedBytes - 3 + pad
		if pad == 0 {
			wantLen = MaxNormalizedBytes
		}
		if len(got) != wantLen || strings.ContainsRune(got, '�') || (pad == 0) != strings.HasSuffix(got, "あ") {
			t.Errorf("pad %d: cut %d bytes (want %d), ends %q", pad, len(got), wantLen, got[len(got)-4:])
		}
	}
	// A trailing space left by the cut is trimmed.
	in := strings.Repeat("a", MaxNormalizedBytes-1) + " bbb"
	if got, _ := NormalizeText(in); strings.HasSuffix(got, " ") {
		t.Errorf("cut left trailing space")
	}
}

func TestNormalizedTextSHA256IsSha256OfNormalised(t *testing.T) {
	got, err := NormalizedTextSHA256("Hello   World\n")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("Hello World"))
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %s", got)
	}
}

func exportStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(filepath.Join(t.TempDir(), "labels"), filepath.Join(t.TempDir(), "text"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBuildHeldoutExportContentAndPrivacy(t *testing.T) {
	s := exportStore(t)
	// A triage label, an audit-drawn would_apply label and a manual one.
	must := func(e Entry) {
		t.Helper()
		if err := s.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	must(Entry{Key: "gh:b", Labels: map[string]string{"role_fit": "strong_fit"}})
	must(Entry{Key: "gh:a", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:10", PSelect: 0.5})
	must(Entry{Key: "gh:c", Labels: map[string]string{WouldApply: "no"}, Source: SourceManual})
	texts := map[posting.Key]string{
		"gh:a": "Build  things\nSECRET-PERSONAL jane@example.com",
		"gh:b": "Other text",
		"gh:c": "Third",
		"gh:z": "unlabelled posting, not exported",
	}
	x, err := BuildHeldoutExport(s, func(k posting.Key) (string, bool) { v, ok := texts[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if x.Rows != 3 || len(x.Missing) != 0 {
		t.Fatalf("rows %d missing %v", x.Rows, x.Missing)
	}
	lines := strings.Split(strings.TrimSpace(string(x.Data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines", len(lines))
	}
	wantKeys := []string{"gh:a", "gh:b", "gh:c"}
	for i, ln := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatal(err)
		}
		if len(m) != 4 || m["v"] != float64(1) || m["key"] != wantKeys[i] {
			t.Errorf("line %d = %s", i, ln)
		}
		if ts, ok := m["first_labeled_at"].(string); !ok || ts == "" {
			t.Errorf("line %d missing first_labeled_at: %s", i, ln)
		} else if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Errorf("line %d invalid first_labeled_at %q: %v", i, ts, err)
		}
		h, _ := NormalizedTextSHA256(texts[posting.Key(wantKeys[i])])
		if m["text_sha256"] != h {
			t.Errorf("line %d hash %v want %s", i, m["text_sha256"], h)
		}
		if _, ok := m["sig"]; ok {
			t.Errorf("a sig field was written")
		}
	}
	for _, leak := range []string{"SECRET-PERSONAL", "jane@example.com", "Build", "decile", "strong_fit", "labels", "unlabelled"} {
		if strings.Contains(string(x.Data), leak) {
			t.Errorf("export contains %q", leak)
		}
	}
}

func TestBuildHeldoutExportReportsMissingText(t *testing.T) {
	s := exportStore(t)
	for _, k := range []posting.Key{"gh:have", "gh:gone", "gh:blank"} {
		if err := s.Put(Entry{Key: k, Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
			t.Fatal(err)
		}
	}
	x, err := BuildHeldoutExport(s, func(k posting.Key) (string, bool) {
		switch k {
		case "gh:have":
			return "text", true
		case "gh:blank":
			return "   ", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if x.Rows != 1 || len(x.Missing) != 2 || x.Missing[0] != "gh:blank" || x.Missing[1] != "gh:gone" {
		t.Fatalf("rows %d missing %v", x.Rows, x.Missing)
	}
}

func TestBuildHeldoutExportFallsBackToCachedText(t *testing.T) {
	s := exportStore(t)
	h, err := s.PutText("cached  body")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:ev", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h}); err != nil {
		t.Fatal(err)
	}
	x, err := BuildHeldoutExport(s, func(posting.Key) (string, bool) { return "", true }) // body evicted
	if err != nil || x.Rows != 1 || len(x.Missing) != 0 {
		t.Fatalf("rows %d missing %v err %v", x.Rows, x.Missing, err)
	}
	want, _ := NormalizedTextSHA256("cached body")
	if !strings.Contains(string(x.Data), want) {
		t.Fatalf("hash not from cached text: %s", x.Data)
	}
}

func TestBuildHeldoutExportDualSnapshotOnEdit(t *testing.T) {
	s := exportStore(t)
	hOrig, err := s.PutText("original  description")
	if err != nil {
		t.Fatal(err)
	}
	hSame, err := s.PutText("same   description")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:edited", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hOrig}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:same", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hSame}); err != nil {
		t.Fatal(err)
	}
	x, err := BuildHeldoutExport(s, func(k posting.Key) (string, bool) {
		switch k {
		case "gh:edited":
			return "edited description", true
		case "gh:same":
			return "same description\n", true
		}
		return "", false
	})
	if err != nil || len(x.Missing) != 0 {
		t.Fatalf("err=%v missing=%v", err, x.Missing)
	}
	if x.Rows != 3 {
		t.Fatalf("rows = %d, want 3 (2 for edited, 1 for same):\n%s", x.Rows, x.Data)
	}
	wantCur, _ := NormalizedTextSHA256("edited description")
	wantOrig, _ := NormalizedTextSHA256("original description")
	wantSame, _ := NormalizedTextSHA256("same description")
	for _, want := range []string{wantCur, wantOrig, wantSame} {
		if !strings.Contains(string(x.Data), want) {
			t.Errorf("export missing hash %s:\n%s", want, x.Data)
		}
	}
}

func TestBuildHeldoutExportRefusesMalformedLabels(t *testing.T) {
	s := exportStore(t)
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(s.labelsPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{not json}\n")
	f.Close()
	if _, err := BuildHeldoutExport(s, nil); err == nil {
		t.Fatal("a malformed label line was exported around")
	}
}

func TestAfterWriteRunsAfterLabelWrite(t *testing.T) {
	s := exportStore(t)
	n := 0
	s.AfterWrite = func() { n++ }
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:b", Labels: map[string]string{"role_fit": "bogus"}}); err == nil {
		t.Fatal("invalid label accepted")
	}
	if n != 1 {
		t.Fatalf("AfterWrite ran %d times, want 1 (not on a refused write)", n)
	}
}

func TestBuildHeldoutExportPreservesFirstLabeledAtAndHistoricalHashes(t *testing.T) {
	s := exportStore(t)
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 12, 15, 30, 0, 0, time.UTC)
	now := t1
	s.Now = func() time.Time { return now }

	h1, err := s.PutText("First  version\nof description")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: h1}); err != nil {
		t.Fatal(err)
	}

	now = t2
	h2, err := s.PutText("Second version of description")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:a", Labels: map[string]string{"role_fit": "partial_fit"}, TextSHA256: h2}); err != nil {
		t.Fatal(err)
	}

	// Also append a legacy line without first_labeled_at followed by a later legacy line.
	tLegacy1 := time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
	tLegacy2 := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	hLeg1, err := s.PutText("Legacy v1")
	if err != nil {
		t.Fatal(err)
	}
	hLeg2, err := s.PutText("Legacy v2")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(s.labelsPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"v":1,"key":"gh:legacy","labels":{"role_fit":"strong_fit"},"text_sha256":"` + hLeg1 + `","labeled_at":"` + tLegacy1.Format(time.RFC3339) + `"}` + "\n",
		`{"v":1,"key":"gh:legacy","labels":{"role_fit":"strong_fit","would_apply":"yes"},"text_sha256":"` + hLeg2 + `","labeled_at":"` + tLegacy2.Format(time.RFC3339) + `","source":"decile:10","p_select":0.5}` + "\n",
	} {
		if _, err := f.WriteString(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	x, err := BuildHeldoutExport(s, func(k posting.Key) (string, bool) {
		switch k {
		case "gh:a":
			return "Second version of description", true
		case "gh:legacy":
			return "Legacy v2", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if x.Rows != 2 || len(x.Missing) != 0 {
		t.Fatalf("rows %d missing %v", x.Rows, x.Missing)
	}
	lines := strings.Split(strings.TrimSpace(string(x.Data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}

	var rowA, rowLeg HeldoutRow
	if err := json.Unmarshal([]byte(lines[0]), &rowA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &rowLeg); err != nil {
		t.Fatal(err)
	}

	wantHashesA := []string{h1, h2}
	slices.Sort(wantHashesA)
	if rowA.Key != "gh:a" || !rowA.FirstLabeledAt.Equal(t1) || !slices.Equal(rowA.TextSHA256s, wantHashesA) {
		t.Fatalf("rowA = %+v, want first_labeled_at=%v hashes=%v", rowA, t1, wantHashesA)
	}

	wantHashesLeg := []string{hLeg1, hLeg2}
	slices.Sort(wantHashesLeg)
	if rowLeg.Key != "gh:legacy" || !rowLeg.FirstLabeledAt.Equal(tLegacy1) || !slices.Equal(rowLeg.TextSHA256s, wantHashesLeg) {
		t.Fatalf("rowLeg = %+v, want first_labeled_at=%v hashes=%v", rowLeg, tLegacy1, wantHashesLeg)
	}
}
