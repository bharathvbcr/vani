// Package jsoncompat provides unknown-field-preserving JSON object decoding and
// encoding for two-way (N <-> N-1) schema compatibility across Vani's Go stores.
//
// A store that decodes with DecodeObject accepts unknown fields written by a
// newer release while still rejecting malformed JSON, non-object documents, and
// trailing data. Re-encoding with MarshalObject or MarshalObjectIndent merges
// any preserved unknown fields back without overwriting known fields.
package jsoncompat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Extra holds unknown JSON object fields captured during decoding so they
// survive a load/save cycle under an older release.
type Extra map[string]json.RawMessage

// Clone returns a deep copy of e (nil when empty).
func (e Extra) Clone() Extra {
	if len(e) == 0 {
		return nil
	}
	out := make(Extra, len(e))
	for k, v := range e {
		out[k] = slices.Clone(v)
	}
	return out
}

// NonEmpty returns a pointer to e when non-empty, or nil when empty. Storing
// *Extra on a struct keeps the struct comparable with == and !=.
func NonEmpty(e Extra) *Extra {
	if len(e) == 0 {
		return nil
	}
	return &e
}

// Deref returns *p or nil when p is nil.
func Deref(p *Extra) Extra {
	if p == nil {
		return nil
	}
	return *p
}

// IsNull reports whether data is the JSON null literal (ignoring whitespace).
func IsNull(data []byte) bool {
	return bytes.Equal(bytes.TrimSpace(data), []byte("null"))
}

// DecodeObject decodes a single JSON object from data into dst (a pointer to a
// struct) without rejecting unknown fields, rejects trailing data after the
// JSON document, and returns any unknown top-level keys (excluding ignoreKeys).
func DecodeObject(data []byte, dst any, ignoreKeys ...string) (Extra, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON document")
	}
	if raw == nil {
		return nil, errors.New("expected JSON object, got null")
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return nil, err
	}
	known := structJSONKeys(reflect.TypeOf(dst))
	for _, k := range ignoreKeys {
		known[k] = struct{}{}
	}
	var extra Extra
	for k, v := range raw {
		if _, ok := known[k]; ok {
			continue
		}
		if extra == nil {
			extra = make(Extra)
		}
		extra[k] = slices.Clone(v)
	}
	return extra, nil
}

// MarshalObject encodes src (a struct or pointer to struct whose own
// MarshalJSON does not recurse back here) as compact JSON, merging any
// preserved unknown fields from extra without overwriting known fields.
func MarshalObject(src any, extra Extra) ([]byte, error) {
	base, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return base, nil
	}
	merged, err := mergeRawObject(base, extra)
	if err != nil {
		return nil, err
	}
	return json.Marshal(merged)
}

// MarshalObjectIndent is MarshalObject with json.MarshalIndent formatting.
func MarshalObjectIndent(src any, extra Extra, prefix, indent string) ([]byte, error) {
	if len(extra) == 0 {
		return json.MarshalIndent(src, prefix, indent)
	}
	base, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	merged, err := mergeRawObject(base, extra)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(merged, prefix, indent)
}

func mergeRawObject(base []byte, extra Extra) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(base, &m); err != nil {
		return nil, fmt.Errorf("jsoncompat: base value is not a JSON object: %w", err)
	}
	if m == nil {
		m = make(map[string]json.RawMessage, len(extra))
	}
	for k, v := range extra {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	return m, nil
}

// MergeExtra returns a new Extra combining a and b, with b winning on key
// collision. Nil when both are empty.
func MergeExtra(a, b Extra) Extra {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(Extra, len(a)+len(b))
	maps.Copy(out, a.Clone())
	maps.Copy(out, b.Clone())
	return out
}

func structJSONKeys(t reflect.Type) map[string]struct{} {
	keys := make(map[string]struct{})
	if t == nil {
		return keys
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return keys
	}
	collectStructJSONKeys(t, keys)
	return keys
}

func collectStructJSONKeys(t reflect.Type, keys map[string]struct{}) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectStructJSONKeys(ft, keys)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		keys[name] = struct{}{}
	}
}
