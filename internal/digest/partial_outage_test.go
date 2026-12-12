package digest

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestRenderShownPartialOutage(t *testing.T) {
	recs := []ledger.Record{
		rec("gh:a:1", posting.Explained, "PartialRole", map[string]string{
			"rank":                        "85",
			ledger.AnnTriagePartialOutage: "remote,role_fit",
			"triage.level":                "senior",
			"triage.level.reading":        "answered",
			"triage.remote.reading":       "unavailable",
			"triage.role_fit.reading":     "unavailable",
		}),
		rec("gh:a:2", posting.Explained, "SemanticUnsureRole", map[string]string{
			"rank":                  "90",
			ledger.AnnTriageUnsure:  `slot "remote" abstained`,
			"triage.remote.reading": "abstained",
		}),
		rec("gh:a:3", posting.Explained, "BothRole", map[string]string{
			"rank":                        "95",
			ledger.AnnTriageUnsure:        `slot "remote" failed`,
			ledger.AnnTriagePartialOutage: "role_fit",
			"triage.remote.reading":       "failed",
			"triage.role_fit.reading":     "unavailable",
		}),
	}

	md, _, shown := RenderShown(recs, nil, day, Counts{}, Options{})

	sections := map[posting.Key]string{}
	for _, s := range shown {
		sections[s.Key] = s.Section
	}
	if sections["gh:a:1"] != SectionRanked {
		t.Fatalf("outage-only role section = %q, want %q", sections["gh:a:1"], SectionRanked)
	}
	if sections["gh:a:2"] != SectionUnsure {
		t.Fatalf("semantic unsure role section = %q, want %q", sections["gh:a:2"], SectionUnsure)
	}
	if sections["gh:a:3"] != SectionUnsure {
		t.Fatalf("combined role section = %q, want %q", sections["gh:a:3"], SectionUnsure)
	}

	if !strings.Contains(md, "- Partial triage: remote, role\\_fit unavailable (`vani retriage --partial --include-digested` to retry)") {
		t.Fatalf("digest missing explicit partial-triage notice:\n%s", md)
	}
	// Unsure roles share the one priority-ordered section (#92); only the
	// semantically unsure ones carry a "Why unsure" line.
	block := func(title string) string {
		i := strings.Index(md, "### "+title)
		if i < 0 {
			t.Fatalf("%s missing:\n%s", title, md)
		}
		rest := md[i+4:]
		if j := strings.Index(rest, "\n### "); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	if strings.Contains(block("PartialRole"), "Why unsure") {
		t.Fatalf("outage-only role reads as unsure:\n%s", md)
	}
	for _, title := range []string{"SemanticUnsureRole", "BothRole"} {
		if !strings.Contains(block(title), "Why unsure") {
			t.Fatalf("%s lost its unsure reason:\n%s", title, md)
		}
	}
}
