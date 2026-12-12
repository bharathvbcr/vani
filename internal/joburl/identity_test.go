package joburl

import "testing"

func TestIdentityWorkdayRequiresPostingID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{
			name:   "workday slug with req id folds across locale and location",
			raw:    "https://acme.wd5.myworkdayjobs.com/en-US/External/job/San-Francisco/Senior-Engineer_JR12345/apply",
			want:   "https://acme.wd5.myworkdayjobs.com/External/job/Senior-Engineer_JR12345",
			wantOK: true,
		},
		{
			name:   "workday details route with req id folds to job route",
			raw:    "https://acme.wd5.myworkdayjobs.com/External/details/Senior-Engineer_R-00987",
			want:   "https://acme.wd5.myworkdayjobs.com/External/job/Senior-Engineer_R-00987",
			wantOK: true,
		},
		{
			name:   "workday slug without posting id returns no identity",
			raw:    "https://acme.wd5.myworkdayjobs.com/en-US/External/job/San-Francisco/Software-Engineer",
			wantOK: false,
		},
		{
			name:   "workday shared host numeric site without posting id returns no identity",
			raw:    "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin/Software-Engineer",
			wantOK: false,
		},
		{
			name:   "workday shared host numeric site with posting id folds",
			raw:    "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Austin/Software-Engineer_JR12345",
			want:   "https://wd5.myworkdaysite.com/recruiting/acme/1234/job/Software-Engineer_JR12345",
			wantOK: true,
		},
		{
			name:   "workday route with id in posting segment before title keeps literal form",
			raw:    "https://acme.wd5.myworkdayjobs.com/External/job/REQ12345/Software-Engineer",
			want:   "https://acme.wd5.myworkdayjobs.com/External/job/REQ12345/Software-Engineer",
			wantOK: true,
		},
		{
			name:   "workday route with job-naming query parameter preserves query",
			raw:    "https://acme.wd5.myworkdayjobs.com/External/job/Software-Engineer?req_id=98765",
			want:   "https://acme.wd5.myworkdayjobs.com/External/job/Software-Engineer?req_id=98765",
			wantOK: true,
		},
		{
			name:   "non-workday careers homepage returns no identity",
			raw:    "https://careers.acme.com/jobs",
			wantOK: false,
		},
		{
			name:   "greenhouse http posting normalizes to https",
			raw:    "http://job-boards.greenhouse.io/acme/jobs/1234567/apply?utm_source=test",
			want:   "https://boards.greenhouse.io/acme/jobs/1234567",
			wantOK: true,
		},
		{
			name:   "workable short uppercase shortcode counts below first segment",
			raw:    "https://apply.workable.com/acme/j/AB12CD/",
			want:   "https://apply.workable.com/acme/j/AB12CD",
			wantOK: true,
		},
		{
			name:   "board homepage with short alnum first segment returns no identity",
			raw:    "https://jobs.ashbyhq.com/Team17",
			wantOK: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Identity(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("Identity(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
