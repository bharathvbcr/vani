package main

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
)

// The scripted commands other than a run (shimrun.go) and the resume studio
// (shimresume.go). Each answers in vani's own wire form, and one whose result
// the app reads again later writes it to the state as vani would.

type obj = map[string]any

func (s *shim) emit(v any) error {
	raw, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	_, err = s.out.Write(append(raw, '\n'))
	return err
}

func (s *shim) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&s.json, "json", s.json, "")
	return fs
}

// parse reads the command's own flags. A flag the script does not know is an
// error and never ignored: the app asked for something the demo would not show.
func (s *shim) parse(fs *flag.FlagSet, min, max int) ([]string, error) {
	pos, err := interleaved(fs, s.args)
	if err != nil {
		return nil, codedError{"bad_request", err.Error()}
	}
	if len(pos) < min || len(pos) > max {
		return nil, codedError{"bad_request", fmt.Sprintf("%s: %d arguments, want %d to %d", fs.Name(), len(pos), min, max)}
	}
	return pos, nil
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

const maxShimInput = 1 << 20

func (s *shim) input(v any) error {
	raw, err := io.ReadAll(io.LimitReader(s.in, maxShimInput+1))
	if err != nil {
		return err
	}
	if len(raw) > maxShimInput {
		return codedError{"bad_request", "the request is too large"}
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return codedError{"bad_request", "the request does not read: " + err.Error()}
	}
	return nil
}

func (s *shim) records() ([]ledger.Record, error) {
	snap, err := ledger.ReadSnapshot(filepath.Join(s.l.state(), "ledger"))
	return snap.Records, err
}

// job is the seeded job behind a posting key.
func (s *shim) job(key string) (seededJob, error) {
	recs, err := s.records()
	if err != nil {
		return seededJob{}, err
	}
	for _, r := range recs {
		if string(r.Key) == key {
			return jobOf(r)
		}
	}
	return seededJob{}, codedError{"not_found", fmt.Sprintf("no posting has the key %q", clip(key, 200))}
}

// jobOf finds the company, role and place a record was made from.
func jobOf(r ledger.Record) (seededJob, error) {
	j := seededJob{posting: r.Posting}
	j.Company = slices.IndexFunc(companies, func(c company) bool { return c.Name == r.Posting.Company })
	j.Role = slices.IndexFunc(roles, func(x role) bool { return x.Title == r.Posting.Title })
	j.Place = slices.IndexFunc(places, func(p place) bool { return p.Location == r.Posting.Location })
	if j.Company < 0 || j.Role < 0 || j.Place < 0 {
		return j, codedError{"not_found", fmt.Sprintf("%s is not a posting of this demo", r.Key)}
	}
	j.Status, j.first = r.Status, r.Posting.SeenAt
	j.Fit, j.Sponsor = r.Annotations[ledger.AnnTriagePrefix+slotRoleFit], r.Annotations[ledger.AnnTriagePrefix+"sponsorship"]
	j.Missing = r.Annotations[ledger.AnnMissing]
	return j, nil
}

// shown is what `jobs show --json` says of a posting, the parts scripts use.
type shown struct {
	Relevance    float64        `json:"relevance"`
	Priority     float64        `json:"priority"`
	ManualTriage jsontext.Value `json:"manual_triage"`
	Keywords     []struct {
		Term string `json:"term"`
	} `json:"keywords"`
	RawKeywords jsontext.Value `json:"-"`
}

func (s *shim) shown(key string) (shown, error) {
	raw, err := s.real("jobs", "show", "--json", key)
	if err != nil {
		return shown{}, err
	}
	var v shown
	if err := json.Unmarshal(raw, &v); err != nil {
		return shown{}, err
	}
	var k struct {
		Keywords jsontext.Value `json:"keywords"`
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return shown{}, err
	}
	v.RawKeywords = k.Keywords
	return v, nil
}

// ---- jobs retriage ---------------------------------------------------------

type tokenCost struct {
	Input  int     `json:"input_tokens"`
	Output int     `json:"output_tokens"`
	USD    float64 `json:"usd"`
}

func scriptRetriage(s *shim) error {
	fs := s.flags("jobs retriage")
	batch := fs.Bool("batch", false, "")
	skipRead := fs.Bool("skip-read", false, "")
	fs.Bool("dry-run", false, "")
	fs.Bool("clear", false, "")
	keys, err := s.parse(fs, 1, 1000)
	if err != nil {
		return err
	}
	if *batch {
		return s.retriageBatch(keys, *skipRead)
	}
	if len(keys) != 1 {
		return codedError{"bad_request", "jobs retriage: expected one posting key"}
	}
	if err := s.work(3 * time.Second); err != nil {
		return err
	}
	res, _, _, err := s.retriageOne(keys[0])
	if err != nil {
		return err
	}
	return s.emit(res)
}

// retriageOne stores a second reading of one posting and says what it changed.
func (s *shim) retriageOne(key string) (obj, tokenCost, bool, error) {
	j, err := s.job(key)
	if err != nil {
		return nil, tokenCost{}, false, err
	}
	before, err := s.shown(key)
	if err != nil {
		return nil, tokenCost{}, false, err
	}
	at := s.now().UTC().Truncate(time.Second)
	r := newReading(j.demoJob, j.posting, at)
	if err := manualtriage.Set(manualtriage.Dir(s.l.state()), r); err != nil {
		return nil, tokenCost{}, false, err
	}
	cost := tokenCost{Input: 420 + len(j.posting.Description)/4, Output: 146}
	cost.USD = float64(cost.Input)*2000e-9 + float64(cost.Output)*10000e-9
	if err := chargeLLM(s.ctx, s.l, at, cost.USD); err != nil {
		return nil, cost, false, err
	}
	after, err := s.shown(key)
	if err != nil {
		return nil, cost, false, err
	}
	was, now := obj{}, obj{}
	changed := false
	recs, err := s.records()
	if err != nil {
		return nil, cost, false, err
	}
	i := slices.IndexFunc(recs, func(r ledger.Record) bool { return string(r.Key) == key })
	for slot, v := range r.Slots {
		now[slot] = obj{"value": v, "backend": "manual"}
		pre := ledger.AnnTriagePrefix + slot
		old, had := recs[i].Annotations[pre]
		changed = changed || old != v
		if !had {
			continue
		}
		o := obj{"value": old, "backend": recs[i].Annotations[pre+ledger.AnnTriageSuffixBackend]}
		if p, err := strconv.ParseFloat(recs[i].Annotations[pre+ledger.AnnTriageSuffixP], 64); err == nil {
			o["p"] = p
		}
		was[slot] = o
	}
	res := obj{"key": key, "model": r.Model, "status": j.Status, "cost": cost,
		"before": obj{"slots": was, "relevance": before.Relevance, "priority": before.Priority},
		"after":  obj{"slots": now, "relevance": after.Relevance, "priority": after.Priority, "model": r.Model, "at": at}}
	if len(after.ManualTriage) > 0 {
		res["manual_triage"] = after.ManualTriage
	}
	return res, cost, changed, nil
}

type batchItem struct {
	Key    string `json:"key"`
	Skip   string `json:"skip,omitempty"`
	Reason string `json:"reason,omitempty"`
	Read   string `json:"read,omitempty"`
}

type batchSummary struct {
	Kept     int      `json:"kept"`
	Failed   int      `json:"failed"`
	NotAsked int      `json:"not_asked"`
	Skipped  int      `json:"skipped"`
	Changed  int      `json:"changed"`
	USD      float64  `json:"usd"`
	Stopped  string   `json:"stopped,omitempty"`
	Message  string   `json:"message,omitempty"`
	Left     []string `json:"not_asked_keys,omitempty"`
}

// retriageBatch streams one event a line, as vani does. Which keys can be read
// is the real vani's own plan.
func (s *shim) retriageBatch(keys []string, skipRead bool) error {
	raw, err := s.real(append([]string{"jobs", "retriage", "--json", "--batch", "--dry-run"}, keys...)...)
	if err != nil {
		return err
	}
	var plan struct {
		Model string      `json:"model"`
		Items []batchItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return err
	}
	var todo []string
	var sum batchSummary
	skipped := []batchItem{}
	for _, it := range plan.Items {
		if it.Skip == "" && skipRead && it.Read == "current" {
			it.Skip, it.Reason = "already_read", "Sonnet already has a current reading of it"
		}
		if it.Skip != "" {
			skipped = append(skipped, it)
			continue
		}
		todo = append(todo, it.Key)
	}
	sum.Skipped = len(skipped)
	start := obj{"event": "start", "model": plan.Model, "total": len(todo), "parallel": 4}
	if len(skipped) > 0 {
		start["skipped"] = skipped
	}
	if err := s.emit(start); err != nil {
		return err
	}
	for i, key := range todo {
		if s.work(900*time.Millisecond) != nil {
			sum.Stopped, sum.Message, sum.Left, sum.NotAsked = "cancelled", "stopped before every posting was read", todo[i:], len(todo)-i
			break
		}
		res, cost, changed, err := s.retriageOne(key)
		if err != nil {
			sum.Failed++
			if err := s.emit(obj{"event": "item", "key": key, "error": err.Error(), "code": "provider"}); err != nil {
				return err
			}
			continue
		}
		sum.Kept++
		sum.USD += cost.USD
		if changed {
			sum.Changed++
		}
		if err := s.emit(obj{"event": "item", "key": key, "result": res, "cost": cost}); err != nil {
			return err
		}
	}
	if err := s.emit(obj{"event": "done", "summary": sum}); err != nil {
		return err
	}
	if sum.Stopped != "" {
		return replied{errors.New(sum.Message)}
	}
	return nil
}

// ---- jobs cover build ------------------------------------------------------

func scriptCoverBuild(s *shim) error {
	pos, err := s.parse(s.flags("jobs cover build"), 1, 1)
	if err != nil {
		return err
	}
	j, err := s.job(pos[0])
	if err != nil {
		return err
	}
	if err := s.work(4 * time.Second); err != nil {
		return err
	}
	st, err := letterstore.Open(s.l.state())
	if err != nil {
		return err
	}
	st.Now = s.now
	body, pdf := letterText(j.posting.Company, j.posting.Title), letterPDF(j.posting.Company, j.posting.Title)
	m, err := st.Save(s.ctx, pos[0], body, "named", pdf)
	if err != nil {
		return err
	}
	if err := chargeLLM(s.ctx, s.l, s.now(), 0.031); err != nil {
		return err
	}
	return s.emit(obj{"key": pos[0], "version": m.Version, "words": len(strings.Fields(body)), "company_check": "named", "pdf": true, "bytes": len(pdf), "text_saved": true})
}

// ---- doctor ----------------------------------------------------------------

func scriptDoctor(s *shim) error {
	fs := s.flags("doctor")
	most := fs.Float64("budget-usd", 0, "")
	seed := fs.String("seed", "", "")
	fs.Bool("dry-run", false, "")
	fs.Bool("last", false, "")
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	raw, err := s.real("doctor", "--json", "--dry-run")
	if err != nil {
		return err
	}
	var plan obj
	if err := json.Unmarshal(raw, &plan); err != nil {
		return err
	}
	if worst, _ := plan["worst_case_usd"].(float64); *most > 0 && *most < worst {
		return codedError{"budget", fmt.Sprintf("the worst case is $%.2f, over the $%.2f budget; nothing was sent", worst, *most)}
	}
	if err := s.work(7 * time.Second); err != nil {
		return err
	}
	recs, err := s.records()
	if err != nil {
		return err
	}
	var jobs []seededJob
	for _, r := range recs {
		if j, err := jobOf(r); err == nil {
			jobs = append(jobs, j)
		}
	}
	at := s.now().UTC().Truncate(time.Second)
	rep := demoDoctor(jobs, at)
	if planned, ok := plan["seed"].(string); ok {
		rep.Seed = planned
	}
	if *seed != "" {
		rep.Seed = *seed
	}
	if err := writeDoctorReport(s.l, rep); err != nil {
		return err
	}
	if err := chargeLLM(s.ctx, s.l, at, 0.19); err != nil {
		return err
	}
	plan["sent"], plan["seed"], plan["report"], plan["result"] = true, rep.Seed, doctorPath(s.l, at)+".md", rep
	return s.emit(plan)
}

// ---- draft and suggest -----------------------------------------------------

type draftJob struct {
	Company string `json:"company"`
	Title   string `json:"title"`
}

// demoEssay answers an open question from the invented bank.
func demoEssay(question string, j draftJob, attempt int) string {
	who := j.Company
	if who == "" {
		who = "your team"
	}
	q := strings.ToLower(question)
	var options []string
	switch {
	case strings.Contains(q, "why"):
		options = []string{
			"I want to work at " + who + " because the posting says plainly what the job is. For four years I have run a platform for forty engineers, and the work I am proudest of was making it smaller. I would like to do that again with people who write their decisions down.",
			"The posting reads like it was written by someone who does the work, and that is the team I look for. At Marrowgate Post I cut the time from merge to production from 47 minutes to 9. I would bring the same patience to " + who + ".",
		}
	case strings.Contains(q, "improve"):
		options = []string{"I would start by watching three people use it and writing down where they stop. My guess is the first ten minutes: that is where most tools ask for too much. Then I would fix one thing, measure it, and tell everyone what I got wrong."}
	default:
		options = []string{
			"At Marrowgate Post I moved 63 services onto one Terraform layout and retired four hand-built clusters. The hard part was agreeing on what to delete, so I wrote a page for each cluster that said who still needed it and why. Most pages ended up empty, and that settled it.",
			"I turned 31 recurring pages into tests, and the rota went from nine alerts a week to two. Each test came from a real incident, so nobody had to be persuaded that it mattered.",
		}
	}
	return options[max(0, attempt)%len(options)]
}

func scriptDraft(s *shim) error {
	if _, err := s.parse(s.flags("draft"), 0, 0); err != nil {
		return err
	}
	var req struct {
		Question string   `json:"question"`
		Job      draftJob `json:"job"`
		Attempt  int      `json:"attempt"`
	}
	if err := s.input(&req); err != nil {
		return err
	}
	if strings.TrimSpace(req.Question) == "" {
		return codedError{"bad_request", "the request has no question"}
	}
	if err := s.work(2500 * time.Millisecond); err != nil {
		return err
	}
	if err := chargeLLM(s.ctx, s.l, s.now(), 0.012); err != nil {
		return err
	}
	res := obj{"draft": demoEssay(req.Question, req.Job, req.Attempt), "model": demoTriageModel, "evidence_items": 5}
	if req.Job.Company != "" {
		res["company_check"] = "named"
	}
	return s.emit(res)
}

func scriptSuggest(s *shim) error {
	if _, err := s.parse(s.flags("suggest"), 0, 0); err != nil {
		return err
	}
	var req struct {
		Job    draftJob `json:"job"`
		Fields []struct {
			ID      string   `json:"id"`
			Kind    string   `json:"kind"`
			Label   string   `json:"label"`
			Options []string `json:"options"`
		} `json:"fields"`
	}
	if err := s.input(&req); err != nil {
		return err
	}
	if len(req.Fields) == 0 {
		return codedError{"bad_request", "the request has no fields"}
	}
	if err := s.work(3 * time.Second); err != nil {
		return err
	}
	fields := []obj{}
	for i, f := range req.Fields {
		o := obj{"id": f.ID}
		switch {
		case len(f.Options) > 0, !strings.Contains(f.Kind, "area") && !strings.HasSuffix(strings.TrimSpace(f.Label), "?"):
			// A demo does not guess a fact or a choice for the applicant.
			o["status"], o["reason"] = "manual", "only you can answer this one"
		default:
			o["status"], o["category"], o["answer_kind"] = "drafted", "essay", "essay"
			o["backend"], o["model"], o["evidence_items"] = decisionBackend, demoTriageModel, 5
			o["draft"] = demoEssay(f.Label, req.Job, i)
		}
		fields = append(fields, o)
	}
	if err := chargeLLM(s.ctx, s.l, s.now(), 0.014); err != nil {
		return err
	}
	return s.emit(obj{"fields": fields})
}

// ---- contacts --------------------------------------------------------------

// contactsFile stands in for the owner's own contact bank, which another
// program keeps.
func (l layout) contactsFile() string { return filepath.Join(l.state(), "demo-contacts.json") }

func scriptContacts(s *shim) error {
	if _, err := s.parse(s.flags("contacts"), 0, 0); err != nil {
		return err
	}
	var req struct {
		Op    string `json:"op"`
		Key   string `json:"key"`
		Text  string `json:"text"`
		Label string `json:"label"`
		Items []struct {
			Key  string `json:"key"`
			Text string `json:"text"`
		} `json:"items"`
	}
	if err := s.input(&req); err != nil {
		return err
	}
	kept := map[string]string{"email": demoEmail, "phone": demoPhone, "website": demoSite}
	raw, err := os.ReadFile(s.l.contactsFile())
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &kept); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	save := func() error {
		raw, err := json.Marshal(kept, json.Deterministic(true))
		if err != nil {
			return err
		}
		return atomicfile.Write(s.l.contactsFile(), raw)
	}
	switch req.Op {
	case "list":
		keys := []string{}
		for k := range kept {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return s.emit(obj{"keys": keys})
	case "get":
		text, ok := kept[req.Key]
		if !ok {
			return codedError{"E_NOT_FOUND", "that contact answer is not stored"}
		}
		return s.emit(obj{"key": req.Key, "text": text})
	case "put":
		if req.Key == "" || req.Text == "" {
			return codedError{"E_BAD_REQUEST", "a contact answer needs a key and a text"}
		}
		kept[req.Key] = req.Text
		if err := save(); err != nil {
			return err
		}
		return s.emit(obj{"stored": true})
	case "import":
		stored := []string{}
		for _, it := range req.Items {
			if it.Key != "" && it.Text != "" {
				kept[it.Key] = it.Text
				stored = append(stored, it.Key)
			}
		}
		if err := save(); err != nil {
			return err
		}
		return s.emit(obj{"stored": stored})
	case "choose":
		if err := s.work(time.Second); err != nil {
			return err
		}
		label := strings.ToLower(req.Label)
		for _, k := range []string{"email", "phone", "website"} {
			if text, ok := kept[k]; ok && strings.Contains(label, k) {
				return s.emit(obj{"status": "ok", "key": k, "text": text, "review": true})
			}
		}
		return s.emit(obj{"status": "not_run", "note": "no contact answer fits this question", "code": "no_match", "failure_scope": "model"})
	}
	return codedError{"E_BAD_REQUEST", fmt.Sprintf("unknown contacts op %q", clip(req.Op, 40))}
}

// ---- config models --catalog -----------------------------------------------

func scriptModelCatalog(s *shim) error {
	fs := s.flags("config models")
	provider := fs.String("catalog", "", "")
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	if err := s.work(1200 * time.Millisecond); err != nil {
		return err
	}
	model := func(id, label string, in, out, window int) obj {
		return obj{"id": id, "label": label, "input_nano_usd_per_token": in, "output_nano_usd_per_token": out, "context_window": window}
	}
	lists := map[string][]obj{
		"anthropic": {model("claude-opus-5-6", "Claude Opus 5.6", 4000, 20000, 1000000), model("claude-sonnet-5-6", "Claude Sonnet 5.6", 2000, 10000, 1000000), model("claude-opus-5-5", "Claude Opus 5.5", 4000, 20000, 1000000), model("claude-sonnet-5-5", "Claude Sonnet 5.5", 2000, 10000, 1000000), model("claude-haiku-5-5", "Claude Haiku 5.5", 500, 2500, 200000)},
		"gemini":    {model("gemini-4-hydrogen", "Gemini 4 Hydrogen", 1500, 7500, 1000000), model("gemini-3.8-flash", "Gemini 3.8 Flash", 1500, 7500, 1000000)},
		"openrouter": {model("google/gemini-decision-2", "Gemini Decision 2", 300, 1200, 256000), model("demo/quiet-heron-1", "Quiet Heron 1", 150, 600, 128000),
			model("demo/long-otter-2", "Long Otter 2", 900, 3600, 400000)},
	}
	list, ok := lists[*provider]
	if !ok {
		return codedError{"not_found", fmt.Sprintf("the demo has no model list for %q", clip(*provider, 60))}
	}
	return s.emit(obj{"provider": *provider, "models": list})
}

// ---- jobs ingest -----------------------------------------------------------

func scriptIngest(s *shim) error {
	if _, err := s.parse(s.flags("jobs ingest"), 0, 0); err != nil {
		return err
	}
	var req struct {
		SaveSearch bool `json:"save_search"`
		Jobs       []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"jobs"`
	}
	if err := s.input(&req); err != nil {
		return err
	}
	recs, err := s.records()
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, r := range recs {
		known[r.Posting.URL] = true
	}
	queued, dup := 0, 0
	rejected := []obj{}
	for i, j := range req.Jobs {
		switch {
		case strings.TrimSpace(j.Title) == "" || !strings.HasPrefix(j.URL, "https://"):
			rejected = append(rejected, obj{"index": i, "reason": "a job needs a title and an https link"})
		case known[j.URL]:
			dup++
		default:
			known[j.URL] = true
			queued++
		}
	}
	search := "not_requested"
	if req.SaveSearch {
		search = "unsupported"
	}
	return s.emit(obj{"queued": queued, "duplicates": dup, "rejected": rejected, "search": obj{"status": search}, "analysis": "next_run"})
}

// ---- answers ---------------------------------------------------------------

type similarParams struct {
	Texts   []string `json:"texts"`
	MinCos  *float64 `json:"min_cos"`
	Split   *int     `json:"split"`
	Private bool     `json:"private"`
}

type similarPair struct {
	A    int     `json:"a"`
	B    int     `json:"b"`
	Cos  float64 `json:"cos"`
	Tier string  `json:"tier"`
}

const maxSimilarTexts = 2000

// similar pairs texts by the words they share. The real one compares meanings
// with a local model, which a demo does not load.
func similar(p similarParams) (obj, error) {
	if len(p.Texts) > maxSimilarTexts {
		return nil, codedError{"bad_request", fmt.Sprintf("%d texts, over %d", len(p.Texts), maxSimilarTexts)}
	}
	words := make([]map[string]bool, len(p.Texts))
	for i, t := range p.Texts {
		words[i] = map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
			if !slices.Contains([]string{"the", "a", "of", "to", "do", "you", "your", "url", "profile", "please", "is"}, w) {
				words[i][w] = true
			}
		}
	}
	least := 0.6
	if p.MinCos != nil {
		least = *p.MinCos
	}
	pairs := []similarPair{}
	for a := range words {
		for b := a + 1; b < len(words); b++ {
			if p.Split != nil && (a < *p.Split) == (b < *p.Split) {
				continue
			}
			same := 0
			for w := range words[a] {
				if words[b][w] {
					same++
				}
			}
			if same == 0 {
				continue
			}
			cos := math.Round(1000*float64(same)/math.Sqrt(float64(len(words[a])*len(words[b])))) / 1000
			if cos < least {
				continue
			}
			tier := "possible"
			if cos >= 0.85 {
				tier = "likely"
			}
			pairs = append(pairs, similarPair{a, b, cos, tier})
		}
	}
	slices.SortStableFunc(pairs, func(x, y similarPair) int {
		if x.Cos > y.Cos {
			return -1
		} else if x.Cos < y.Cos {
			return 1
		}
		return 0
	})
	res := obj{"available": true, "model": "demo", "pairs": pairs}
	if len(pairs) > 500 {
		res["pairs"], res["truncated"] = pairs[:500], len(pairs)-500
	}
	if p.Split != nil {
		res["split"] = *p.Split
	}
	if p.Private {
		res["private"] = true
	}
	return res, nil
}

func scriptSimilar(s *shim) error {
	fs := s.flags("answers similar")
	fs.Duration("timeout", 0, "")
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	var p similarParams
	if err := s.input(&p); err != nil {
		return err
	}
	res, err := similar(p)
	if err != nil {
		return err
	}
	return s.emit(res)
}

// scriptAnswersServe answers one request a line until stdin ends.
func scriptAnswersServe(s *shim) error {
	fs := s.flags("answers serve")
	timeout := fs.Duration("timeout", 30*time.Second, "")
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	lines := make(chan []byte)
	ended := make(chan error, 1)
	go func() {
		in := bufio.NewScanner(s.in)
		in.Buffer(make([]byte, 64<<10), maxShimInput)
		for in.Scan() {
			select {
			case lines <- bytes.Clone(in.Bytes()):
			case <-s.ctx.Done():
				return
			}
		}
		ended <- in.Err()
	}()
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case err := <-ended:
			return err
		case line := <-lines:
			if err := s.emit(answerLine(line, *timeout)); err != nil {
				return err
			}
		}
	}
}

func answerLine(line []byte, timeout time.Duration) obj {
	var req struct {
		ID     string         `json:"id"`
		Op     string         `json:"op"`
		Params jsontext.Value `json:"params"`
	}
	fail := func(code, msg string) obj {
		return obj{"id": req.ID, "ok": false, "error": obj{"code": code, "message": msg}}
	}
	if err := json.Unmarshal(line, &req); err != nil {
		return fail("E_BAD_REQUEST", "the request does not read")
	}
	switch req.Op {
	case "hello":
		return obj{"id": req.ID, "ok": true, "result": obj{"protocol": 1, "ops": []string{"hello", "similar"}, "op_limits": obj{"similar": obj{"deadline_ms": timeout.Milliseconds()}},
			"idle_exit_ms": 120000, "max_line": maxShimInput}}
	case "similar":
		var p similarParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail("E_BAD_REQUEST", "the params do not read")
		}
		res, err := similar(p)
		if err != nil {
			return fail("E_BAD_REQUEST", err.Error())
		}
		return obj{"id": req.ID, "ok": true, "result": res, "warm": true}
	}
	return fail("E_UNKNOWN_OP", fmt.Sprintf("unknown op %q", clip(req.Op, 40)))
}
