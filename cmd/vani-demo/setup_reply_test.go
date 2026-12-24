package main

import "testing"

func TestAsSetUp(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":{"configured":true,"ready":false,"status":"key_missing","detail":"no key","hint":"h"}}`: `{"a":{"configured":true,"ready":true,"status":"ready"}}` + "\n",
		`[{"configured":true,"ready":false,"n":4000}]`:                                                `[{"configured":true,"n":4000,"ready":true,"status":"ready"}]` + "\n",
		// What is not configured stays so, and a reply with nothing to say is not touched.
		`{"configured":false,"ready":false,"detail":"d"}`: `{"configured":false,"ready":false,"detail":"d"}`,
		`{ "configured":true, "ready":true,"detail":"d"}`: `{ "configured":true, "ready":true,"detail":"d"}`,
		"vani: error\n": "vani: error\n",
		"":              "",
	} {
		if got := string(asSetUp([]byte(in))); got != want {
			t.Errorf("asSetUp(%s) = %s, want %s", in, got, want)
		}
	}
}
