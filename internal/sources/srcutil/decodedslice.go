package srcutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// DecodedRow is one element of a DecodedSlice: Value when the element decoded
// into T, or Err when it was not a JSON object or failed to unmarshal into T.
// Fingerprint is a canonical SHA-256 hex digest populated for every failed row
// (Err != nil) so malformed objects and non-objects have a stable identity
// without retaining untrusted payload text.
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
			out[i].Fingerprint = canonicalFingerprint(elem)
			continue
		}
		if err := json.Unmarshal(elem, &out[i].Value); err != nil {
			out[i].Err = err
			out[i].Fingerprint = canonicalFingerprint(elem)
		}
	}
	if capped {
		out[MaxPostings].Err = ErrTooManyPostings
		out[MaxPostings].Fingerprint = canonicalFingerprint([]byte(ErrTooManyPostings.Error()))
	}
	*s = out
	return nil
}

// canonicalFingerprint returns a SHA-256 hex digest of the canonical JSON
// encoding of raw (object keys sorted, insignificant whitespace stripped,
// numbers preserved via json.Number). Falls back to hashing trimmed raw bytes
// if raw cannot be decoded as generic JSON.
func canonicalFingerprint(raw []byte) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err == nil {
		if canon, err := json.Marshal(v); err == nil {
			sum := sha256.Sum256(canon)
			return hex.EncodeToString(sum[:])
		}
	}
	sum := sha256.Sum256(bytes.TrimSpace(raw))
	return hex.EncodeToString(sum[:])
}
