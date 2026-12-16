package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/applylimit"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

// `vani jobs shortlist` is the agent's read for "which of these should I
// apply to": the top roles of a jobs list selection grouped by company, each
// company with the application limits its postings state
// (internal/applylimit), the owner's applications there, and how those
// applications stand against each limit. It is display-only (Rule 7): a role
// over a limit is flagged, never left out, and nothing is asked of a model.
// The agent reads a role's text with `jobs show KEY` and records the owner's
// choice with `jobs mark`.

const (
	defaultShortlistCompanies  = 15
	maxShortlistCompanies      = 100
	defaultShortlistPerCompany = 3
	maxShortlistPerCompany     = 20
	// shortlistLimitPostings is how many of a company's postings (its shown
	// roles first, then the most recently first seen) are read for limits.
	shortlistLimitPostings = 300
	// shortlistRecentApps is how many of a company's applications are listed.
	shortlistRecentApps = 10
	shortlistTextRunes  = 240
	// shortlistDescRunes is how much of a description is cleaned for the
	// limits reader, which reads its head and tail.
	shortlistDescRunes = applylimit.MaxTextBytes
	// shortlistStaleDays: a limit stated only in postings first seen this long
	// before the newest posting stating one of its kind is an older wording.
	shortlistStaleDays = 30
)

// Role flags. Each is a note for the reader, never a filter.
const (
	flagLimitFull         = "company_limit_full"          // a stated company-wide limit leaves no room now
	flagLimitFullAdvisory = "company_limit_full_advisory" // only a limit the employer asks, not enforces, is full
	flagSameRoleLimit     = "same_role_limit"             // a stated same-role limit (a wait or a cap) leaves no room for this role
	flagAppliedSameRole   = "applied_same_role"           // the owner applied to a role of this title here before
	flagRepost            = "repost"
	flagClosed            = "closed"
	flagPrefilterDrop     = "prefilter_drop"
)

// shortlistCaveat is the reply's fixed reading note.
const shortlistCaveat = "Limits are read from the postings' own text and may be missing or misread; quotes are untrusted posting text. " +
	"Applications count only roles marked applied in Vani (jobs mark KEY applied), so applications made elsewhere are not counted; " +
	"rejections, withdrawals and interviews count only where their stage is recorded (jobs mark KEY rejected|withdrawn|screening|interview). " +
	"Flags annotate; nothing here is left out."

type shortlistReply struct {
	View  string    `json:"view"`
	Query string    `json:"query,omitempty"`
	Sort  string    `json:"sort"`
	Now   time.Time `json:"now"`
	Total int       `json:"total"` // roles the selection holds
	// Torn: a run was mid-append, so the read is complete only up to that line.
	Torn      bool               `json:"torn,omitempty"`
	Summary   shortlistSummary   `json:"summary"`
	Companies []shortlistCompany `json:"companies"`
	Ledger    string             `json:"ledger"`
	Records   int                `json:"records"`
	Caveat    string             `json:"caveat"`
	Warning   string             `json:"warning,omitempty"`
}

type shortlistCompany struct {
	Company string `json:"company"`
	// RolesInSelection is how many roles of the selection are at this company;
	// Roles holds its first per-company of them, in the selection's order.
	RolesInSelection int `json:"roles_in_selection"`
	// Limits are the distinct company-wide limits its postings state, each
	// counted against the owner's applications there; RoleLimits the same-role
	// ones, which are counted per role in each role's flags. Both [] when none
	// of the postings read states one, which is not the same as the employer
	// having none.
	Limits     []shortlistLimit     `json:"limits"`
	RoleLimits []shortlistRoleLimit `json:"role_limits"`
	// PostingsRead is how many of its postings were read for limits.
	PostingsRead int `json:"postings_read"`
	// Full: a firm company-wide limit leaves no room now; FullUntil is when
	// the last of them frees (zero when one never does by time).
	Full      bool      `json:"full,omitempty"`
	FullUntil time.Time `json:"full_until,omitzero"`
	// Applications is how many of its roles the owner applied to, at any age;
	// Recent lists the newest of them.
	Applications int             `json:"applications"`
	Recent       []shortlistApp  `json:"recent_applications,omitempty"`
	Roles        []shortlistRole `json:"roles"`
}

// shortlistSummary counts the companies listed, for a first read.
type shortlistSummary struct {
	Companies    int `json:"companies"`
	WithLimits   int `json:"with_limits"`   // states at least one limit
	NoneStated   int `json:"none_stated"`   // no limit in the postings read: unknown, not none
	Full         int `json:"full"`          // a firm company-wide limit leaves no room now
	FullAdvisory int `json:"full_advisory"` // only a limit the employer asks for is full
	RolesFlagged int `json:"roles_flagged"` // roles shown with a company or same-role limit flag
}

// statedLimit is one limit as the postings read state it.
type statedLimit struct {
	applylimit.Limit
	// Postings is how many of the postings read state it; Newest is when the
	// newest of them was first seen.
	Postings int       `json:"postings"`
	Newest   time.Time `json:"newest_posting,omitzero"`
	// Superseded: stated only in postings first seen more than
	// shortlistStaleDays before the newest posting that states a limit of its
	// kind and scope, so most likely an older wording. It sets no flag.
	Superseded bool `json:"superseded,omitempty"`
}

// shortlistLimit is a company-wide limit counted against the applications.
type shortlistLimit struct {
	applylimit.Budget
	Postings   int       `json:"postings"`
	Newest     time.Time `json:"newest_posting,omitzero"`
	Superseded bool      `json:"superseded,omitempty"`
}

// shortlistRoleLimit is a same-role limit, counted per role.
type shortlistRoleLimit = statedLimit

type shortlistApp struct {
	Key   posting.Key `json:"key"`
	Title string      `json:"title"`
	At    time.Time   `json:"at"`
	Stage string      `json:"stage,omitempty"`
}

type shortlistRole struct {
	Key         posting.Key `json:"key"`
	Title       string      `json:"title"`
	Where       string      `json:"where,omitempty"`
	URL         string      `json:"url,omitempty"`
	Fit         string      `json:"fit,omitempty"`
	Rank        *float64    `json:"rank,omitempty"`
	Priority    float64     `json:"priority"`
	AgeDays     *int        `json:"age_days,omitempty"`
	Pay         string      `json:"pay,omitempty"`
	Similar     int         `json:"similar,omitempty"`
	Explanation string      `json:"explanation,omitempty"`
	Missing     string      `json:"missing,omitempty"`
	Flags       []string    `json:"flags,omitempty"`
	// CooldownUntil is when a same-role limit lets this role be applied to
	// again; zero with same_role_limit when it does not free by time.
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
}

func (e *env) jobsShortlist(args []string) error {
	fs := e.newFlags("jobs shortlist")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	var o jobsOpts
	addSelectFlags(fs, &o)
	// A closed role cannot be applied to: left out unless --open=false.
	o.Open = true
	fs.Lookup("open").DefValue = "true"
	fs.StringVar(&o.Sort, "sort", "default", "default, priority, relevance, fresh, company or salary, as jobs list")
	companies := fs.Int("companies", defaultShortlistCompanies, fmt.Sprintf("at most this many companies (1-%d)", maxShortlistCompanies))
	perCompany := fs.Int("per-company", defaultShortlistPerCompany, fmt.Sprintf("at most this many roles per company (1-%d)", maxShortlistPerCompany))
	if err := parse(fs, args); err != nil {
		return err
	}
	var out shortlistReply
	err := func() error {
		switch {
		case *companies < 1 || *companies > maxShortlistCompanies:
			return usagef("jobs shortlist: --companies must be 1-%d", maxShortlistCompanies)
		case *perCompany < 1 || *perCompany > maxShortlistPerCompany:
			return usagef("jobs shortlist: --per-company must be 1-%d", maxShortlistPerCompany)
		}
		if err := o.check("jobs shortlist", true); err != nil {
			return err
		}
		rd, in, err := e.jobsView(o.HalfLife)
		if err != nil {
			return err
		}
		ix := in.same.index()
		groupOf := shortlistGroupOf(ix)
		list, groups := jobview.BuildGroups(rd.snap, rd.m, &o.Opts, in, in.info, listKeywords, *companies, *perCompany, groupOf)
		if err := in.facts.err(); err != nil {
			return err
		}
		limits, read, err := e.shortlistLimits(groups, groupOf)
		if err != nil {
			return err
		}
		out = shortlistReply{View: list.View, Query: list.Query, Sort: list.Sort, Now: in.now, Total: list.Total, Torn: list.Torn,
			Companies: []shortlistCompany{}, Ledger: filepath.Join(e.stateDir, "ledger"),
			Records: len(rd.snap.Records), Caveat: shortlistCaveat, Warning: list.Insight.Warning}
		for _, g := range groups {
			c := shortlistFor(g.Jobs, limits[g.ID], read[g.ID], ix, rd.m, in.now, o.more.Currency)
			c.RolesInSelection = g.Total
			out.Companies = append(out.Companies, c)
		}
		out.Summary = summarize(out.Companies)
		return nil
	}()
	return e.reply(*asJSON, out, err, func() { e.printShortlist(out) })
}

// shortlistGroupOf groups postings by company identity as samecompany
// gathers applications (a board's domain, or the folded name), so a company
// listed under two spellings is one entry whose limits count every
// application there. A posting with no identity groups by its name's text.
func shortlistGroupOf(ix *samecompany.Index) func(posting.Key, string) string {
	return func(k posting.Key, company string) string {
		if id := ix.Company(k, company); id != "" {
			return id
		}
		return "name:" + companyKey(company)
	}
}

// shortlistLimits reads the limits the shown companies' postings state: each
// company's shown roles and its most recently first-seen postings, at most
// shortlistLimitPostings, with their text loaded for this read only. It
// returns, per group id, the distinct limits and how many postings were read.
func (e *env) shortlistLimits(groups []jobview.Group, groupOf func(posting.Key, string) string) (map[string][]statedLimit, map[string]int, error) {
	shown := map[string][]posting.Key{}
	for _, g := range groups {
		for _, j := range g.Jobs {
			shown[g.ID] = append(shown[g.ID], j.Key)
		}
	}
	limits, read := map[string][]statedLimit{}, map[string]int{}
	if len(shown) == 0 {
		return limits, read, nil
	}
	scope := func(lean ledger.Snapshot) func(ledger.Record) bool {
		pick := shortlistPostings(lean.Records, shown, groupOf)
		return func(r ledger.Record) bool { return pick[r.Key] }
	}
	snap, _, err := e.jobsStateFor(scope)
	if err != nil {
		return nil, nil, err
	}
	pick := shortlistPostings(snap.Records, shown, groupOf)
	for _, r := range snap.Records {
		if !pick[r.Key] || r.BodyEvicted {
			continue
		}
		id := groupOf(r.Key, r.Posting.Company)
		read[id]++
		for _, l := range applylimit.Find(jobview.CleanText(r.Posting.Description, shortlistDescRunes, true)) {
			i := slices.IndexFunc(limits[id], func(s statedLimit) bool { return s.Same(l) })
			if i < 0 {
				limits[id] = append(limits[id], statedLimit{Limit: l})
				i = len(limits[id]) - 1
			}
			s := &limits[id][i]
			s.Postings++
			if r.FirstSeen.After(s.Newest) {
				s.Newest = r.FirstSeen
			}
		}
	}
	for _, ls := range limits {
		markSuperseded(ls)
	}
	return limits, read, nil
}

// shortlistPostings picks the postings read for limits: per group in shown,
// its shown keys, then its other postings by first seen, newest first (then
// by key), up to shortlistLimitPostings in all.
func shortlistPostings(recs []ledger.Record, shown map[string][]posting.Key, groupOf func(posting.Key, string) string) map[posting.Key]bool {
	pick := map[posting.Key]bool{}
	byGroup := map[string][]ledger.Record{}
	for _, r := range recs {
		id := groupOf(r.Key, r.Posting.Company)
		if _, ok := shown[id]; ok {
			byGroup[id] = append(byGroup[id], r)
		}
	}
	for id, keys := range shown {
		n := 0
		for _, key := range keys {
			if n < shortlistLimitPostings && !pick[key] {
				pick[key] = true
				n++
			}
		}
		rs := byGroup[id]
		slices.SortFunc(rs, func(a, b ledger.Record) int {
			if c := b.FirstSeen.Compare(a.FirstSeen); c != 0 {
				return c
			}
			return strings.Compare(string(a.Key), string(b.Key))
		})
		for _, r := range rs {
			if n == shortlistLimitPostings {
				break
			}
			if !pick[r.Key] {
				pick[r.Key] = true
				n++
			}
		}
	}
	return pick
}

// markSuperseded marks each limit stated only in postings first seen more
// than shortlistStaleDays before the newest posting stating a limit of its
// kind and scope: an employer that changed its wording keeps old postings up.
func markSuperseded(ls []statedLimit) {
	type kindScope struct {
		k applylimit.Kind
		s applylimit.Scope
	}
	newest := map[kindScope]time.Time{}
	for _, l := range ls {
		if k := (kindScope{l.Kind, l.Scope}); l.Newest.After(newest[k]) {
			newest[k] = l.Newest
		}
	}
	for i := range ls {
		n := newest[kindScope{ls[i].Kind, ls[i].Scope}]
		ls[i].Superseded = ls[i].Newest.Before(n.Add(-shortlistStaleDays * 24 * time.Hour))
	}
}

// applicationsOf is prior as the limits count it, with each application's
// recorded stage: closed when rejected or withdrawn, rejected at the
// rejection's date, advanced when it reached screening or later. Only the
// latest stage change has a date, so an application that reached interview
// and was then rejected counts as advanced at the rejection: later, never
// earlier, than the interview.
func applicationsOf(prior []samecompany.Prior, m map[posting.Key]marks.Entry) []applylimit.Application {
	out := make([]applylimit.Application, len(prior))
	for i, p := range prior {
		e := m[p.Key]
		a := applylimit.Application{At: p.At, Closed: e.Stage.Terminal()}
		if e.Stage == marks.StageRejected {
			a.Rejected = e.StageAt
		}
		if e.Furthest != marks.StageNone {
			a.Advanced = e.StageAt
		}
		out[i] = a
	}
	return out
}

// shortlistFor is one company's entry: its roles g, the limits its postings
// state counted against the owner's applications there, and each role's flags.
func shortlistFor(g []jobview.Job, stated []statedLimit, read int, ix *samecompany.Index, m map[posting.Key]marks.Entry, now time.Time, cur string) shortlistCompany {
	c := shortlistCompany{Company: g[0].Company, Limits: []shortlistLimit{}, RoleLimits: []shortlistRoleLimit{},
		PostingsRead: read, Roles: []shortlistRole{}}
	_, prior := ix.Applications(g[0].Key, g[0].Company)
	apps := applicationsOf(prior, m)
	c.Applications = len(prior)
	for i, a := range prior {
		if i == shortlistRecentApps {
			break
		}
		c.Recent = append(c.Recent, shortlistApp{Key: a.Key, Title: oneLine(a.Title, shortlistTextRunes), At: a.At, Stage: string(m[a.Key].Stage)})
	}
	advisoryFull := false
	var firm []applylimit.Budget // the firm, current company-wide limits that leave no room
	for _, s := range stated {
		if s.Scope == applylimit.Role {
			c.RoleLimits = append(c.RoleLimits, s)
			continue
		}
		b := applylimit.Against(s.Limit, apps, now)
		c.Limits = append(c.Limits, shortlistLimit{Budget: b, Postings: s.Postings, Newest: s.Newest, Superseded: s.Superseded})
		switch {
		case !b.Full() || s.Superseded:
		case s.Advisory:
			advisoryFull = true
		default:
			firm = append(firm, b)
		}
	}
	// Full until the last firm limit frees; a cap with no window frees when an
	// application closes, not by time, so then there is no date.
	c.Full = len(firm) > 0
	for _, b := range firm {
		if b.FreesAt.IsZero() {
			c.FullUntil = time.Time{}
			break
		}
		c.FullUntil = maxTime(c.FullUntil, b.FreesAt)
	}
	for _, j := range g {
		c.Roles = append(c.Roles, shortlistRoleOf(j, prior, apps, c.RoleLimits, c.Full, advisoryFull && !c.Full, now, cur))
	}
	return c
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func shortlistRoleOf(j jobview.Job, prior []samecompany.Prior, apps []applylimit.Application, roleLimits []shortlistRoleLimit, full, advisoryFull bool, now time.Time, cur string) shortlistRole {
	r := shortlistRole{Key: j.Key, Title: oneLine(j.Title, shortlistTextRunes), Where: whereText(j), URL: j.URL, Fit: jobview.FitOf(j),
		Rank: j.Rank, Priority: j.Priority, AgeDays: j.AgeDays, Pay: payNote(j, cur), Similar: j.Similar,
		Explanation: oneLine(j.Explanation, shortlistTextRunes), Missing: oneLine(j.Missing, shortlistTextRunes)}
	if full {
		r.Flags = append(r.Flags, flagLimitFull)
	} else if advisoryFull {
		r.Flags = append(r.Flags, flagLimitFullAdvisory)
	}
	var same []applylimit.Application
	for i, p := range prior {
		if p.Key != j.Key && samecompany.SameRole(p.Title, j.Title) {
			same = append(same, apps[i])
		}
	}
	held := false
	for _, l := range roleLimits {
		if l.Superseded {
			continue
		}
		if b := applylimit.Against(l.Limit, same, now); b.Full() {
			held = true
			r.CooldownUntil = maxTime(r.CooldownUntil, b.FreesAt)
		}
	}
	if held {
		r.Flags = append(r.Flags, flagSameRoleLimit)
	} else if len(same) > 0 {
		r.Flags = append(r.Flags, flagAppliedSameRole)
	}
	if j.Repost != nil {
		r.Flags = append(r.Flags, flagRepost)
	}
	if j.Closed {
		r.Flags = append(r.Flags, flagClosed)
	}
	if j.PrefilterDrop != "" {
		r.Flags = append(r.Flags, flagPrefilterDrop)
	}
	return r
}

// summarize counts the companies listed.
func summarize(cs []shortlistCompany) shortlistSummary {
	s := shortlistSummary{Companies: len(cs)}
	for _, c := range cs {
		if len(c.Limits)+len(c.RoleLimits) == 0 {
			s.NoneStated++
		} else {
			s.WithLimits++
		}
		if c.Full {
			s.Full++
		}
		for _, r := range c.Roles {
			if slices.Contains(r.Flags, flagLimitFullAdvisory) {
				s.FullAdvisory++
				break
			}
		}
		for _, r := range c.Roles {
			if slices.ContainsFunc(r.Flags, func(f string) bool { return f == flagLimitFull || f == flagSameRoleLimit }) {
				s.RolesFlagged++
			}
		}
	}
	return s
}

func (e *env) printShortlist(out shortlistReply) {
	for _, c := range out.Companies {
		fmt.Fprintf(e.stdout, "%s  (%d role(s) here; applied %d", c.Company, c.RolesInSelection, c.Applications)
		if c.Full {
			_, _ = fmt.Fprint(e.stdout, "; FULL")
			if !c.FullUntil.IsZero() {
				fmt.Fprintf(e.stdout, " until %s", c.FullUntil.Format(time.DateOnly))
			}
		}
		fmt.Fprintln(e.stdout, ")")
		if len(c.Limits)+len(c.RoleLimits) == 0 {
			fmt.Fprintf(e.stdout, "  limits: none stated in %d posting(s) read\n", c.PostingsRead)
		}
		for _, l := range c.Limits {
			fmt.Fprintf(e.stdout, "  limit: %s\n", limitLine(l.Limit, &l.Budget, l.Superseded))
		}
		for _, l := range c.RoleLimits {
			fmt.Fprintf(e.stdout, "  limit: %s\n", limitLine(l.Limit, nil, l.Superseded))
		}
		for _, r := range c.Roles {
			rank := "  -"
			if r.Rank != nil {
				rank = fmt.Sprintf("%3.0f", *r.Rank)
			}
			flags := ""
			if len(r.Flags) > 0 {
				flags = "  [" + strings.Join(r.Flags, ", ") + "]"
			}
			fmt.Fprintf(e.stdout, "  %s  %5.1f  %-11s  %s%s  %s\n", rank, r.Priority, orDash(r.Fit), r.Title, flags, r.Key)
		}
	}
	s := out.Summary
	fmt.Fprintf(e.stdout, "%s: %d companies of %d roles; %d state a limit (%d full), %d state none\n",
		out.View, s.Companies, out.Total, s.WithLimits, s.Full, s.NoneStated)
	if out.Torn {
		fmt.Fprintln(e.stdout, "note: a run was writing the ledger; the read is complete up to its last whole line")
	}
	if out.Warning != "" {
		fmt.Fprintf(e.stdout, "note: %s\n", out.Warning)
	}
}

// limitLine words one limit for the text reply, with its count when b is
// set (a company-wide limit).
func limitLine(l applylimit.Limit, b *applylimit.Budget, superseded bool) string {
	var s string
	switch {
	case l.Kind == applylimit.Cooldown:
		s = fmt.Sprintf("wait %dd after %s", l.WindowDays, map[applylimit.From]string{
			applylimit.FromRejection: "a rejection", applylimit.FromInterview: "an interview or assessment"}[l.From])
		if l.From == applylimit.FromApplication || l.From == "" {
			s = fmt.Sprintf("wait %dd after an application", l.WindowDays)
		}
		if l.Scope == applylimit.Role {
			s += ", to reapply to the same role"
		}
	case l.WindowDays == 0:
		s = fmt.Sprintf("%d applications at a time", l.Max)
	default:
		s = fmt.Sprintf("%d per %dd", l.Max, l.WindowDays)
	}
	if l.Kind == applylimit.Cap && l.Scope == applylimit.Role {
		s += " to the same role"
	}
	if b != nil {
		if b.Left != nil {
			s += fmt.Sprintf(" (used %d, %d left)", b.Used, *b.Left)
		} else if b.Used > 0 {
			s += fmt.Sprintf(" (running for %d application(s))", b.Used)
		}
		if !b.FreesAt.IsZero() {
			s += ", frees " + b.FreesAt.Format(time.DateOnly)
		}
	}
	if l.ActiveOnly {
		s += ", counts open applications only"
	}
	if l.Advisory {
		s += ", asked, not enforced"
	}
	if superseded {
		s += ", superseded by a newer wording"
	}
	return s + ": \"" + l.Quote + "\""
}
