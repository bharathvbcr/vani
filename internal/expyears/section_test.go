package expyears

import (
	"strings"
	"testing"
)

// "in business" names how long a company has existed only at a phrase
// boundary; before a discipline ("business analysis") it is the seeker's years.
func TestRequiredInBusinessDisciplineIsAnAsk(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{"business analysis", "5+ years in business analysis.", 5},
		{"bare business development", "6 years in business development.", 6},
		{"business intelligence", "4+ years in business intelligence", 4},
		{"business-to-business", "5+ years in business-to-business sales.", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := Required(tc.text); !ok || got != tc.want {
				t.Errorf("Required(%q) = %d, %v; want %d, true", tc.text, got, ok, tc.want)
			}
		})
	}
	for _, text := range []string{
		"20+ years in business.",
		"20 years in business",
		"20+ years in business, and growing.",
		"20 plus years in business - and counting.",
		"20+ years in business serving banks.",
		"20+ years in business\nJoin us.",
		"20+ years in business (and counting).",
	} {
		if got, ok := Required(text); ok {
			t.Errorf("Required(%q) = %d, want company history ignored", text, got)
		}
	}
}

func TestRequiredCompanyOverviewSection(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       int // 0 means no figure is an ask
	}{
		{"about us, then requirements", "About Us\n30+ years on the market.\n\nRequirements\n5+ years of Go.", 5},
		{"markdown headings", "## About the Company\n25 plus years building platforms.\n\n## What You Bring\n4+ years in backend work.", 4},
		{"inline colon headings", "About Us: 30+ years on the market.\r\nRequirements: 5+ years of Go.", 5},
		{"curly apostrophe heading", "Who We Are\n30 years on the market.\nWhat You’ll Bring\n5 years of Go.", 5},
		{"overview only", "Our Story\n15+ years transforming healthcare.", 0},
		{"ask inside the overview", "About Us\nWe require 8+ years of experience.", 8},
		{"range inside the overview", "About Us\nFor this team, 8\tto\t10 years.", 8},
		{"about the role is not an overview", "About Us\n30+ years on the market.\nAbout the Role\n8+ years of leadership in engineering teams.", 8},
		{"heading words inside a sentence", "Tell us about us\n30+ years on the market.", 30},
		{"overlong heading line", "About Us " + strings.Repeat("x", 200) + "\n30+ years on the market.", 30},
		{"no heading", "30+ years on the market.", 30},
		{"tab range with a longevity cue", "8\tto\t10 years serving enterprise teams as a lead.", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Required(tc.text)
			if ok != (tc.want != 0) || got != tc.want {
				t.Errorf("Required(%q) = %d, %v; want %d", tc.text, got, ok, tc.want)
			}
		})
	}
}

// One line holding the whole scan bound, full of figures, must not be rescanned
// per figure; the test's own timeout is the guard.
func TestRequiredManyFiguresOnOneLongLine(t *testing.T) {
	text := "About Us\n" + strings.Repeat("30 years ", MaxScanBytes/9) + "\nRequirements\n5 years"
	if got, ok := Required(text); ok && got > 30 {
		t.Errorf("Required = %d", got)
	}
}

// A heading the maps do not list still ends an About Us section when it is marked as one, so the
// asks under it count. A sentence that merely ends the paragraph does not.
func TestAnUnlistedMarkedHeadingEndsTheCompanyOverview(t *testing.T) {
	for _, heading := range []string{"What You Will Need:", "## Must haves", "**Your toolkit**", "What you'll need", "What You Will Need", "Job Description"} {
		if n, ok := Required("About Us\nWe build tools.\n\n" + heading + "\n5+ years of Go."); !ok || n != 5 {
			t.Errorf("heading %q: Required = %d, %v; want 5, true", heading, n, ok)
		}
	}
	// A plain short line set off by a blank line is a heading too, listed or not.
	for _, heading := range []string{"Your Profile", "What You Will Do", "Nice to Have"} {
		if n, ok := Required("About Us\nWe build tools.\n\n" + heading + "\n8+ years building distributed systems."); !ok || n != 8 {
			t.Errorf("plain heading %q: Required = %d, %v; want 8, true", heading, n, ok)
		}
	}
	if n, ok := Required("About Us\nWe build tools.\n\nOur Mission\n30+ years on the market."); ok {
		t.Errorf("a company heading ended the overview: Required = %d", n)
	}
	for _, line := range []string{"We build tools.", "Acme Robotics", "#", "**"} {
		if n, ok := Required("About Us\n" + line + "\n30+ years on the market."); ok {
			t.Errorf("line %q: Required = %d, true; want company history ignored", line, n)
		}
	}
}
