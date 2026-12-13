package srcutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// RowFingerprint returns a deterministic SHA-256 hex digest of the trimmed raw
// bytes of a malformed or unidentifiable row so adapters can deduplicate
// repeated bad rows across shifted pages and overlapping search terms.
func RowFingerprint(raw []byte) string {
	sum := sha256.Sum256(bytes.TrimSpace(raw))
	return hex.EncodeToString(sum[:])
}

// DecodedRow is one element of a DecodedSlice: Value when the element decoded
// into T, or Err when it was not a JSON object or failed to unmarshal into T.
// Fingerprint is populated with RowFingerprint(elem) only when Err != nil so
// healthy rows incur no hashing overhead.
type DecodedRow[T any] struct {
	Value       T
	Err         error
	Fingerprint string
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
		if len(elem) == 0 || elem[0] != '{' {
			out[i].Err = errRowNotObject
			out[i].Fingerprint = RowFingerprint(elem)
			continue
		}
		if err := json.Unmarshal(elem, &out[i].Value); err != nil {
			out[i].Err = err
			out[i].Fingerprint = RowFingerprint(elem)
		}
	}
	if capped {
		out[MaxPostings].Err = ErrTooManyPostings
	}
	*s = out
	return nil
}
