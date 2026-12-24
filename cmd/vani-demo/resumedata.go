package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/rkbcoverage"
	"github.com/bharathvbcr/Vani/internal/rkbresume"
)

// The invented applicant. rkb owns the real knowledge base; a demo has this one
// instead, held in the binary so the shim answers from what the seeder used.
const (
	demoName  = "Riley Sample"
	demoEmail = "riley.sample@example.com"
	demoPhone = "+1 555 0100"
	demoSite  = "https://riley-sample.example.com"
)

type bankBullet struct {
	ID, Text string
	Skills   []string
}

type bankEntry struct {
	ID, Title, Org, Dates, Section string
	Bullets                        []bankBullet
}

const (
	summarySection    = "Summary"
	experienceSection = "Experience"
	projectsSection   = "Projects"
)

var resumeSummary = []bankBullet{
	{"sum-platform", "Platform engineer who makes deploys dull: eight years of Go, Kubernetes and PostgreSQL in small teams.", []string{"Go", "Kubernetes", "PostgreSQL"}},
	{"sum-systems", "Systems engineer at home in Rust and Go, from replicated logs to the tools that test them.", []string{"Rust", "Go", "Raft"}},
	{"sum-writing", "Writes the design note first and deletes the runbook last.", nil},
}

var resumeEntries = []bankEntry{
	{"exp-marrowgate", "Senior Platform Engineer", "Marrowgate Post", "2022 \u2013 Present", experienceSection, []bankBullet{
		{"mg-deploy", "Cut merge-to-production time from 47 to 9 minutes for 40 engineers with a Go deploy controller on Kubernetes.", []string{"Go", "Kubernetes", "CI/CD"}},
		{"mg-terraform", "Moved 63 services to one Terraform layout and retired four hand-built clusters on AWS.", []string{"Terraform", "AWS", "Kubernetes"}},
		{"mg-pg", "Ran a zero-downtime PostgreSQL upgrade across 11 databases and halved the slowest query.", []string{"PostgreSQL", "SQL"}},
		{"mg-oncall", "Turned 31 recurring pages into tests; the rota went from nine alerts a week to two.", []string{"Prometheus", "Linux"}},
		{"mg-mentor", "Mentored four engineers, two of whom now lead teams.", nil},
	}},
	{"exp-lanternway", "Software Engineer", "Lanternway Freight", "2018 \u2013 2022", experienceSection, []bankBullet{
		{"lw-ledger", "Built an idempotent billing ledger in Go that settled 2.1 million parcels without a lost cent.", []string{"Go", "PostgreSQL", "gRPC"}},
		{"lw-kafka", "Replaced a nightly batch with Kafka streams and cut invoice delay from 20 hours to 4 minutes.", []string{"Kafka", "Go"}},
		{"lw-rust", "Rewrote the route scorer in Rust; it plans the same day in a tenth of the time.", []string{"Rust", "Linux"}},
		{"lw-python", "Wrote the Python checks that catch bad address data before drivers do.", []string{"Python", "SQL", "Airflow"}},
	}},
	{"exp-inkwell", "Junior Developer", "Inkwell and Daughters", "2016 \u2013 2018", experienceSection, []bankBullet{
		{"iw-web", "Shipped the first online catalogue for a printing shop with TypeScript and Node.js.", []string{"TypeScript", "Node.js", "React"}},
		{"iw-ci", "Set up the shop's first automated tests and releases.", []string{"CI/CD"}},
	}},
	{"prj-pebblelog", "Pebblelog", "", "2023", projectsSection, []bankBullet{
		{"pb-raft", "Wrote a small replicated log in Rust and proved it against 10,000 injected faults.", []string{"Rust", "Raft", "Linux"}},
		{"pb-bench", "Published its benchmark with the runs that went badly left in.", nil},
	}},
	{"prj-tinplate", "Tinplate", "", "2021", projectsSection, []bankBullet{
		{"tp-cli", "Made a Go command line that turns a folder of notes into a searchable site; 600 people use it.", []string{"Go", "TypeScript"}},
		{"tp-serve", "Added a quantized model server in Python that answers from the notes on a laptop.", []string{"Python", "PyTorch"}},
	}},
}

// selEntry and selSection are the owner-edit shape a version stores.
type selEntry struct {
	Entry   string   `json:"entry"`
	Bullets []string `json:"bullets"`
	Title   string   `json:"title,omitempty"`
	Stack   string   `json:"stack,omitempty"`
	Lead    string   `json:"lead,omitempty"`
	Org     string   `json:"org,omitempty"`
	Dates   string   `json:"dates,omitempty"`
}

type selSection struct {
	Title   string     `json:"title"`
	Bullets []string   `json:"bullets,omitempty"`
	Entries []selEntry `json:"entries,omitempty"`
}

type selection struct {
	Sections []selSection `json:"sections"`
	Keywords []string     `json:"jd_keywords,omitempty"`
}

func findBullet(id string) (bankBullet, bool) {
	for _, b := range resumeSummary {
		if b.ID == id {
			return b, true
		}
	}
	for _, e := range resumeEntries {
		for _, b := range e.Bullets {
			if b.ID == id {
				return b, true
			}
		}
	}
	return bankBullet{}, false
}

func findEntry(id string) (bankEntry, bool) {
	i := slices.IndexFunc(resumeEntries, func(e bankEntry) bool { return e.ID == id })
	if i < 0 {
		return bankEntry{}, false
	}
	return resumeEntries[i], true
}

// parseSelection reads an owner edit and checks every id in it.
func parseSelection(raw []byte) (selection, error) {
	var s selection
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("the edit does not read: %w", err)
	}
	if len(s.Sections) == 0 {
		return s, errors.New("the edit has no sections")
	}
	seen := map[string]bool{}
	for _, id := range s.bulletIDs() {
		if _, ok := findBullet(id); !ok {
			return s, fmt.Errorf("the bank has no bullet %q", id)
		}
		if seen[id] {
			return s, fmt.Errorf("bullet %q is on the page twice", id)
		}
		seen[id] = true
	}
	for _, sec := range s.Sections {
		for _, e := range sec.Entries {
			if _, ok := findEntry(e.Entry); !ok {
				return s, fmt.Errorf("the bank has no entry %q", e.Entry)
			}
		}
	}
	if len(seen) == 0 {
		return s, errors.New("the edit has no bullets")
	}
	return s, nil
}

func (s selection) bulletIDs() []string {
	var out []string
	for _, sec := range s.Sections {
		out = append(out, sec.Bullets...)
		for _, e := range sec.Entries {
			out = append(out, e.Bullets...)
		}
	}
	return out
}

func (s selection) raw() ([]byte, error) { return json.Marshal(s, json.Deterministic(true)) }

// score is how many of the posting's words a bullet has.
func (b bankBullet) score(keywords []string) int {
	n := 0
	for _, s := range b.Skills {
		if slices.ContainsFunc(keywords, func(k string) bool { return strings.EqualFold(k, s) }) {
			n++
		}
	}
	return n
}

// tailor picks the bullets that match keywords best, most of them from recent
// work. avoid lowers bullets a redraft should turn away from, so a second build
// is not the first one again.
func tailor(keywords []string, avoid map[string]bool) selection {
	pick := func(list []bankBullet, n int) []string {
		order := slices.Clone(list)
		rank := func(b bankBullet) int {
			r := 2 * b.score(keywords)
			if avoid[b.ID] {
				r -= 3
			}
			return r
		}
		slices.SortStableFunc(order, func(a, b bankBullet) int { return rank(b) - rank(a) })
		var out []string
		for _, b := range order[:min(n, len(order))] {
			out = append(out, b.ID)
		}
		return out
	}
	quota := map[string]int{"exp-marrowgate": 4, "exp-lanternway": 3, "exp-inkwell": 1, "prj-pebblelog": 1, "prj-tinplate": 1}
	exp, prj := selSection{Title: experienceSection}, selSection{Title: projectsSection}
	for _, e := range resumeEntries {
		entry := selEntry{Entry: e.ID, Bullets: pick(e.Bullets, quota[e.ID])}
		if e.Section == experienceSection {
			exp.Entries = append(exp.Entries, entry)
		} else {
			prj.Entries = append(prj.Entries, entry)
		}
	}
	return selection{Sections: []selSection{{Title: summarySection, Bullets: pick(resumeSummary, 1)}, exp, prj}, Keywords: slices.Clone(keywords)}
}

// baseSelection is the page no posting shaped.
func baseSelection() selection { return tailor(nil, nil) }

func (s selection) refs() ([]resumestore.BulletRef, map[string]int) {
	refs, lines := []resumestore.BulletRef{}, map[string]int{}
	for _, id := range s.bulletIDs() {
		b, _ := findBullet(id)
		refs = append(refs, resumestore.BulletRef{ID: id, TextHash: kbsync.WordingHash(b.Text)})
		lines[id] = len(wrap(b.Text, resumeLineChars))
	}
	return refs, lines
}

const resumeLineChars = 98

func hexSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func resumePrints() resumestore.Fingerprints {
	return resumestore.Fingerprints{Bank: hexSum("demo bank"), BaseSelection: hexSum("demo base"), Selections: hexSum("demo selections"), Claims: hexSum("demo claims"), RKB: hexSum("demo rkb")}
}

// heading is what an entry prints as, the owner's overrides over the bank's.
func (e selEntry) heading() (title, org, dates string) {
	b, _ := findEntry(e.Entry)
	or := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	return or(e.Title, b.Title), or(e.Org, b.Org), or(e.Dates, b.Dates)
}

func (s selection) pdf() []byte {
	lines := []pdfLine{{Text: demoName, Size: 18, Bold: true}, {Text: demoEmail + "  |  " + demoPhone + "  |  " + demoSite, Size: 9.5}}
	bullet := func(id string) {
		b, _ := findBullet(id)
		lines = append(lines, pdfLine{Text: "\u2022 " + b.Text, Size: 10, Indent: 8})
	}
	for _, sec := range s.Sections {
		lines = append(lines, pdfLine{}, pdfLine{}, pdfLine{Text: strings.ToUpper(sec.Title), Size: 11, Bold: true})
		for _, id := range sec.Bullets {
			bullet(id)
		}
		for _, e := range sec.Entries {
			title, org, dates := e.heading()
			head := title
			for _, part := range []string{org, dates} {
				if part != "" {
					head += "  |  " + part
				}
			}
			lines = append(lines, pdfLine{}, pdfLine{Text: head, Size: 10.5, Bold: true})
			for _, id := range e.Bullets {
				bullet(id)
			}
		}
	}
	return makePDF(demoName, lines)
}

func (s selection) html() string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!doctype html><html><head><meta charset=\"utf-8\"><title>%s</title><style>body{font:14px/1.45 -apple-system,Helvetica,sans-serif;max-width:720px;margin:36px auto;color:#1a1a1a}h1{margin:0}h2{font-size:13px;letter-spacing:.08em;border-bottom:1px solid #999;margin-top:22px}h3{font-size:14px;margin:12px 0 2px}ul{margin:4px 0;padding-left:20px}</style></head><body><h1>%s</h1><p>%s | %s | %s</p>",
		html.EscapeString(demoName), html.EscapeString(demoName), demoEmail, demoPhone, demoSite)
	list := func(ids []string) {
		if len(ids) == 0 {
			return
		}
		b.WriteString("<ul>")
		for _, id := range ids {
			t, _ := findBullet(id)
			fmt.Fprintf(&b, "<li>%s</li>", html.EscapeString(t.Text))
		}
		b.WriteString("</ul>")
	}
	for _, sec := range s.Sections {
		fmt.Fprintf(&b, "<h2>%s</h2>", html.EscapeString(strings.ToUpper(sec.Title)))
		list(sec.Bullets)
		for _, e := range sec.Entries {
			title, org, dates := e.heading()
			fmt.Fprintf(&b, "<h3>%s</h3><div>%s %s</div>", html.EscapeString(title), html.EscapeString(org), html.EscapeString(dates))
			list(e.Bullets)
		}
	}
	b.WriteString("</body></html>\n")
	return b.String()
}

// poolView is the bank as the Studio's editor offers it.
func poolView() (rkbresume.PoolView, error) {
	base, err := baseSelection().raw()
	if err != nil {
		return rkbresume.PoolView{}, err
	}
	bullets := func(list []bankBullet) []rkbresume.PoolBullet {
		out := []rkbresume.PoolBullet{}
		for _, b := range list {
			out = append(out, rkbresume.PoolBullet{ID: b.ID, Text: b.Text, TextHash: kbsync.WordingHash(b.Text)})
		}
		return out
	}
	p := resumePrints()
	v := rkbresume.PoolView{Summary: bullets(resumeSummary), SummarySections: []string{summarySection}, Entries: []rkbresume.PoolEntry{},
		Base: []byte(jsontext.Value(base)), ReorderableSections: []string{experienceSection, projectsSection}, Headings: []rkbresume.PoolHeading{},
		Fingerprints: rkbresume.Fingerprints(p)}
	for _, e := range resumeEntries {
		v.Entries = append(v.Entries, rkbresume.PoolEntry{ID: e.ID, Title: e.Title, Org: e.Org, Dates: e.Dates, Sections: []string{e.Section}, Bullets: bullets(e.Bullets)})
		v.Headings = append(v.Headings, rkbresume.PoolHeading{Section: e.Section, Entry: e.ID})
	}
	return v, nil
}

func coveragePool() []rkbcoverage.Bullet {
	var out []rkbcoverage.Bullet
	for _, b := range resumeSummary {
		out = append(out, rkbcoverage.Bullet{ID: b.ID, Text: b.Text})
	}
	for _, e := range resumeEntries {
		for _, b := range e.Bullets {
			out = append(out, rkbcoverage.Bullet{ID: b.ID, Text: b.Text})
		}
	}
	return out
}

// letterText is a cover letter body for one posting. It names the company,
// which is what the letter store's company check records.
func letterText(company, title string) string {
	return fmt.Sprintf(`Dear %[1]s team,

I am writing about the %[2]s role. For the last four years I have run the platform at a small postal company, where I cut the time from merge to production from 47 minutes to 9 and moved 63 services onto one layout. The part I liked best was deleting the runbooks afterwards.

What draws me to %[1]s is that you say plainly what the work is. I would bring the same habit: a short design note first, tests that come from real incidents, and graphs that stay flat.

Before that I built a billing ledger that settled two million parcels without losing a cent. I would be glad to talk through how, including the first version, which did lose one.

Thank you for reading.

%[3]s`, company, title, demoName)
}

func letterPDF(company, title string) []byte {
	lines := []pdfLine{{Text: demoName, Size: 16, Bold: true}, {Text: demoEmail + "  |  " + demoPhone, Size: 9.5}, {}, {}, {}}
	for _, p := range strings.Split(letterText(company, title), "\n") {
		if p == "" {
			lines = append(lines, pdfLine{}, pdfLine{})
			continue
		}
		lines = append(lines, pdfLine{Text: p, Size: 11})
	}
	return makePDF("Cover letter", lines)
}
