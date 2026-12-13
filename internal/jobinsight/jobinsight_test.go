package jobinsight

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

var now = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

func TestFresh(t *testing.T) {
	seen := now.Add(-5 * 24 * time.Hour)
	cases := []struct {
		name         string
		posted, seen time.Time
		want         time.Time
		src          FreshSource
	}{
		{"posted before seen", now.Add(-30 * 24 * time.Hour), seen, now.Add(-30 * 24 * time.Hour), FromPosted},
		{"no posted date", time.Time{}, seen, seen, FromSeen},
		{"placeholder date", time.Unix(0, 0), seen, seen, FromSeen},
		{"posted after seen by a day is skew", seen.Add(24 * time.Hour), seen, seen.Add(24 * time.Hour), FromPosted},
		{"posted well after first seen (a repost)", seen.Add(4 * 24 * time.Hour), seen, seen, FromSeen},
		{"future date", now.Add(10 * 24 * time.Hour), time.Time{}, time.Time{}, FromSeen},
		{"neither", time.Time{}, time.Time{}, time.Time{}, FromSeen},
	}
	for _, c := range cases {
		got, src := Fresh(c.posted, c.seen, now)
		if !got.Equal(c.want) || src != c.src {
			t.Errorf("%s: got %v %s, want %v %s", c.name, got, src, c.want, c.src)
		}
	}
}

func TestAgeDays(t *testing.T) {
	if got := AgeDays(time.Time{}, now); got != -1 {
		t.Errorf("zero time: %d, want -1", got)
	}
	if got := AgeDays(now.Add(time.Hour), now); got != 0 {
		t.Errorf("future: %d, want 0", got)
	}
	if got := AgeDays(now.Add(-49*time.Hour), now); got != 2 {
		t.Errorf("49h: %d, want 2", got)
	}
}

func TestDefaultVocabParses(t *testing.T) {
	v, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if v.Len() < 150 {
		t.Errorf("vocab has %d terms", v.Len())
	}
}

func terms(hits []Hit) map[string]int {
	out := map[string]int{}
	for _, h := range hits {
		out[h.Term] = h.Count
	}
	return out
}

func TestExtract(t *testing.T) {
	v, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	text := "We build LLM inference in Go and Rust. Go to market is not a language. " +
		"You know C++, C# and .NET; Node.js and React Native apps; CI/CD with GitHub Actions.\n" +
		"React quickly to incidents. Experience with React and Kubernetes (k8s) is a plus. " +
		"Fine-tuning and fine tuning both count, as does Weights & Biases. Guard rails, not Rails apps on Ruby on Rails."
	got := terms(v.Extract(text))
	want := map[string]int{
		"LLM": 1, "inference": 1, "Go": 1, "Rust": 1, "C++": 1, "C#": 1, ".NET": 1, "Node.js": 1,
		"React Native": 1, "CI/CD": 1, "GitHub Actions": 1, "React": 1, "Kubernetes": 2,
		"fine-tuning": 2, "Weights & Biases": 1, "Rails": 2,
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: %d, want %d (all: %v)", k, got[k], n, got)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected term %q (all: %v)", k, got)
		}
	}
}

func TestExtractOrderIsDeterministic(t *testing.T) {
	v, _ := Default()
	hits := v.Extract("Python Rust Python Kafka Rust Python Airflow")
	var names []string
	for _, h := range hits {
		names = append(names, h.Term)
	}
	if got := strings.Join(names, ","); got != "Python,Rust,Airflow,Kafka" {
		t.Errorf("order %s", got)
	}
}

func TestExtractAdversarial(t *testing.T) {
	v, _ := Default()
	for name, text := range map[string]string{
		"empty":           "",
		"punctuation":     strings.Repeat("...---&&&+++###", 1000),
		"one huge token":  strings.Repeat("a", 1<<20),
		"invalid utf8":    "Rust \xff\xfe Python",
		"control chars":   "Rust\x00Python\x1b[31m",
		"many tokens":     strings.Repeat("x ", MaxTokens*3),
		"split last rune": strings.Repeat("a", MaxScanBytes-1) + "é",
	} {
		hits := v.Extract(text) // must not panic or run away
		if len(hits) > v.Len() {
			t.Errorf("%s: %d hits", name, len(hits))
		}
	}
	// Terms past the scan bound are not read.
	far := strings.Repeat("x ", MaxScanBytes/2+10) + "Kubernetes"
	if got := terms(v.Extract(far)); got["Kubernetes"] != 0 {
		t.Error("read past MaxScanBytes")
	}
	// Invalid bytes split tokens rather than joining them.
	if got := terms(v.Extract("Rust \xff\xfe Python")); got["Rust"] != 1 || got["Python"] != 1 {
		t.Errorf("invalid utf8: %v", got)
	}
}

func TestStopPhrases(t *testing.T) {
	v, _ := Default()
	got := terms(v.Extract("Backed by Spark Capital. We use Apache Spark and our go-to-market team, and Go to market fast."))
	if got["Spark"] != 1 || got["Go"] != 0 || len(got) != 1 {
		t.Errorf("stop phrases: %v", got)
	}
	if n := v.Len(); n != len(v.terms)-3 {
		t.Errorf("Len counts stop phrases: %d of %d", n, len(v.terms))
	}
}

func TestBoilerplate(t *testing.T) {
	blurb := []Hit{{"agents", "llm", 1}}
	var companies []string
	var hits [][]Hit
	// Acme: 10 postings, every one with the blurb, 3 with Rust.
	for i := range 10 {
		h := append([]Hit{}, blurb...)
		if i < 3 {
			h = append(h, Hit{"Rust", "lang", 1})
		}
		companies, hits = append(companies, "Acme"), append(hits, h)
	}
	// Small: 3 postings, all with the same term; too few to call it a blurb.
	for range 3 {
		companies, hits = append(companies, "small"), append(hits, []Hit{{"Go", "lang", 1}})
	}
	b := Boilerplate(companies, hits)
	if !b["acme"]["agents"] || b["acme"]["Rust"] || len(b["small"]) != 0 {
		t.Fatalf("boilerplate %v", b)
	}
	kept := Without(hits[0], b["acme"])
	if len(kept) != 1 || kept[0].Term != "Rust" || len(hits[0]) != 2 {
		t.Errorf("Without %v (input %v)", kept, hits[0])
	}
	if got := Without(hits[0], nil); len(got) != 2 {
		t.Error("nil drop")
	}
	if len(Boilerplate(nil, nil)) != 0 || len(Boilerplate([]string{"a"}, nil)) != 0 {
		t.Error("empty or mismatched input")
	}
}

func TestParseVocabRefuses(t *testing.T) {
	for name, text := range map[string]string{
		"empty":         "",
		"comments only": "# nothing",
		"no term":       "lang",
		"duplicate":     "lang Go\nlang go",
		"alias dup":     "lang Rust|rs\ndata rs",
		"too long":      "lang a b c d e",
		"empty alias":   "lang Go||golang",
	} {
		if _, err := ParseVocab(text); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Case-sensitive and case-insensitive spellings of one word may coexist.
	if _, err := ParseVocab("lang =Go\nverb go"); err != nil {
		t.Errorf("exact and loose: %v", err)
	}
}

func TestAnnotate(t *testing.T) {
	hits := []Hit{{"Python", "lang", 5}, {"Rust", "lang", 3}, {"Kafka", "data", 2}, {"Go", "lang", 1}}
	got := Annotate(hits, map[string]bool{"Go": true, "Rust": true}, map[string]bool{"Kafka": true}, 3)
	var names []string
	for _, k := range got {
		names = append(names, k.Term)
	}
	if s := strings.Join(names, ","); s != "Rust,Go,Kafka" {
		t.Errorf("order %s", s)
	}
	if !got[0].Target || got[2].Target || !got[2].Gap {
		t.Errorf("flags %+v", got)
	}
	if len(Annotate(hits, nil, nil, 0)) != 0 || len(Annotate(nil, nil, nil, 5)) != 0 {
		t.Error("limits")
	}
	if n := TargetHits(hits, map[string]bool{"Go": true, "Nope": true}); n != 1 {
		t.Errorf("TargetHits %d", n)
	}
}

func TestFreshAge(t *testing.T) {
	first := now.Add(-10 * 24 * time.Hour) // the board's first crawl
	later := now.Add(-3 * 24 * time.Hour)  // a later crawl
	cases := []struct {
		name                  string
		posted, seen, boardAt time.Time
		want                  time.Time
		src                   FreshSource
		known                 bool
	}{
		{"plausible posted date", first.Add(-20 * 24 * time.Hour), first, first, first.Add(-20 * 24 * time.Hour), FromPosted, true},
		{"posted date known even in the first crawl", first.Add(-time.Hour), first, first, first.Add(-time.Hour), FromPosted, true},
		{"1970 placeholder, first crawl", time.Unix(0, 0), first, first, first, FromSeen, false},
		{"1970 placeholder, later crawl", time.Unix(0, 0), later, first, later, FromSeen, true},
		{"posted a day after first seen is capped to first seen", later.Add(24 * time.Hour), later, first, later, FromPosted, true},
		{"posted 36h+ after first seen is implausible, first crawl", first.Add(4 * 24 * time.Hour), first, first, first, FromSeen, false},
		{"posted 36h+ after first seen is implausible, later crawl", later.Add(4 * 24 * time.Hour), later, first, later, FromSeen, true},
		{"posted in the future", now.Add(10 * 24 * time.Hour), later, first, later, FromSeen, true},
		{"undated, first crawl", time.Time{}, first, first, first, FromSeen, false},
		{"undated, later crawl", time.Time{}, later, first, later, FromSeen, true},
		{"zero everything", time.Time{}, time.Time{}, time.Time{}, time.Time{}, FromSeen, false},
		{"zero first seen, board dated", time.Time{}, time.Time{}, first, time.Time{}, FromSeen, false},
	}
	for _, c := range cases {
		at, src, known := FreshAge(c.posted, c.seen, c.boardAt, now)
		if !at.Equal(c.want) || src != c.src || known != c.known {
			t.Errorf("%s: got %v %s %v, want %v %s %v", c.name, at, src, known, c.want, c.src, c.known)
		}
	}
}

func TestBoardOf(t *testing.T) {
	for in, want := range map[string]string{
		"gh:acme:123": "gh:acme", "wd:tenant:site:9": "wd:tenant:site", "plain": "plain", "": "", "a:": "a",
	} {
		if got := BoardOf(in); got != want {
			t.Errorf("BoardOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTargetMatcher(t *testing.T) {
	const summary = "Staff Go and Kubernetes engineer building LLM inference systems."

	var recs []ledger.Record
	// Boilerplate-heavy company: BoilerplateMin postings all repeating "Kubernetes"
	// in their standard blurb; only posting 0 uniquely asks for "Go" (title) and "inference" (body).
	for i := range BoilerplateMin {
		k := posting.Key(fmt.Sprintf("gh:blurbco:%d", i))
		title := "Software Engineer"
		desc := "About BlurbCo: we run Kubernetes everywhere."
		if i == 0 {
			title = "Staff Go Engineer"
			desc += " Build Go and LLM inference pipelines."
		}
		recs = append(recs, ledger.Record{
			Key:    k,
			Status: posting.Explained,
			Posting: posting.Posting{
				Key: k, Company: "BlurbCo", Title: title, Description: desc,
			},
		})
	}

	// Normal small company: below BoilerplateMin, so nothing is stripped.
	smallRec := ledger.Record{
		Key:    "gh:smallco:1",
		Status: posting.Explained,
		Posting: posting.Posting{
			Key: "gh:smallco:1", Company: "SmallCo",
			Title:       "Senior Go Platform Engineer",
			Description: "Write Go services on Kubernetes for inference.",
		},
	}
	recs = append(recs, smallRec)

	// Dropped posting excluded by include filter (simulating an Explore pick).
	droppedRec := ledger.Record{
		Key:         "gh:blurbco:dropped",
		Status:      posting.Dropped,
		BodyEvicted: true,
		Posting: posting.Posting{
			Key: "gh:blurbco:dropped", Company: "BlurbCo", Title: "LLM Engineer",
		},
	}
	recs = append(recs, droppedRec)

	tm, err := NewTargetMatcher(nil, summary, recs, func(r ledger.Record) bool {
		return r.Status != posting.Dropped
	})
	if err != nil {
		t.Fatalf("NewTargetMatcher: %v", err)
	}
	if !tm.HasTarget() {
		t.Fatal("HasTarget() = false, want true")
	}

	// BlurbCo posting 0: "Go" in title (and body -> counted once as title),
	// "LLM" and "inference" in body, "Kubernetes" stripped as boilerplate.
	if th, bh := tm.Hits(recs[0]); th != 1 || bh != 2 {
		t.Errorf("blurbco[0] Hits = (%d, %d), want (1, 2)", th, bh)
	}
	// BlurbCo posting 1: only boilerplate "Kubernetes" -> (0, 0).
	if th, bh := tm.Hits(recs[1]); th != 0 || bh != 0 {
		t.Errorf("blurbco[1] Hits = (%d, %d), want (0, 0)", th, bh)
	}
	// SmallCo posting: "Go" in title (counted once), "Kubernetes" + "inference" in body.
	if th, bh := tm.Hits(smallRec); th != 1 || bh != 2 {
		t.Errorf("smallco Hits = (%d, %d), want (1, 2)", th, bh)
	}

	// Hydrated dropped Explore pick absent from learned map: falls back to Extract
	// while still stripping BlurbCo's learned boilerplate ("Kubernetes").
	hydrated := droppedRec
	hydrated.BodyEvicted = false
	hydrated.Posting.Description = "About BlurbCo: we run Kubernetes everywhere. Own inference systems."
	if th, bh := tm.Hits(hydrated); th != 1 || bh != 1 {
		t.Errorf("hydrated dropped pick Hits = (%d, %d), want (1, 1) (LLM in title, inference in body, Kubernetes stripped)", th, bh)
	}

	// Blank target summary leaves HasTarget false and returns (0, 0).
	blank, err := NewTargetMatcher(nil, "  \n\t ", recs, nil)
	if err != nil {
		t.Fatalf("blank NewTargetMatcher: %v", err)
	}
	if blank.HasTarget() {
		t.Error("blank summary: HasTarget() = true, want false")
	}
	if th, bh := blank.Hits(smallRec); th != 0 || bh != 0 {
		t.Errorf("blank Hits = (%d, %d), want (0, 0)", th, bh)
	}

	// Non-blank summary with no vocab terms: HasTarget is true, Hits is (0, 0).
	noTerms, err := NewTargetMatcher(nil, "Chief Happiness Officer", recs, nil)
	if err != nil {
		t.Fatalf("noTerms NewTargetMatcher: %v", err)
	}
	if !noTerms.HasTarget() {
		t.Error("non-blank summary without vocab terms: HasTarget() = false, want true")
	}
	if th, bh := noTerms.Hits(smallRec); th != 0 || bh != 0 {
		t.Errorf("noTerms Hits = (%d, %d), want (0, 0)", th, bh)
	}

	// Nil receiver is safe.
	var nilTM *TargetMatcher
	if nilTM.HasTarget() {
		t.Error("nil TargetMatcher HasTarget() = true, want false")
	}
	if th, bh := nilTM.Hits(smallRec); th != 0 || bh != 0 {
		t.Errorf("nil TargetMatcher Hits = (%d, %d), want (0, 0)", th, bh)
	}
}
