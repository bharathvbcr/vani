package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestWatchlistAddFromURL(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")

	cases := []struct {
		name      string
		args      []string
		wantATS   posting.ATS
		wantToken string
		wantCo    string
		wantHost  string
		wantSrch  string
		wantURL   string
		allowHost string
	}{
		{
			name:      "eu greenhouse",
			args:      []string{"--url", "https://job-boards.eu.greenhouse.io/prolificacademicltd/jobs/4870348101", "--company", "Prolific Academic Ltd", "--allow-host"},
			wantATS:   posting.Greenhouse,
			wantToken: "prolificacademicltd",
			wantCo:    "Prolific Academic Ltd",
			allowHost: "boards-api.greenhouse.io",
		},
		{
			name:      "greenhouse embed",
			args:      []string{"--url", "https://boards.greenhouse.io/embed/job_board?for=acme-robotics", "--allow-host"},
			wantATS:   posting.Greenhouse,
			wantToken: "acme-robotics",
			wantCo:    "acme-robotics",
			allowHost: "boards-api.greenhouse.io",
		},
		{
			name:      "jobvite",
			args:      []string{"--url", "https://jobs.jobvite.com/nutanix/jobs", "--company", "Nutanix", "--allow-host"},
			wantATS:   posting.Jobvite,
			wantToken: "nutanix",
			wantCo:    "Nutanix",
			allowHost: "jobs.jobvite.com",
		},
		{
			name:      "oracle vanity host",
			args:      []string{"--url", "https://enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX_1001/jobs?keyword=ml", "--company", "Dell", "--allow-host"},
			wantATS:   posting.OracleHCM,
			wantToken: "dell/CX_1001",
			wantCo:    "Dell",
			wantHost:  "enterpriseplatform.dell.com",
			wantSrch:  "ml",
			allowHost: "enterpriseplatform.dell.com",
		},
		{
			name:      "talentbrew",
			args:      []string{"--url", "https://jobs.intuit.com/job/san-diego/staff-software-engineer/27595/102521439872", "--company", "Intuit", "--allow-host"},
			wantATS:   posting.TalentBrew,
			wantToken: "jobs-intuit-com",
			wantCo:    "Intuit",
			wantHost:  "jobs.intuit.com",
			allowHost: "jobs.intuit.com",
		},
		{
			name:      "avature",
			args:      []string{"--url", "https://careers.twosigma.com/careers/OpenRoles", "--company", "Two Sigma", "--allow-host"},
			wantATS:   posting.Avature,
			wantToken: "careers-twosigma-com",
			wantCo:    "Two Sigma",
			wantHost:  "careers.twosigma.com",
			wantURL:   "https://careers.twosigma.com/careers/OpenRoles",
			allowHost: "careers.twosigma.com",
		},
		{
			name:      "eightfold with search flag override",
			args:      []string{"--url", "https://apply.careers.microsoft.com/careers?domain=microsoft.com", "--search", "systems", "--company", "Microsoft", "--allow-host"},
			wantATS:   posting.Eightfold,
			wantToken: "microsoft.com",
			wantCo:    "Microsoft",
			wantHost:  "apply.careers.microsoft.com",
			wantSrch:  "systems",
			allowHost: "apply.careers.microsoft.com",
		},
		{
			name:      "amazon default company",
			args:      []string{"--url", "https://www.amazon.jobs/en/search?base_query=ml+engineer", "--allow-host"},
			wantATS:   posting.Amazon,
			wantToken: "amazon",
			wantCo:    "Amazon",
			wantSrch:  "ml engineer",
			allowHost: "www.amazon.jobs",
		},
		{
			name:      "remoteok default company",
			args:      []string{"--url", "https://remoteok.com/remote-dev-jobs", "--allow-host"},
			wantATS:   posting.RemoteOK,
			wantToken: "remoteok",
			wantCo:    "Remote OK",
			allowHost: "remoteok.com",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := append([]string{"watchlist", "add", "--json"}, tc.args...)
			out, _ := mustCode(t, 0, cmd...)
			var reply struct {
				Board watchlistJSON `json:"board"`
			}
			if err := json.Unmarshal([]byte(out), &reply); err != nil {
				t.Fatalf("invalid json: %v\n%s", err, out)
			}
			b := reply.Board
			if b.ATS != tc.wantATS || b.Token != tc.wantToken || b.Company != tc.wantCo || b.Host != tc.wantHost || b.Search != tc.wantSrch || b.URL != tc.wantURL {
				t.Errorf("got %+v, want ats=%s token=%q company=%q host=%q search=%q url=%q",
					b, tc.wantATS, tc.wantToken, tc.wantCo, tc.wantHost, tc.wantSrch, tc.wantURL)
			}
			cfg := watchlistOf(t, cfgPath)
			if !slices.Contains(cfg.AllowedHosts, tc.allowHost) {
				t.Errorf("allowed_hosts %v missing %q", cfg.AllowedHosts, tc.allowHost)
			}
		})
	}
	mustCode(t, 0, "config", "check")
}

func TestWatchlistAddFromURLRequiresAllowHost(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")

	_, stderr := mustCode(t, 1, "watchlist", "add", "--url", "https://jobs.jobvite.com/nutanix/jobs", "--company", "Nutanix")
	if !strings.Contains(stderr, "--allow-host") {
		t.Errorf("stderr = %q, want --allow-host hint", stderr)
	}
	cfg := watchlistOf(t, cfgPath)
	if len(cfg.Watchlist) != 0 || slices.Contains(cfg.AllowedHosts, "jobs.jobvite.com") {
		t.Errorf("watchlist/allowed_hosts modified without --allow-host: %+v", cfg)
	}
}

func TestWatchlistAddFromURLAdversarialAndErrors(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	for name, tc := range map[string]struct {
		args    []string
		wantErr string
	}{
		"whitespace url":          {[]string{"--url", "   "}, "non-empty https URL"},
		"http url":                {[]string{"--url", "http://boards.greenhouse.io/acme"}, "must use https"},
		"userinfo url":            {[]string{"--url", "https://user@boards.greenhouse.io/acme"}, "must not contain userinfo"},
		"port url":                {[]string{"--url", "https://boards.greenhouse.io:8443/acme"}, "must not contain a port"},
		"control char url":        {[]string{"--url", "https://boards.greenhouse.io/acme\n"}, "control characters"},
		"oversized url":           {[]string{"--url", "https://boards.greenhouse.io/" + strings.Repeat("a", 2100)}, "exceeds 2048 bytes"},
		"percent encoded escape":  {[]string{"--url", "https://jobs.lever.co/acme%1b%5b2J/uuid"}, "non-printable"},
		"unsupported host":        {[]string{"--url", "https://careers.example.com/jobs"}, "unsupported career URL"},
		"greenhouse missing path": {[]string{"--url", "https://boards.greenhouse.io/"}, "names no Greenhouse board"},
		"amazon missing search":   {[]string{"--url", "https://www.amazon.jobs/en/jobs/123456/role"}, "needs at least one search"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := append([]string{"watchlist", "add"}, tc.args...)
			_, stderr := mustCode(t, 2, cmd...)
			if !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want substring %q", stderr, tc.wantErr)
			}
		})
	}
}
