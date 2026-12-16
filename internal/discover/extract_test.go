package discover

import (
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestExtractBoardHandlesAllTenDiscoverSearchAdapters(t *testing.T) {
	cases := []struct {
		name      string
		url       string
		wantATS   posting.ATS
		wantToken string
	}{
		{"workday", "https://netflix.wd108.myworkdayjobs.com/Netflix/job/1", posting.Workday, "netflix/Netflix"},
		{"amazon", "https://www.amazon.jobs/en/jobs/12345/ml-engineer", posting.Amazon, "amazon"},
		{"google", "https://www.google.com/about/careers/applications/jobs/results/12345-ml-engineer", posting.Google, "google"},
		{"apple", "https://jobs.apple.com/en-us/details/200555/ml-engineer", posting.Apple, "apple"},
		{"ibm", "https://careers.ibm.com/job/12345/ml-engineer", posting.IBM, "ibm"},
		{"oracle", "https://jpmc.fa.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX_1001/job/123", posting.OracleHCM, "jpmc/CX_1001"},
		{"jibe", "https://amd.jibeapply.com/jobs/12345", posting.Jibe, "amd"},
		{"himalayas", "https://himalayas.app/companies/acme/jobs/ml-engineer", posting.Himalayas, "himalayas"},
		{"ziprecruiter", "https://www.ziprecruiter.com/jobs/acme-123/ml-engineer", posting.ZipRecruiter, "ziprecruiter"},
		{"dice", "https://www.dice.com/job-detail/12345-abcd", posting.Dice, "dice"},
		{"adzuna", "https://www.adzuna.com/details/123456789", posting.Adzuna, "us"},
	}

	// Verify we are testing every DiscoverSearch: true adapter in the registry.
	var wantSet []posting.ATS
	for _, spec := range sources.Registry() {
		if spec.DiscoverSearch {
			wantSet = append(wantSet, spec.ATS)
		}
	}
	if len(wantSet) != len(cases) {
		t.Fatalf("registry has %d DiscoverSearch adapters (%v), test covers %d", len(wantSet), wantSet, len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name+"_single_search", func(t *testing.T) {
			b, reason := ExtractBoard(tc.url, ExtractOptions{Searches: []string{"ml engineer"}})
			if reason != "" {
				t.Fatalf("ExtractBoard(%q) failed: %s", tc.url, reason)
			}
			if b.ATS != tc.wantATS || b.Token != tc.wantToken {
				t.Errorf("got %s/%s, want %s/%s", b.ATS, b.Token, tc.wantATS, tc.wantToken)
			}
			if b.Search != "ml engineer" || len(b.Searches) != 0 {
				t.Errorf("search=%q searches=%v, want Search='ml engineer'", b.Search, b.Searches)
			}
		})
		t.Run(tc.name+"_multi_search", func(t *testing.T) {
			b, reason := ExtractBoard(tc.url, ExtractOptions{Searches: []string{"ml engineer", "ML Engineer", "rust"}})
			if reason != "" {
				t.Fatalf("ExtractBoard(%q) multi failed: %s", tc.url, reason)
			}
			if b.Search != "" || !slices.Equal(b.Searches, []string{"ml engineer", "rust"}) {
				t.Errorf("search=%q searches=%v, want Searches=['ml engineer' 'rust']", b.Search, b.Searches)
			}
		})
	}
}

func TestExtractBoardExcludeATSAndInvalidInputs(t *testing.T) {
	if _, reason := ExtractBoard("https://himalayas.app/companies/acme/jobs/1", ExtractOptions{
		ExcludeATS: posting.Himalayas,
		Searches:   []string{"ml"},
	}); reason != ReasonNoBoard {
		t.Errorf("excluded ATS reason = %q, want %q", reason, ReasonNoBoard)
	}
	if _, reason := ExtractBoard("http://boards.greenhouse.io/acme/jobs/1", ExtractOptions{}); reason != ReasonBadURL {
		t.Errorf("http URL reason = %q, want %q", reason, ReasonBadURL)
	}
	if _, reason := ExtractBoard("https://user:pass@boards.greenhouse.io/acme/jobs/1", ExtractOptions{}); reason != ReasonBadURL {
		t.Errorf("userinfo URL reason = %q, want %q", reason, ReasonBadURL)
	}
	if _, reason := ExtractBoard("https://boards.greenhouse.io/acme/jobs/1", ExtractOptions{
		Source:        "loxo",
		UseSourceSpec: true,
	}); reason != ReasonNoAdapter {
		t.Errorf("unknown source reason = %q, want %q", reason, ReasonNoAdapter)
	}
	if _, reason := ExtractBoard("https://example.com/"+strings.Repeat("a", maxExtractURL), ExtractOptions{}); reason != ReasonBadURL {
		t.Errorf("oversized URL reason = %q, want %q", reason, ReasonBadURL)
	}
}

func TestExtractBoardRegionalURLs(t *testing.T) {
	cases := []struct {
		name      string
		url       string
		wantATS   posting.ATS
		wantToken string
		wantHost  string
	}{
		{
			name:      "oracle vanity co.uk",
			url:       "https://enterpriseplatform.dell.co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs",
			wantATS:   posting.OracleHCM,
			wantToken: "dell/CX",
			wantHost:  "enterpriseplatform.dell.co.uk",
		},
		{
			name:      "ziprecruiter co.uk",
			url:       "https://www.ziprecruiter.co.uk/jobs/acme",
			wantATS:   posting.ZipRecruiter,
			wantToken: "ziprecruiter",
		},
		{
			name:      "ziprecruiter ca",
			url:       "https://ziprecruiter.ca/jobs/acme",
			wantATS:   posting.ZipRecruiter,
			wantToken: "ziprecruiter",
		},
		{
			name:      "dice co.uk",
			url:       "https://www.dice.co.uk/job-detail/abc",
			wantATS:   posting.Dice,
			wantToken: "dice",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, reason := ExtractBoard(tc.url, ExtractOptions{Searches: []string{"ml engineer"}})
			if reason != "" {
				t.Fatalf("ExtractBoard(%q) failed: %s", tc.url, reason)
			}
			if b.ATS != tc.wantATS || b.Token != tc.wantToken || b.Host != tc.wantHost {
				t.Errorf("got %+v, want %s/%s host %q", b, tc.wantATS, tc.wantToken, tc.wantHost)
			}
		})
	}
	for _, rejected := range []string{
		"https://co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs",
		"https://api.dice.com/job-detail/abc",
		"https://blog.ziprecruiter.com/jobs/acme",
	} {
		if _, reason := ExtractBoard(rejected, ExtractOptions{}); reason != ReasonNoBoard {
			t.Errorf("ExtractBoard(%q) reason = %q, want %q", rejected, reason, ReasonNoBoard)
		}
	}
}
