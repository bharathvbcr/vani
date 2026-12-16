package sources

import (
	"errors"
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
	}{
		"greenhouse posting":     {raw: "https://boards.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse new host":    {raw: "https://job-boards.greenhouse.io/acme/jobs/1?utm_source=x", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse no board":    {raw: "https://boards.greenhouse.io/", known: true, err: "names no Greenhouse board"},
		"greenhouse mixed case":  {raw: "https://Boards.Greenhouse.io/Acme/jobs/1", known: true, ats: posting.Greenhouse, token: "Acme"},
		"greenhouse EU host":     {raw: "https://job-boards.eu.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse EU boards":   {raw: "https://boards.eu.greenhouse.io/acme/jobs/1", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse embed board": {raw: "https://boards.greenhouse.io/embed/job_board?for=acme", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse embed app":   {raw: "https://job-boards.eu.greenhouse.io/embed/job_app?for=acme&token=123", known: true, ats: posting.Greenhouse, token: "acme"},
		"greenhouse embed nofor": {raw: "https://boards.greenhouse.io/embed/job_board", known: true, err: "names no Greenhouse board"},
		"greenhouse custom page": {raw: "https://careers.acme.com/?gh_jid=1"},
		// Fixed-host adapters
		"amazon":                        {raw: "https://www.amazon.jobs/en/jobs/123456/ml-engineer?base_query=ml", known: true, ats: posting.Amazon, token: "amazon", search: "ml"},
		"google about careers":          {raw: "https://www.google.com/about/careers/applications/jobs/results?q=ml", known: true, ats: posting.Google, token: "google", search: "ml"},
		"google careers host":           {raw: "https://careers.google.com/jobs/results/?q=systems", known: true, ats: posting.Google, token: "google", search: "systems"},
		"google non careers":            {raw: "https://www.google.com/search?q=ml"},
		"apple":                         {raw: "https://jobs.apple.com/en-us/search?search=gpu", known: true, ats: posting.Apple, token: "apple", search: "gpu"},
		"ibm":                           {raw: "https://careers.ibm.com/job/123456/engineer", known: true, ats: posting.IBM, token: "ibm"},
		"deshaw":                        {raw: "https://www.deshaw.com/careers/software-developer", known: true, ats: posting.DEShaw, token: "deshaw"},
		"deshaw non careers":            {raw: "https://www.deshaw.com/who-we-are"},
		"atlassian":                     {raw: "https://www.atlassian.com/company/careers/details/123", known: true, ats: posting.Atlassian, token: "atlassian"},
		"atlassian non careers":         {raw: "https://www.atlassian.com/software/jira"},
		"meta":                          {raw: "https://www.metacareers.com/profile/job_details/12345/", known: true, ats: posting.Meta, token: "meta"},
		"jobvite":                       {raw: "https://jobs.jobvite.com/nutanix/job/ohorAfwq", known: true, ats: posting.Jobvite, token: "nutanix"},
		"jobvite careers prefix":        {raw: "https://jobs.jobvite.com/careers/nutanix/jobs", known: true, ats: posting.Jobvite, token: "nutanix"},
		"jobvite no company":            {raw: "https://jobs.jobvite.com/", known: true, err: "names no Jobvite company"},
		"himalayas":                     {raw: "https://himalayas.app/companies/ravenpack/jobs/ml-engineer", known: true, ats: posting.Himalayas, token: "himalayas"},
		"remoteok":                      {raw: "https://remoteok.com/remote-jobs/12345", known: true, ats: posting.RemoteOK, token: "remoteok"},
		"ziprecruiter":                  {raw: "https://www.ziprecruiter.com/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter bare":             {raw: "https://ziprecruiter.com/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter uk":               {raw: "https://www.ziprecruiter.co.uk/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter uk bare":          {raw: "https://ziprecruiter.co.uk/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter ca":               {raw: "https://www.ziprecruiter.ca/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter ca bare":          {raw: "https://ziprecruiter.ca/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter au":               {raw: "https://www.ziprecruiter.com.au/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter au bare":          {raw: "https://ziprecruiter.com.au/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter nz":               {raw: "https://www.ziprecruiter.co.nz/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter nz bare":          {raw: "https://ziprecruiter.co.nz/jobs/acme", known: true, ats: posting.ZipRecruiter, token: "ziprecruiter"},
		"ziprecruiter subdomain":        {raw: "https://blog.ziprecruiter.com/jobs/acme", known: false},
		"ziprecruiter double www":       {raw: "https://www.www.ziprecruiter.com/jobs/acme", known: false},
		"ziprecruiter lookalike":        {raw: "https://ziprecruiter.co.uk.evil.test/jobs/acme", known: false},
		"ziprecruiter suffix lookalike": {raw: "https://notziprecruiter.com/jobs/acme", known: false},
		"dice":                          {raw: "https://www.dice.com/job-detail/abc", known: true, ats: posting.Dice, token: "dice"},
		"dice bare":                     {raw: "https://dice.com/job-detail/abc", known: true, ats: posting.Dice, token: "dice"},
		"dice uk":                       {raw: "https://www.dice.co.uk/job-detail/abc", known: true, ats: posting.Dice, token: "dice"},
		"dice uk bare":                  {raw: "https://dice.co.uk/job-detail/abc", known: true, ats: posting.Dice, token: "dice"},
		"dice subdomain":                {raw: "https://api.dice.com/job-detail/abc", known: false},
		"dice uk subdomain":             {raw: "https://api.dice.co.uk/job-detail/abc", known: false},
		"dice double www":               {raw: "https://www.www.dice.com/job-detail/abc", known: false},
		"dice lookalike":                {raw: "https://dice.co.uk.evil.test/job-detail/abc", known: false},
		"dice suffix lookalike":         {raw: "https://notdice.com/job-detail/abc", known: false},
		"adzuna us":                     {raw: "https://www.adzuna.com/details/123", known: true, ats: posting.Adzuna, token: "us"},
		"adzuna gb":                     {raw: "https://www.adzuna.co.uk/details/123", known: true, ats: posting.Adzuna, token: "gb"},
		"adzuna mx":                     {raw: "https://www.adzuna.com.mx/details/123", known: true, ats: posting.Adzuna, token: "mx"},
		"adzuna invalid mx host":        {raw: "https://www.adzuna.mx/details/123", known: false},
		// Oracle HCM vanity hosts
		"oracle vanity host":           {raw: "https://enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX/jobs?keyword=ml", known: true, ats: posting.OracleHCM, token: "dell/CX", host: "enterpriseplatform.dell.com", search: "ml"},
		"oracle vanity co.uk":          {raw: "https://enterpriseplatform.dell.co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs?keyword=ml", known: true, ats: posting.OracleHCM, token: "dell/CX", host: "enterpriseplatform.dell.co.uk", search: "ml"},
		"oracle vanity bare co.uk":     {raw: "https://dell.co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs", known: true, ats: posting.OracleHCM, token: "dell/CX", host: "dell.co.uk"},
		"oracle vanity com.au":         {raw: "https://careers.acme.com.au/hcmUI/CandidateExperience/en/sites/CX_1/jobs", known: true, ats: posting.OracleHCM, token: "acme/CX_1", host: "careers.acme.com.au"},
		"oracle vanity bare suffix uk": {raw: "https://co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs", known: false},
		"oracle vanity bare suffix au": {raw: "https://com.au/hcmUI/CandidateExperience/en/sites/CX/jobs", known: false},
		"oracle vanity fa label":       {raw: "https://jpmc.fa.example.co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs", known: false},
		"oracle vanity oraclecloud":    {raw: "https://jpmc.fa.oraclecloud.com.evil.test/hcmUI/CandidateExperience/en/sites/CX/jobs", known: false},
		"oracle vanity ip literal":     {raw: "https://10.0.0.1/hcmUI/CandidateExperience/en/sites/CX/jobs", known: false},
		// JazzHR and classic iCIMS
		"jazzhr":      {raw: "https://brightvisiontechnologies.applytojob.com/apply/aGh6pP1Lol/ML-Systems-Engineer", known: true, ats: posting.JazzHR, token: "brightvisiontechnologies"},
		"jazzhr www":  {raw: "https://www.applytojob.com/"},
		"icims":       {raw: "https://careers-simventions.icims.com/jobs/1650/ai-ml-engineer/job", known: true, ats: posting.ICIMS, token: "careers-simventions"},
		"icims www":   {raw: "https://www.icims.com/"},
		"icims login": {raw: "https://login.icims.com/"},
		// A TalentBrew site is on the customer's own host and its token is the
		// owner's choice, so, like custom-domain Eightfold/Jibe/Avature sites,
		// its job page names no board via BoardFromURL.
		"talentbrew job page": {raw: "https://jobs.intuit.com/job/san-diego/staff-software-engineer/27595/102521439872"},
		// Eightfold vendor-hosted (*.eightfold.ai) vs custom vanity domain
		"eightfold vendor with domain":      {raw: "https://nvidia.eightfold.ai/careers?domain=nvidia.com&query=ml%20engineer", known: true, ats: posting.Eightfold, token: "nvidia.com", host: "nvidia.eightfold.ai", search: "ml engineer"},
		"eightfold vendor microsite":        {raw: "https://netflix.eightfold.ai/careers?microsite=netflix.com&q=systems", known: true, ats: posting.Eightfold, token: "netflix.com", host: "netflix.eightfold.ai", search: "systems"},
		"eightfold vendor no domain":        {raw: "https://nvidia.eightfold.ai/careers", known: true, err: "names no Eightfold domain"},
		"eightfold vendor www":              {raw: "https://www.eightfold.ai/careers?domain=eightfold.ai"},
		"eightfold vendor api":              {raw: "https://api.eightfold.ai/careers?domain=acme.com"},
		"eightfold vendor two labels":       {raw: "https://a.b.eightfold.ai/careers?domain=acme.com", known: true, err: "names no Eightfold board"},
		"eightfold vendor lookalike":        {raw: "https://nvidia.eightfold.ai.evil.test/careers?domain=nvidia.com"},
		"eightfold custom vanity unmatched": {raw: "https://apply.careers.microsoft.com/careers?domain=microsoft.com&query=ml"},
		// Jibe vendor-hosted (*.jibeapply.com) vs custom vanity domain
		"jibe vendor job":              {raw: "https://amd.jibeapply.com/jobs/12345?keywords=gpu", known: true, ats: posting.Jibe, token: "amd", host: "amd.jibeapply.com", search: "gpu"},
		"jibe vendor root":             {raw: "https://githubinc.jibeapply.com/jobs", known: true, ats: posting.Jibe, token: "githubinc", host: "githubinc.jibeapply.com"},
		"jibe vendor www":              {raw: "https://www.jibeapply.com/jobs"},
		"jibe vendor two labels":       {raw: "https://a.b.jibeapply.com/jobs", known: true, err: "names no Jibe board"},
		"jibe vendor lookalike":        {raw: "https://amd.jibeapply.com.evil.test/jobs/1"},
		"jibe custom vanity unmatched": {raw: "https://careers.amd.com/jobs/12345"},
		// Avature vendor-hosted (*.avature.net/{portal}/(SearchJobs|OpenRoles)) vs custom vanity domain
		"avature vendor searchjobs":       {raw: "https://bloomberg.avature.net/careers/SearchJobs?jobOffset=10", known: true, ats: posting.Avature, token: "bloomberg", host: "bloomberg.avature.net"},
		"avature vendor openroles":        {raw: "https://acme.avature.net/global/OpenRoles/", known: true, ats: posting.Avature, token: "acme", host: "acme.avature.net"},
		"avature vendor detail page":      {raw: "https://bloomberg.avature.net/careers/JobDetail/Software-Engineer/123", known: true, err: "names no Avature listing page"},
		"avature vendor root":             {raw: "https://bloomberg.avature.net/", known: true, err: "names no Avature listing page"},
		"avature vendor www":              {raw: "https://www.avature.net/careers/SearchJobs"},
		"avature vendor two labels":       {raw: "https://a.b.avature.net/careers/SearchJobs", known: true, err: "names no Avature board"},
		"avature vendor lookalike":        {raw: "https://bloomberg.avature.net.evil.test/careers/SearchJobs"},
		"avature custom vanity unmatched": {raw: "https://careers.twosigma.com/careers/OpenRoles"},
		"lever":                           {raw: "https://jobs.lever.co/acme/uuid", known: true, ats: posting.Lever, token: "acme"},
		"lever eu":                        {raw: "https://jobs.eu.lever.co/acme", known: true, ats: posting.Lever, token: "acme", region: "eu"},
		"lever no board":                  {raw: "https://jobs.lever.co", known: true, err: "names no Lever board"},
		"gem":                             {raw: "https://jobs.gem.com/acme/abc", known: true, ats: posting.Gem, token: "acme"},
		"gem no board":                    {raw: "https://jobs.gem.com/", known: true, err: "names no Gem board"},
		"manatal":                         {raw: "https://www.careers-page.com/performacentric/job/RY787VY6", known: true, ats: posting.Manatal, token: "performacentric"},
		"manatal bare":                    {raw: "https://careers-page.com/performacentric", known: true, ats: posting.Manatal, token: "performacentric"},
		"manatal no board":                {raw: "https://www.careers-page.com/", known: true, err: "names no Manatal board"},
		"manatal api path":                {raw: "https://www.careers-page.com/api/v1.0/c/acme", known: true, err: "names no Manatal board"},
		"smartrecruiters":                 {raw: "https://careers.smartrecruiters.com/Acme/1-x", known: true, ats: posting.SmartRecruiters, token: "Acme"},
		"smartrecruiters jobs":            {raw: "https://jobs.smartrecruiters.com/Acme", known: true, ats: posting.SmartRecruiters, token: "Acme"},
		"smartrecruiters app":             {raw: "https://jobs.smartrecruiters.com/oneclick-ui/company/Acme", known: true, err: "names no SmartRecruiters company"},
		"smartrecruiters ext":             {raw: "https://jobs.smartrecruiters.com/External-Referrals/x", known: true, err: "names no SmartRecruiters company"},
		"ashby":                           {raw: "https://jobs.ashbyhq.com/acme/uuid", known: true, ats: posting.Ashby, token: "acme"},
		"ashby space":                     {raw: "https://jobs.ashbyhq.com/Hippocratic%20AI/uuid", known: true, ats: posting.Ashby, token: "hippocratic-ai", board: "Hippocratic AI"},
		"ashby dotted":                    {raw: "https://jobs.ashbyhq.com/careers.azx.io/uuid", known: true, ats: posting.Ashby, token: "careers.azx.io"},
		"ashby refused name":              {raw: "https://jobs.ashbyhq.com/a%20%2Fb", known: true, ats: posting.Ashby, token: "a "},
		"ashby no board":                  {raw: "https://jobs.ashbyhq.com/", known: true, err: "names no Ashby board"},
		"workable":                        {raw: "https://apply.workable.com/acme/j/ABC123/", known: true, ats: posting.Workable, token: "acme"},
		"workable account page":           {raw: "https://apply.workable.com/acme/", known: true, ats: posting.Workable, token: "acme"},
		"workable shortlink":              {raw: "https://apply.workable.com/j/ABC123", known: true, err: "names no Workable account"},
		"workable no account":             {raw: "https://apply.workable.com/", known: true, err: "names no Workable account"},
		"rippling":                        {raw: "https://ats.rippling.com/acme/jobs/uuid", known: true, ats: posting.Rippling, token: "acme"},
		"rippling locale":                 {raw: "https://ats.rippling.com/en-GB/acme/jobs/uuid", known: true, ats: posting.Rippling, token: "acme"},
		"rippling bare job":               {raw: "https://ats.rippling.com/jobs/uuid", known: true, err: "names no Rippling board"},
		"rippling locale only":            {raw: "https://ats.rippling.com/en-GB", known: true, err: "names no Rippling board"},
		"tiktok job page":                 {raw: "https://lifeattiktok.com/search/7700932418329725237", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok www job page":             {raw: "https://www.lifeattiktok.com/search/7700932418329725237?x=1", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok search page":              {raw: "https://lifeattiktok.com/search", known: true, ats: posting.TikTok, token: "tiktok"},
		"tiktok blog":                     {raw: "https://lifeattiktok.com/blog/x", known: true, err: "names no TikTok job page"},
		"tiktok root":                     {raw: "https://lifeattiktok.com/", known: true, err: "names no TikTok job page"},
		"tiktok lookalike host":           {raw: "https://lifeattiktok.com.evil.test/search/1", known: false},
		"tiktok other subdomain":          {raw: "https://api.lifeattiktok.com/search/1", known: false},
		"workday":                         {raw: "https://r1rcm.wd1.myworkdayjobs.com/R1RCM/job/Remote-USA/x_R1", known: true, ats: posting.Workday, token: "r1rcm/R1RCM", host: "r1rcm.wd1.myworkdayjobs.com"},
		"workday locale":                  {raw: "https://netflix.wd108.myworkdayjobs.com/en-US/Netflix/job/x", known: true, ats: posting.Workday, token: "netflix/Netflix", host: "netflix.wd108.myworkdayjobs.com"},
		"workday search":                  {raw: "https://acme.wd5.myworkdayjobs.com/Careers?q=ml%20engineer", known: true, ats: posting.Workday, token: "acme/Careers", host: "acme.wd5.myworkdayjobs.com", search: "ml engineer"},
		"workday site is apply":           {raw: "https://ebay.wd5.myworkdayjobs.com/apply/job/San-Jose/x", known: true, ats: posting.Workday, token: "ebay/apply", host: "ebay.wd5.myworkdayjobs.com"},
		"workday no site":                 {raw: "https://acme.wd5.myworkdayjobs.com/", known: true, err: "names no Workday site"},
		"workday only a locale":           {raw: "https://acme.wd5.myworkdayjobs.com/en-US", known: true, err: "names no Workday site"},
		"workday shared host":             {raw: "https://wd3.myworkdaysite.com/en-US/recruiting/acme/Careers/job/1", known: true, ats: posting.Workday, token: "acme/Careers", host: "wd3.myworkdaysite.com"},
		"workday shared, no tnt":          {raw: "https://wd3.myworkdaysite.com/recruiting/acme", known: true, err: "names no Workday site"},
		"oracle":                          {raw: "https://eeho.fa.us2.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX_1/jobs?keyword=ml", known: true, ats: posting.OracleHCM, token: "eeho/CX_1", host: "eeho.fa.us2.oraclecloud.com", search: "ml"},
		"oracle other page":               {raw: "https://eeho.fa.us2.oraclecloud.com/other/path", known: true, err: "names no Oracle HCM site"},
		"recruitee":                       {raw: "https://syrve.recruitee.com/o/backend-engineer", known: true, ats: posting.Recruitee, token: "syrve"},
		"pinpoint":                        {raw: "https://workwithus.pinpointhq.com/postings/abc", known: true, ats: posting.Pinpoint, token: "workwithus"},
		"bamboohr":                        {raw: "https://sortitt.bamboohr.com/careers/76", known: true, ats: posting.BambooHR, token: "sortitt"},
		"personio":                        {raw: "https://deskbird.jobs.personio.com/job/2759612?language=en", known: true, ats: posting.Personio, token: "deskbird"},
		"breezy":                          {raw: "https://thirdchannel-inc.breezy.hr/p/e9d983bbc5b2-role", known: true, ats: posting.Breezy, token: "thirdchannel-inc"},
		"teamtailor":                      {raw: "https://polestar.teamtailor.com/jobs/8690571-role", known: true, ats: posting.Teamtailor, token: "polestar"},
		"hirehive":                        {raw: "https://amcsgroup.hirehive.com/enterprise-account-executive-remote-us-zo9SLD", known: true, ats: posting.HireHive, token: "amcsgroup"},
		"hibob":                           {raw: "https://corlytics.careers.hibob.com/jobs/d1c264ea-1ab6-4ff8-be27-227fa82f179a", known: true, ats: posting.HiBob, token: "corlytics"},
		"breezy www":                      {raw: "https://www.breezy.hr/"},
		"teamtailor app":                  {raw: "https://app.teamtailor.com/"},
		"hirehive www":                    {raw: "https://www.hirehive.com/"},
		"hibob www":                       {raw: "https://www.careers.hibob.com/jobs"},
		"hibob api":                       {raw: "https://api.careers.hibob.com/api/job-ad"},
		"breezy two labels":               {raw: "https://a.b.breezy.hr/p/x", known: true, err: "names no bz board"},
		"hirehive two labels":             {raw: "https://a.b.hirehive.com/x", known: true, err: "names no hv board"},
		"hibob two labels":                {raw: "https://a.b.careers.hibob.com/jobs/1", known: true, err: "names no hb board"},
		"teamtailor lookalike":            {raw: "https://acme.teamtailor.com.evil.test/jobs/1"},
		"hirehive lookalike":              {raw: "https://acme.hirehive.com.evil.test/1"},
		"hibob lookalike":                 {raw: "https://acme.careers.hibob.com.evil.test/jobs/1"},
		"breezy suffix only":              {raw: "https://notbreezy.hr/p/x"},
		"hirehive suffix only":            {raw: "https://nothirehive.com/1"},
		"hibob suffix only":               {raw: "https://careers.hibob.com/jobs"},
		"tenant mixed case":               {raw: "https://Syrve.Recruitee.com/o/x", known: true, ats: posting.Recruitee, token: "syrve"},
		"tenant two labels":               {raw: "https://a.b.recruitee.com/o/x", known: true, err: "names no rc board"},
		"recruitee api host":              {raw: "https://api.recruitee.com/c/1/offers"},
		"bamboohr www":                    {raw: "https://www.bamboohr.com/careers"},
		"pinpoint app":                    {raw: "https://app.pinpointhq.com/"},
		"personio bare jobs":              {raw: "https://jobs.personio.com/"},
		"personio de":                     {raw: "https://deskbird.jobs.personio.de/job/1", known: true, ats: posting.Personio, token: "deskbird", region: "de"},
		"personio de bare":                {raw: "https://jobs.personio.de/"},
		"personio de www":                 {raw: "https://www.jobs.personio.de/"},
		"personio de two labels":          {raw: "https://a.b.jobs.personio.de/job/1", known: true, err: "names no ps board"},
		"tenant lookalike":                {raw: "https://acme.recruitee.com.evil.test/o/x"},
		"tenant suffix only":              {raw: "https://evilrecruitee.com/o/x"},
		"not an ATS host":                 {raw: "https://www.example.com/careers"},
		"lookalike host":                  {raw: "https://jobs.lever.co.evil.test/acme"},
		"suffix lookalike":                {raw: "https://notjobs.lever.co/acme"},
		"workday lookalike":               {raw: "https://acme.wd5.myworkdayjobs.com.evil.test/Careers"},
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
			if b.ATS != tc.ats || b.Token != tc.token || b.Host != tc.host || b.Region != tc.region || b.Search != tc.search || b.BoardName != tc.board || b.Company != "" {
				t.Errorf("board %+v, want %s/%s host %q region %q search %q board name %q", b, tc.ats, tc.token, tc.host, tc.region, tc.search, tc.board)
			}
			if tc.ats == posting.Avature && !strings.HasPrefix(b.URL, "https://"+tc.host+"/") {
				t.Errorf("avature board URL = %q, want https://%s/...", b.URL, tc.host)
			}
		})
	}
}

func TestBoardFromURLRejectsMalformedInputs(t *testing.T) {
	longPath := "/" + strings.Repeat("a", MaxBoardPathLen)
	longURL := "https://boards.greenhouse.io/acme/jobs/1?pad=" + strings.Repeat("x", MaxBoardURLLen)
	longSearch := strings.Repeat("s", MaxSearchLen+1)

	for name, tc := range map[string]struct {
		raw   string
		known bool
	}{
		"http scheme":               {raw: "http://boards.greenhouse.io/acme/jobs/1"},
		"ftp scheme":                {raw: "ftp://boards.greenhouse.io/acme/jobs/1"},
		"missing host":              {raw: "https:///acme/jobs/1"},
		"userinfo":                  {raw: "https://user:pass@boards.greenhouse.io/acme/jobs/1"},
		"explicit port 443":         {raw: "https://boards.greenhouse.io:443/acme/jobs/1"},
		"explicit port 8443":        {raw: "https://boards.greenhouse.io:8443/acme/jobs/1"},
		"oversized path":            {raw: "https://boards.greenhouse.io" + longPath},
		"oversized url":             {raw: longURL},
		"workday control in search": {raw: "https://acme.wd5.myworkdayjobs.com/Careers?q=ml%00eng", known: true},
		"workday newline in search": {raw: "https://acme.wd5.myworkdayjobs.com/Careers?q=ml%0aeng", known: true},
		"workday oversized search":  {raw: "https://acme.wd5.myworkdayjobs.com/Careers?q=" + longSearch, known: true},
		"oracle control in keyword": {raw: "https://eeho.fa.us2.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX_1/jobs?keyword=ml%1b", known: true},
		"amazon control in query":   {raw: "https://www.amazon.jobs/en/jobs/1?base_query=ml%00", known: true},
		"google oversized q":        {raw: "https://careers.google.com/jobs/results/?q=" + longSearch, known: true},
		"apple control in search":   {raw: "https://jobs.apple.com/en-us/search?search=gpu%7f", known: true},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", tc.raw, err)
			}
			b, known, err := BoardFromURL(u)
			if !errors.Is(err, ErrInvalidBoardURL) {
				t.Fatalf("BoardFromURL(%q) = (%+v, %v, %v), want ErrInvalidBoardURL", tc.raw, b, known, err)
			}
			if known != tc.known {
				t.Errorf("known = %v, want %v", known, tc.known)
			}
			if b.ATS != "" || b.Token != "" {
				t.Errorf("expected empty board on error, got %+v", b)
			}
		})
	}
}

func TestBoardFromURLOracleHCMAllTwoPartPublicSuffixes(t *testing.T) {
	if len(twoPartPublicSuffixes) != 36 {
		t.Fatalf("twoPartPublicSuffixes has %d entries, want 36", len(twoPartPublicSuffixes))
	}
	for suffix := range twoPartPublicSuffixes {
		t.Run(suffix, func(t *testing.T) {
			validURL, err := url.Parse("https://careers.acme." + suffix + "/hcmUI/CandidateExperience/en/sites/CX/jobs?keyword=go")
			if err != nil {
				t.Fatal(err)
			}
			b, known, err := BoardFromURL(validURL)
			if err != nil || !known {
				t.Fatalf("BoardFromURL(%q) = (%+v, %v, %v), want known OracleHCM board", validURL, b, known, err)
			}
			wantHost := "careers.acme." + suffix
			if b.ATS != posting.OracleHCM || b.Token != "acme/CX" || b.Host != wantHost || b.Search != "go" {
				t.Errorf("board = %+v, want oc acme/CX host %q search %q", b, wantHost, "go")
			}

			bareURL, err := url.Parse("https://" + suffix + "/hcmUI/CandidateExperience/en/sites/CX/jobs")
			if err != nil {
				t.Fatal(err)
			}
			b, known, err = BoardFromURL(bareURL)
			if known || err != nil || b.ATS != "" {
				t.Errorf("bare suffix %q: BoardFromURL = (%+v, %v, %v), want (empty, false, nil)", suffix, b, known, err)
			}
		})
	}
}
