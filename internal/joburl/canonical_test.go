package joburl

import (
	"strings"
	"testing"
)

func TestCanonicalKeyFoldsRoutesAndApplyPages(t *testing.T) {
	cases := []struct {
		name string
		urls []string
		want string
	}{
		{
			name: "workday tenant routes and apply",
			urls: []string{
				"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR1",
				"http://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Engineer_JR1?utm_source=dice",
				"https://acme.wd5.myworkdayjobs.com/fr-FR/careers/details/Engineer_JR1/apply/applyManually",
			},
			want: "https://acme.wd5.myworkdayjobs.com/careers/job/Engineer_JR1",
		},
		{
			name: "workday shared site host",
			urls: []string{
				"https://wd5.myworkdaysite.com/recruiting/acme/careers/job/Austin/Engineer_JR1",
				"http://wd5.myworkdaysite.com/en-US/recruiting/acme/careers/details/Engineer_JR1/apply",
			},
			want: "https://wd5.myworkdaysite.com/recruiting/acme/careers/job/Engineer_JR1",
		},
		{
			name: "lever apply and short id",
			urls: []string{
				"https://jobs.lever.co/acme/a1",
				"http://jobs.lever.co/acme/a1/apply?utm_medium=board",
			},
			want: "https://jobs.lever.co/acme/a1",
		},
		{
			name: "ashby application and uuid",
			urls: []string{
				"https://jobs.ashbyhq.com/acme/uuid-2",
				"https://jobs.ashbyhq.com/acme/uuid-2/application?ref=hm",
			},
			want: "https://jobs.ashbyhq.com/acme/uuid-2",
		},
		{
			name: "greenhouse hosts embed and short id",
			urls: []string{
				"https://boards.greenhouse.io/acme/jobs/42",
				"http://job-boards.greenhouse.io/acme/jobs/42/?utm_source=x",
				"https://boards.greenhouse.io/embed/job_app?for=acme&token=42",
			},
			want: "https://boards.greenhouse.io/acme/jobs/42",
		},
		{
			name: "query id param with apply sub-page",
			urls: []string{
				"https://acme.example/careers/open?gh_jid=77&utm_source=x",
				"http://acme.example/careers/open/apply?gh_jid=77",
			},
			want: "https://acme.example/careers/open?gh_jid=77",
		},
		{
			name: "generic host with 3+ digits",
			urls: []string{
				"https://acme.example/jobs/4012345",
				"http://acme.example/jobs/4012345/application?ref=board",
			},
			want: "https://acme.example/jobs/4012345",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, raw := range tc.urls {
				got, ok := CanonicalKey(raw)
				if !ok || got != tc.want {
					t.Errorf("CanonicalKey(%q) = %q, %v; want %q, true", raw, got, ok, tc.want)
				}
				c, err := ParseCanonical(raw)
				if err != nil || c.Key != tc.want {
					t.Errorf("ParseCanonical(%q).Key = %q, %v; want %q", raw, c.Key, err, tc.want)
				}
				fromNorm := CanonicalFromNormalized(c.Norm)
				if fromNorm != c {
					t.Errorf("CanonicalFromNormalized(%q) = %+v; want %+v", c.Norm, fromNorm, c)
				}
			}
		})
	}
}

func TestCanonicalKeyRejectsNonPostingAndMalformedURLs(t *testing.T) {
	rejects := []string{
		"",
		"   ",
		"not a url",
		"javascript:alert(1)//4012345",
		"ftp://acme.example/jobs/4012345",
		"https://acme.example/",
		"https://acme.example/careers",
		"https://acme.example/jobs/12",
		"https://acme.example/jobs/12/apply",
		"https://acme.example/jobs/v2/web3",
		"https://acme.example/careers/en-us",
		"https://boards.greenhouse.io/acme",
		"https://jobs.lever.co/acme",
		"https://jobs.lever.co/acme/apply",
		"https://jobs.lever.co/acme/careers",
		"https://jobs.ashbyhq.com/acme",
		"https://jobs.ashbyhq.com/acme/application",
		"https://acme.wd5.myworkdayjobs.com/careers",
		"https://acme.wd5.myworkdayjobs.com/careers/login",
		"https://acme.wd5.myworkdayjobs.com/careers/job/apply",
		"https://acme.example/jobs/" + strings.Repeat("1", MaxBytes),
	}
	for _, raw := range rejects {
		if got, ok := CanonicalKey(raw); ok || got != "" {
			t.Errorf("CanonicalKey(%q) = %q, %v; want empty, false", raw, got, ok)
		}
	}
}
