package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// Every company, person, link and number here is invented. Links are under
// example.com, which no one can register, and phone numbers are from the
// 555-01xx block kept for fiction.

type company struct {
	Name, Token, Blurb string
	ATS                posting.ATS
	Preferred          bool // carries an employer badge and the rank that goes with it
	LCA                string
}

var companies = []company{
	{"Zephyrine Robotics", "demo-zephyrine", "builds picking arms for small warehouses", posting.Greenhouse, true, "sponsored 41 roles, FY2024 to FY2026"},
	{"Quillfin", "demo-quillfin", "runs payments for independent publishers", posting.Greenhouse, false, "sponsored 12 roles, FY2025 to FY2026"},
	{"Tidewatt", "demo-tidewatt", "balances power for harbour towns", posting.Ashby, true, "sponsored 27 roles, FY2024 to FY2026"},
	{"Bramblecote Health", "demo-bramblecote", "schedules visits for rural clinics", posting.Lever, false, ""},
	{"Osprelle Maps", "demo-osprelle", "draws maps from drone surveys", posting.Greenhouse, true, "sponsored 63 roles, FY2024 to FY2026"},
	{"Copperquill Analytics", "demo-copperquill", "turns shop receipts into forecasts", posting.Ashby, false, ""},
	{"Fernhollow Games", "demo-fernhollow", "makes slow games about gardens", posting.Lever, false, ""},
	{"Halcyrail", "demo-halcyrail", "keeps night trains on time", posting.Greenhouse, false, "sponsored 5 roles, FY2026"},
	{"Moonbarrow Labs", "demo-moonbarrow", "serves language models on small machines", posting.Ashby, true, "sponsored 88 roles, FY2024 to FY2026"},
	{"Pinemoss Cloud", "demo-pinemoss", "rents storage by the acre", posting.Greenhouse, true, "sponsored 34 roles, FY2024 to FY2026"},
}

type role struct {
	Title, Department, Seniority string
	Skills                       []string
	Duties                       []string
	Low, High                    int // thousands of dollars a year; 0 leaves the pay out
}

var roles = []role{
	{"Senior Platform Engineer", "Platform", "senior", []string{"Go", "Kubernetes", "Terraform", "PostgreSQL", "AWS"},
		[]string{"Own the deploy path that forty engineers use every day", "Cut the time from merge to production", "Write the runbooks and be glad to delete them"}, 178, 224},
	{"Staff Infrastructure Engineer", "Infrastructure", "staff_plus", []string{"Go", "Rust", "Kubernetes", "Linux", "gRPC"},
		[]string{"Set the direction for compute and networking", "Lead the move off the last hand-built cluster", "Mentor engineers across three teams"}, 215, 275},
	{"Backend Engineer, Payments", "Payments", "mid", []string{"Go", "PostgreSQL", "Kafka", "gRPC"},
		[]string{"Build ledgers that never lose a cent", "Design idempotent APIs for partners", "Watch the numbers after every release"}, 152, 190},
	{"Site Reliability Engineer", "Reliability", "mid", []string{"Kubernetes", "Prometheus", "Terraform", "Python", "Linux"},
		[]string{"Keep the error budget honest", "Turn incidents into tests", "Share an on-call rota of six"}, 158, 198},
	{"Senior Software Engineer, Developer Tools", "Developer Experience", "senior", []string{"Go", "TypeScript", "Rust", "CI/CD"},
		[]string{"Make builds fast and boring", "Own the internal command line", "Sit with teams and remove what slows them down"}, 172, 218},
	{"Machine Learning Engineer, Inference", "Machine Learning", "senior", []string{"Python", "Rust", "PyTorch", "CUDA", "Kubernetes"},
		[]string{"Make model serving cheaper every month", "Profile kernels and batch schedulers", "Ship quantized models without losing quality"}, 198, 262},
	{"Data Engineer", "Data", "mid", []string{"Python", "SQL", "Spark", "Airflow", "AWS"},
		[]string{"Own the pipelines behind the weekly forecast", "Find bad data before customers do", "Keep the warehouse small"}, 146, 184},
	{"Full Stack Engineer", "Product", "mid", []string{"TypeScript", "React", "Node.js", "PostgreSQL"},
		[]string{"Take features from sketch to release", "Talk to customers every week", "Keep pages quick on old laptops"}, 140, 178},
	{"Engineering Manager, Platform", "Platform", "manager", []string{"Kubernetes", "AWS"},
		[]string{"Lead a team of seven", "Hire two engineers this year", "Keep the roadmap short"}, 205, 250},
	{"Security Engineer, Cloud", "Security", "senior", []string{"AWS", "Terraform", "Python", "Kubernetes"},
		[]string{"Review designs before they are built", "Automate the controls an auditor asks about", "Run the yearly recovery drill"}, 180, 228},
	{"Distributed Systems Engineer", "Storage", "senior", []string{"Rust", "Go", "Linux", "Raft"},
		[]string{"Build a replicated log from the protocol up", "Prove it under fault injection", "Tune it until the graphs are flat"}, 190, 245},
	{"Software Engineer, New Grad", "Engineering", "intern_or_new_grad", []string{"Python", "Java", "SQL"},
		[]string{"Rotate through three teams", "Ship something in the first week"}, 118, 138},
	{"Senior iOS Engineer", "Mobile", "senior", []string{"Swift", "SwiftUI", "Objective-C"},
		[]string{"Own the crew app end to end", "Make it work with no signal"}, 168, 210},
	{"Enterprise Account Executive", "Sales", "senior", []string{"Salesforce"},
		[]string{"Carry a regional number", "Run demos for transport agencies"}, 0, 0},
	{"Firmware Engineer", "Hardware", "mid", []string{"C++", "C", "Linux", "Rust"},
		[]string{"Bring up new controller boards", "Write drivers that survive a power cut"}, 150, 192},
	{"Principal Engineer, Storage", "Storage", "staff_plus", []string{"Rust", "Go", "Kubernetes", "PostgreSQL"},
		[]string{"Own the storage engine and its file format", "Review every change to the durability path"}, 240, 310},
}

// place is where a role is and how one works there.
type place struct {
	Location, Mode string
	Remote         bool
}

var places = []place{
	{"Remote, United States", "remote", true},
	{"Seattle, WA", "hybrid", false},
	{"Austin, TX", "hybrid", false},
	{"New York, NY", "onsite", false},
	{"Denver, CO", "hybrid", false},
	{"Toronto, ON, Canada", "hybrid", false},
	{"San Francisco, CA", "onsite", false},
}

// demoJob is one seeded posting: indexes into the lists above, how old it is
// and what triage and the owner made of it.
type demoJob struct {
	Company, Role, Place int
	Age                  float64 // days since it was first listed
	Status               posting.Status
	Fit                  string // "" is not triaged
	P                    float64
	Sponsor              string
	Coverage             float64
	Missing              string
	Mark, Stage          string
	MarkedAgo            float64
	Note                 string
	Form                 bool
}

const (
	strong    = "strong_fit"
	partial   = "partial_fit"
	adjacent  = "adjacent"
	offDomain = "mismatch_domain"
	offLevel  = "mismatch_seniority"
	sponsors  = "sponsors_visa"
	noSponsor = "no_sponsorship"
	clearance = "citizenship_or_clearance_required"
	unstated  = "not_stated"
)

// The first rows are the ones a demo opens on: strong, fresh and unmarked.
var demoJobs = []demoJob{
	{Company: 8, Role: 0, Place: 0, Age: 0.3, Status: posting.Digested, Fit: strong, P: 0.96, Sponsor: sponsors, Coverage: 91, Missing: "Ansible (weak)", Form: true},
	{Company: 9, Role: 10, Place: 0, Age: 0.4, Status: posting.Digested, Fit: strong, P: 0.94, Sponsor: sponsors, Coverage: 86, Missing: "Raft; formal methods (weak)", Form: true},
	{Company: 0, Role: 4, Place: 1, Age: 0.5, Status: posting.Digested, Fit: strong, P: 0.93, Sponsor: sponsors, Coverage: 88, Missing: "Bazel"},
	{Company: 4, Role: 1, Place: 0, Age: 1.2, Status: posting.Digested, Fit: strong, P: 0.88, Sponsor: unstated, Coverage: 82, Missing: "gRPC (weak); Envoy", Form: true},
	{Company: 2, Role: 0, Place: 1, Age: 1.4, Status: posting.Digested, Fit: strong, P: 0.91, Sponsor: sponsors, Coverage: 84, Missing: "SCADA"},
	{Company: 8, Role: 5, Place: 6, Age: 1.6, Status: posting.Digested, Fit: partial, P: 0.81, Sponsor: sponsors, Coverage: 67, Missing: "PyTorch; CUDA; quantization (weak)", Form: true},
	{Company: 1, Role: 2, Place: 0, Age: 2.1, Status: posting.Digested, Fit: strong, P: 0.87, Sponsor: unstated, Coverage: 79, Missing: "Kafka (weak); PCI DSS"},
	{Company: 9, Role: 3, Place: 4, Age: 2.3, Status: posting.Digested, Fit: partial, P: 0.79, Sponsor: sponsors, Coverage: 74, Missing: "Prometheus (weak); chaos testing"},
	{Company: 7, Role: 0, Place: 2, Age: 2.6, Status: posting.Explained, Fit: strong, P: 0.89, Sponsor: unstated, Coverage: 80, Missing: "Terraform (weak)"},
	{Company: 0, Role: 14, Place: 1, Age: 3.0, Status: posting.Digested, Fit: adjacent, P: 0.72, Sponsor: unstated, Coverage: 48, Missing: "C++; device drivers; board bring-up"},
	{Company: 5, Role: 6, Place: 0, Age: 3.1, Status: posting.Digested, Fit: partial, P: 0.76, Sponsor: unstated, Coverage: 63, Missing: "Spark; Airflow (weak)"},
	{Company: 4, Role: 9, Place: 0, Age: 3.4, Status: posting.Digested, Fit: partial, P: 0.74, Sponsor: clearance, Coverage: 66, Missing: "threat modelling; SOC 2 (weak)"},
	{Company: 9, Role: 15, Place: 0, Age: 3.8, Status: posting.Digested, Fit: partial, P: 0.69, Sponsor: sponsors, Coverage: 71, Missing: "storage engines; file formats (weak)", Form: true},
	{Company: 3, Role: 7, Place: 2, Age: 4.2, Status: posting.Digested, Fit: partial, P: 0.71, Sponsor: noSponsor, Coverage: 58, Missing: "React; design systems"},
	{Company: 2, Role: 3, Place: 0, Age: 4.4, Status: posting.Scored, Fit: partial, P: 0.8, Sponsor: sponsors, Coverage: 72, Missing: "Prometheus (weak)"},
	{Company: 6, Role: 7, Place: 0, Age: 4.9, Status: posting.Digested, Fit: adjacent, P: 0.66, Sponsor: unstated, Coverage: 51, Missing: "React; WebGL; Node.js (weak)"},
	{Company: 1, Role: 4, Place: 3, Age: 5.3, Status: posting.Digested, Fit: strong, P: 0.85, Sponsor: unstated, Coverage: 81, Missing: "TypeScript (weak)"},
	{Company: 7, Role: 3, Place: 2, Age: 5.8, Status: posting.Digested, Fit: partial, P: 0.77, Sponsor: unstated, Coverage: 69, Missing: "on-call leadership"},
	{Company: 5, Role: 2, Place: 5, Age: 6.2, Status: posting.Digested, Fit: partial, P: 0.73, Sponsor: unstated, Coverage: 70, Missing: "Kafka"},
	{Company: 8, Role: 10, Place: 0, Age: 6.5, Status: posting.Digested, Fit: strong, P: 0.92, Sponsor: sponsors, Coverage: 87, Missing: "Raft"},

	{Company: 9, Role: 0, Place: 0, Age: 5, Status: posting.Digested, Fit: strong, P: 0.95, Sponsor: sponsors, Coverage: 90, Missing: "Ansible (weak)", Mark: "saved", MarkedAgo: 2, Note: "Ask about the on-call rota.\nThe storage team posts here too.", Form: true},
	{Company: 4, Role: 10, Place: 4, Age: 7, Status: posting.Digested, Fit: strong, P: 0.9, Sponsor: unstated, Coverage: 85, Missing: "Raft (weak)", Mark: "saved", MarkedAgo: 1},
	{Company: 0, Role: 1, Place: 1, Age: 8, Status: posting.Digested, Fit: partial, P: 0.78, Sponsor: sponsors, Coverage: 76, Missing: "team leadership (weak)", Mark: "saved", MarkedAgo: 3, Note: "One level up. Worth a try with the platform story first."},
	{Company: 3, Role: 2, Place: 0, Age: 12, Status: posting.Dead, Fit: partial, P: 0.75, Sponsor: unstated, Coverage: 73, Missing: "HL7", Mark: "saved", MarkedAgo: 9},

	{Company: 2, Role: 4, Place: 0, Age: 24, Status: posting.Digested, Fit: strong, P: 0.93, Sponsor: sponsors, Coverage: 89, Missing: "Bazel (weak)", Mark: "applied", Stage: "interview", MarkedAgo: 18, Note: "Second round is about incident response.", Form: true},
	{Company: 8, Role: 1, Place: 0, Age: 21, Status: posting.Digested, Fit: strong, P: 0.89, Sponsor: sponsors, Coverage: 83, Missing: "Envoy", Mark: "applied", Stage: "offer", MarkedAgo: 16, Note: "Offer letter came on Friday."},
	{Company: 9, Role: 4, Place: 0, Age: 15, Status: posting.Digested, Fit: strong, P: 0.9, Sponsor: sponsors, Coverage: 86, Missing: "TypeScript (weak)", Mark: "applied", Stage: "screening", MarkedAgo: 6},
	{Company: 7, Role: 2, Place: 2, Age: 26, Status: posting.Dead, Fit: partial, P: 0.76, Sponsor: unstated, Coverage: 71, Missing: "Kafka", Mark: "applied", Stage: "rejected", MarkedAgo: 20},
	{Company: 1, Role: 3, Place: 3, Age: 17, Status: posting.Digested, Fit: partial, P: 0.74, Sponsor: unstated, Coverage: 68, Missing: "Prometheus", Mark: "applied", Stage: "withdrawn", MarkedAgo: 11},
	{Company: 4, Role: 0, Place: 0, Age: 9, Status: posting.Digested, Fit: strong, P: 0.92, Sponsor: sponsors, Coverage: 88, Missing: "GIS (weak)", Mark: "applied", MarkedAgo: 2, Form: true},
	{Company: 5, Role: 0, Place: 5, Age: 10, Status: posting.Digested, Fit: strong, P: 0.86, Sponsor: unstated, Coverage: 81, Missing: "Snowflake", Mark: "applied", MarkedAgo: 4},

	{Company: 6, Role: 12, Place: 0, Age: 6, Status: posting.Digested, Fit: adjacent, P: 0.61, Sponsor: unstated, Coverage: 34, Missing: "SwiftUI; Objective-C; App Store release work", Mark: "hidden", MarkedAgo: 4},
	{Company: 5, Role: 8, Place: 5, Age: 9, Status: posting.Digested, Fit: adjacent, P: 0.64, Sponsor: unstated, Coverage: 52, Missing: "people management", Mark: "hidden", MarkedAgo: 7},

	{Company: 3, Role: 6, Place: 0, Age: 1.1, Status: posting.Unsure, Fit: partial, P: 0.41, Sponsor: unstated},
	{Company: 6, Role: 14, Place: 5, Age: 2.8, Status: posting.Unsure, Fit: adjacent, P: 0.38, Sponsor: unstated},
	{Company: 7, Role: 9, Place: 2, Age: 0.9, Status: posting.Triaged, Fit: partial, P: 0.7, Sponsor: unstated},

	{Company: 2, Role: 10, Place: 0, Age: 0.2, Status: posting.Live},
	{Company: 0, Role: 3, Place: 1, Age: 0.2, Status: posting.Live},
	{Company: 9, Role: 9, Place: 0, Age: 0.2, Status: posting.Live},
	{Company: 4, Role: 6, Place: 0, Age: 0.2, Status: posting.Live},
	{Company: 1, Role: 7, Place: 3, Age: 0.2, Status: posting.Live},

	{Company: 7, Role: 13, Place: 3, Age: 3, Status: posting.Dropped, Fit: offDomain, P: 0.98, Sponsor: unstated},
	{Company: 1, Role: 13, Place: 6, Age: 5, Status: posting.Dropped, Fit: offDomain, P: 0.97, Sponsor: unstated},
	{Company: 9, Role: 11, Place: 0, Age: 4, Status: posting.Dropped, Fit: offLevel, P: 0.95, Sponsor: unstated},
	{Company: 3, Role: 11, Place: 2, Age: 8, Status: posting.Dropped, Fit: offLevel, P: 0.93, Sponsor: unstated},
	{Company: 4, Role: 8, Place: 0, Age: 7, Status: posting.Dropped, Fit: offLevel, P: 0.92, Sponsor: unstated},
	{Company: 6, Role: 13, Place: 0, Age: 11, Status: posting.Dropped, Fit: offDomain, P: 0.99, Sponsor: unstated},
	{Company: 0, Role: 8, Place: 1, Age: 13, Status: posting.Dropped, Fit: offLevel, P: 0.94, Sponsor: unstated},
	{Company: 6, Role: 2, Place: 0, Age: 19, Status: posting.Dead, Fit: partial, P: 0.72, Sponsor: unstated, Coverage: 64, Missing: "Kafka"},
	{Company: 5, Role: 3, Place: 5, Age: 23, Status: posting.Dead, Fit: partial, P: 0.7, Sponsor: unstated, Coverage: 66, Missing: "Prometheus"},

	// The top role again in a second office, for "Also posted". The default sort
	// folds the two into one row, so the card shows under any other sort.
	{Company: 9, Role: 10, Place: 4, Age: 1.1, Status: posting.Digested, Fit: strong, P: 0.9, Sponsor: sponsors, Coverage: 80, Missing: "Raft; formal methods (weak)"},
}

// arrivals are the postings a scripted run finds, one after the other, so a
// second run in one demo still brings something in.
var arrivals = []demoJob{
	{Company: 8, Role: 4, Place: 0, Fit: strong, P: 0.93, Sponsor: sponsors, Coverage: 88, Missing: "Bazel (weak)"},
	{Company: 2, Role: 1, Place: 0, Fit: strong, P: 0.88, Sponsor: sponsors, Coverage: 83, Missing: "Envoy"},
	{Company: 9, Role: 2, Place: 0, Fit: partial, P: 0.8, Sponsor: sponsors, Coverage: 75, Missing: "Kafka (weak)"},
	{Company: 0, Role: 9, Place: 1, Fit: partial, P: 0.74, Sponsor: unstated, Coverage: 65, Missing: "threat modelling"},
	{Company: 7, Role: 4, Place: 2, Fit: strong, P: 0.86, Sponsor: unstated, Coverage: 82, Missing: "TypeScript (weak)"},
	{Company: 1, Role: 0, Place: 3, Fit: strong, P: 0.9, Sponsor: unstated, Coverage: 85, Missing: "PCI DSS"},
	{Company: 4, Role: 3, Place: 0, Fit: partial, P: 0.78, Sponsor: sponsors, Coverage: 73, Missing: "Prometheus (weak)"},
	{Company: 6, Role: 6, Place: 0, Fit: partial, P: 0.71, Sponsor: unstated, Coverage: 62, Missing: "Airflow"},
}

// posting builds the job's posting. n is its number on its board; first is when
// the board first listed it.
func (j demoJob) posting(n int, first time.Time) (posting.Posting, error) {
	c, r, pl := companies[j.Company], roles[j.Role], places[j.Place]
	id := fmt.Sprintf("90%04d", n)
	var key posting.Key
	var err error
	switch c.ATS {
	case posting.Lever:
		key, err = posting.LeverKey(c.Token, "00000000-0000-4000-8000-000000"+id)
	case posting.Ashby:
		key, err = posting.AshbyKey(c.Token, "00000000-0000-4000-8000-000000"+id)
	default:
		key, err = posting.GreenhouseKey(c.Token, id)
	}
	if err != nil {
		return posting.Posting{}, err
	}
	url := fmt.Sprintf("https://careers.%s.example.com/jobs/%s", strings.TrimPrefix(c.Token, "demo-"), id)
	p := posting.Posting{Key: key, ATS: c.ATS, Company: c.Name, Title: r.Title, Location: pl.Location, Remote: pl.Remote,
		Department: r.Department, URL: url, ApplyURL: url + "/apply", PostedAt: first.Add(-3 * time.Hour), UpdatedAt: first.Add(-3 * time.Hour),
		SeenAt: first, Description: j.description()}
	if j.Form {
		p.Form = &posting.ApplyForm{V: posting.ApplyFormVersion, Questions: 14, Required: 9, Essays: 1, Uploads: []string{"resume", "cover_letter"},
			Gates: []posting.FormGate{
				{Kind: posting.GateWorkAuth, Text: "Are you authorized to work in the country where this role is based?", YesNo: true},
				{Kind: posting.GateSponsorship, Text: "Will you now or in the future require sponsorship?", YesNo: true},
			}}
	}
	return p, nil
}

var sponsorText = map[string]string{
	sponsors:  "We sponsor work visas, including H-1B transfers, for this role.",
	noSponsor: "We are unable to sponsor work visas for this role.",
	clearance: "This role requires U.S. citizenship and the ability to obtain a security clearance.",
	unstated:  "",
	"":        "",
}

var modeText = map[string]string{
	"remote": "This is a fully remote role. We meet in person twice a year.",
	"hybrid": "This is a hybrid role with three days a week in the office.",
	"onsite": "This role is on site five days a week.",
}

var yearsText = map[string]string{
	"intern_or_new_grad": "A degree finished this year, or work of your own to show",
	"mid":                "3+ years of professional experience",
	"senior":             "6+ years of professional experience",
	"staff_plus":         "10+ years of professional experience, some of it leading across teams",
	"manager":            "8+ years of experience, 3 of them managing engineers",
}

func (j demoJob) description() string {
	c, r, pl := companies[j.Company], roles[j.Role], places[j.Place]
	var b strings.Builder
	fmt.Fprintf(&b, "About %s\n%s %s. We are a small team and we write things down.\n\nWhat you will do\n", c.Name, c.Name, c.Blurb)
	for _, d := range r.Duties {
		fmt.Fprintf(&b, "- %s\n", d)
	}
	fmt.Fprintf(&b, "\nWhat we look for\n- %s\n- Strong experience with %s\n", yearsText[r.Seniority], strings.Join(r.Skills[:max(1, len(r.Skills)-1)], ", "))
	if len(r.Skills) > 1 {
		fmt.Fprintf(&b, "- Nice to have: %s\n", r.Skills[len(r.Skills)-1])
	}
	b.WriteString("- Clear writing\n\nWhere\n" + modeText[pl.Mode] + "\n")
	if r.Low > 0 {
		cur := "$"
		if strings.Contains(pl.Location, "Canada") {
			cur = "CAD $"
		}
		// Boards differ in pay for one title, so the pay chart is not one spike.
		low, high := r.Low+3*j.Company, r.High+4*j.Company
		fmt.Fprintf(&b, "\nPay\nThe base salary range for this role is %s%d,000 - %s%d,000 per year, plus equity.\n", cur, low, cur, high)
	}
	if s := sponsorText[j.Sponsor]; s != "" {
		b.WriteString("\n" + s + "\n")
	}
	return b.String()
}

// reasons is the job's explanation note in the form jobview reads back.
func (j demoJob) reasons() string {
	c, r := companies[j.Company], roles[j.Role]
	gap, _, _ := strings.Cut(j.Missing, ";")
	note := fmt.Sprintf("Fits: %s work close to what you did last (%d%%). Gap: %s (%d%%).", r.Department, int(j.P*100), strings.TrimSuffix(gap, " (weak)"), 100-int(j.Coverage))
	if j.Sponsor == unstated {
		note += fmt.Sprintf(" Check: whether %s sponsors visas (58%%).", c.Name)
	}
	return note
}

// boardCompanies is every company in watchlist order.
func boardCompanies() []company {
	out := slices.Clone(companies)
	slices.SortFunc(out, func(a, b company) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
