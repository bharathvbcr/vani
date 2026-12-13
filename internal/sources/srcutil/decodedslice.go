package srcutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
)

// DecodedRow is one element of a DecodedSlice: Value when the element decoded
// into T, or Err when it was not a JSON object or failed to unmarshal into T.
// Fingerprint holds the SHA-256 hash of the trimmed raw JSON element bytes so
// malformed rows without a valid ID can be deduplicated without retaining
// untrusted payload bytes.
type DecodedRow[T any] struct {
	Value       T
	Err         error
	Fingerprint [32]byte
}

// RowFingerprint returns the SHA-256 hash of raw after trimming surrounding
// whitespace.
func RowFingerprint(raw []byte) [32]byte {
	return sha256.Sum256(bytes.TrimSpace(raw))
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
		out[i].Fingerprint = sha256.Sum256(elem)
		if len(elem) == 0 || elem[0] != '{' {
			out[i].Err = errRowNotObject
			continue
		}
		if err := json.Unmarshal(elem, &out[i].Value); err != nil {
			out[i].Err = err
		}
	}
	if capped {
		out[MaxPostings].Err = ErrTooManyPostings
	}
	*s = out
	return nil
}
