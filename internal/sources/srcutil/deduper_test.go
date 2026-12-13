package srcutil

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDecodedSliceFingerprintsValidAndMalformedRows(t *testing.T) {
	raw := `[
		{"id":"a","count":1},
		null,
		{"id":"bad","count":"oops"},
		  {"id":"bad","count":"oops"}  
	]`
	var s DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(s) != 4 {
		t.Fatalf("len = %d, want 4", len(s))
	}
	zero := [32]byte{}
	for i, dr := range s {
		if dr.Fingerprint == zero {
			t.Errorf("row %d has zero fingerprint", i)
		}
	}
	if s[2].Fingerprint != s[3].Fingerprint {
		t.Errorf("identical malformed rows with different surrounding whitespace had different fingerprints")
	}
	if s[1].Fingerprint == s[2].Fingerprint {
		t.Errorf("distinct malformed rows collided on fingerprint")
	}
	if got := RowFingerprint([]byte(`  {"id":"bad","count":"oops"}  `)); got != s[2].Fingerprint {
		t.Errorf("RowFingerprint mismatch with DecodedSlice")
	}
}

func TestPageDeduperSkipPolicy(t *testing.T) {
	d := NewPageDeduper(DupSkip)
	fp1 := RowFingerprint([]byte(`{"id":"bad","title":123}`))
	fp2 := RowFingerprint([]byte(`null`))

	// Term 1: valid ID + malformed row.
	d.NextTerm()
	if got, err := d.See("job-1", fp1); err != nil || got != DedupNew {
		t.Fatalf("first valid ID = (%v, %v), want (DedupNew, nil)", got, err)
	}
	if got, err := d.See("job-1", fp2); err != nil || got != DedupRepeatInTerm {
		t.Fatalf("repeat valid ID = (%v, %v), want (DedupRepeatInTerm, nil)", got, err)
	}
	if got, err := d.See("", fp1); err != nil || got != DedupNew {
		t.Fatalf("first malformed fp1 = (%v, %v), want (DedupNew, nil)", got, err)
	}
	if got, err := d.See("", fp1); err != nil || got != DedupRepeatInTerm {
		t.Fatalf("repeat malformed fp1 = (%v, %v), want (DedupRepeatInTerm, nil)", got, err)
	}
	if got, err := d.See("", fp2); err != nil || got != DedupNew {
		t.Fatalf("distinct malformed fp2 = (%v, %v), want (DedupNew, nil)", got, err)
	}

	// Term 2: overlapping valid ID and malformed row return DedupSeenOtherTerm once,
	// then DedupRepeatInTerm if repeated again within Term 2.
	d.NextTerm()
	if got, err := d.See("job-1", fp1); err != nil || got != DedupSeenOtherTerm {
		t.Fatalf("cross-term valid ID = (%v, %v), want (DedupSeenOtherTerm, nil)", got, err)
	}
	if got, err := d.See("job-1", fp1); err != nil || got != DedupRepeatInTerm {
		t.Fatalf("repeat cross-term valid ID in term 2 = (%v, %v), want (DedupRepeatInTerm, nil)", got, err)
	}
	if got, err := d.See("", fp1); err != nil || got != DedupSeenOtherTerm {
		t.Fatalf("cross-term malformed fp1 = (%v, %v), want (DedupSeenOtherTerm, nil)", got, err)
	}
	if got, err := d.See("", fp1); err != nil || got != DedupRepeatInTerm {
		t.Fatalf("repeat cross-term malformed fp1 in term 2 = (%v, %v), want (DedupRepeatInTerm, nil)", got, err)
	}

	// Zero fingerprint with empty ID is treated as un-fingerprinted (always DedupNew).
	if got, err := d.See("", [32]byte{}); err != nil || got != DedupNew {
		t.Fatalf("zero fingerprint first = (%v, %v), want (DedupNew, nil)", got, err)
	}
	if got, err := d.See("", [32]byte{}); err != nil || got != DedupNew {
		t.Fatalf("zero fingerprint second = (%v, %v), want (DedupNew, nil)", got, err)
	}
}

func TestPageDeduperFailPolicy(t *testing.T) {
	d := NewPageDeduper(DupFail)
	fp := RowFingerprint([]byte(`{"broken":true}`))

	// Term 1: intra-term duplicate valid ID fails with ErrDuplicateRow.
	d.NextTerm()
	if got, err := d.See("100", fp); err != nil || got != DedupNew {
		t.Fatalf("first valid ID = (%v, %v), want (DedupNew, nil)", got, err)
	}
	if _, err := d.See("100", fp); !errors.Is(err, ErrDuplicateRow) {
		t.Fatalf("duplicate valid ID err = %v, want ErrDuplicateRow", err)
	}

	// Intra-term duplicate malformed row fails with ErrDuplicateRow.
	if got, err := d.See("", fp); err != nil || got != DedupNew {
		t.Fatalf("first malformed row = (%v, %v), want (DedupNew, nil)", got, err)
	}
	if _, err := d.See("", fp); !errors.Is(err, ErrDuplicateRow) {
		t.Fatalf("duplicate malformed row err = %v, want ErrDuplicateRow", err)
	}

	// Term 2: cross-term overlap succeeds with DedupSeenOtherTerm.
	d.NextTerm()
	if got, err := d.See("100", fp); err != nil || got != DedupSeenOtherTerm {
		t.Fatalf("cross-term valid ID = (%v, %v), want (DedupSeenOtherTerm, nil)", got, err)
	}
	if got, err := d.See("", fp); err != nil || got != DedupSeenOtherTerm {
		t.Fatalf("cross-term malformed row = (%v, %v), want (DedupSeenOtherTerm, nil)", got, err)
	}
}
