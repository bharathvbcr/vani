package inbox

import (
	"strings"
	"testing"
	"time"
)

func TestBatchPostingsPreservesSourceHost(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	b := Batch{
		V:          Version,
		ReceivedAt: now,
		Token:      "my-dice-com-scrape",
		SourceHost: "My-Dice.com.",
		Company:    "My Dice",
		Page:       Page{URL: "https://my-dice.com/jobs"},
		Jobs: []Job{
			{Title: "Engineer", URL: "https://my-dice.com/jobs/1"},
		},
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	ps := b.Postings()
	if len(ps) != 1 || ps[0].SourceHost != "my-dice.com" {
		t.Fatalf("Postings() SourceHost = %+v, want %q", ps, "my-dice.com")
	}

	// Legacy batch without explicit SourceHost derives it from Page.URL.
	b.SourceHost = ""
	ps = b.Postings()
	if len(ps) != 1 || ps[0].SourceHost != "my-dice.com" {
		t.Fatalf("legacy Postings() SourceHost = %+v, want %q", ps, "my-dice.com")
	}

	// Oversized SourceHost is rejected by Validate.
	b.SourceHost = strings.Repeat("a", 254)
	if err := b.Validate(); err == nil {
		t.Fatal("Validate accepted oversized SourceHost, want error")
	}
}
