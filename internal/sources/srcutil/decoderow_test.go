package srcutil

import (
	"encoding/json"
	"testing"
)

func TestDecodeRow(t *testing.T) {
	type sample struct {
		ID    string `json:"id"`
		Count int    `json:"count"`
	}
	var ok sample
	if err := DecodeRow(json.RawMessage(`  {"id":"a","count":3}  `), &ok); err != nil {
		t.Fatalf("valid object failed: %v", err)
	}
	if ok.ID != "a" || ok.Count != 3 {
		t.Fatalf("got %+v, want {ID:a Count:3}", ok)
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"null", `null`},
		{"padded null", `  null  `},
		{"string", `"row 1"`},
		{"number", `42`},
		{"array", `[1,2]`},
		{"empty", ``},
		{"whitespace", `   `},
		{"wrong field type", `{"id":123,"count":1}`},
		{"bad json", `{"id":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s sample
			if err := DecodeRow(json.RawMessage(tc.raw), &s); err == nil {
				t.Fatalf("DecodeRow(%s) = nil, want error", tc.raw)
			}
		})
	}
}
