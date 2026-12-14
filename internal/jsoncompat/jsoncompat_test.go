package jsoncompat

import (
	"encoding/json"
	"testing"
)

type sampleDoc struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	Extra   Extra  `json:"-"`
}

func TestDecodeAndMarshalPreservesUnknownFields(t *testing.T) {
	in := []byte(`{"version":2,"name":"alice","future_flag":true,"future_obj":{"a":1,"b":[2,3]}}`)
	var doc sampleDoc
	extra, err := DecodeObject(in, &doc)
	if err != nil {
		t.Fatalf("DecodeObject: %v", err)
	}
	if doc.Version != 2 || doc.Name != "alice" {
		t.Fatalf("decoded known fields = %+v, want version=2 name=alice", doc)
	}
	if len(extra) != 2 {
		t.Fatalf("extra len = %d, want 2: %v", len(extra), extra)
	}
	doc.Name = "bob"
	out, err := MarshalObjectIndent(doc, extra, "", "  ")
	if err != nil {
		t.Fatalf("MarshalObjectIndent: %v", err)
	}
	var round map[string]any
	if err := json.Unmarshal(out, &round); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	if round["name"] != "bob" {
		t.Fatalf("updated known field lost: %v", round["name"])
	}
	if round["future_flag"] != true {
		t.Fatalf("unknown bool lost: %v", round["future_flag"])
	}
	if _, ok := round["future_obj"].(map[string]any); !ok {
		t.Fatalf("unknown object lost: %v", round["future_obj"])
	}
}

func TestDecodeRejectsTrailingDataAndNonObject(t *testing.T) {
	var doc sampleDoc
	if _, err := DecodeObject([]byte(`{"version":1}{"extra":2}`), &doc); err == nil {
		t.Fatal("expected error for trailing data")
	}
	if _, err := DecodeObject([]byte(`null`), &doc); err == nil {
		t.Fatal("expected error for null")
	}
	if _, err := DecodeObject([]byte(`[1,2,3]`), &doc); err == nil {
		t.Fatal("expected error for array")
	}
}

func TestDecodeIgnoreKeys(t *testing.T) {
	in := []byte(`{"version":1,"name":"a","legacy_alias":"old","future_key":42}`)
	var doc sampleDoc
	extra, err := DecodeObject(in, &doc, "legacy_alias")
	if err != nil {
		t.Fatalf("DecodeObject: %v", err)
	}
	if _, has := extra["legacy_alias"]; has {
		t.Fatal("ignored key should not appear in extra")
	}
	if string(extra["future_key"]) != "42" {
		t.Fatalf("future_key = %q, want 42", string(extra["future_key"]))
	}
}
