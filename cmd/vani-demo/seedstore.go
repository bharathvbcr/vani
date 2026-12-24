package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// The app's own files, in the formats of macos/Sources/VaniApplyKit: BankStore
// (bank.json, activity.jsonl), DraftSettings, FillReports, ResumeStore and
// CoverStore. The app copies bank.json into its SQLite mirror when it opens it.

type bankFile struct {
	Rev  int  `json:"rev"`
	Bank bank `json:"bank"`
}

type bank struct {
	Version  int               `json:"version"`
	Answers  map[string]answer `json:"answers"`
	Settings bankSettings      `json:"settings"`
}

type bankSettings struct {
	CaptureSelfID bool     `json:"captureSelfId"`
	DisabledHosts []string `json:"disabledHosts"`
}

type answer struct {
	Key         string   `json:"key"`
	Labels      []string `json:"labels"`
	Kind        string   `json:"kind"`
	Value       []string `json:"value"`
	Sensitivity string   `json:"sensitivity"`
	Signatures  []string `json:"signatures"`
	Uses        int      `json:"uses"`
	Fills       int      `json:"fills"`
	UpdatedAt   string   `json:"updatedAt"`
	Review      bool     `json:"review"`
	PostingKey  string   `json:"postingKey,omitempty"`
}

// isoMS is JavaScript's toISOString, which the app and the extension write.
func isoMS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func (s *seeder) answers() map[string]answer {
	out := map[string]answer{}
	add := func(kind, key, label, value string, uses, fills int, days float64) {
		out[key] = answer{Key: key, Labels: []string{label}, Kind: kind, Value: []string{value}, Sensitivity: "standard", Signatures: []string{},
			Uses: uses, Fills: fills, UpdatedAt: isoMS(s.ago(days))}
	}
	add("text", "first name", "First name", "Riley", 14, 31, 40)
	add("text", "last name", "Last name", "Sample", 14, 31, 40)
	add("email", "email", "Email", demoEmail, 14, 31, 40)
	add("tel", "phone", "Phone", demoPhone, 12, 26, 40)
	add("text", "city", "City", "Exampleton", 9, 18, 33)
	add("url", "website", "Website", demoSite, 7, 12, 30)
	add("url", "linkedin profile url", "LinkedIn Profile URL", demoSite+"/linkedin", 8, 17, 30)
	add("url", "linkedin", "LinkedIn", demoSite+"/linkedin", 3, 4, 12)
	add("select", "are you legally authorized to work in the united states", "Are you legally authorized to work in the United States?", "Yes", 11, 22, 28)
	add("select", "will you now or in the future require sponsorship", "Will you now or in the future require sponsorship?", "No", 10, 19, 28)
	add("select", "how did you hear about us", "How did you hear about us?", "Company website", 6, 9, 21)
	add("text", "years of experience with go", "Years of experience with Go", "8", 5, 8, 19)
	add("text", "years of experience with kubernetes", "Years of experience with Kubernetes", "6", 5, 7, 19)
	add("text", "notice period", "Notice period", "Two weeks", 4, 6, 16)
	add("text", "salary expectations", "Salary expectations", "In the posted range", 4, 5, 15)
	add("radio", "are you willing to relocate", "Are you willing to relocate?", "No", 3, 4, 11)
	add("textarea", "why do you want to work here", "Why do you want to work here?", "Your engineers write design notes in the open, and the last one I read ended with what you got wrong. That is how I like to work.", 2, 2, 6)
	add("textarea", "describe a project you are proud of", "Describe a project you are proud of", "I cut the time from merge to production from 47 minutes to 9 for forty engineers. The hard part was agreeing on what to delete.", 3, 3, 9)
	add("textarea", "what would you improve about our product", "What would you improve about our product?", "I would start with the export: it takes four clicks and forgets the last choice.", 1, 0, 2)
	r := out["what would you improve about our product"]
	r.Review, r.PostingKey = true, s.jobs[29].posting.URL
	out[r.Key] = r
	return out
}

type activityEntry struct {
	At     string         `json:"at"`
	Source string         `json:"source"`
	Event  string         `json:"event"`
	Host   string         `json:"host,omitempty"`
	Counts map[string]int `json:"counts,omitempty"`
}

func jsonLines[T any](rows []T) ([]byte, error) {
	var b bytes.Buffer
	for _, r := range rows {
		raw, err := json.Marshal(r, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

func (s *seeder) activity() []activityEntry {
	var out []activityEntry
	add := func(days float64, source, event, host string, counts map[string]int) {
		out = append(out, activityEntry{isoMS(s.ago(days)), source, event, host, counts})
	}
	host := func(i int) string { return "careers." + s.jobs[i].hostName() + ".example.com" }
	add(40, "app", "import", "", map[string]int{"answers": 9})
	add(30, "app", "settings", "", nil)
	add(18.1, "safari", "fill", host(24), map[string]int{"filled": 11, "missed": 2})
	add(18.0, "safari", "capture", host(24), map[string]int{"answers": 3})
	add(16.2, "app", "resume", "", map[string]int{"version": 1})
	add(16.0, "chrome", "fill", host(25), map[string]int{"filled": 13, "missed": 0})
	add(11.0, "safari", "fill", host(28), map[string]int{"filled": 9, "missed": 3})
	add(9.0, "app", "edit", "", map[string]int{"answers": 1})
	add(6.1, "chrome", "fill", host(26), map[string]int{"filled": 12, "missed": 1})
	add(6.0, "chrome", "capture", host(26), map[string]int{"answers": 1})
	add(4.0, "safari", "fill", host(30), map[string]int{"filled": 10, "missed": 1})
	add(3.0, "app", "cover", "", map[string]int{"version": 1})
	add(2.2, "app", "draft", "", map[string]int{"words": 96})
	add(2.0, "safari", "fill", host(29), map[string]int{"filled": 14, "missed": 1})
	add(1.9, "safari", "capture", host(29), map[string]int{"answers": 2})
	add(1.0, "app", "export", "", map[string]int{"answers": 19})
	add(0.2, "app", "edit", "", map[string]int{"answers": 1})
	return out
}

func (j seededJob) hostName() string { return companies[j.Company].Token[len("demo-"):] }

type fillReport struct {
	V           int       `json:"v"`
	Trigger     string    `json:"trigger"`
	Exit        string    `json:"exit"`
	Portal      string    `json:"portal"`
	Scan        fillScan  `json:"scan"`
	Filled      int       `json:"filled"`
	RowsDropped int       `json:"rowsDropped"`
	Rows        []fillRow `json:"rows"`
}

type fillScan struct {
	Fields      int  `json:"fields"`
	Capped      bool `json:"capped"`
	NodesCapped bool `json:"nodesCapped"`
	Unread      int  `json:"unread"`
}

type fillRow struct {
	Reason       string `json:"reason"`
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Class        string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automationId"`
	Autocomplete string `json:"autocomplete"`
	Required     bool   `json:"required"`
	Options      int    `json:"options"`
}

type fillLine struct {
	At      string     `json:"at"`
	Source  string     `json:"source"`
	Host    string     `json:"host"`
	TopHost string     `json:"topHost"`
	Version string     `json:"version"`
	Build   string     `json:"build"`
	Dropped int        `json:"dropped"`
	Report  fillReport `json:"report"`
}

func (s *seeder) fillReports() []fillLine {
	var out []fillLine
	add := func(i int, days float64, source, portal string, filled int, rows ...fillRow) {
		h := "careers." + s.jobs[i].hostName() + ".example.com"
		if rows == nil {
			rows = []fillRow{}
		}
		out = append(out, fillLine{At: isoMS(s.ago(days)), Source: source, Host: h, TopHost: h, Version: "1.0", Build: "demo",
			Report: fillReport{V: 1, Trigger: "fill", Exit: "done", Portal: portal, Scan: fillScan{Fields: filled + len(rows)}, Filled: filled, Rows: rows}})
	}
	add(24, 18.1, "safari", "ashby", 11, fillRow{Reason: "no_match", Kind: "textarea", Widget: "native", Class: "standard", Label: "Why Tidewatt?", Name: "q_why", Required: true},
		fillRow{Reason: "no_option", Kind: "select", Widget: "combobox", Class: "standard", Label: "Preferred office", Name: "office", Options: 4})
	add(25, 16, "chrome", "ashby", 13)
	add(28, 11, "safari", "greenhouse", 9, fillRow{Reason: "no_option", Kind: "select", Widget: "combobox", Class: "standard", Label: "Preferred office", Name: "office", Options: 6})
	add(26, 6.1, "chrome", "greenhouse", 12, fillRow{Reason: "no_match", Kind: "text", Widget: "native", Class: "standard", Label: "Earliest start date", Name: "start"})
	add(29, 2, "safari", "greenhouse", 14, fillRow{Reason: "no_match", Kind: "textarea", Widget: "native", Class: "standard", Label: "What would you improve about our product?", Name: "q_improve", Required: true})
	return out
}

type resumeIndexEntry struct {
	File     string `json:"file"`
	Name     string `json:"name"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
	PickedAt string `json:"pickedAt"`
}

type letterIndexEntry struct {
	File       string `json:"file"`
	TextFile   string `json:"textFile"`
	Name       string `json:"name"`
	Bytes      int    `json:"bytes"`
	TextBytes  int    `json:"textBytes"`
	SHA256     string `json:"sha256"`
	TextSHA256 string `json:"textSHA256"`
	PickedAt   string `json:"pickedAt"`
}

type storeIndex[T any] struct {
	Version int          `json:"version"`
	Entries map[string]T `json:"entries"`
}

func (s *seeder) store(context.Context) error {
	dir := s.l.store()
	put := func(name string, v any) error {
		raw, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
		if err != nil {
			return err
		}
		return atomicfile.Write(filepath.Join(dir, name), raw)
	}
	if err := put("bank.json", bankFile{Rev: 1, Bank: bank{Version: 1, Answers: s.answers(), Settings: bankSettings{DisabledHosts: []string{"mail.example.com"}}}}); err != nil {
		return err
	}
	if err := put("draft-settings.json", map[string]string{"vaniConfig": s.l.config(), "vaniStateDir": s.l.state(), "anthropicAccount": ""}); err != nil {
		return err
	}
	activity, err := jsonLines(s.activity())
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "activity.jsonl"), activity); err != nil {
		return err
	}
	fills, err := jsonLines(s.fillReports())
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "fill-reports.jsonl"), fills); err != nil {
		return err
	}
	for _, d := range []string{"resumes", "letters"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return err
		}
	}
	blob := func(sub, ext string, b []byte) (string, string, error) {
		sum := sha256.Sum256(b)
		name := hex.EncodeToString(sum[:])
		return name + ext, name, atomicfile.Write(filepath.Join(dir, sub, name+ext), b)
	}
	// The job this app has a resume and a letter bound for, keyed as
	// ResumePageKey keys a page: its URL.
	j := s.jobs[29]
	pdf := tailor(roles[j.Role].Skills, nil).pdf()
	file, sum, err := blob("resumes", ".pdf", pdf)
	if err != nil {
		return err
	}
	picked := isoMS(s.ago(2.1))
	if err := put(filepath.Join("resumes", "index.json"), storeIndex[resumeIndexEntry]{1, map[string]resumeIndexEntry{
		j.posting.URL: {File: file, Name: "Resume_Osprelle_Maps.pdf", Bytes: len(pdf), SHA256: sum, PickedAt: picked}}}); err != nil {
		return err
	}
	text := []byte(letterText(j.posting.Company, j.posting.Title))
	letter := letterPDF(j.posting.Company, j.posting.Title)
	lfile, lsum, err := blob("letters", ".pdf", letter)
	if err != nil {
		return err
	}
	tfile, tsum, err := blob("letters", ".txt", text)
	if err != nil {
		return err
	}
	return put(filepath.Join("letters", "index.json"), storeIndex[letterIndexEntry]{1, map[string]letterIndexEntry{
		j.posting.URL: {File: lfile, TextFile: tfile, Name: "Cover_Letter_Osprelle_Maps.pdf", Bytes: len(letter), TextBytes: len(text), SHA256: lsum, TextSHA256: tsum, PickedAt: picked}}})
}
