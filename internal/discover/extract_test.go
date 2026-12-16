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
		{"eightfold", "https://nvidia.eightfold.ai/careers?domain=nvidia.com", posting.Eightfold, "nvidia.com"},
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

func TestExtractBoardFreehireAndVendorHosts(t *testing.T) {
	t.Run("freehire eightfold custom domain", func(t *testing.T) {
		b, reason := ExtractBoard("https://apply.careers.microsoft.com/careers?domain=microsoft.com", ExtractOptions{
			Source:        "eightfold",
			UseSourceSpec: true,
			Searches:      []string{"ml engineer"},
		})
		if reason != "" {
			t.Fatalf("ExtractBoard failed: %s", reason)
		}
		if b.ATS != posting.Eightfold || b.Token != "microsoft.com" || b.Host != "apply.careers.microsoft.com" || b.Search != "ml engineer" {
			t.Errorf("got %+v", b)
		}
	})

	t.Run("freehire avature custom domain", func(t *testing.T) {
		b, reason := ExtractBoard("https://careers.twosigma.com/careers/OpenRoles?jobOffset=10", ExtractOptions{
			Source:        "avature",
			UseSourceSpec: true,
		})
		if reason != "" {
			t.Fatalf("ExtractBoard failed: %s", reason)
		}
		if b.ATS != posting.Avature || b.Token != "careers-twosigma-com" || b.Host != "careers.twosigma.com" || b.URL != "https://careers.twosigma.com/careers/OpenRoles" {
			t.Errorf("got %+v", b)
		}
	})

	t.Run("freehire jibe custom domain", func(t *testing.T) {
		b, reason := ExtractBoard("https://careers.amd.com/jobs/12345", ExtractOptions{
			Source:        "jibe",
			UseSourceSpec: true,
			Searches:      []string{"gpu"},
		})
		if reason != "" {
			t.Fatalf("ExtractBoard failed: %s", reason)
		}
		if b.ATS != posting.Jibe || b.Token != "amd" || b.Host != "careers.amd.com" || b.Search != "gpu" {
			t.Errorf("got %+v", b)
		}
	})

	t.Run("freehire radancy custom domain", func(t *testing.T) {
		b, reason := ExtractBoard("https://jobs.intuit.com/job/san-diego/staff-software-engineer/27595/102521439872", ExtractOptions{
			Source:        "radancy",
			UseSourceSpec: true,
		})
		if reason != "" {
			t.Fatalf("ExtractBoard failed: %s", reason)
		}
		if b.ATS != posting.TalentBrew || b.Token != "jobs-intuit-com" || b.Host != "jobs.intuit.com" {
			t.Errorf("got %+v", b)
		}
	})

	t.Run("sourceless vendor-hosted URLs", func(t *testing.T) {
		for _, tc := range []struct {
			raw       string
			searches  []string
			wantATS   posting.ATS
			wantToken string
			wantHost  string
			wantURL   string
		}{
			{
				raw:       "https://nvidia.eightfold.ai/careers?domain=nvidia.com",
				searches:  []string{"cuda"},
				wantATS:   posting.Eightfold,
				wantToken: "nvidia.com",
				wantHost:  "nvidia.eightfold.ai",
			},
			{
				raw:       "https://bloomberg.avature.net/careers/SearchJobs?jobOffset=0",
				wantATS:   posting.Avature,
				wantToken: "bloomberg",
				wantHost:  "bloomberg.avature.net",
				wantURL:   "https://bloomberg.avature.net/careers/SearchJobs",
			},
			{
				raw:       "https://amd.jibeapply.com/jobs/12345",
				searches:  []string{"compiler"},
				wantATS:   posting.Jibe,
				wantToken: "amd",
				wantHost:  "amd.jibeapply.com",
			},
		} {
			b, reason := ExtractBoard(tc.raw, ExtractOptions{Searches: tc.searches})
			if reason != "" {
				t.Fatalf("ExtractBoard(%q) failed: %s", tc.raw, reason)
			}
			if b.ATS != tc.wantATS || b.Token != tc.wantToken || b.Host != tc.wantHost || b.URL != tc.wantURL {
				t.Errorf("ExtractBoard(%q) = %+v", tc.raw, b)
			}
		}
	})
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
