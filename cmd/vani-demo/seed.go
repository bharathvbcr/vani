package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdreasons"
	"github.com/bharathvbcr/Vani/internal/doctor"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/track"
)

const (
	day              = 24 * time.Hour
	slotRoleFit      = "role_fit"
	demoResumeModel  = config.ResumeModel
	demoTriageModel  = "claude-sonnet-5-5"
	decisionBackend  = "openrouter"
	deadBoardToken   = "demo-thistledown"
	deadBoardCompany = "Thistledown Freight"
	lastRunAgo       = 130 * time.Minute
	targetSummary    = "Senior platform, infrastructure or distributed systems roles at small product companies. Go, Rust, Kubernetes and PostgreSQL. Remote in the United States, or hybrid in Seattle or Austin."
	motivationNotes  = "I like small teams that write things down.\nI would rather delete a system than add one.\nI care about tools that people use without thinking about them."
)

// seeder fills an empty root. Every date is counted back from now, so a demo
// made next month is as fresh as one made today.
type seeder struct {
	l    layout
	now  time.Time
	jobs []seededJob
}

type seededJob struct {
	demoJob
	posting posting.Posting
	first   time.Time
}

func (l layout) seeded() bool {
	st, err := os.Lstat(l.config())
	return err == nil && st.Mode().IsRegular()
}

// seed writes everything, the config last: a root with a config is a whole one.
func seed(ctx context.Context, l layout, now time.Time) error {
	s := &seeder{l: l, now: now.UTC().Truncate(time.Second)}
	for i, j := range demoJobs {
		first := s.now.Add(-time.Duration(j.Age * float64(day)))
		p, err := j.posting(i+1, first)
		if err != nil {
			return fmt.Errorf("seed: job %d: %w", i+1, err)
		}
		s.jobs = append(s.jobs, seededJob{j, p, first})
	}
	for _, step := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"ledger", s.ledger}, {"marks", s.marks}, {"readings", s.readings}, {"resumes", s.resumes}, {"letters", s.letters},
		{"labels", s.labels}, {"runs", s.runs}, {"spend", s.spend}, {"doctor", s.doctorReport}, {"words", s.words}, {"browsers", s.browsers},
		{"store", s.store}, {"config", s.config},
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("seed %s: %w", step.name, err)
		}
	}
	return nil
}

// triageAnnotations is what a triage pass leaves on a posting.
func (j demoJob) triageAnnotations(p posting.Posting) map[string]string {
	r, pl := roles[j.Role], places[j.Place]
	a := map[string]string{
		ledger.AnnTriageDescSHA256: posting.RawSHA256(p.Description), ledger.AnnTriageTitleSHA256: posting.RawSHA256(p.Title),
		ledger.AnnTriageLocationSHA256: posting.RawSHA256(p.Location), ledger.AnnDescHash: p.DescriptionHash(),
	}
	for slot, v := range map[string]struct {
		value string
		p     float64
	}{slotRoleFit: {j.Fit, j.P}, "sponsorship": {j.Sponsor, 0.95}, "work_mode": {pl.Mode, 0.97}, "seniority": {r.Seniority, 0.93}} {
		pre := ledger.AnnTriagePrefix + slot
		a[pre] = v.value
		a[pre+ledger.AnnTriageSuffixReading] = "answered"
		a[pre+ledger.AnnTriageSuffixBackend] = decisionBackend
		a[pre+ledger.AnnTriageSuffixP] = strconv.FormatFloat(v.p, 'g', -1, 64)
	}
	c := companies[j.Company]
	if c.LCA != "" {
		a[ledger.AnnLCA] = c.LCA
	}
	if c.Preferred {
		a[ledger.AnnEmployer] = "on the demo's preferred list"
	}
	if j.Status == posting.Unsure {
		a[ledger.AnnTriageUnsure] = "role_fit read below the bar"
	}
	return a
}

func (j demoJob) scoreAnnotations() map[string]string {
	rank := j.Coverage
	if companies[j.Company].Preferred {
		rank = min(100, rank+ledger.EmployerRankBoost)
	}
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	return map[string]string{ledger.AnnRank: f(rank), ledger.AnnCoverage: f(j.Coverage), ledger.AnnMissing: j.Missing, ledger.AnnBlocks: "9"}
}

// events is the life of the posting up to its status.
func (j demoJob) events(p posting.Posting, first time.Time) []ledger.Event {
	at := first
	ev := func(st posting.Status, a map[string]string, reason string) ledger.Event {
		e := ledger.Event{V: 1, At: at, Key: p.Key, Status: st, Annotations: a, Reason: reason}
		at = at.Add(20 * time.Second)
		return e
	}
	live := ev(posting.Live, nil, "")
	live.Posting, live.SeenAt = &p, first
	out := []ledger.Event{live}
	if j.Fit == "" {
		return out
	}
	triage := j.triageAnnotations(p)
	switch j.Status {
	case posting.Unsure:
		return append(out, ev(posting.Unsure, triage, "role_fit below the bar"))
	case posting.Dropped:
		return append(out, ev(posting.Dropped, triage, "drop rule: role_fit="+j.Fit))
	}
	out = append(out, ev(posting.Triaged, triage, ""))
	if j.Status == posting.Triaged {
		return out
	}
	out = append(out, ev(posting.Scored, j.scoreAnnotations(), ""))
	if j.Status == posting.Scored {
		return out
	}
	out = append(out, ev(posting.Explained, map[string]string{ledger.AnnExplanation: j.reasons()}, ""))
	if j.Status == posting.Digested || j.Status == posting.Dead {
		out = append(out, ev(posting.Digested, nil, ""))
	}
	return out
}

func (s *seeder) lastRun() time.Time { return s.now.Add(-lastRunAgo) }

func (s *seeder) ledger(ctx context.Context) error {
	f, err := ledger.Open(filepath.Join(s.l.state(), "ledger"))
	if err != nil {
		return err
	}
	var evs []ledger.Event
	for _, j := range s.jobs {
		own := j.events(j.posting, j.first)
		last := own[len(own)-1]
		if j.Status == posting.Dead {
			gone := j.first.Add(time.Duration(0.7 * j.Age * float64(day)))
			own = append(own, ledger.Event{V: 1, At: gone, Key: j.posting.Key, Status: posting.Dead, Reason: "no longer listed"})
		} else {
			// The newest run saw it on its board.
			own = append(own, ledger.Event{V: 1, At: s.lastRun(), SeenAt: s.lastRun(), Key: j.posting.Key, Status: last.Status})
		}
		evs = append(evs, own...)
	}
	slices.SortStableFunc(evs, func(a, b ledger.Event) int { return a.At.Compare(b.At) })
	return errors.Join(f.AppendBatch(ctx, evs), f.Close())
}

func (s *seeder) ago(days float64) time.Time { return s.now.Add(-time.Duration(days * float64(day))) }

func (s *seeder) marks(context.Context) error {
	dir := marks.Dir(s.l.state())
	jobs := slices.DeleteFunc(slices.Clone(s.jobs), func(j seededJob) bool { return j.Mark == "" })
	slices.SortStableFunc(jobs, func(a, b seededJob) int { return cmp.Compare(b.MarkedAgo, a.MarkedAgo) })
	for _, j := range jobs {
		at := s.ago(j.MarkedAgo)
		var err error
		if j.Mark == string(marks.Applied) {
			used := 0
			if v, ok := seededVersions[string(roles[j.Role].Title)+"@"+companies[j.Company].Name]; ok {
				used = v
			}
			_, err = marks.SetApplied(dir, j.posting.Key, used, at)
		} else {
			_, err = marks.SetMark(dir, j.posting.Key, marks.Mark(j.Mark), at)
		}
		if err != nil {
			return err
		}
		if j.Note != "" {
			if _, err := marks.SetNote(dir, j.posting.Key, j.Note, at.Add(time.Hour)); err != nil {
				return err
			}
		}
		for i, st := range stagePath(marks.Stage(j.Stage)) {
			if _, err := marks.SetStage(dir, j.posting.Key, st, at.Add(time.Duration(i+1)*30*time.Hour)); err != nil {
				return err
			}
		}
	}
	return nil
}

// stagePath is how an application gets to st.
func stagePath(st marks.Stage) []marks.Stage {
	path := []marks.Stage{marks.StageScreening, marks.StageInterview, marks.StageOffer}
	switch st {
	case marks.StageNone:
		return nil
	case marks.StageRejected, marks.StageWithdrawn:
		return []marks.Stage{marks.StageScreening, st}
	}
	return path[:slices.Index(path, st)+1]
}

// readings is one owner-asked re-triage, so the detail pane has one to show.
func (s *seeder) readings(context.Context) error {
	j := s.jobs[11]
	return manualtriage.Set(manualtriage.Dir(s.l.state()), newReading(j.demoJob, j.posting, s.ago(1)))
}

// newReading is a second model's reading of j: the same facts, and one step
// more sure of the fit.
func newReading(j demoJob, p posting.Posting, at time.Time) manualtriage.Reading {
	up := map[string]string{adjacent: partial, partial: strong, offLevel: adjacent, "": partial}
	fit := j.Fit
	if v, ok := up[fit]; ok {
		fit = v
	}
	sponsor := j.Sponsor
	if sponsor == "" {
		sponsor = unstated
	}
	return manualtriage.Reading{Key: p.Key, Model: demoTriageModel, At: at, Text: manualtriage.TextSHA256(p), Prompt: manualtriage.PromptSHA256("demo"),
		Slots: map[string]string{slotRoleFit: fit, "sponsorship": sponsor, "work_mode": places[j.Place].Mode, "seniority": roles[j.Role].Seniority}}
}

// seededVersions is which resume version each seeded application went out with.
var seededVersions = map[string]int{
	"Senior Software Engineer, Developer Tools@Tidewatt": 2,
	"Staff Infrastructure Engineer@Moonbarrow Labs":      1,
	"Senior Platform Engineer@Osprelle Maps":             1,
}

func (s *seeder) resumes(ctx context.Context) error {
	st, err := resumestore.Open(s.l.state())
	if err != nil {
		return err
	}
	save := func(j seededJob, at time.Time, m resumestore.Meta, sel selection) error {
		st.Now = func() time.Time { return at }
		m, pdf, err := completeVersion(m, sel)
		if err != nil {
			return err
		}
		_, _, err = st.Save(ctx, string(j.posting.Key), m, pdf)
		return err
	}
	for _, j := range s.jobs {
		words := roles[j.Role].Skills
		at := s.ago(j.MarkedAgo + 0.5)
		first := resumestore.Meta{Source: "tailored", Model: demoResumeModel, Cost: resumestore.Cost{USD: 0.23, Complete: true, Turns: 2}}
		used, applied := seededVersions[roles[j.Role].Title+"@"+companies[j.Company].Name]
		applied = applied && j.Mark == "applied"
		if !applied && !(j.Mark == "saved" && j.Company == 9) {
			continue
		}
		sel := tailor(words, nil)
		if err := save(j, at, first, sel); err != nil {
			return err
		}
		if used == 1 {
			if _, err := st.Use(ctx, string(j.posting.Key), 1); err != nil {
				return err
			}
			continue
		}
		// The owner swapped one bullet by hand, then asked for a redraft.
		edited := selection{Sections: slices.Clone(sel.Sections), Keywords: sel.Keywords}
		edited.Sections[0] = selSection{Title: summarySection, Bullets: []string{"sum-platform", "sum-writing"}}
		if err := save(j, at.Add(2*time.Hour), resumestore.Meta{Source: "edited", Parent: 1}, edited); err != nil {
			return err
		}
		redraft := resumestore.Meta{Source: "tailored", Parent: 2, Model: demoResumeModel, Cost: resumestore.Cost{USD: 0.19, Complete: true, Turns: 1},
			Instruction: "Lead with developer tools", Lock: []string{summarySection}}
		again := tailor(words, map[string]bool{"mg-terraform": true, "lw-ledger": true})
		again.Sections[0] = edited.Sections[0]
		if err := save(j, at.Add(3*time.Hour), redraft, again); err != nil {
			return err
		}
		if used == 0 {
			continue
		}
		if _, err := st.Use(ctx, string(j.posting.Key), used); err != nil {
			return err
		}
	}
	return nil
}

// completeVersion fills in what a fitted build records about its page.
func completeVersion(m resumestore.Meta, sel selection) (resumestore.Meta, []byte, error) {
	raw, err := sel.raw()
	if err != nil {
		return m, nil, err
	}
	m.Selection, m.Keywords, m.Pages = []byte(jsontext.Value(raw)), sel.Keywords, 1
	m.Bullets, m.FitLines = sel.refs()
	m.Prints = resumePrints()
	m.Checks = resumestore.Checks{Eligibility: "current", Lint: "passed", Fit: "passed", Figures: "verified"}
	if m.Source == "tailored" {
		m.Notes = []string{"The page has room for one more line."}
	}
	return m, sel.pdf(), nil
}

func (s *seeder) letters(ctx context.Context) error {
	st, err := letterstore.Open(s.l.state())
	if err != nil {
		return err
	}
	for _, i := range []int{20, 24} {
		j := s.jobs[i]
		st.Now = func() time.Time { return s.ago(j.MarkedAgo + 0.3) }
		m, err := st.Save(ctx, string(j.posting.Key), letterText(j.posting.Company, j.posting.Title), "named", letterPDF(j.posting.Company, j.posting.Title))
		if err != nil {
			return err
		}
		if j.Mark == "applied" {
			if _, err := st.Use(ctx, string(j.posting.Key), m.Version); err != nil {
				return err
			}
		}
	}
	return nil
}

// labels are earlier audit answers, so agreement and readiness have something
// to count.
func (s *seeder) labels(context.Context) error {
	st, err := eval.NewStore(filepath.Join(s.l.state(), "eval", "labels"), filepath.Join(s.l.state(), "eval", "text"))
	if err != nil {
		return err
	}
	n := 0
	for _, j := range s.jobs {
		if j.Fit == "" || j.Mark == "" && j.Status != posting.Dropped {
			continue
		}
		l := map[string]string{eval.WouldApply: "yes"}
		switch j.Fit {
		case offDomain:
			l[eval.WouldApply], l[eval.WouldApplyReason] = "no", "domain"
		case offLevel:
			l[eval.WouldApply], l[eval.WouldApplyReason] = "no", "level"
		case adjacent:
			l[eval.WouldApply], l[eval.WouldApplyReason] = "maybe", "domain"
		}
		n++
		if n > 12 {
			break
		}
		if err := st.Put(eval.Entry{Key: j.posting.Key, Labels: l, Source: eval.SourceManual, LabeledAt: s.ago(8 - 0.4*float64(n))}); err != nil {
			return err
		}
	}
	return nil
}

// boards is the watchlist, with one board that has moved away.
func boards() []sources.Board {
	var out []sources.Board
	for _, c := range boardCompanies() {
		out = append(out, sources.Board{ATS: c.ATS, Token: c.Token, Company: c.Name})
	}
	return append(out, sources.Board{ATS: posting.Greenhouse, Token: deadBoardToken, Company: deadBoardCompany})
}

func (s *seeder) statusCounts() map[string]int {
	counts := map[string]int{}
	for _, j := range s.jobs {
		counts[string(j.Status)]++
	}
	return counts
}

func ptr[T any](v T) *T { return &v }

func runID(start time.Time, pid int) string {
	return start.UTC().Format("20060102T150405.000Z") + "-" + strconv.Itoa(pid)
}

// boardsRead is a run's board report: every board read but the dead one.
func boardsRead(added map[string]int) *boardsReport {
	perBoard := map[string]int{}
	for _, j := range demoJobs {
		if j.Status != posting.Dead {
			perBoard[companies[j.Company].Token]++
		}
	}
	rep := &boardsReport{Items: []boardReport{}}
	total := 0
	for _, b := range boards() {
		rep.Configured++
		item := boardReport{ATS: string(b.ATS), Token: b.Token, Company: b.Company}
		if b.Token == deadBoardToken {
			rep.Failed++
			item.Outcome, item.Error = "failed", "boards-api.greenhouse.io answered 404: no board has this token"
		} else {
			n := perBoard[b.Token] + added[b.Token]
			rep.Read++
			rep.Listed += n
			total += added[b.Token]
			item.Outcome, item.Listed = "read", ptr(n)
			item.Reconcile = &reconcile{New: added[b.Token], Unchanged: n - added[b.Token], Open: n}
		}
		rep.Items = append(rep.Items, item)
	}
	rep.Added = ptr(total)
	return rep
}

func (s *seeder) runs(context.Context) error {
	counts := s.statusCounts()
	const history = 14
	for i := history - 1; i >= 0; i-- {
		start := s.lastRun().Add(-time.Duration(i) * day).Add(-time.Duration(170+7*i) * time.Second)
		pid := 41000 + 37*i
		added := map[string]int{companies[i%len(companies)].Token: 1 + i%3, companies[(i+4)%len(companies)].Token: 1}
		if i == 0 {
			added = map[string]int{"demo-tidewatt": 1, "demo-zephyrine": 1, "demo-pinemoss": 1, "demo-osprelle": 1, "demo-quillfin": 1}
		}
		r := runRecord{V: 1, ID: runID(start, pid), PID: pid, StartedAt: start, FinishedAt: start.Add(time.Duration(170+7*i) * time.Second), Outcome: "ok",
			Trigger: "schedule", Boards: boardsRead(added), DigestRoles: ptr(12 + i%5), CountsBefore: counts, CountsAfter: counts,
			Advance: &pipeline.AdvanceReport{Eligible: 9 + i%4, Limit: 300, Workers: 4, Attempted: 9 + i%4}, NearDup: &nearDup{Records: 61, Examined: 9}, Exclusions: &exclusions{Dropped: i % 2}}
		switch i {
		case 4:
			r.Outcome, r.Stage, r.DigestRoles, r.Advance = "failed", "pipeline", nil, nil
			r.Error = "the decision model did not answer: openrouter.ai: connection reset (3 tries)"
		case 8:
			r.Outcome, r.Stage, r.Trigger, r.DigestRoles = "cancelled", "pipeline", "manual", nil
		case 6:
			r.Trigger, r.Options = "manual", &runOptions{Advance: 25, NoDigest: true}
			r.DigestRoles = nil
		}
		if err := writeRun(s.l, r, runLogText(r), i == 0); err != nil {
			return err
		}
	}
	return nil
}

// writeRun stores a finished run as vani does: its own log, its history file
// and, for the newest, last.json.
func writeRun(l layout, r runRecord, log string, newest bool) error {
	dir := filepath.Join(l.state(), "runs")
	if err := os.MkdirAll(filepath.Join(dir, "history"), 0o700); err != nil {
		return err
	}
	r.Log = filepath.Join(dir, "history", r.ID+".log")
	raw, err := json.Marshal(r, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := atomicfile.Write(r.Log, []byte(log)); err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "history", r.ID+".json"), raw); err != nil {
		return err
	}
	if !newest {
		return nil
	}
	return atomicfile.Write(filepath.Join(dir, "last.json"), raw)
}

// runLogText is the log lines vani prints for such a run.
func runLogText(r runRecord) string {
	var b strings.Builder
	at := r.StartedAt
	line := func(format string, a ...any) {
		fmt.Fprintf(&b, "%s %s\n", at.Format("2006/01/02 15:04:05"), fmt.Sprintf(format, a...))
		at = at.Add(4 * time.Second)
	}
	line("run %s started (%s)", r.ID, r.Trigger)
	for _, it := range r.Boards.Items {
		if it.Outcome == "read" {
			line("%s:%s: %d listed, %d new", it.ATS, it.Token, *it.Listed, it.Reconcile.New)
		} else {
			line("%s:%s: %s: %s", it.ATS, it.Token, it.Outcome, it.Error)
		}
	}
	if r.Advance != nil {
		line("advance: %d of %d tried", r.Advance.Attempted, r.Advance.Eligible)
	}
	if r.Error != "" {
		line("vani: %s", r.Error)
	}
	line("run finished: %s", r.Outcome)
	return b.String()
}

func (s *seeder) spend(ctx context.Context) error {
	dir := filepath.Join(s.l.state(), "budget")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	type spendFile struct {
		Version int                           `json:"version"`
		Days    map[string]map[string]float64 `json:"days"`
	}
	for name, usd := range map[string]float64{"jev.json": 0.0612, "jev-notes.json": 0.0184} {
		f := spendFile{Version: 1, Days: map[string]map[string]float64{}}
		for i := range 14 {
			f.Days[s.ago(float64(i)).Format("2006-01-02")] = map[string]float64{"jev": usd * float64(10+i%4) / 10}
		}
		raw, err := json.Marshal(f, jsontext.WithIndent("  "), json.Deterministic(true))
		if err != nil {
			return err
		}
		if err := atomicfile.Write(filepath.Join(dir, name), raw); err != nil {
			return err
		}
	}
	return chargeLLM(ctx, s.l, s.now, 0.42)
}

// chargeLLM records usd against today's language-model cap in Manvi's own
// ledger format, through its own package.
func chargeLLM(ctx context.Context, l layout, now time.Time, usd float64) error {
	path := filepath.Join(l.state(), "budget", "llm-"+now.UTC().Format("2006-01-02")+".json")
	led, err := budget.Open(ctx, path, 1000*1e9)
	if err != nil {
		return err
	}
	nano := int64(usd * 1e9)
	id, err := led.Reserve(ctx, budget.ReserveRequest{Provider: "anthropic", Model: demoResumeModel, AmountNanoUSD: nano})
	if err != nil {
		return err
	}
	if err := led.TransportResult(ctx, id, transport.AttemptResult{State: transport.AttemptAccepted, Status: 200}, false); err != nil {
		return err
	}
	_, err = led.Settle(ctx, budget.SettleRequest{AttemptID: id, ChargeNanoUSD: nano})
	return err
}

func (s *seeder) doctorReport(context.Context) error {
	return writeDoctorReport(s.l, demoDoctor(s.jobs, s.ago(6)))
}

// demoDoctor is a doctor report on the dropped jobs and the dead board.
func demoDoctor(jobs []seededJob, at time.Time) doctor.Report {
	rep := doctor.Report{At: at, Model: demoResumeModel, Through: at.Add(-3 * time.Hour), Seed: "demo", Boards: doctor.Part{Asked: 1, Answered: 1},
		Logs: doctor.LogDigest{Lines: []doctor.LogLine{}, Unreadable: []string{}, TailOnlyFor: []string{}, LogsRead: 14}}
	board := string(posting.Greenhouse) + ":" + deadBoardToken
	rep.BoardFinds = []doctor.BoardFinding{{Board: board, Verdict: doctor.VerdictLoudFailure, Confidence: "high",
		Evidence: "404 in every one of the last 14 runs", NextStep: "The company may have moved to another board. Look at its careers page, or remove the search."}}
	rep.Signals = []doctor.BoardSignal{{Board: board, Company: deadBoardCompany, Signals: []string{doctor.SigChronicFailure, doctor.SigFailingNow}, Runs: 14, Failures: 14,
		LastError: "boards-api.greenhouse.io answered 404"}}
	pools := map[string]int{}
	for _, j := range jobs {
		if j.Status != posting.Dropped {
			continue
		}
		key, stratum := string(j.posting.Key), "dropped:model:"+slotRoleFit
		f := doctor.DropFinding{Key: key, Verdict: doctor.DropCorrect, Cause: "role_fit", Why: "The role is outside the target."}
		if roles[j.Role].Seniority == "manager" && j.Company == 4 {
			f = doctor.DropFinding{Key: key, Verdict: doctor.DropWrong, Cause: "seniority", Why: "The text says half the time is hands-on platform work, which the target asks for."}
		}
		rep.DropFinds = append(rep.DropFinds, f)
		rep.Sampled = append(rep.Sampled, doctor.SampledDrop{Key: key, Stratum: stratum, Company: j.posting.Company, Title: j.posting.Title})
		pools[stratum]++
	}
	rep.Drops = doctor.Part{Asked: len(rep.Sampled), Answered: len(rep.Sampled), Patterns: []doctor.Pattern{{Title: "Manager titles that are half engineering",
		Detail: "One dropped manager role describes hands-on platform work.", Refs: []string{}, Fix: "Let role_fit decide when the text names hands-on work."}}}
	for name, n := range pools {
		rep.Strata = append(rep.Strata, doctor.Stratum{Name: name, Pool: n, Taken: n})
	}
	slices.SortFunc(rep.Strata, func(a, b doctor.Stratum) int { return strings.Compare(a.Name, b.Name) })
	return rep
}

func doctorPath(l layout, at time.Time) string {
	return filepath.Join(l.state(), "doctor", at.UTC().Format("20060102T150405Z"))
}

// sentDrops is the report's sample as the Markdown writer wants it.
func sentDrops(rep doctor.Report) []doctor.DropCase {
	var out []doctor.DropCase
	for _, d := range rep.Sampled {
		out = append(out, doctor.DropCase{Key: d.Key, Stratum: d.Stratum, Company: d.Company, Title: d.Title})
	}
	return out
}

func writeDoctorReport(l layout, rep doctor.Report) error {
	base := doctorPath(l, rep.At)
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(rep, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := atomicfile.Write(base+".json", raw); err != nil {
		return err
	}
	return atomicfile.Write(base+".md", []byte(doctor.Markdown(rep, sentDrops(rep))))
}

// browsers is Chrome as the Browsers pane looks for it: the folder it keeps profiles in.
// Connecting then writes the app's one file there, in the demo's home.
func (s *seeder) browsers(context.Context) error {
	return os.MkdirAll(filepath.Join(s.l.home(), "Library", "Application Support", "Google", "Chrome"), 0o700)
}

// words is the list that keeps the applicant's name out of a prompt; the
// settings page says when it is missing.
func (s *seeder) words(context.Context) error {
	dir := filepath.Join(s.l.state(), "tracks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, track.WordsFile), []byte("# invented\n"+demoName+"\n"+demoEmail+"\nMarrowgate Post\nLanternway Freight\n"))
}

func demoCatalog() jdreasons.Catalog {
	return jdreasons.Catalog{Version: jdreasons.Version, TargetSHA256: jdreasons.TargetHash(targetSummary), DraftedBy: demoResumeModel,
		Fit:   []jdreasons.Item{{ID: "platform", Label: "Platform work close to what you did last", Description: "Deploys, clusters and internal tools."}},
		Gap:   []jdreasons.Item{{ID: "frontend", Label: "Mostly front-end work", Description: "The posting is about user interfaces."}},
		Check: []jdreasons.Item{{ID: "sponsorship", Label: "Whether they sponsor visas", Description: "The posting does not say."}}}
}

func demoConfig() config.Config {
	c := config.Default()
	c.Watchlist = boards()
	hosts := []string{"openrouter.ai", "api.anthropic.com"}
	for _, b := range c.Watchlist {
		hosts = append(hosts, config.BoardHosts(b)...)
	}
	slices.Sort(hosts)
	c.AllowedHosts = slices.Compact(hosts)
	c.LLM = config.LLM{Provider: "anthropic", Model: demoResumeModel, TriageModel: demoTriageModel, InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}
	c.Decide.DailyUSD.LLM = 3
	c.TargetSummary, c.MotivationNotes = targetSummary, motivationNotes
	c.DropRules = []config.DropRule{{Slot: slotRoleFit, Values: []string{offDomain, offLevel}, MinOpenRouterProb: config.MinDropOpenRouterProb, MinLappiScore: config.MinDropLappiScore}}
	c.Exclude = config.Exclude{Titles: []string{"account executive", "intern"}, Companies: []string{"Gadwall Staffing"}}
	return c
}

func (s *seeder) config(context.Context) error {
	if err := jdreasons.Write(filepath.Join(s.l.state(), jdreasons.FileName), demoCatalog(), true); err != nil {
		return err
	}
	return config.Create(s.l.config(), demoConfig())
}
