package eval

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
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
		t.Fatalf("unexpected skipped: %v", skipped)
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

// Cross-repo Unicode parity vector shared with Lappi-decision
// (`crates/qd-prep/src/posting_door.rs:unicode_signature_matches_vani_parity_vector`),
// exercising accented Latin words (Montréal, Zürich, résumé) and Greek capital
// sigma U+03A3 in both final (ΟΔΟΣ -> οδος) and non-final (ΣΥΣΤΗΜΑ -> συστημα) contexts.
func TestExportDoorFingerprintsUnicodeParity(t *testing.T) {
	const text = "Senior engineer in Montréal and Zürich reviewing résumé drafts for ΟΔΟΣ and ΣΥΣΤΗΜΑ teams"
	raw, skipped, err := ExportDoorFingerprints([]DoorPosting{{Key: "held-unicode-1", Text: text}}, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped: %v", skipped)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Ngrams != 7 {
		t.Fatalf("n_ngrams: %+v", doc.Entries)
	}
	if doc.Entries[0].Signature[0] != "038f698ac8a89232" {
		t.Fatalf("sig0: %s, want 038f698ac8a89232", doc.Entries[0].Signature[0])
	}
	const wantDigest = "9a6bbdc80e7079d555a69895ce306c0b4a8f78d9f119d7cfd2279186e0a88df1"
	if doc.Digest != wantDigest {
		t.Fatalf("digest: %s, want %s", doc.Digest, wantDigest)
	}
}

func TestPyUnicodeHardCases(t *testing.T) {
	if got := pyLower("\u0130stanbul"); got != "i\u0307stanbul" {
		t.Errorf("lower(İstanbul) = %q", got)
	}
	if got := pyWords(pyLower("\u0130stanbul")); !slices.Equal(got, []string{"i", "stanbul"}) {
		t.Errorf("words(lower(İstanbul)) = %v", got)
	}
	if got := pyLower("ΟΔΟΣ"); got != "οδος" {
		t.Errorf("lower(ΟΔΟΣ) = %q", got)
	}
	if got := pyLower("ΟΔΟΣ ΚΑΙ"); got != "οδος και" {
		t.Errorf("lower(ΟΔΟΣ ΚΑΙ) = %q", got)
	}
	if got := pyLower("Σ"); got != "σ" {
		t.Errorf("lower(Σ) = %q", got)
	}
	if got := pyLower("ΑΣΑ"); got != "ασα" {
		t.Errorf("lower(ΑΣΑ) = %q", got)
	}
	if got := pyLower("Α'Σ'"); got != "α'ς'" {
		t.Errorf("lower(Α'Σ') = %q", got)
	}
	if got := pyWords("नमस्ते"); !slices.Equal(got, []string{"नमस", "त"}) {
		t.Errorf("words(नमस्ते) = %v", got)
	}
	if got := pyLower("Ⓐ"); got != "ⓐ" {
		t.Errorf("lower(Ⓐ) = %q", got)
	}
	if got := pyWords("Ⓐⓑ"); len(got) != 0 {
		t.Errorf("words(Ⓐⓑ) = %v, want empty", got)
	}
	if got := pyWords("x_y ٣٤ 漢字!"); !slices.Equal(got, []string{"x_y", "٣٤", "漢字"}) {
		t.Errorf("words(mixed) = %v", got)
	}
	if err := pyCheckAssigned("plain ascii, Ελληνικά, 漢字"); err != nil {
		t.Errorf("checkAssigned valid text: %v", err)
	}
	if err := pyCheckAssigned("SECRET-TEXT\u0378tail"); err == nil {
		t.Errorf("checkAssigned accepted unassigned U+0378")
	} else if strings.Contains(err.Error(), "SECRET-TEXT") || !strings.Contains(err.Error(), "U+0378") {
		t.Errorf("checkAssigned error = %q", err.Error())
	}
}

func TestExportDoorFingerprintsSkipsShortPostings(t *testing.T) {
	const valid = "The senior platform engineer builds reliable systems for the team in the city office every week"
	raw, skipped, err := ExportDoorFingerprints([]DoorPosting{
		{Key: "held-short", Text: "only five words are here"},
		{Key: "held-valid", Text: valid},
	}, DoorSeed)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(skipped, []string{"held-short"}) {
		t.Fatalf("skipped = %v, want [held-short]", skipped)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Key != "held-valid" {
		t.Fatalf("entries = %+v", doc.Entries)
	}

	// All postings under 8 words is still an error.
	_, skippedAll, err := ExportDoorFingerprints([]DoorPosting{
		{Key: "held-short", Text: "only five words are here"},
	}, DoorSeed)
	if err == nil {
		t.Fatal("expected error when zero usable postings remain")
	}
	if !slices.Equal(skippedAll, []string{"held-short"}) {
		t.Fatalf("skippedAll = %v, want [held-short]", skippedAll)
	}
}

func TestExportLabelledFingerprintsDualSnapshot(t *testing.T) {
	s := exportStore(t)
	orig := "Original senior engineer description in Montréal building distributed systems for our core team"
	edited := "Edited senior engineer description in Zürich building inference systems for our platform team"
	hOrig, err := s.PutText(orig)
	if err != nil {
		t.Fatal(err)
	}
	same := "Unchanged staff engineer building reliable storage systems for the distributed infrastructure team"
	hSame, err := s.PutText(same)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:edited", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hOrig}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Entry{Key: "gh:same", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hSame}); err != nil {
		t.Fatal(err)
	}
	raw, missing, skipped, err := ExportLabelledFingerprints(s, func(k posting.Key) (string, bool) {
		switch k {
		case "gh:edited":
			return edited, true
		case "gh:same":
			return "  " + same + "\n", true // whitespace-only difference after normalization
		}
		return "", false
	}, DoorSeed)
	if err != nil || len(missing) != 0 || len(skipped) != 0 {
		t.Fatalf("err=%v missing=%v skipped=%v", err, missing, skipped)
	}
	var doc doorFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range doc.Entries {
		keys = append(keys, e.Key)
	}
	wantKeys := []string{"gh:edited", "gh:edited#orig", "gh:same"}
	if !slices.Equal(keys, wantKeys) {
		t.Fatalf("keys = %v, want %v", keys, wantKeys)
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
