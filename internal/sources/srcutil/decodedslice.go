package srcutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
)

// DecodedRow is one element of a DecodedSlice: Value when the element decoded
// into T, or Err when it was not a JSON object or failed to unmarshal into T.
// Fingerprint is the SHA-256 of the trimmed element JSON, set only when Err is
// non-nil (and zero for synthetic errors such as ErrTooManyPostings), so a
// caller can tell a malformed row repeated by shifted paging from a new one
// without keeping the untrusted payload.
type DecodedRow[T any] struct {
	Value       T
	Err         error
	Fingerprint [sha256.Size]byte
}

// DecodedSlice is a JSON array whose elements are decoded one at a time so a
// single row with a wrong JSON type or non-object value becomes a per-row error
// (DecodedRow.Err) rather than failing the entire response.
//
// Non-array JSON still returns a hard error, and JSON null leaves the slice
// nil. At most MaxPostings elements are decoded into T so an oversized payload
// cannot force full struct decoding before CheckCount runs.
type DecodedSlice[T any] []DecodedRow[T]

var errRowNotObject = errors.New("row is not a JSON object")

// RowErrs counts the rows of s that did not decode (Err set).
func (s DecodedSlice[T]) RowErrs() int {
	n := 0
	for _, r := range s {
		if r.Err != nil {
			n++
		}
	}
	return n
}

// UnmarshalJSON parses a JSON array into per-row DecodedRow[T] entries.
func (s *DecodedSlice[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(trimmed, &raws); err != nil {
		return err
	}
	n := len(raws)
	capped := n > MaxPostings
	if capped {
		n = MaxPostings + 1
	}
	out := make(DecodedSlice[T], n)
	limit := len(raws)
	if capped {
		limit = MaxPostings
	}
	for i := 0; i < limit; i++ {
		elem := bytes.TrimSpace(raws[i])
		if len(elem) == 0 || elem[0] != '{' {
			out[i].Err = errRowNotObject
			out[i].Fingerprint = sha256.Sum256(elem)
			continue
		}
		if err := json.Unmarshal(elem, &out[i].Value); err != nil {
			out[i].Err = err
			out[i].Fingerprint = sha256.Sum256(elem)
		}
	}
	if capped {
		out[MaxPostings].Err = ErrTooManyPostings
	}
	*s = out
	return nil
}
