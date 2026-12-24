package main

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The app gives up first on every op, so its reason arrives and the connection
// lives. The app's bound is read from its source: a copy would drift.
func TestTheClientOutwaitsTheApp(t *testing.T) {
	src, err := os.ReadFile("../../macos/Sources/VaniApply/DemoDispatcher.swift")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`var total = ([0-9.]+)`).FindSubmatch(src)
	if m == nil {
		t.Fatal("DemoDispatcher.swift no longer states Limits.total")
	}
	total, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil || time.Duration(total*float64(time.Second)) != appOpLimit {
		t.Fatalf("the app's bound is %s s, appOpLimit is %v", m[1], appOpLimit)
	}
	for op, spec := range opSpecs {
		quick := op == "hello" || op == "catalog" || op == "state" || op == "quit" || op == "record.status"
		if got := opTimeout(op, nil); !quick && got < appOpLimit+10*time.Second && op != "wait" {
			t.Errorf("%s: the client waits %v", op, got)
		}
		for _, k := range []string{"duration_ms", "typing_ms", "timeout_ms"} {
			long := args{k: 20000}
			if slices.Contains(spec.optional, k) && opTimeout(op, long) < 25*time.Second {
				t.Errorf("%s: the client does not wait for its own %s", op, k)
			}
		}
	}
	long := args{"typing_ms": 30000}
	if got := opTimeout("set", long); got < appOpLimit+40*time.Second {
		t.Errorf("typing for 30 s: the client waits %v", got)
	}
}

// What the app refuses, a scenario's check refuses first.
func TestLimitsMatchTheApp(t *testing.T) {
	c, err := embeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		op   string
		a    args
		ok   bool
	}{
		{"longest caption", "caption", args{"text": strings.Repeat("a", 280)}, true},
		{"caption too long", "caption", args{"text": strings.Repeat("a", 281)}, false},
		{"smallest window", "window", args{"width": 640, "height": 480}, true},
		{"narrow window", "window", args{"width": 639, "height": 480}, false},
		{"short window", "window", args{"width": 640, "height": 479}, false},
		{"largest window", "window", args{"width": 5120, "height": 2880}, true},
		{"tall window", "window", args{"width": 5120, "height": 2881}, false},
		{"slowest typing", "set", args{"control": "jobs.query", "value": "a", "typing_ms": 30000}, true},
		{"typing too slow", "set", args{"control": "jobs.query", "value": "a", "typing_ms": 30001}, false},
	} {
		if err := checkOp(c, tc.op, tc.a); (err == nil) != tc.ok {
			t.Errorf("%s: got %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}
