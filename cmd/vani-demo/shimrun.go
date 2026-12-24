package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// The scripted run: it lists the boards of the real config, finds a few invented
// postings, reads and scores what waits, and leaves the same record, progress and
// ledger rows a real run leaves. The app reads them through the real vani.

func runFlags(fs *flag.FlagSet) *runOptions {
	o := &runOptions{}
	fs.IntVar(&o.Advance, "advance", 0, "")
	fs.IntVar(&o.Workers, "workers", 0, "")
	fs.Var((*stringList)(&o.Boards), "board", "")
	comma := func(to *[]string) func(string) error {
		return func(v string) error {
			for part := range strings.SplitSeq(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					*to = append(*to, part)
				}
			}
			return nil
		}
	}
	fs.Func("company", "", comma(&o.Companies))
	fs.Func("state", "", comma(&o.States))
	fs.Func("area", "", comma(&o.Areas))
	fs.BoolVar(&o.Remote, "remote", false, "")
	fs.BoolVar(&o.OrRemote, "or-remote", false, "")
	fs.BoolVar(&o.ListOnly, "list-only", false, "")
	fs.BoolVar(&o.NoDigest, "no-digest", false, "")
	fs.BoolVar(&o.USFirst, "us-first", false, "")
	return o
}

// covers reports whether the run's scope lets p be advanced.
func (o *runOptions) covers(p posting.Posting) bool {
	if len(o.Companies) > 0 && !slices.ContainsFunc(o.Companies, func(c string) bool { return strings.EqualFold(c, p.Company) }) {
		return false
	}
	where := len(o.States) == 0 && len(o.Areas) == 0
	for _, st := range o.States {
		where = where || strings.HasSuffix(p.Location, ", "+strings.ToUpper(st)) || strings.EqualFold(st, "none") && p.Remote
	}
	for _, a := range o.Areas {
		where = where || strings.Contains(strings.ToLower(p.Location), strings.ToLower(a))
	}
	where = where || o.OrRemote && p.Remote
	return where && (!o.Remote || p.Remote)
}

func scriptRunRequest(s *shim) error {
	fs := s.flags("run-request")
	o := runFlags(fs)
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	if _, err := s.runBoards(o); err != nil {
		return err
	}
	at := s.now().UTC()
	args := []string{"run-once"}
	for _, a := range s.args {
		if a != "--json" && a != "-json" {
			args = append(args, a)
		}
	}
	// The run outlives this command, as the daemon's would. Its output has a
	// file of its own; the run writes its own log.
	cmd := exec.Command(s.l.shim(), args...)
	cmd.Env = shimEnv(s.l)
	if s.fast {
		cmd.Env = append(cmd.Env, "VANI_DEMO_FAST=1")
	}
	cmd.Dir = s.l.root
	cmd.SysProcAttr = ownSession()
	// The run has the root from its first moment, not from when it gets to ask.
	if s.held != nil {
		cmd.ExtraFiles = []*os.File{s.held}
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the run: %w", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Release(); err != nil {
		return err
	}
	return s.emit(obj{"requested_at": at, "options": o, "daemon_pid": pid})
}

// runBoards is the watchlist of the real config, or the boards a run names.
func (s *shim) runBoards(o *runOptions) ([]sources.Board, error) {
	raw, err := os.ReadFile(s.l.config())
	if err != nil {
		return nil, err
	}
	var c struct {
		Watchlist []sources.Board `json:"watchlist"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if len(o.Boards) == 0 {
		return c.Watchlist, nil
	}
	var out []sources.Board
	for _, ref := range o.Boards {
		i := slices.IndexFunc(c.Watchlist, func(b sources.Board) bool { return strings.EqualFold(string(b.ATS)+":"+b.Token, ref) })
		if i < 0 {
			return nil, codedError{"usage", fmt.Sprintf("board selection: %s is not on the watchlist", clip(ref, 100))}
		}
		out = append(out, c.Watchlist[i])
	}
	return out, nil
}

type demoRun struct {
	*shim
	opts   *runOptions
	boards []sources.Board
	rec    runRecord
	log    strings.Builder
	own    bool // the log is this run's to write; false when the app keeps it
	added  map[string]int
}

func scriptRunOnce(s *shim) error {
	fs := s.flags("run-once")
	o := runFlags(fs)
	if _, err := s.parse(fs, 0, 0); err != nil {
		return err
	}
	if o.ListOnly && (o.Advance != 0 || o.Workers != 0 || o.USFirst) {
		return codedError{"usage", "--list-only skips the advance phase"}
	}
	boards, err := s.runBoards(o)
	if err != nil {
		return err
	}
	lctx, cancel := context.WithTimeout(s.ctx, 500*time.Millisecond)
	defer cancel()
	lock, err := filelock.Acquire(lctx, filepath.Join(s.l.state(), "runs", "demo-run.lock"))
	if err != nil {
		return codedError{"busy", "another run is going; wait for it to end"}
	}
	defer func() { _ = lock.Release() }()
	r := &demoRun{shim: s, opts: o, boards: boards, added: map[string]int{}}
	return r.run()
}

func (r *demoRun) dir() string { return filepath.Join(r.l.state(), "runs") }

func (r *demoRun) run() error {
	start := r.now().UTC()
	pid := os.Getpid()
	r.rec = runRecord{V: 1, ID: runID(start, pid), PID: pid, StartedAt: start, Outcome: "running", Trigger: "manual", Options: r.opts}
	if (*r.opts).zero() {
		r.rec.Options = nil
	}
	var err error
	if r.rec.CountsBefore, err = r.counts(); err != nil {
		return err
	}
	if r.rec.Log = r.givenLog(); r.rec.Log == "" {
		r.rec.Log, r.own = filepath.Join(r.dir(), "history", r.rec.ID+".log"), true
	}
	if err := r.saveLast(); err != nil {
		return err
	}
	defer func() { _ = os.Remove(filepath.Join(r.dir(), "progress.json")) }()
	r.note("run %s started (manual)", r.rec.ID)
	runErr := r.phases()
	r.rec.FinishedAt, r.rec.Outcome = r.now().UTC(), "ok"
	switch {
	case r.ctx.Err() != nil:
		r.rec.Outcome = "cancelled"
	case runErr != nil:
		r.rec.Outcome, r.rec.Error = "failed", runErr.Error()
	default:
		r.rec.Stage = ""
	}
	if r.rec.CountsAfter, err = r.counts(); err != nil {
		return errors.Join(runErr, err)
	}
	r.note("run finished: %s", r.rec.Outcome)
	if err := r.finishRecord(); err != nil {
		return errors.Join(runErr, err)
	}
	if runErr != nil || r.ctx.Err() != nil {
		return cmpErr(runErr, codedError{"cancelled", "the run was stopped"})
	}
	if r.json {
		return r.emit(obj{"id": r.rec.ID, "outcome": r.rec.Outcome})
	}
	return nil
}

func cmpErr(a, b error) error {
	if a != nil && !errors.Is(a, context.Canceled) {
		return a
	}
	return b
}

func (o runOptions) zero() bool {
	return o.Advance == 0 && o.Workers == 0 && len(o.Boards)+len(o.Companies)+len(o.States)+len(o.Areas) == 0 &&
		!o.Remote && !o.OrRemote && !o.ListOnly && !o.NoDigest && !o.USFirst
}

// givenLog is the file the app sends this run's output to, once it is sure to be
// one in the run directory.
func (r *demoRun) givenLog() string {
	p := os.Getenv("VANI_RUN_LOG")
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	rel, err := filepath.Rel(r.dir(), filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.Clean(p)
}

func (r *demoRun) note(format string, a ...any) {
	line := r.now().Format("2006/01/02 15:04:05") + " " + fmt.Sprintf(format, a...) + "\n"
	r.log.WriteString(line)
	fmt.Fprint(r.err, line)
}

func (r *demoRun) saveLast() error {
	raw, err := json.Marshal(r.rec, json.Deterministic(true))
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(r.dir(), "last.json"), raw)
}

func (r *demoRun) finishRecord() error {
	raw, err := json.Marshal(r.rec, json.Deterministic(true))
	if err != nil {
		return err
	}
	if r.own {
		if err := atomicfile.Write(r.rec.Log, []byte(r.log.String())); err != nil {
			return err
		}
	}
	return errors.Join(atomicfile.Write(filepath.Join(r.dir(), "history", r.rec.ID+".json"), raw), r.saveLast())
}

func (r *demoRun) counts() (map[string]int, error) {
	recs, err := r.records()
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, x := range recs {
		out[string(x.Status)]++
	}
	return out, nil
}

func (r *demoRun) progress(p runProgress) error {
	p.V, p.PID, p.ID, p.At = 1, r.rec.PID, r.rec.ID, r.now().UTC()
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(r.dir(), "progress.json"), raw)
}

// step shows a stage for a while.
func (r *demoRun) step(p runProgress, d time.Duration) error {
	if err := r.progress(p); err != nil {
		return err
	}
	return r.work(d)
}

func (r *demoRun) phases() error {
	r.rec.Stage = "list"
	for _, st := range []string{"starting", "preparing"} {
		if err := r.step(runProgress{Stage: st}, 300*time.Millisecond); err != nil {
			return err
		}
	}
	if err := r.listBoards(); err != nil {
		return err
	}
	for _, st := range []string{"near_dup", "exclusions", "logos"} {
		if err := r.step(runProgress{Stage: st}, 300*time.Millisecond); err != nil {
			return err
		}
	}
	recs, err := r.records()
	if err != nil {
		return err
	}
	r.rec.NearDup, r.rec.Exclusions = &nearDup{Records: len(recs), Examined: *r.rec.Boards.Added}, &exclusions{}
	if !r.opts.ListOnly {
		r.rec.Stage = "pipeline"
		if err := r.advance(recs); err != nil {
			return err
		}
	}
	if r.opts.NoDigest || r.opts.ListOnly {
		return nil
	}
	r.rec.Stage = "digest"
	return r.digest()
}

// listBoards reads each board in turn. The dead board fails; the others may
// bring a posting.
func (r *demoRun) listBoards() error {
	recs, err := r.records()
	if err != nil {
		return err
	}
	open := map[string][]ledger.Record{}
	known := map[posting.Key]bool{}
	for _, x := range recs {
		known[x.Key] = true
		if x.Status == posting.Dead {
			continue
		}
		if i := slices.IndexFunc(companies, func(c company) bool { return c.Name == x.Posting.Company }); i >= 0 {
			open[companies[i].Token] = append(open[companies[i].Token], x)
		}
	}
	rep := &boardsReport{Configured: len(r.boards), Items: []boardReport{}, Added: ptr(0)}
	r.rec.Boards = rep
	found := 0
	for i, b := range r.boards {
		p := runProgress{Stage: "listing", Phase: "listing", Index: i + 1, Total: len(r.boards), Done: i, Read: rep.Read, Failed: rep.Failed, Listed: rep.Listed, Added: ptr(*rep.Added),
			ATS: string(b.ATS), Token: b.Token, Company: b.Company, InFlight: 1}
		if err := r.step(p, 260*time.Millisecond); err != nil {
			return err
		}
		item := boardReport{ATS: string(b.ATS), Token: b.Token, Company: b.Company, Outcome: "read"}
		c := slices.IndexFunc(companies, func(c company) bool { return c.Token == b.Token })
		switch {
		case b.Token == deadBoardToken:
			item.Outcome, item.Error = "failed", "boards-api.greenhouse.io answered 404: no board has this token"
			rep.Failed++
			r.note("%s:%s: %s", b.ATS, b.Token, item.Error)
		default:
			var evs []ledger.Event
			now := r.now().UTC()
			for _, x := range open[b.Token] {
				evs = append(evs, ledger.Event{V: 1, At: now, SeenAt: now, Key: x.Key, Status: x.Status})
			}
			fresh := 0
			for n, a := range arrivals {
				if a.Company != c || found >= 3 {
					continue
				}
				po, err := a.posting(len(demoJobs)+n+1, now)
				if err != nil {
					return err
				}
				if known[po.Key] {
					continue
				}
				a.Status = posting.Live
				evs = append(evs, ledger.Event{V: 1, At: now, SeenAt: now, Key: po.Key, Status: posting.Live, Posting: &po})
				fresh++
				found++
			}
			p.Phase = "reconciling"
			if err := r.step(p, 60*time.Millisecond); err != nil {
				return err
			}
			if err := r.append(evs); err != nil {
				return err
			}
			listed := len(open[b.Token]) + fresh
			item.Listed, item.Reconcile = ptr(listed), &reconcile{New: fresh, Unchanged: len(open[b.Token]), Open: listed}
			rep.Read++
			rep.Listed += listed
			*rep.Added += fresh
			r.note("%s:%s: %d listed, %d new", b.ATS, b.Token, listed, fresh)
		}
		rep.Items = append(rep.Items, item)
		p.Phase, p.Outcome, p.Done, p.Read, p.Failed, p.Listed, p.Added, p.InFlight = "done", item.Outcome, i+1, rep.Read, rep.Failed, rep.Listed, ptr(*rep.Added), 0
		if err := r.step(p, 60*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

func (r *demoRun) append(evs []ledger.Event) error {
	if len(evs) == 0 {
		return nil
	}
	f, err := ledger.Open(filepath.Join(r.l.state(), "ledger"))
	if err != nil {
		return err
	}
	return errors.Join(f.AppendBatch(r.ctx, evs), f.Close())
}

// judged is what the decision model makes of a waiting posting: the reading
// written for it, or one from how much of the role the applicant has done.
func judged(j demoJob) demoJob {
	for _, a := range arrivals {
		if a.Company == j.Company && a.Role == j.Role && a.Place == j.Place {
			a.Status = posting.Explained
			return a
		}
	}
	known, missing := 0, []string{}
	for _, sk := range roles[j.Role].Skills {
		has := false
		for _, e := range resumeEntries {
			has = has || slices.ContainsFunc(e.Bullets, func(b bankBullet) bool { return b.score([]string{sk}) > 0 })
		}
		if has {
			known++
		} else {
			missing = append(missing, sk)
		}
	}
	share := float64(known) / float64(len(roles[j.Role].Skills))
	j.Coverage = math.Round(40 + 45*share)
	j.Missing, j.Sponsor, j.P, j.Fit = strings.Join(append(missing, "domain experience (weak)"), "; "), unstated, 0.78, partial
	if companies[j.Company].LCA != "" && companies[j.Company].Preferred {
		j.Sponsor = sponsors
	}
	if share >= 1 && roles[j.Role].Seniority == "senior" {
		j.Fit, j.P = strong, 0.9
	}
	j.Status = posting.Explained
	return j
}

func (r *demoRun) advance(recs []ledger.Record) error {
	var todo []seededJob
	for _, x := range recs {
		if x.Status != posting.Live || !r.opts.covers(x.Posting) {
			continue
		}
		if j, err := jobOf(x); err == nil {
			todo = append(todo, j)
		}
	}
	if r.opts.USFirst {
		slices.SortStableFunc(todo, func(a, b seededJob) int {
			ca, cb := strings.Contains(a.posting.Location, "Canada"), strings.Contains(b.posting.Location, "Canada")
			switch {
			case ca == cb:
				return 0
			case cb:
				return -1
			}
			return 1
		})
	}
	limit, workers := r.opts.Advance, r.opts.Workers
	if limit == 0 {
		limit = 300
	}
	if workers == 0 {
		workers = 4
	}
	rep := &pipeline.AdvanceReport{Eligible: len(todo), Limit: limit, Workers: workers}
	r.rec.Advance = rep
	n := min(limit, len(todo))
	for i := 0; ; i++ {
		p := runProgress{Stage: "advance", Attempted: i, Limit: limit, Eligible: len(todo), Workers: workers, InFlight: min(workers, n-i)}
		if err := r.step(p, 550*time.Millisecond); err != nil {
			return err
		}
		if i == n {
			break
		}
		j := judged(todo[i].demoJob)
		evs := j.events(todo[i].posting, r.now().UTC())[1:]
		if err := r.append(evs); err != nil {
			return err
		}
		rep.Attempted++
		r.note("%s: %s, coverage %.0f%%", todo[i].posting.Key, j.Fit, j.Coverage)
	}
	r.note("advance: %d of %d tried", rep.Attempted, rep.Eligible)
	return chargeLLM(r.ctx, r.l, r.now(), 0.004*float64(rep.Attempted+1))
}

func (r *demoRun) digest() error {
	if err := r.step(runProgress{Stage: "digest"}, 600*time.Millisecond); err != nil {
		return err
	}
	recs, err := r.records()
	if err != nil {
		return err
	}
	var evs []ledger.Event
	now := r.now().UTC()
	for _, x := range recs {
		if x.Status == posting.Explained {
			evs = append(evs, ledger.Event{V: 1, At: now, Key: x.Key, Status: posting.Digested})
		}
	}
	r.rec.DigestRoles = ptr(len(evs))
	r.note("digest: %d roles", len(evs))
	return r.append(evs)
}
