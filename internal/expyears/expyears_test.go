package expyears

import (
	"strings"
	"testing"
)

func TestRequired(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       int
		ok         bool
	}{
		{"empty", "", 0, false},
		{"no figure", "Strong Go and Rust; ships production LLM features.", 0, false},
		{"plain plus", "5+ years of experience as a software engineer", 5, true},
		// Real postings often name no "experience" beside the figure (Anthropic, Staff+ Caching).
		{"no experience word", "10+ years building and scaling distributed infrastructure, with 3+ years leading large-scale projects", 10, true},
		{"largest figure wins", "3+ years with Kubernetes. 8+ years of software engineering.", 8, true},
		{"range takes its lower bound", "2 to 10+ years of experience", 2, true},
		{"en dash range", "8–15+ years in security", 8, true},
		{"hyphen range", "3-5 years building backend services", 3, true},
		{"plus word", "7 plus years of industry experience", 7, true},
		{"yrs", "6 yrs experience with CUDA", 6, true},
		{"singular", "1 year of Go", 1, true},
		{"case", "5+ YEARS OF EXPERIENCE", 5, true},
		{"ago is history, not a requirement", "Founded 10 years ago, we now serve millions.", 0, false},
		{"old is age", "Applicants must be 18 years old.", 0, false},
		{"within is a deadline", "Ship the platform within 2 years.", 0, false},
		{"past is history", "Over the past 5 years we tripled. Over the last 3 years too.", 0, false},
		{"hyphenated degree", "A 4-year degree in computer science.", 0, false},
		{"three digits are no figure", "Our 100 years of combined experience.", 0, false},
		{"implausible figure ignored", "50 years of history; 5+ years of Python.", 5, true},
		{"zero ignored", "0 years of experience needed", 0, false},
		{"glued to a word is no figure", "v2years of x", 0, false},
		{"bare figure still works", "6+ years", 6, true},
		{"over alone is still a real ask", "Over 5 years of experience in backend systems.", 5, true},
		{"longevity for over ignored", "For over 15 years, Acme has built cloud tools.", 0, false},
		{"longevity for over beside lower ask", "For over 15 years, Acme has built cloud tools. Requires 5+ years of experience.", 5, true},
		{"longevity for more than beside lower ask", "Trusted for more than 20 years. 4+ years developing Go services.", 4, true},
		{"longevity for nearly beside lower ask", "Operating for nearly 12 years. At least 3 years of Python.", 3, true},
		{"longevity celebrating beside lower ask", "Celebrating 25 years of innovation. 5+ years of experience required.", 5, true},
		{"longevity celebrating over beside lower ask", "Celebrating over 20 years of excellence. Minimum 4 years of Go.", 4, true},
		{"longevity in business beside bare ask", "20 years in business. 6+ years", 6, true},
		{"longevity serving beside lower ask", "15 years serving enterprise teams. 5+ years working with Kubernetes.", 5, true},
		{"longevity helping beside lower ask", "12 years helping customers scale. 4+ years building APIs.", 4, true},
		{"longevity strong beside lower ask", "18 years strong! 5 yrs exp in distributed systems.", 5, true},
		{"longevity of history ignored", "25 years of history in fintech.", 0, false},
		{"longevity of leadership beside lower ask", "20 years of leadership in AI. 4+ years of software engineering.", 4, true},
		{"longevity of pioneering beside lower ask", "15 years of pioneering research. 5+ years leading projects.", 5, true},
		{"multi-requirement explicit largest wins", "3+ years leading teams; 8+ years of software engineering; 5+ years of experience with Go.", 8, true},
		{"multi-requirement unqualified largest wins", "2+ years of Go; 6+ years of distributed systems.", 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Required(tc.text)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Required(%q) = %d, %v; want %d, %v", tc.text, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRequiredBoundsItsInput(t *testing.T) {
	// A figure past the scan bound is not read: the bound holds on hostile input.
	long := strings.Repeat("x ", MaxScanBytes) + "12+ years of experience"
	if y, ok := Required(long); ok {
		t.Fatalf("read %d years past the %d-byte scan bound", y, MaxScanBytes)
	}
	// One inside it is.
	if y, ok := Required("12+ years of experience " + strings.Repeat("x ", MaxScanBytes)); !ok || y != 12 {
		t.Fatalf("Required = %d, %v; want 12, true", y, ok)
	}
	// Many figures stay linear and pick the largest.
	many := strings.Repeat("2+ years of Go. ", 2000) + "9+ years of systems work."
	if len(many) > MaxScanBytes {
		t.Fatalf("fixture is %d bytes, past the %d-byte bound", len(many), MaxScanBytes)
	}
	if y, ok := Required(many); !ok || y != 9 {
		t.Fatalf("Required = %d, %v; want 9, true", y, ok)
	}
}

func TestBelowStaff(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		ok               bool
	}{
		{"no figure keeps the reading", "Staff engineer for our platform.", "", false},
		{"staff-level years keep it", "8+ years of experience", "", false},
		{"exactly the floor keeps it", "7+ years building production systems", "", false},
		{"5 years reads senior", "5+ years of experience as a software engineer", "senior", true},
		{"6 years reads senior", "6+ years", "senior", true},
		{"4 years reads mid", "Member of Technical Staff: 4+ years of experience", "mid", true},
		{"1 year reads mid, never a new-grad claim", "1 year of Go", "mid", true},
		{"largest figure decides", "3+ years leading teams; 10+ years building infrastructure", "", false},
		{"longevity ignored so 5 years reads senior", "For over 20 years in business, Acme has served millions. 5+ years of experience.", "senior", true},
		{"longevity ignored so 4 years reads mid", "Celebrating 15 years of innovation! Member of Technical Staff: 4+ years developing Go.", "mid", true},
		{"longevity only keeps staff reading", "For more than 25 years, we have led the industry.", "", false},
		{"multi-requirement with longevity keeps staff when largest ask is 7+", "For over 20 years we served enterprises. 3+ years leading teams; 8+ years building systems.", "", false},
		{"leadership ask past the window keeps staff", "5+ years of Go; 8+ years of leadership and management experience.", "", false},
		{"longevity with an unrelated comma clause still ignored", "For over 15 years, Acme has built experience platforms. 5+ years of Go.", "senior", true},
		// PR #660 review round 2.
		{"abbreviation keeps the leadership ask", "5+ years of Go; 8 years of leadership in U.S. engineering teams required.", "", false},
		{"comma list keeps the leadership ask", "5+ years of Go; 8+ years of leadership, management, or mentoring experience.", "", false},
		{"parenthetical keeps the leadership ask", "5+ years of Go. You must have, at minimum, 8 years of leadership.", "", false},
		{"role tenure keeps staff", "5+ years of Go; 8+ years serving as a technical lead.", "", false},
		{"history after a list comma is still history", "20 years of leadership, and we are now hiring engineers for platform work. 5+ years of Go.", "senior", true},
		{"history with an abbreviation is still history", "20 years of leadership in U.S. markets. 5+ years of Go.", "senior", true},
		{"a real sentence end still ends the clause", "20 years of leadership in AI. Experience with Go: 5+ years.", "senior", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BelowStaff(tc.text)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("BelowStaff(%q) = %q, %v; want %q, %v", tc.text, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// Longevity cues ("for more than", "of leadership") mark company history only
// when no experience ask shares the figure's clause, and an unqualified figure
// still counts: the largest stated figure decides, as before (review of #641).
func TestRequiredLongevityCueYieldsToExperienceAsk(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{"leadership experience is an ask", "8+ years of leadership experience in platform teams.", 8},
		{"experience for more than", "Professional experience for more than 5 years with Go.", 5},
		{"unqualified larger figure still counts", "5+ years of experience with Go; 10+ years in software.", 10},
		// PR #660 review: the ask may sit past the 32-byte context window, be an
		// explicit requirement phrase, or be a qualifier set off by a comma.
		{"ask past the context window", "5+ years of Go; 8+ years of leadership and management experience.", 8},
		{"must have is an explicit requirement", "5+ years of Go; You must have 8+ years of leadership in engineering teams.", 8},
		{"requires form agrees", "5+ years of Go; Requires 8+ years of leadership in engineering teams.", 8},
		{"qualifier after a comma", "5+ years of Go; 8+ years of leadership, experience required.", 8},
		{"qualifier before a comma", "Experience required, 8+ years of leadership. 5+ years of Go.", 8},
		{"truncated clause is not proof of no ask", "5+ years of Go; 8+ years of leadership " + strings.Repeat("and cross functional collaboration ", 8) + "experience.", 8},
		// PR #660 review round 2. Bare counts ("8 years", no "+") so the
		// requirement-shape rule does not decide these: the clause has to.
		{"abbreviation period is not a clause end after", "5+ years of Go; 8 years of leadership in U.S. engineering teams required.", 8},
		{"abbreviation period is not a clause end before", "5+ years of Go; must have e.g. 8 years of leadership in teams.", 8},
		{"comma list runs on to its ask", "5+ years of Go; 8 years of leadership, management, or mentoring experience.", 8},
		{"parenthetical at minimum keeps the ask before it", "5+ years of Go. You must have, at minimum, 8 years of leadership.", 8},
		{"plus form is a requirement shape", "5+ years of Go; 8+ years of leadership in engineering teams.", 8},
		{"role tenure is an ask", "5+ years of Go; 8 years serving as a technical lead.", 8},
		{"range is a requirement shape", "5+ years of Go; 8-10 years serving enterprise teams as a lead.", 8},
		{"tab-separated range is a requirement shape", "5+ years of Go; 8\tto\t10 years serving enterprise teams as a lead.", 8},
		{"business analysis is an ask", "5+ years in business analysis", 5},
		{"business development is an ask", "5+ years in business development and partnerships.", 5},
		{"leadership ask inside About the Role", "About the Role\n8+ years of leadership in engineering teams.", 8},
		{"leadership ask inside About This Position", "About Us\n30+ years on the market.\n\nAbout This Position\n8+ years of leadership in engineering teams.", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := Required(tc.text); !ok || got != tc.want {
				t.Errorf("Required(%q) = %d, %v; want %d, true", tc.text, got, ok, tc.want)
			}
		})
	}
}

func TestBelowStaffPlusSignLongevityAndSections(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		ok               bool
	}{
		// All 9 plus-sign longevity phrases (8 strict cues flat + of leadership under About Us).
		{"plus in business", "20+ years in business. 5+ years of Go.", "senior", true},
		{"plus word in business", "20 plus years in business. 5+ years of Go.", "senior", true},
		{"plus serving", "15+ years serving enterprise teams. 5+ years working with Kubernetes.", "senior", true},
		{"plus helping", "12+ years helping customers scale. 4+ years building APIs.", "mid", true},
		{"plus strong", "18+ years strong! 5 yrs exp in distributed systems.", "senior", true},
		{"plus of history", "25+ years of history in fintech. 5+ years of Go.", "senior", true},
		{"plus of innovation", "25+ years of innovation. 5+ years of experience required.", "senior", true},
		{"plus of excellence", "20+ years of excellence. Minimum 4 years of Go.", "mid", true},
		{"plus of pioneering", "15+ years of pioneering research. 5+ years leading projects.", "senior", true},
		{"plus of leadership under About Us", "About Us\n20+ years of leadership in AI.\n\nRequirements\n4+ years of software engineering.", "mid", true},
		// Novel company-overview phrases outside longevityAfter.
		{"novel phrase under About Us", "About Us\n30+ years on the market.\n\nQualifications\n5+ years of Go.", "senior", true},
		{"novel plus word under About the Company", "## About the Company\n25 plus years building cloud platforms.\n\n## What You Bring\n4+ years in backend engineering.", "mid", true},
		{"novel phrase under Who We Are", "Who We Are:\n30+ years on the market.\n\nWhat We're Looking For:\n5+ years of Go.", "senior", true},
		{"novel phrase under Company Overview", "**Company Overview**\n20+ years delivering enterprise software.\n\n**Experience**\n5+ years of distributed systems.", "senior", true},
		{"novel phrase under Our Story", "Our Story\n15+ years transforming healthcare.\n\nAbout the Role\n5+ years of Python.", "senior", true},
		{"inline colon heading About Us and Requirements", "About Us: 30+ years on the market.\nRequirements: 5+ years of Go.", "senior", true},
		// Experience ask inside About Us is still respected.
		{"ask inside About Us kept", "About Us\nWe require 8+ years of experience in distributed systems.", "", false},
		// About the Role and About This Position never suppress requirements.
		{"About the Role keeps 8+ years of leadership", "About the Role\n8+ years of leadership in engineering teams.", "", false},
		{"About This Position keeps 8+ years of leadership", "About Us\n30+ years on the market.\n\nAbout This Position\n8+ years of leadership in engineering teams.", "", false},
		// Business analysis is a real ask, not company history.
		{"5+ years in business analysis reads senior", "5+ years in business analysis.", "senior", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BelowStaff(tc.text)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("BelowStaff(%q) = %q, %v; want %q, %v", tc.text, got, ok, tc.want, tc.ok)
			}
		})
	}
}
