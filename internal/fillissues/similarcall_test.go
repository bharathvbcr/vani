package fillissues

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// similarVectors are the vector cases (extension/test/vectors/fill-report.json) whose ms.similar is a list of entries.
type similarVector struct {
	Name string
	In   []jsontext.Value
	Out  []SimilarCall // nil: the extension refused the report
}

func similarVectors(t *testing.T) []similarVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "fill-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Cases []struct {
			Name string         `json:"name"`
			In   jsontext.Value `json:"in"`
			Out  jsontext.Value `json:"out"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	// similarOf is a case side's ms.similar, when that side is an object whose ms is an object holding one.
	similarOf := func(side jsontext.Value) jsontext.Value {
		var report map[string]jsontext.Value
		if side.Kind() != '{' || json.Unmarshal(side, &report) != nil || report["ms"].Kind() != '{' {
			return nil
		}
		var ms map[string]jsontext.Value
		if json.Unmarshal(report["ms"], &ms) != nil {
			return nil
		}
		return ms["similar"]
	}
	var out []similarVector
	for _, c := range v.Cases {
		in := similarOf(c.In)
		if in.Kind() != '[' {
			continue
		}
		sv := similarVector{Name: c.Name}
		if err := json.Unmarshal(in, &sv.In); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if c.Out.Kind() != 'n' {
			kept := similarOf(c.Out)
			if kept.Kind() != '[' || json.Unmarshal(kept, &sv.Out) != nil {
				t.Fatalf("%s: kept without a readable ms.similar", c.Name)
			}
		}
		out = append(out, sv)
	}
	return out
}

func sameCall(a, b SimilarCall) bool {
	eqInt := (a.Native == nil) == (b.Native == nil) && (a.Native == nil || *a.Native == *b.Native)
	eqBool := (a.Warm == nil) == (b.Warm == nil) && (a.Warm == nil || *a.Warm == *b.Warm)
	return a.Via == b.Via && a.Wall == b.Wall && eqInt && eqBool
}

// Every entry the extension keeps is read as it keeps it, and every report it refuses for its similar list holds an
// entry this reader takes as an untimed call it will not time.
func TestSimilarCallFollowsTheVectors(t *testing.T) {
	vs := similarVectors(t)
	var kept, refused int
	for _, v := range vs {
		if v.Out != nil {
			kept++
			if len(v.Out) != len(v.In) {
				t.Fatalf("%s: %d entries in, %d kept", v.Name, len(v.In), len(v.Out))
			}
			for i, raw := range v.In {
				if got := similarCall(raw); !sameCall(got, v.Out[i]) {
					t.Errorf("%s entry %d: read %+v, the extension keeps %+v", v.Name, i, got, v.Out[i])
				}
			}
			continue
		}
		if len(v.In) == 0 || len(v.In) > 16 {
			continue // refused for the list itself, not an entry
		}
		refused++
		found := false
		for _, raw := range v.In {
			if c := similarCall(raw); c.Via == "untimed" && c.Native == nil && !strings.Contains(string(raw), `"via":"untimed"`) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: the extension refuses it, and every entry reads as a call it keeps", v.Name)
		}
	}
	if kept < 3 || refused < 15 {
		t.Fatalf("read %d kept and %d refused similar vectors; the vector file lost its similar cases", kept, refused)
	}
}

// One entry at a time, against fillreportwire.ts similarCall: what it keeps is read the same, and what it refuses is
// an untimed call with no wall and no native time, so addSimilar never times it.
func TestSimilarCallReadsWhatTheExtensionKeepsOnly(t *testing.T) {
	n := func(v int) *int { return &v }
	b := func(v bool) *bool { return &v }
	refused := SimilarCall{Via: "untimed"}
	cases := []struct {
		raw  string
		want SimilarCall
	}{
		{`{"via":"oneshot","wall":2100,"native":1800}`, SimilarCall{Via: "oneshot", Wall: 2100, Native: n(1800)}},
		{`{"via":"resident","wall":400,"native":150,"warm":true}`, SimilarCall{Via: "resident", Wall: 400, Native: n(150), Warm: b(true)}},
		{`{"via":"resident","wall":0,"native":0,"warm":false}`, SimilarCall{Via: "resident", Wall: 0, Native: n(0), Warm: b(false)}},
		{`{"via":"fallback","wall":600000,"native":600000}`, SimilarCall{Via: "fallback", Wall: 600000, Native: n(600000)}},
		{`{"via":"oneshot","wall":1.0,"native":2e3}`, SimilarCall{Via: "oneshot", Wall: 1, Native: n(2000)}},
		{`{"via":"cache","wall":3}`, SimilarCall{Via: "cache", Wall: 3}},
		{`{"via":"pending","wall":5000}`, SimilarCall{Via: "pending", Wall: 5000}},
		{`{"via":"untimed","wall":9}`, SimilarCall{Via: "untimed", Wall: 9}},
		{`{"via":"teleport","wall":77}`, SimilarCall{Via: "untimed", Wall: 77}},
		{`{"via":"teleport","wall":77,"native":5}`, SimilarCall{Via: "untimed", Wall: 77}},
		// refused by the extension
		{`{"via":"oneshot","native":900}`, refused},
		{`{"via":"oneshot","wall":null,"native":900}`, refused},
		{`{"via":"oneshot","wall":-1,"native":900}`, refused},
		{`{"via":"oneshot","wall":600001,"native":900}`, refused},
		{`{"via":"oneshot","wall":1.5,"native":900}`, refused},
		{`{"via":"oneshot","wall":"900","native":900}`, refused},
		{`{"via":"oneshot","wall":1e400,"native":900}`, refused},
		{`{"via":"oneshot","wall":900}`, refused},
		{`{"via":"oneshot","wall":900,"native":600001}`, refused},
		{`{"via":"oneshot","wall":900,"native":-3}`, refused},
		{`{"via":"oneshot","wall":900,"native":null}`, refused},
		{`{"via":"oneshot","wall":900,"native":800,"warm":true}`, refused},
		{`{"via":"resident","wall":900,"native":800}`, refused},
		{`{"via":"resident","wall":900,"native":800,"warm":"yes"}`, refused},
		{`{"via":"resident","wall":900,"native":800,"warm":null}`, refused},
		{`{"via":"cache","wall":3,"native":1}`, refused},
		{`{"via":"pending","wall":3,"warm":false}`, refused},
		{`{"via":"oneshot","wall":900,"native":800,"extra":1}`, refused},
		{`{"via":"One Shot","wall":900,"native":800}`, refused},
		{`{"via":"","wall":900}`, refused},
		{`{"via":"abcdefghijklmnopqrstuvwxy","wall":900}`, refused},
		{`{"via":7,"wall":900}`, refused},
		{`{"wall":900}`, refused},
		{`[]`, refused},
		{`null`, refused},
		{`"oneshot"`, refused},
		{`{}`, refused},
	}
	for _, c := range cases {
		if got := similarCall(jsontext.Value(c.raw)); !sameCall(got, c.want) {
			t.Errorf("%s: read %+v, want %+v", c.raw, got, c.want)
		}
	}
}

// A refused entry is counted as untimed and adds no sample to the native or overhead times.
func TestAddSimilarCountsARefusedEntryUntimed(t *testing.T) {
	a := &hostAcc{}
	r := &Report{MS: &MS{Similar: []jsontext.Value{
		jsontext.Value(`{"via":"oneshot","native":900}`),
		jsontext.Value(`{"via":"oneshot","wall":600001,"native":900}`),
		jsontext.Value(`{"via":"fallback","wall":900,"native":800,"extra":1}`),
		jsontext.Value(`{"via":"oneshot","wall":1000,"native":800}`),
	}}}
	a.addSimilar(r)
	if a.sim.Untimed != 3 || a.sim.Oneshot != 1 || a.sim.Fallback != 0 || len(a.simNative) != 1 || a.simOver[0] != 200 {
		t.Fatalf("sim %+v native %v overhead %v", a.sim, a.simNative, a.simOver)
	}
}
