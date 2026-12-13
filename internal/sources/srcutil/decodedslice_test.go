package srcutil

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type sampleRow struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

func TestDecodedSliceValidAndEmpty(t *testing.T) {
	t.Run("valid array", func(t *testing.T) {
		var s DecodedSlice[sampleRow]
		if err := json.Unmarshal([]byte(`[{"id":"a","count":1},{"id":"b","count":2}]`), &s); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(s) != 2 {
			t.Fatalf("len = %d, want 2", len(s))
		}
		if s[0].Err != nil || s[0].Value != (sampleRow{ID: "a", Count: 1}) {
			t.Fatalf("row 0 = %+v, want {a 1}", s[0])
		}
		if s[1].Err != nil || s[1].Value != (sampleRow{ID: "b", Count: 2}) {
			t.Fatalf("row 1 = %+v, want {b 2}", s[1])
		}
	})

	t.Run("empty array is non-nil", func(t *testing.T) {
		var s DecodedSlice[sampleRow]
		if err := json.Unmarshal([]byte(`[]`), &s); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if s == nil || len(s) != 0 {
			t.Fatalf("got %#v, want non-nil empty slice", s)
		}
	})
}

func TestDecodedSliceNullPreservesNil(t *testing.T) {
	t.Run("direct null", func(t *testing.T) {
		s := DecodedSlice[sampleRow]{{Value: sampleRow{ID: "old"}}}
		if err := json.Unmarshal([]byte(`null`), &s); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if s != nil {
			t.Fatalf("got %#v, want nil", s)
		}
	})

	t.Run("struct field absent or null", func(t *testing.T) {
		type doc struct {
			Rows DecodedSlice[sampleRow]  `json:"rows"`
			Ptr  *DecodedSlice[sampleRow] `json:"ptr"`
		}
		for _, raw := range []string{`{}`, `{"rows":null,"ptr":null}`} {
			var d doc
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				t.Fatalf("%s: unexpected error: %v", raw, err)
			}
			if d.Rows != nil || d.Ptr != nil {
				t.Fatalf("%s: got Rows=%#v Ptr=%#v, want both nil", raw, d.Rows, d.Ptr)
			}
		}
		var d doc
		if err := json.Unmarshal([]byte(`{"rows":[],"ptr":[]}`), &d); err != nil {
			t.Fatalf("empty arrays: unexpected error: %v", err)
		}
		if d.Rows == nil || d.Ptr == nil || len(d.Rows) != 0 || len(*d.Ptr) != 0 {
			t.Fatalf("empty arrays: got Rows=%#v Ptr=%#v", d.Rows, d.Ptr)
		}
	})
}

func TestDecodedSliceNonArrayHardError(t *testing.T) {
	for _, raw := range []string{`{}`, `"hello"`, `42`, `true`, `[{`} {
		var s DecodedSlice[sampleRow]
		if err := json.Unmarshal([]byte(raw), &s); err == nil {
			t.Errorf("input %s: expected hard error, got nil", raw)
		}
	}
}

func TestDecodedSlicePerRowErrors(t *testing.T) {
	raw := `[
		{"id":"ok1","count":1},
		null,
		"secret-payload-string",
		123,
		true,
		[1,2,3],
		{"id":"bad-count","count":"lots"},
		{"id":"ok2","count":2}
	]`
	var s DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if len(s) != 8 {
		t.Fatalf("len = %d, want 8", len(s))
	}
	if s[0].Err != nil || s[0].Value.ID != "ok1" {
		t.Fatalf("row 0 = %+v", s[0])
	}
	for _, idx := range []int{1, 2, 3, 4, 5} {
		if s[idx].Err == nil {
			t.Errorf("row %d: expected non-object error, got nil", idx)
		}
		if strings.Contains(s[idx].Err.Error(), "secret-payload") {
			t.Errorf("row %d: error leaked untrusted payload: %v", idx, s[idx].Err)
		}
	}
	if s[6].Err == nil {
		t.Fatalf("row 6: expected type mismatch error, got nil")
	}
	var ut *json.UnmarshalTypeError
	if !errors.As(s[6].Err, &ut) {
		t.Errorf("row 6: expected *json.UnmarshalTypeError, got %T: %v", s[6].Err, s[6].Err)
	}
	if s[7].Err != nil || s[7].Value.ID != "ok2" {
		t.Fatalf("row 7 = %+v", s[7])
	}
}

type countingRow struct {
	ID int `json:"id"`
}

var countingRowDecodes int

func (c *countingRow) UnmarshalJSON(data []byte) error {
	countingRowDecodes++
	type alias countingRow
	return json.Unmarshal(data, (*alias)(c))
}

func TestDecodedSliceCapsDecodingAtMaxPostings(t *testing.T) {
	const total = MaxPostings + 5
	var b strings.Builder
	b.Grow(total * 9)
	b.WriteByte('[')
	for i := 0; i < total; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":1}`)
	}
	b.WriteByte(']')

	countingRowDecodes = 0
	var s DecodedSlice[countingRow]
	if err := json.Unmarshal([]byte(b.String()), &s); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if countingRowDecodes != MaxPostings {
		t.Fatalf("decoded %d elements, want cap at MaxPostings (%d)", countingRowDecodes, MaxPostings)
	}
	if len(s) != MaxPostings+1 {
		t.Fatalf("len = %d, want MaxPostings+1 (%d)", len(s), MaxPostings+1)
	}
	if err := CheckCount(len(s)); !errors.Is(err, ErrTooManyPostings) {
		t.Fatalf("CheckCount(%d) = %v, want ErrTooManyPostings", len(s), err)
	}
	if !errors.Is(s[MaxPostings].Err, ErrTooManyPostings) {
		t.Fatalf("sentinel row err = %v, want ErrTooManyPostings", s[MaxPostings].Err)
	}
}

func TestRowFingerprintAndDecodedRowFingerprints(t *testing.T) {
	// RowFingerprint trims leading/trailing whitespace and is deterministic.
	fp1 := RowFingerprint([]byte(`  {"id":123}  `))
	fp2 := RowFingerprint([]byte(`{"id":123}`))
	fp3 := RowFingerprint([]byte(`{"id":124}`))
	if fp1 == "" || len(fp1) != 64 {
		t.Fatalf("unexpected fingerprint %q (len %d)", fp1, len(fp1))
	}
	if fp1 != fp2 {
		t.Fatalf("trimmed whitespace changed fingerprint: %q vs %q", fp1, fp2)
	}
	if fp1 == fp3 {
		t.Fatalf("distinct payloads produced identical fingerprint %q", fp1)
	}

	raw := `[
		{"id":"ok1","count":1},
		null,
		  null  ,
		{"id":"bad","count":"oops"},
		  {"id":"bad","count":"oops"}  ,
		{"id":"bad2","count":"oops"}
	]`
	var s DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Healthy row must have an empty fingerprint (no hashing overhead).
	if s[0].Err != nil || s[0].Fingerprint != "" {
		t.Fatalf("healthy row 0: Err=%v Fingerprint=%q, want nil and empty", s[0].Err, s[0].Fingerprint)
	}
	// Identical malformed non-objects share the same fingerprint.
	if s[1].Err == nil || s[2].Err == nil || s[1].Fingerprint == "" || s[1].Fingerprint != s[2].Fingerprint {
		t.Fatalf("non-object fingerprints: row1=%q row2=%q", s[1].Fingerprint, s[2].Fingerprint)
	}
	// Identical malformed objects (ignoring surrounding whitespace) share the same fingerprint.
	if s[3].Err == nil || s[4].Err == nil || s[3].Fingerprint == "" || s[3].Fingerprint != s[4].Fingerprint {
		t.Fatalf("malformed object fingerprints: row3=%q row4=%q", s[3].Fingerprint, s[4].Fingerprint)
	}
	// Distinct malformed rows have distinct fingerprints.
	if s[3].Fingerprint == s[5].Fingerprint || s[1].Fingerprint == s[3].Fingerprint {
		t.Fatalf("distinct malformed rows collided: row1=%q row3=%q row5=%q", s[1].Fingerprint, s[3].Fingerprint, s[5].Fingerprint)
	}
}
