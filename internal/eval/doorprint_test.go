package eval

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestBlake2bMatchesHashlib(t *testing.T) {
	empty := newBlake2b(nil, 64).digest(nil)
	if got := fmtHex(empty); got != "786a02f742015903c6c6fd852552d272912f4740e15847618a86e217f71f5419d25e1031afee585313896444934eb04b903a685b1448b755d56f701afe9be2ce" {
		t.Fatalf("empty blake2b: %s", got)
	}
	abc := newBlake2b(nil, 64).digest([]byte("abc"))
	if got := fmtHex(abc); got != "ba80a53f981c4d0d6a2797b69f12f6e94c212f14685ac4b74b12bb6fdbffa2d17d87c5392aab792dc252d5de4533cc9518d38aa8dbf1925ab92386edd4009923" {
		t.Fatalf("abc blake2b: %s", got)
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	keyed := newBlake2b(key, 8).digest(nil)
	if got := fmtHex(keyed); got != "b6fbe0459eb623da" {
		t.Fatalf("keyed empty: %s", got)
	}
}

func TestExportDoorFingerprintFile(t *testing.T) {
	const text = "The senior platform engineer builds reliable systems for the team in the city office every week"
	raw, skipped, err := ExportDoorFingerprints([]DoorPosting{{Key: "held-1", Text: text}}, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped: %+v", skipped)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != DoorFormat || doc.NgramN != 8 || doc.NumPerm != 128 || doc.Seed != DoorSeed {
		t.Fatalf("header: %+v", doc)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Ngrams != 9 {
		t.Fatalf("n_ngrams: %+v", doc.Entries)
	}
	if doc.Entries[0].Signature[0] != "01c5dece6d155d9f" {
		t.Fatalf("sig0: %s", doc.Entries[0].Signature[0])
	}
	const want = "8e55d0f35df37ecc6c88a45abe67073d30bbeaa952233d987e67d8336efe711d"
	if doc.Digest != want {
		t.Fatalf("digest: %s", doc.Digest)
	}
	if path := os.Getenv("VANI_DOOR_EXPORT_OUT"); path != "" {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestExportDoorFingerprintUnicodeParity shares its test vector and expected
// digest with Lappi-decision's posting_door::tests::unicode_signature_matches_vani_parity_vector.
func TestExportDoorFingerprintUnicodeParity(t *testing.T) {
	const text = "Senior engineer in Montréal and Zürich reviewing résumé drafts for ΟΔΟΣ and ΣΥΣΤΗΜΑ teams"
	raw, skipped, err := ExportDoorFingerprints([]DoorPosting{{Key: "held-unicode-1", Text: text}}, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped: %+v", skipped)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Ngrams != 7 {
		t.Fatalf("n_ngrams: %+v", doc.Entries)
	}
	if doc.Entries[0].Signature[0] != "038f698ac8a89232" {
		t.Fatalf("sig0: %s", doc.Entries[0].Signature[0])
	}
	const want = "9a6bbdc80e7079d555a69895ce306c0b4a8f78d9f119d7cfd2279186e0a88df1"
	if doc.Digest != want {
		t.Fatalf("digest: got %s, want %s", doc.Digest, want)
	}
}

func TestPyUnicodeMatchesPythonHardCases(t *testing.T) {
	// U+0130 lowers to two code points, the second a combining dot (not \w).
	if got := pyLower("\u0130stanbul"); got != "i\u0307stanbul" {
		t.Fatalf("dotted I lower: %q", got)
	}
	if got := pyWords(pyLower("\u0130stanbul")); !slices.Equal(got, []string{"i", "stanbul"}) {
		t.Fatalf("dotted I words: %v", got)
	}
	// Final sigma context rules.
	for _, tc := range []struct{ in, want string }{
		{"ΟΔΟΣ", "οδος"},
		{"ΟΔΟΣ ΚΑΙ", "οδος και"},
		{"Σ", "σ"},
		{"ΑΣΑ", "ασα"},
		{"Α'Σ'", "α'ς'"},
	} {
		if got := pyLower(tc.in); got != tc.want {
			t.Errorf("pyLower(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Devanagari vowel signs are Mc/Mn: Python's \w stops at them.
	if got := pyWords("नमस्ते"); !slices.Equal(got, []string{"नमस", "त"}) {
		t.Fatalf("Devanagari words: %v", got)
	}
	// Circled letters lower, but are not \w.
	if got := pyLower("Ⓐ"); got != "ⓐ" {
		t.Fatalf("circled lower: %q", got)
	}
	if got := pyWords("Ⓐⓑ"); len(got) != 0 {
		t.Fatalf("circled words: %v", got)
	}
	// Arabic-Indic digits, CJK, and underscore are \w.
	if got := pyWords("x_y ٣٤ 漢字!"); !slices.Equal(got, []string{"x_y", "٣٤", "漢字"}) {
		t.Fatalf("mixed words: %v", got)
	}
	if err := pyCheckAssigned("plain ascii, Ελληνικά, 漢字"); err != nil {
		t.Fatalf("assigned rejected: %v", err)
	}
	if err := pyCheckAssigned("a\u0378b"); err == nil {
		t.Fatalf("U+0378 (unassigned) was not rejected")
	}
}

func TestExportDoorFingerprintsSkipsUnsignable(t *testing.T) {
	valid := "The senior platform engineer builds reliable systems for the team in the city office every week"
	oversized := strings.Repeat("word ", DoorMaxPostingBytes/5+10)
	if len(oversized) <= DoorMaxPostingBytes {
		t.Fatalf("oversized test string too short: %d", len(oversized))
	}
	unassigned := "The senior platform engineer builds reliable systems with \u0378 unassigned codepoint"

	raw, skipped, err := ExportDoorFingerprints([]DoorPosting{
		{Key: "short-1", Text: "only five words in here"},
		{Key: "valid-1", Text: valid},
		{Key: "huge-1", Text: oversized},
		{Key: "unassigned-1", Text: unassigned},
	}, DoorSeed)
	if err != nil {
		t.Fatalf("unexpected error when one signable posting exists: %v", err)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Key != "valid-1" {
		t.Fatalf("entries: %+v", doc.Entries)
	}
	if len(skipped) != 3 {
		t.Fatalf("want 3 skipped postings, got %+v", skipped)
	}
	if skipped[0].Key != "short-1" || !strings.Contains(skipped[0].Reason, "fewer than 8 words") {
		t.Errorf("skipped[0]: %+v", skipped[0])
	}
	if skipped[1].Key != "huge-1" || !strings.Contains(skipped[1].Reason, "bound") {
		t.Errorf("skipped[1]: %+v", skipped[1])
	}
	if skipped[2].Key != "unassigned-1" || !strings.Contains(skipped[2].Reason, "U+0378") {
		t.Errorf("skipped[2]: %+v", skipped[2])
	}

	// Zero signable postings remaining is an error.
	_, skippedOnly, err := ExportDoorFingerprints([]DoorPosting{
		{Key: "short-1", Text: "too short"},
		{Key: "huge-1", Text: oversized},
	}, DoorSeed)
	if err == nil {
		t.Fatal("expected error when zero signable postings remain")
	}
	if len(skippedOnly) != 2 {
		t.Fatalf("expected 2 skipped keys on error, got %+v", skippedOnly)
	}
}

func fmtHex(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}
