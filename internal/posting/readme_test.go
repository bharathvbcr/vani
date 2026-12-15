package posting

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The README states how many sources Vani reads and lists their codes; both drifted once (30 stated, 40 built).
// This pins every stated count, and the ingestion list, to AllATS.
func TestReadmeSourceCountsMatchAllATS(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)
	want := len(AllATS)

	counts := regexp.MustCompile(`\b(\d+) (?:ATS and careers sources|ATS APIs|board flags|board types|ATS flags|built-in sources)\b`).FindAllStringSubmatch(readme, -1)
	if len(counts) < 5 {
		t.Fatalf("found %d source counts in README.md, want at least 5 (did the wording change?)", len(counts))
	}
	for _, m := range counts {
		if n, _ := strconv.Atoi(m[1]); n != want {
			t.Errorf("README.md says %q; AllATS has %d", m[0], want)
		}
	}

	var bullet string
	for _, line := range strings.Split(readme, "\n") {
		if strings.HasPrefix(line, "- **Ingestion (`watchlist` + extension):**") {
			bullet = line
		}
	}
	if bullet == "" {
		t.Fatal("README.md has no ingestion bullet")
	}
	listed := regexp.MustCompile("\\(`([a-z]{2})`\\)").FindAllStringSubmatch(bullet, -1)
	seen := map[string]bool{}
	for _, m := range listed {
		seen[m[1]] = true
	}
	for _, a := range AllATS {
		if !seen[string(a)] {
			t.Errorf("README.md ingestion list lacks (`%s`)", a)
		}
	}
	if len(seen) != want {
		t.Errorf("README.md ingestion list names %d codes; AllATS has %d", len(seen), want)
	}
}
