package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/rkbcoverage"
)

// The resume studio's paid and rkb-backed commands. The versions they make are
// saved through vani's own store, so the lists, diffs and pointers that the real
// vani answers show them.

var versionArg = regexp.MustCompile(`^v([1-9][0-9]{0,3})$`)

func parseVersion(s string) (int, error) {
	m := versionArg.FindStringSubmatch(s)
	if m == nil {
		return 0, codedError{"bad_request", fmt.Sprintf("%q is not a version (v3)", clip(s, 20))}
	}
	return strconv.Atoi(m[1])
}

func (s *shim) resumeStore() (*resumestore.Store, error) {
	st, err := resumestore.Open(s.l.state())
	if err != nil {
		return nil, err
	}
	st.Now = s.now
	return st, nil
}

// selectionOf reads a stored version, or the current one for n 0. found is
// false when the job has no version yet.
func selectionOf(st *resumestore.Store, key string, n int) (sel selection, version int, found bool, err error) {
	var m resumestore.Meta
	if n > 0 {
		m, _, err = st.Get(key, n)
	} else {
		m, err = st.Current(key)
	}
	if errors.Is(err, resumestore.ErrNotFound) {
		if n > 0 {
			return sel, 0, false, codedError{"not_found", fmt.Sprintf("there is no v%d for this posting", n)}
		}
		return sel, 0, false, nil
	}
	if err != nil {
		return sel, 0, false, err
	}
	sel, err = parseSelection(m.Selection)
	return sel, m.Version, true, err
}

type buildFlags struct {
	from, scope, instruction string
	lock                     stringList
}

func scriptResumeBuild(s *shim) error {
	fs := s.flags("jobs resume build")
	dry := fs.Bool("dry-run", false, "")
	fs.Bool("allow-base", false, "")
	var b buildFlags
	fs.StringVar(&b.from, "from", "", "")
	fs.StringVar(&b.scope, "scope", "", "")
	fs.StringVar(&b.instruction, "instruction", "", "")
	fs.Var(&b.lock, "lock", "")
	pos, err := s.parse(fs, 1, 1)
	if err != nil {
		return err
	}
	key := pos[0]
	j, err := s.job(key)
	if err != nil {
		return err
	}
	from := 0
	if b.from != "" {
		if from, err = parseVersion(b.from); err != nil {
			return err
		}
	}
	if from == 0 && (b.scope != "" || len(b.lock) > 0) {
		return codedError{"bad_request", "a scope or a lock keeps parts of a version; name it with --from"}
	}
	st, err := s.resumeStore()
	if err != nil {
		return err
	}
	base, parent, found, err := selectionOf(st, key, from)
	if err != nil {
		return err
	}
	if *dry {
		return s.resumeEstimate(key, parent, from, b)
	}
	if err := s.work(8 * time.Second); err != nil {
		return err
	}
	words := s.keywords(key, j)
	sel := tailor(words, nil)
	if found {
		// A build beside another turns away from what that one chose, or the
		// studio would show two equal pages.
		avoid := map[string]bool{}
		for i, id := range base.bulletIDs() {
			if i%3 == 1 {
				avoid[id] = true
			}
		}
		sel = tailor(words, avoid)
	}
	if from > 0 {
		sel = keepParts(base, sel, b.scope, b.lock)
	}
	m := resumestore.Meta{Source: "tailored", Model: demoResumeModel, Cost: resumestore.Cost{USD: 0.21, Complete: true, Turns: 1}, Scope: b.scope, Lock: b.lock, Instruction: b.instruction}
	if found {
		m.Parent = parent
	}
	if err := chargeLLM(s.ctx, s.l, s.now(), m.Cost.USD); err != nil {
		return err
	}
	return s.saveVersion(st, key, m, sel)
}

// keepParts is fresh with the locked sections, and with a scope everything
// outside it, as they were in old.
func keepParts(old, fresh selection, scope string, lock []string) selection {
	out := selection{Keywords: fresh.Keywords}
	for _, was := range old.Sections {
		i := slices.IndexFunc(fresh.Sections, func(x selSection) bool { return x.Title == was.Title })
		if i < 0 || slices.Contains(lock, was.Title) {
			out.Sections = append(out.Sections, was)
			continue
		}
		now := fresh.Sections[i]
		if scope != "" && scope != was.Title {
			entries := slices.Clone(was.Entries)
			for k, e := range entries {
				if e.Entry != scope {
					continue
				}
				if n := slices.IndexFunc(now.Entries, func(x selEntry) bool { return x.Entry == scope }); n >= 0 {
					entries[k].Bullets = now.Entries[n].Bullets
				}
			}
			was.Entries = entries
			now = was
		}
		out.Sections = append(out.Sections, now)
	}
	return out
}

// keywords are the posting's own terms, as `jobs show` finds them.
func (s *shim) keywords(key string, j seededJob) []string {
	v, err := s.shown(key)
	if err != nil || len(v.Keywords) == 0 {
		return roles[j.Role].Skills
	}
	out := slices.Clone(roles[j.Role].Skills)
	for _, k := range v.Keywords {
		if !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, k.Term) }) {
			out = append(out, k.Term)
		}
	}
	return out
}

// resumeEstimate prices a build. The budget numbers are the real vani's, from
// the re-triage plan it makes against the same daily cap.
func (s *shim) resumeEstimate(key string, current, from int, b buildFlags) error {
	raw, err := s.real("jobs", "retriage", "--json", "--dry-run", key)
	if err != nil {
		return err
	}
	var plan struct {
		Estimate struct {
			Cap       float64 `json:"daily_cap_usd"`
			Spent     float64 `json:"spent_usd"`
			Remaining float64 `json:"remaining_usd"`
		} `json:"estimate"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return err
	}
	e := plan.Estimate
	const in, most = 21400, 8000
	usd := float64(in)*4000e-9 + most*20000e-9
	res := obj{"key": key, "dry_run": true, "model": demoResumeModel, "opus_usable": true,
		"budget":   obj{"daily_cap_usd": e.Cap, "spent_usd": e.Spent, "remaining_usd": e.Remaining},
		"estimate": obj{"turns": 1, "input_tokens": in, "max_output_tokens": most, "max_usd": usd, "price_source": "the demo's config", "cap_reached": e.Cap > 0 && usd > e.Remaining}}
	if current > 0 {
		res["current"] = current
	}
	if from > 0 {
		res["from"] = from
	}
	if b.scope != "" {
		res["scope"] = b.scope
	}
	if len(b.lock) > 0 {
		res["lock"] = []string(b.lock)
	}
	if n := len([]rune(b.instruction)); n > 0 {
		res["instruction_runes"] = n
	}
	return s.emit(res)
}

// saveVersion stores a version and replies with what the real vani then reads
// back of it.
func (s *shim) saveVersion(st *resumestore.Store, key string, m resumestore.Meta, sel selection) error {
	m, pdf, err := completeVersion(m, sel)
	if err != nil {
		return err
	}
	saved, current, err := st.Save(s.ctx, key, m, pdf)
	if err != nil {
		return err
	}
	all, err := s.storedVersions(key, saved.Version)
	if err != nil {
		return err
	}
	for _, v := range all.Versions {
		var n int
		if err := json.Unmarshal(v["version"], &n); err != nil {
			return err
		}
		if n != saved.Version {
			continue
		}
		v["eligibility"] = jsontext.Value(`{"state":"current"}`)
		v["current_moved"] = jsontext.Value(strconv.FormatBool(current))
		if !current {
			v["current_note"] = jsontext.Value(`"another version is current; choose this one to use it"`)
		}
		return s.emit(v)
	}
	return fmt.Errorf("v%d was saved and does not list", saved.Version)
}

// storedVersions is a show reply with its versions apart, everything vani said
// kept as it said it.
type storedVersions struct {
	Rest     map[string]jsontext.Value
	Versions []map[string]jsontext.Value
}

func (s *shim) storedVersions(key string, n int) (storedVersions, error) {
	args := []string{"jobs", "resume", "show", "--json", "--no-check", key}
	if n > 0 {
		args = append(args, "v"+strconv.Itoa(n))
	}
	raw, err := s.real(args...)
	var v storedVersions
	if err != nil {
		// vani's own refusal, a posting it does not know for one, goes out as it is.
		var said struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(raw, &said) == nil && said.Error != "" {
			return v, codedError{said.Code, said.Error}
		}
		return v, err
	}
	if err := json.Unmarshal(raw, &v.Rest); err != nil {
		return v, err
	}
	v.Versions = []map[string]jsontext.Value{}
	return v, json.Unmarshal(v.Rest["versions"], &v.Versions)
}

// scriptResumeShow is the stored list with what the check would add: every
// bullet still in the bank, and the bank itself for the editor.
func scriptResumeShow(s *shim) error {
	pos, err := s.parse(s.flags("jobs resume show"), 1, 2)
	if err != nil {
		return err
	}
	n := 0
	if len(pos) == 2 {
		if n, err = parseVersion(pos[1]); err != nil {
			return err
		}
	}
	v, err := s.storedVersions(pos[0], n)
	if err != nil {
		return err
	}
	if err := s.work(600 * time.Millisecond); err != nil {
		return err
	}
	for _, x := range v.Versions {
		x["eligibility"] = jsontext.Value(`{"state":"current"}`)
	}
	versions, err := json.Marshal(v.Versions, json.Deterministic(true))
	if err != nil {
		return err
	}
	pool, err := poolView()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(pool)
	if err != nil {
		return err
	}
	job, err := s.shown(pos[0])
	if err != nil {
		return err
	}
	v.Rest["versions"], v.Rest["eligibility_checked"], v.Rest["pool"] = versions, jsontext.Value("true"), raw
	if len(job.RawKeywords) > 0 {
		v.Rest["keywords"] = job.RawKeywords
	}
	return s.emit(v.Rest)
}

const maxResumeEdit = 64 << 10

func scriptResumeRender(s *shim) error {
	fs := s.flags("jobs resume render")
	fit := fs.Bool("fit", false, "")
	from := fs.String("from", "", "")
	pos, err := s.parse(fs, 1, 1)
	if err != nil {
		return err
	}
	if _, err := s.job(pos[0]); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(s.in, maxResumeEdit+1))
	if err != nil {
		return err
	}
	if len(raw) > maxResumeEdit {
		return codedError{"bad_edit", "the edit is over 64 KiB"}
	}
	sel, err := parseSelection(raw)
	if err != nil {
		return codedError{"bad_edit", err.Error()}
	}
	if !*fit {
		if *from != "" {
			return codedError{"bad_request", "--from needs --fit"}
		}
		if err := s.work(500 * time.Millisecond); err != nil {
			return err
		}
		return s.previewPage(pos[0], sel)
	}
	if err := s.work(3 * time.Second); err != nil {
		return err
	}
	st, err := s.resumeStore()
	if err != nil {
		return err
	}
	n := 0
	if *from != "" {
		if n, err = parseVersion(*from); err != nil {
			return err
		}
	}
	old, parent, _, err := selectionOf(st, pos[0], n)
	if err != nil {
		return err
	}
	if len(sel.Keywords) == 0 {
		sel.Keywords = old.Keywords
	}
	return s.saveVersion(st, pos[0], resumestore.Meta{Source: "edited", Parent: parent}, sel)
}

func (s *shim) previewPage(key string, sel selection) error {
	dir := filepath.Join(s.l.state(), "resumes", ".tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "preview-*.html")
	if err != nil {
		return err
	}
	if _, err := f.WriteString(sel.html()); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	refs, _ := sel.refs()
	return s.emit(obj{"key": key, "saved": false, "html_path": f.Name(), "bullets": refs, "keywords": sel.Keywords,
		"checks": resumestore.Checks{Eligibility: "current", Lint: "passed", Fit: "not_run", Figures: "verified"}})
}

func scriptResumeRevalidate(s *shim) error {
	pos, err := s.parse(s.flags("jobs resume revalidate"), 2, 2)
	if err != nil {
		return err
	}
	n, err := parseVersion(pos[1])
	if err != nil {
		return err
	}
	st, err := s.resumeStore()
	if err != nil {
		return err
	}
	sel, _, _, err := selectionOf(st, pos[0], n)
	if err != nil {
		return err
	}
	if err := s.work(2 * time.Second); err != nil {
		return err
	}
	return s.saveVersion(st, pos[0], resumestore.Meta{Source: "revalidated", Parent: n, Reason: "every bullet is still in the bank"}, sel)
}

func scriptResumeUse(s *shim) error {
	pos, err := s.parse(s.flags("jobs resume use"), 2, 2)
	if err != nil {
		return err
	}
	n, err := parseVersion(pos[1])
	if err != nil {
		return err
	}
	j, err := s.job(pos[0])
	if err != nil {
		return err
	}
	st, err := s.resumeStore()
	if err != nil {
		return err
	}
	m, err := st.Use(s.ctx, pos[0], n)
	if errors.Is(err, resumestore.ErrNotFound) {
		return codedError{"not_found", fmt.Sprintf("there is no v%d for this posting", n)}
	}
	if err != nil {
		return err
	}
	path, err := st.PDFPath(pos[0], n)
	if err != nil {
		return err
	}
	return s.emit(obj{"key": pos[0], "version": m.Version, "pdf_path": path, "name": "Resume_" + strings.ReplaceAll(j.posting.Company, " ", "_") + ".pdf", "pdf_sha256": m.PDFSHA256})
}

type coverageReply struct {
	Key     string `json:"key"`
	Version int    `json:"version,omitzero"`
	Base    bool   `json:"base,omitzero"`
	Source  string `json:"keywords_source"`
	rkbcoverage.Report
	GapMissing []string `json:"gap_missing"`
}

func (s *shim) coverage(key string, n int) (coverageReply, seededJob, error) {
	j, err := s.job(key)
	if err != nil {
		return coverageReply{}, j, err
	}
	st, err := s.resumeStore()
	if err != nil {
		return coverageReply{}, j, err
	}
	sel, version, found, err := selectionOf(st, key, n)
	if err != nil {
		return coverageReply{}, j, err
	}
	res := coverageReply{Key: key, Version: version, Source: "posting+jd_keywords", GapMissing: []string{}}
	if !found {
		sel, res.Base, res.Source = baseSelection(), true, "posting"
	}
	job, err := s.shown(key)
	if err != nil {
		return coverageReply{}, j, err
	}
	raw, err := sel.raw()
	if err != nil {
		return coverageReply{}, j, err
	}
	in := rkbcoverage.Input{Selection: raw, Pool: coveragePool(), JD: sel.Keywords}
	for _, k := range job.Keywords {
		in.Posting = append(in.Posting, k.Term)
	}
	if res.Report, err = rkbcoverage.Compute(in); err != nil {
		return coverageReply{}, j, err
	}
	for part := range strings.SplitSeq(j.Missing, ";") {
		if t := strings.TrimSuffix(strings.TrimSpace(part), " (weak)"); t != "" {
			res.GapMissing = append(res.GapMissing, t)
		}
	}
	slices.Sort(res.GapMissing)
	return res, j, nil
}

func scriptResumeCoverage(s *shim) error {
	pos, err := s.parse(s.flags("jobs resume coverage"), 1, 2)
	if err != nil {
		return err
	}
	n := 0
	if len(pos) == 2 {
		if n, err = parseVersion(pos[1]); err != nil {
			return err
		}
	}
	res, _, err := s.coverage(pos[0], n)
	if err != nil {
		return err
	}
	return s.emit(res)
}

// scriptResumeGaps hands the terms the bank lacks to the gaps file.
func scriptResumeGaps(s *shim) error {
	fs := s.flags("jobs resume gaps")
	dry := fs.Bool("dry-run", false, "")
	pos, err := s.parse(fs, 1, 1)
	if err != nil {
		return err
	}
	c, j, err := s.coverage(pos[0], 0)
	if err != nil {
		return err
	}
	file := filepath.Join(s.l.state(), "resumes", "gaps.jsonl")
	terms := slices.Clone(c.Uncovered)
	if terms == nil {
		terms = []string{}
	}
	res := obj{"key": pos[0], "terms": terms, "written": false, "file": file}
	switch {
	case *dry:
		res["dry_run"] = true
	case len(terms) == 0:
		res["note"] = "the bank covers every term of this posting"
	default:
		same, err := rkbcoverage.AppendHandoff(s.ctx, file, rkbcoverage.Line{At: s.now().UTC().Format(time.RFC3339), Key: pos[0], Company: j.posting.Company, Title: j.posting.Title, Terms: terms})
		if err != nil {
			return err
		}
		res["written"] = !same
		if same {
			res["unchanged"] = true
		}
	}
	return s.emit(res)
}
