package sources

import (
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestBoardFromURL(t *testing.T) {
	for name, tc := range map[string]struct {
		raw    string
		known  bool
		err    string // a substring of the reason, "" for a board
		ats    posting.ATS
		token  string
		host   string
		region string
		search string
		board  string
		url    string
	}{
		"greenhouse posting":     {raw: "https://boards.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse new host":    {raw: "https://job-boards.greenhouse.io/acme/jobs/1?utm_source=x", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse no board":    {raw: "https://boards.greenhouse.io/", known: true, err: "names no Greenhouse board"},
		"greenhouse mixed case":  {raw: "https://Boards.Greenhouse.io/Acme/jobs/1", known: true, ats: posting.Greenhouse, token: "Acme"},
		"greenhouse EU host":        {raw: "https://job-boards.eu.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse EU boards host": {raw: "https://boards.eu.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse embed board":    {raw: "https://boards.greenhouse.io/embed/job_board?for=acme-robotics", known: true, ats: posting.Greenhouse, token: "acme-robotics"},
		"greenhouse embed job_app":  {raw: "https://job-boards.greenhouse.io/embed/job_app?for=acme&token=123", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse embed EU":       {raw: "https://job-boards.eu.greenhouse.io/embed/job_board?for=eu-acme", known: true, ats: posting.Greenhouse, token: "eu-acme"},
		"greenhouse embed no for":   {raw: "https://boards.greenhouse.io/embed/job_board", known: true, err: "names no Greenhouse board"},
		"greenhouse embed other":    {raw: "https://boards.greenhouse.io/embed/other?for=acme", known: true, err: "names no Greenhouse board"},
		"greenhouse custom page":    {raw: "https://careers.acme.com/?gh_jid=1"},
		"talentbrew job page":       {raw: "https://jobs.intuit.com/job/san-diego/staff-software-engineer/27595/102521439872", known: true, ats: posting.TalentBrew, token: "jobs-intuit-com", host: "jobs.intuit.com"},
		"talentbrew trailing slash": {raw: "https://careers.unitedhealthgroup.com/job/minnetonka/ai-ml-engineer/34088/99654623024/", known: true, ats: posting.TalentBrew, token: "careers-unitedhealthgroup-com", host: "careers.unitedhealthgroup.com"},
		"jobvite":                   {raw: "https://jobs.jobvite.com/nutanix/jobs", known: true, ats: posting.Jobvite, token: "nutanix"},
		"jobvite job":               {raw: "https://jobs.jobvite.com/nutanix/job/o1234", known: true, ats: posting.Jobvite, token: "nutanix"},
		"jobvite careers prefix":    {raw: "https://jobs.jobvite.com/careers/nutanix/jobs", known: true, ats: posting.Jobvite, token: "nutanix"},
		"jobvite no board":          {raw: "https://jobs.jobvite.com/", known: true, err: "names no Jobvite board"},
		"jobvite bare careers":      {raw: "https://jobs.jobvite.com/careers", known: true, err: "names no Jobvite board"},
		"amazon":                    {raw: "https://www.amazon.jobs/en/search?base_query=ml+engineer", known: true, ats: posting.Amazon, token: "amazon", search: "ml engineer"},
		"amazon bare host":          {raw: "https://amazon.jobs/en/jobs/123456/role", known: true, ats: posting.Amazon, token: "amazon"},
		"google careers":            {raw: "https://www.google.com/about/careers/applications/jobs/results?q=distributed+systems", known: true, ats: posting.Google, token: "google", search: "distributed systems"},
		"google careers host":       {raw: "https://careers.google.com/jobs/results/?q=ml", known: true, ats: posting.Google, token: "google", search: "ml"},
		"google search not board":   {raw: "https://www.google.com/search?q=jobs"},
		"apple":                     {raw: "https://jobs.apple.com/en-us/search?search=kernel", known: true, ats: posting.Apple, token: "apple", search: "kernel"},
		"apple job detail":          {raw: "https://jobs.apple.com/en-us/details/200555/role", known: true, ats: posting.Apple, token: "apple"},
		"ibm":                       {raw: "https://careers.ibm.com/job/12345?q=ai", known: true, ats: posting.IBM, token: "ibm", search: "ai"},
		"meta":                      {raw: "https://www.metacareers.com/jobs?q=ml", known: true, ats: posting.Meta, token: "meta"},
		"meta bare":                 {raw: "https://metacareers.com/profile/job_details/12345/", known: true, ats: posting.Meta, token: "meta"},
		"atlassian":                 {raw: "https://www.atlassian.com/company/careers/all-jobs", known: true, ats: posting.Atlassian, token: "atlassian"},
		"atlassian careers":         {raw: "https://atlassian.com/careers", known: true, ats: posting.Atlassian, token: "atlassian"},
		"atlassian product page":    {raw: "https://www.atlassian.com/software/jira"},
		"deshaw":                    {raw: "https://www.deshaw.com/careers", known: true, ats: posting.DEShaw, token: "deshaw"},
		"deshaw non-careers":        {raw: "https://www.deshaw.com/who-we-are"},
		"himalayas jobs":            {raw: "https://himalayas.app/jobs/machine-learning?q=ml", known: true, ats: posting.Himalayas, token: "himalayas", search: "ml"},
		"himalayas company job":     {raw: "https://himalayas.app/companies/acme/jobs/ai-ml-engineer?utm_source=freehire.me", known: true, ats: posting.Himalayas, token: "himalayas"},
		"himalayas docs":            {raw: "https://himalayas.app/docs/remote-jobs-api", known: true, err: "names no Himalayas job page"},
		"remoteok":                  {raw: "https://remoteok.com/remote-dev-jobs", known: true, ats: posting.RemoteOK, token: "remoteok"},
		"remoteok www":              {raw: "https://www.remoteok.com/", known: true, ats: posting.RemoteOK, token: "remoteok"},
		"oracle vanity dell":        {raw: "https://enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX_1001/jobs?keyword=ml", known: true, ats: posting.OracleHCM, token: "dell/CX_1001", host: "enterpriseplatform.dell.com", search: "ml"},
		"oracle lookalike evil":     {raw: "https://jpmc.fa.oraclecloud.com.evil.test/hcmUI/CandidateExperience/en/sites/CX_1001/jobs"},
		"oracle lookalike fa":       {raw: "https://jpmc.fa.example.com/hcmUI/CandidateExperience/en/sites/CX_1001/jobs"},
		"oracle bad oraclecloud":    {raw: "https://evil.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX_1001/jobs"},
		"avature openroles":         {raw: "https://careers.twosigma.com/careers/OpenRoles", known: true, ats: posting.Avature, token: "careers-twosigma-com", host: "careers.twosigma.com", url: "https://careers.twosigma.com/careers/OpenRoles"},
		"avature host":              {raw: "https://bloomberg.avature.net/careers/SearchJobs?jobOffset=10", known: true, ats: posting.Avature, token: "bloomberg", host: "bloomberg.avature.net", url: "https://bloomberg.avature.net/careers/SearchJobs"},
		"avature www":               {raw: "https://www.avature.net/careers/SearchJobs"},
		"avature two labels":        {raw: "https://a.b.avature.net/careers/SearchJobs", known: true, err: "names no av board"},
		"eightfold subdomain":       {raw: "https://acme.eightfold.ai/careers?domain=acme.com&query=systems", known: true, ats: posting.Eightfold, token: "acme.com", host: "acme.eightfold.ai", search: "systems"},
		"eightfold no domain param": {raw: "https://acme.eightfold.ai/careers", known: true, ats: posting.Eightfold, token: "acme.eightfold.ai", host: "acme.eightfold.ai"},
		"eightfold custom host":     {raw: "https://careers.acme-sub.example/careers?domain=acme.com&q=ml", known: true, ats: posting.Eightfold, token: "acme.com", host: "careers.acme-sub.example", search: "ml"},
		"eightfold apply careers":   {raw: "https://apply.careers.microsoft.com/careers?domain=microsoft.com&query=rust", known: true, ats: posting.Eightfold, token: "microsoft.com", host: "apply.careers.microsoft.com", search: "rust"},
		"eightfold reserved www":    {raw: "https://www.eightfold.ai/careers?domain=eightfold.ai"},
		"eightfold plain careers":   {raw: "https://careers.other.example/careers"},
		"lever":                  {raw: "https://jobs.lever.co/acme/uuid", known: true, ats: posting.Lever, token: "acme"},
		"lever eu":               {raw: "https://jobs.eu.lever.co/acme", known: true, ats: posting.Lever, token: "acme", region: "eu"},
		"lever no board":         {raw: "https://jobs.lever.co", known: true, err: "names no Lever board"},
		"gem":                    {raw: "https://jobs.gem.com/acme/abc", known: true, ats: posting.Gem, token: "acme"},
		"gem no board":           {raw: "https://jobs.gem.com/", known: true, err: "names no Gem board"},
		"manatal":                {raw: "https://www.careers-page.com/performacentric/job/RY787VY6", known: true, ats: posting.Manatal, token: "performacentric"},
		"manatal bare":           {raw: "https://careers-page.com/performacentric", known: true, ats: posting.Manatal, token: "performacentric"},
		"manatal no board":       {raw: "https://www.careers-page.com/", known: true, err: "names no Manatal board"},
		"manatal api path":       {raw: "https://www.careers-page.com/api/v1.0/c/acme", known: true, err: "names no Manatal board"},
		"smartrecruiters":        {raw: "https://careers.smartrecruiters.com/Acme/1-x", known: true, ats: posting.SmartRecruiters, token: "Acme"},
		"smartrecruiters jobs":   {raw: "https://jobs.smartrecruiters.com/Acme", known: true, ats: posting.SmartRecruiters, token: "Acme"},
		"smartrecruiters app":    {raw: "https://jobs.smartrecruiters.com/oneclick-ui/company/Acme", known: true, err: "names no SmartRecruiters company"},
		"smartrecruiters ext":    {raw: "https://jobs.smartrecruiters.com/External-Referrals/x", known: true, err: "names no SmartRecruiters company"},
		"ashby":                  {raw: "https://jobs.ashbyhq.com/acme/uuid", known: true, ats: posting.Ashby, token: "acme"},
		"ashby space":            {raw: "https://jobs.ashbyhq.com/Hippocratic%20AI/uuid", known: true, ats: posting.Ashby, token: "hippocratic-ai", board: "Hippocratic AI"},
		"ashby dotted":           {raw: "https://jobs.ashbyhq.com/careers.azx.io/uuid", known: true, ats: posting.Ashby, token: "careers.azx.io"},
		"ashby refused name":     {raw: "https://jobs.ashbyhq.com/a%20%2Fb", known: true, ats: posting.Ashby, token: "a "},
		"ashby no board":         {raw: "https://jobs.ashbyhq.com/", known: true, err: "names no Ashby board"},
		"workable":               {raw: "https://apply.workable.com/acme/j/ABC123/", known: true, ats: posting.Workable, token: "acme"},
		"workable account page":  {raw: "https://apply.workable.com/acme/", known: true, ats: posting.Workable, token: "acme"},
		"workable shortlink":     {raw: "https://apply.workable.com/j/ABC123", known: true, err: "names no Workable account"},
		"workable no account":    {raw: "https://apply.workable.com/", known: true, err: "names no Workable account"},
		"rippling":               {raw: "https://ats.rippling.com/acme/jobs/uuid", known: true, ats: posting.Rippling, token: "acme"},
		"rippling locale":        {raw: "https://ats.rippling.com/en-GB/acme/jobs/uuid", known: true, ats: posting.Rippling, token: "acme"},
		"rippling bare job":      {raw: "https://ats.rippling.com/jobs/uuid", known: true, err: "names no Rippling board"},
		"rippling locale only":   {raw: "https://ats.rippling.com/en-GB", known: true, err: "names no Rippling board"},
		"tiktok job page":        {raw: "https://lifeattiktok.com/search/7700932418329725237", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok www job page":    {raw: "https://www.lifeattiktok.com/search/7700932418329725237?x=1", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok search page":     {raw: "https://lifeattiktok.com/search", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok blog":            {raw: "https://lifeattiktok.com/blog/x", known: true, err: "names no TikTok job page"},
		"tiktok root":            {raw: "https://lifeattiktok.com/", known: true, err: "names no TikTok job page"},
		"tiktok lookalike host":  {raw: "https://lifeattiktok.com.evil.test/search/1", known: false},
		"tiktok other subdomain": {raw: "https://api.lifeattiktok.com/search/1", known: false},
		"workday":                {raw: "https://r1rcm.wd1.myworkdayjobs.com/R1RCM/job/Remote-USA/x_R1", known: true, ats: posting.Workday, token: "r1rcm/R1RCM", host: "r1rcm.wd1.myworkdayjobs.com"},
		"workday locale":         {raw: "https://netflix.wd108.myworkdayjobs.com/en-US/Netflix/job/x", known: true, ats: posting.Workday, token: "netflix/Netflix", host: "netflix.wd108.myworkdayjobs.com"},
		"workday search":         {raw: "https://acme.wd5.myworkdayjobs.com/Careers?q=ml%20engineer", known: true, ats: posting.Workday, token: "acme/Careers", host: "acme.wd5.myworkdayjobs.com", search: "ml engineer"},
		"workday site is apply":  {raw: "https://ebay.wd5.myworkdayjobs.com/apply/job/San-Jose/x", known: true, ats: posting.Workday, token: "ebay/apply", host: "ebay.wd5.myworkdayjobs.com"},
		"workday no site":        {raw: "https://acme.wd5.myworkdayjobs.com/", known: true, err: "names no Workday site"},
		"workday only a locale":  {raw: "https://acme.wd5.myworkdayjobs.com/en-US", known: true, err: "names no Workday site"},
		"workday shared host":    {raw: "https://wd3.myworkdaysite.com/en-US/recruiting/acme/Careers/job/1", known: true, ats: posting.Workday, token: "acme/Careers", host: "wd3.myworkdaysite.com"},
		"workday shared, no tnt": {raw: "https://wd3.myworkdaysite.com/recruiting/acme", known: true, err: "names no Workday site"},
		"oracle":                 {raw: "https://eeho.fa.us2.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX_1/jobs?keyword=ml", known: true, ats: posting.OracleHCM, token: "eeho/CX_1", host: "eeho.fa.us2.oraclecloud.com", search: "ml"},
		"oracle other page":      {raw: "https://eeho.fa.us2.oraclecloud.com/other/path", known: true, err: "names no Oracle HCM site"},
		"recruitee":              {raw: "https://syrve.recruitee.com/o/backend-engineer", known: true, ats: posting.Recruitee, token: "syrve"},
		"pinpoint":               {raw: "https://workwithus.pinpointhq.com/postings/abc", known: true, ats: posting.Pinpoint, token: "workwithus"},
		"bamboohr":               {raw: "https://sortitt.bamboohr.com/careers/76", known: true, ats: posting.BambooHR, token: "sortitt"},
		"personio":               {raw: "https://deskbird.jobs.personio.com/job/2759612?language=en", known: true, ats: posting.Personio, token: "deskbird"},
		"breezy":                 {raw: "https://thirdchannel-inc.breezy.hr/p/e9d983bbc5b2-role", known: true, ats: posting.Breezy, token: "thirdchannel-inc"},
		"teamtailor":             {raw: "https://polestar.teamtailor.com/jobs/8690571-role", known: true, ats: posting.Teamtailor, token: "polestar"},
		"hirehive":               {raw: "https://amcsgroup.hirehive.com/enterprise-account-executive-remote-us-zo9SLD", known: true, ats: posting.HireHive, token: "amcsgroup"},
		"hibob":                  {raw: "https://corlytics.careers.hibob.com/jobs/d1c264ea-1ab6-4ff8-be27-227fa82f179a", known: true, ats: posting.HiBob, token: "corlytics"},
		"breezy www":             {raw: "https://www.breezy.hr/"},
		"teamtailor app":         {raw: "https://app.teamtailor.com/"},
		"hirehive www":           {raw: "https://www.hirehive.com/"},
		"hibob www":              {raw: "https://www.careers.hibob.com/jobs"},
		"hibob api":              {raw: "https://api.careers.hibob.com/api/job-ad"},
		"breezy two labels":      {raw: "https://a.b.breezy.hr/p/x", known: true, err: "names no bz board"},
		"hirehive two labels":    {raw: "https://a.b.hirehive.com/x", known: true, err: "names no hv board"},
		"hibob two labels":       {raw: "https://a.b.careers.hibob.com/jobs/1", known: true, err: "names no hb board"},
		"teamtailor lookalike":   {raw: "https://acme.teamtailor.com.evil.test/jobs/1"},
		"hirehive lookalike":     {raw: "https://acme.hirehive.com.evil.test/1"},
		"hibob lookalike":        {raw: "https://acme.careers.hibob.com.evil.test/jobs/1"},
		"breezy suffix only":     {raw: "https://notbreezy.hr/p/x"},
		"hirehive suffix only":   {raw: "https://nothirehive.com/1"},
		"hibob suffix only":      {raw: "https://careers.hibob.com/jobs"},
		"tenant mixed case":      {raw: "https://Syrve.Recruitee.com/o/x", known: true, ats: posting.Recruitee, token: "syrve"},
		"tenant two labels":      {raw: "https://a.b.recruitee.com/o/x", known: true, err: "names no rc board"},
		"recruitee api host":     {raw: "https://api.recruitee.com/c/1/offers"},
		"bamboohr www":           {raw: "https://www.bamboohr.com/careers"},
		"pinpoint app":           {raw: "https://app.pinpointhq.com/"},
		"personio bare jobs":     {raw: "https://jobs.personio.com/"},
		"personio de not read":   {raw: "https://deskbird.jobs.personio.de/job/1"},
		"tenant lookalike":       {raw: "https://acme.recruitee.com.evil.test/o/x"},
		"tenant suffix only":     {raw: "https://evilrecruitee.com/o/x"},
		"not an ATS host":        {raw: "https://www.example.com/careers"},
		"lookalike host":         {raw: "https://jobs.lever.co.evil.test/acme"},
		"suffix lookalike":       {raw: "https://notjobs.lever.co/acme"},
		"workday lookalike":      {raw: "https://acme.wd5.myworkdayjobs.com.evil.test/Careers"},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			b, known, err := BoardFromURL(u)
			if known != tc.known {
				t.Fatalf("known = %v, want %v (board %+v, err %v)", known, tc.known, b, err)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one holding %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tc.known {
				if b.ATS != "" || b.Token != "" {
					t.Errorf("a page that is no ATS's gave %+v", b)
				}
				return
			}
			if b.ATS != tc.ats || b.Token != tc.token || b.Host != tc.host || b.Region != tc.region || b.Search != tc.search || b.BoardName != tc.board || b.URL != tc.url || b.Company != "" {
				t.Errorf("board %+v, want %s/%s host %q region %q search %q board name %q url %q", b, tc.ats, tc.token, tc.host, tc.region, tc.search, tc.board, tc.url)
			}
		})
	}
}

func TestBoardFromURLAdversarial(t *testing.T) {
	if b, known, err := BoardFromURL(nil); known || err != nil || b.ATS != "" {
		t.Fatalf("nil URL = (%+v, %v, %v), want zero", b, known, err)
	}
	// Inputs that must never be recognized as a valid board (either known=false or err!=nil).
	for name, raw := range map[string]string{
		"empty":                      "",
		"http greenhouse":            "http://job-boards.eu.greenhouse.io/acme/jobs/1",
		"http amazon":                "http://www.amazon.jobs/en/search?base_query=ml",
		"javascript scheme":          "javascript:alert(1)",
		"userinfo greenhouse":        "https://user:pass@job-boards.eu.greenhouse.io/acme/jobs/1",
		"userinfo oracle vanity":     "https://user@enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX_1/jobs",
		"port greenhouse":            "https://boards.greenhouse.io:8443/acme/jobs/1",
		"port oracle vanity":         "https://enterpriseplatform.dell.com:443/hcmUI/CandidateExperience/en/sites/CX_1/jobs",
		"port talentbrew":            "https://jobs.intuit.com:443/job/san-diego/eng/27595/102521439872",
		"oversized path":             "https://job-boards.eu.greenhouse.io/" + strings.Repeat("a", 2100),
		"oversized query":            "https://boards.greenhouse.io/embed/job_board?for=acme&x=" + strings.Repeat("a", 4200),
		"embed control char":         "https://boards.greenhouse.io/embed/job_board?for=acme%0aevil",
		"embed path traversal":       "https://boards.greenhouse.io/embed/job_board?for=..%2Fetc",
		"embed colon":                "https://boards.greenhouse.io/embed/job_board?for=a:b",
		"embed oversized token":      "https://boards.greenhouse.io/embed/job_board?for=" + strings.Repeat("a", 101),
		"greenhouse EU spoofed":      "https://job-boards.eu.greenhouse.io.evil.test/acme/jobs/1",
		"jobvite spoofed":            "https://jobs.jobvite.com.evil.test/acme/jobs",
		"amazon spoofed":             "https://www.amazon.jobs.evil.test/en/search",
		"google spoofed":             "https://www.google.com.evil.test/about/careers/applications/jobs/results",
		"apple spoofed":              "https://jobs.apple.com.evil.test/en-us/search",
		"ibm spoofed":                "https://careers.ibm.com.evil.test/job/1",
		"meta spoofed":               "https://www.metacareers.com.evil.test/jobs",
		"atlassian spoofed":          "https://www.atlassian.com.evil.test/company/careers",
		"deshaw spoofed":             "https://www.deshaw.com.evil.test/careers",
		"himalayas spoofed":          "https://himalayas.app.evil.test/jobs/ml",
		"remoteok spoofed":           "https://remoteok.com.evil.test/remote-dev-jobs",
		"eightfold spoofed":          "https://acme.eightfold.ai.evil.test/careers?domain=acme.com",
		"eightfold multi-label":      "https://a.b.eightfold.ai/careers?domain=acme.com",
		"eightfold bad domain param": "https://careers.acme.example/careers?domain=evil:8080",
		"oracle ip literal":          "https://127.0.0.1/hcmUI/CandidateExperience/en/sites/CX_1/jobs",
		"oracle bad site traversal":  "https://enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/..%2Fetc/jobs",
		"talentbrew dot city":        "https://jobs.intuit.com/job/.../eng/27595/102521439872",
		"talentbrew ip literal":      "https://127.0.0.1/job/san-diego/eng/27595/102521439872",
		"avature ip literal":         "https://127.0.0.1/careers/OpenRoles",
		"avature spoofed suffix":     "https://acme.avature.net.evil.test/careers/other",
	} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(raw)
			if err != nil {
				return
			}
			b, known, berr := BoardFromURL(u)
			if known && berr == nil {
				t.Errorf("BoardFromURL(%q) accepted adversarial URL as %+v", raw, b)
			}
		})
	}

	// Control characters and oversized search params are stripped, never kept.
	for name, raw := range map[string]string{
		"amazon control search":   "https://www.amazon.jobs/en/search?base_query=ml%0aengineer",
		"amazon oversized search": "https://www.amazon.jobs/en/search?base_query=" + strings.Repeat("a", MaxSearchLen+1),
		"oracle control keyword":  "https://enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX_1/jobs?keyword=ml%00x",
		"eightfold control query": "https://acme.eightfold.ai/careers?domain=acme.com&query=ml%1b%5b2J",
	} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			b, known, berr := BoardFromURL(u)
			if !known || berr != nil {
				t.Fatalf("BoardFromURL(%q) = (%+v, %v, %v), want known board with empty search", raw, b, known, berr)
			}
			if b.Search != "" {
				t.Errorf("BoardFromURL(%q) kept unsafe search %q", raw, b.Search)
			}
		})
	}
}
