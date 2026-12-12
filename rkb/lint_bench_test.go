package main

import (
	"fmt"
	"strings"
	"testing"
)

func makeBenchResume(nBullets int) (*Composed, *ClaimsFile) {
	claims := map[string]*ClaimView{}
	summaryBullets := make([]*Bullet, 0, 3)
	workBullets := make([]*Bullet, 0, nBullets)

	for i := 0; i < nBullets; i++ {
		cid := fmt.Sprintf("clmBench%02d", i)
		claims[cid] = &ClaimView{
			Value: fmt.Sprintf("%d%%", 15+i),
			Kind:  "percent",
		}
		b := &Bullet{
			ID:            fmt.Sprintf("b%02d", i),
			Need:          "show measurable system throughput improvement",
			AllowLiterals: []string{"batch 1", "4-node"},
			Text: fmt.Sprintf(
				"**Reduced pipeline latency by {{%s}} versus the prior batch 1 runner on a 4-node cluster:** "+
					"replaced sequential parsing with parallel worker queues and zero-copy framing across stage %s.",
				cid, fmt.Sprintf("S%d", i+1),
			),
		}
		if i < 3 {
			summaryBullets = append(summaryBullets, b)
		} else {
			workBullets = append(workBullets, b)
		}
	}

	entries := make([]*Entry, 0, 3)
	perEntry := (len(workBullets) + 2) / 3
	for start := 0; start < len(workBullets); start += perEntry {
		end := min(start+perEntry, len(workBullets))
		entries = append(entries, &Entry{
			ID:      fmt.Sprintf("exp-%d", len(entries)+1),
			Title:   fmt.Sprintf("Systems Engineer %d", len(entries)+1),
			Bullets: workBullets[start:end],
		})
	}

	c := &Composed{
		Header: Header{Name: "Alex Rivera"},
		Meta:   Meta{Pages: 2, JDKeywords: []string{"pipeline", "latency", "cluster"}},
		Sections: []*Section{
			{Title: "Summary", Kind: "bullets", Bullets: summaryBullets},
			{Title: "Experience", Kind: "entries", Entries: entries},
		},
	}
	cf := &ClaimsFile{
		Generated:  "2026-12-09T00:00:00Z",
		Guards:     1,
		Claims:     claims,
		Statements: map[string]*StatementView{},
	}
	return c, cf
}

// BenchmarkLint measures a full draft lint pass over a 30-bullet resume with
// configured codenames, extra_banned phrases, and mechanisms.
func BenchmarkLint(b *testing.B) {
	saved := cfg.Rules
	b.Cleanup(func() { cfg.Rules = saved })
	cfg.Rules.Codenames = []string{"Orion", "Helios", "Zephyr"}
	cfg.Rules.ExtraBanned = []string{`\bsynergistic\b`, `\bthought leader\b`}
	cfg.Rules.Mechanisms = []MechanismSpec{
		{ID: "worker queue batching", All: []string{`\bqueue[sd]?\b`, `\bbatch\b`}},
		{ID: "index scan replacement", All: []string{`\bindex(?:ed|es)?\b`, `\btable\b`}},
	}
	c, cf := makeBenchResume(30)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if R := lint(c, cf, false, ""); R == nil {
			b.Fatal("lint returned nil")
		}
	}
}

func TestLiveConfigRulesMutationsTakeEffect(t *testing.T) {
	saveRules(t)

	// 1. Codenames: empty -> populated -> changed -> empty
	sumPage := pageOf("Summary", "bullets", "**Cut query latency {{clmA}} versus the old service:** unified Orion and Helios scheduling across every worker pool.")
	cfg.Rules.Codenames = nil
	if R := lint(sumPage, personalCF, false, ""); errsHave(R, "internal project codenames") {
		t.Fatalf("empty codenames must not flag: %v", R.Errors)
	}
	cfg.Rules.Codenames = []string{"Orion", "Helios"}
	if R := lint(sumPage, personalCF, false, ""); !errsHave(R, "internal project codenames") {
		t.Fatalf("configured codenames must flag immediately: %v", R.Errors)
	}
	cfg.Rules.Codenames = []string{"Zephyr", "Borealis"}
	if R := lint(sumPage, personalCF, false, ""); errsHave(R, "internal project codenames") {
		t.Fatalf("updated codenames must replace previous cache entry: %v", R.Errors)
	}

	// 2. ExtraBanned: empty -> populated -> changed
	workPage := pageOf("Projects", "entries", "**Cut build latency {{clmA}} versus the old runner:** turbofrobbed the scheduler across every worker node.")
	cfg.Rules.ExtraBanned = nil
	if R := lint(workPage, personalCF, false, ""); errsHave(R, "filler or self-assessment phrase") {
		t.Fatalf("empty extra_banned must not flag: %v", R.Errors)
	}
	cfg.Rules.ExtraBanned = []string{`\bturbofrobbed\b`}
	if R := lint(workPage, personalCF, false, ""); !errsHave(R, `filler or self-assessment phrase /\bturbofrobbed\b/`) {
		t.Fatalf("configured extra_banned must flag immediately: %v", R.Errors)
	}
	cfg.Rules.ExtraBanned = []string{`\botherword\b`}
	if R := lint(workPage, personalCF, false, ""); errsHave(R, "filler or self-assessment phrase") {
		t.Fatalf("updated extra_banned must take effect immediately: %v", R.Errors)
	}

	// 3. TestingTerms: mutated directly on cfg.Rules
	testPage := pageOf("Projects", "entries", "**Cut zorkcheck latency {{clmA}} versus the old runner:** ran zorkcheck passes across every nightly build stage.")
	cfg.Rules.TestingTerms = []string{"unit tests?"}
	if R := lint(testPage, personalCF, false, ""); guardHas(R.Warns, "testing-centric") {
		t.Fatalf("unconfigured testing term must not warn: %v", R.Warns)
	}
	cfg.Rules.TestingTerms = []string{"zorkcheck"}
	if R := lint(testPage, personalCF, false, ""); !guardHas(R.Warns, "testing-centric") {
		t.Fatalf("mutated testing_terms must take effect immediately: %v", R.Warns)
	}
	cfg.Rules.TestingTerms = []string{"unit tests?"}
	if R := lint(testPage, personalCF, false, ""); guardHas(R.Warns, "testing-centric") {
		t.Fatalf("reverted testing_terms must take effect immediately: %v", R.Warns)
	}

	// 4. NumberWords: mutated directly on cfg.Rules
	numPage := pageOf("Projects", "entries", "**Cut query latency {{clmA}} versus the old runner:** sharded across eleventy worker pools in production.")
	cfg.Rules.NumberWords = []string{"two", "three"}
	if R := lint(numPage, personalCF, false, ""); guardHas(R.Warns, "spelled-out count") {
		t.Fatalf("unconfigured number word must not warn: %v", R.Warns)
	}
	cfg.Rules.NumberWords = []string{"eleventy"}
	if R := lint(numPage, personalCF, false, ""); !guardHas(R.Warns, "spelled-out count") {
		t.Fatalf("mutated number_words must take effect immediately: %v", R.Warns)
	}

	// 5. Mechanisms: mutated directly on cfg.Rules
	b1 := &Bullet{ID: "m1", Need: "n", Text: "**Cut cache latency {{clmA}} versus cold reads:** warm shard cache served every lookup."}
	b2 := &Bullet{ID: "m2", Need: "n", Text: "**Reduced lookup latency {{clmA}} versus cold reads:** shard cache avoided disk hops."}
	cfg.Rules.Mechanisms = nil
	if R := lint(onePage(b1, b2), personalCF, false, ""); errsHave(R, "make the same point") {
		t.Fatalf("empty mechanisms must not collide: %v", R.Errors)
	}
	cfg.Rules.Mechanisms = []MechanismSpec{{ID: "shard cache", All: []string{`\bshard\b`, `\bcache\b`}}}
	if R := lint(onePage(b1, b2), personalCF, false, ""); !errsHave(R, "make the same point") {
		t.Fatalf("mutated mechanisms must take effect immediately: %v", R.Errors)
	}
	cfg.Rules.Mechanisms = nil
	if R := lint(onePage(b1, b2), personalCF, false, ""); errsHave(R, "make the same point") {
		t.Fatalf("cleared mechanisms must take effect immediately: %v", R.Errors)
	}
}

func TestLiteralFiguresSubstringScan(t *testing.T) {
	// "batch 1" covers only the 1 inside "batch 1", not a later standalone 1.
	got := literalFigures("ran batch 1 then scaled to 1 worker", []string{"batch 1"})
	if len(got) != 1 || got[0] != "1" {
		t.Fatalf("batch 1 scope: got %v, want [1]", got)
	}

	// Multiple occurrences of the same allowlist phrase all get covered.
	got = literalFigures("ran batch 1 and retried batch 1 safely", []string{"batch 1"})
	if len(got) != 0 {
		t.Fatalf("multiple allowlist occurrences: got %v, want []", got)
	}

	// Empty allowlist entries are ignored, and regex metacharacters are matched literally.
	got = literalFigures("cost (1+2) and [3] with 1.5 ratio vs 1x5", []string{"", "(1+2)", "[3]", "1.5"})
	if len(got) != 1 || got[0] != "1x" {
		t.Fatalf("metacharacter literal matching: got %v, want [1x]", got)
	}

	// Non-overlapping scan matches regexp.FindAllStringIndex semantics:
	// "11" in "111" matches [0,2), not [1,3), so a digit at index 2 would not be covered if lit started there;
	// here lit starts at 0 so [0,2) covers index 0.
	if got := literalFigures("111", []string{"11"}); len(got) != 0 {
		t.Fatalf("prefix cover: got %v, want []", got)
	}
	// Verify empty allowlist still flags all literal figures.
	if got := literalFigures("ran 4 workers on 8 nodes", nil); strings.Join(got, ",") != "4,8" {
		t.Fatalf("empty allowlist: got %v, want [4 8]", got)
	}
}
