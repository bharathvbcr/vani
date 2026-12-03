package main

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/applylimit"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// shortlistPolicy is the shape of an employer's stated guidelines: a cap
// across all roles and a same-role wait.
const shortlistPolicy = "Build reliable systems. Please note our application guidelines: Candidates may submit up to 3 total applications " +
	"within a 90 day period across all open roles. If you previously applied for this specific position, please wait 180 days before re-applying."

type shortSeed struct {
	key, company, title, desc string
	firstSeen                 time.Time
	status                    posting.Status
}

func seedShort(t *testing.T, stateDir string, seeds ...shortSeed) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	for _, s := range seeds {
		st := s.status
		if st == "" {
			st = posting.Digested
		}
		desc := s.desc
		if desc == "" {
			desc = "Build things."
		}
		p := posting.Posting{Key: posting.Key(s.key), ATS: "gh", Company: s.company, Title: s.title, Description: desc,
			URL: "https://boards.greenhouse.io/x/jobs/" + strings.ReplaceAll(s.key, ":", "-")}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: s.firstSeen, Key: p.Key, Status: st, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
}

func shortlistJSON(t *testing.T, args ...string) shortlistReply {
	t.Helper()
	o, _ := mustCode(t, 0, append([]string{"jobs", "shortlist", "--json"}, args...)...)
	var out shortlistReply
	if err := jsonv2.Unmarshal([]byte(o), &out); err != nil {
		t.Fatalf("shortlist reply %q: %v", o, err)
	}
	return out
}

func companyNamed(t *testing.T, out shortlistReply, name string) shortlistCompany {
	t.Helper()
	for _, c := range out.Companies {
		if c.Company == name {
			return c
		}
	}
	t.Fatalf("no company %q in %+v", name, out.Companies)
	return shortlistCompany{}
}

func roleKeyed(t *testing.T, c shortlistCompany, key string) shortlistRole {
	t.Helper()
	for _, r := range c.Roles {
		if string(r.Key) == key {
			return r
		}
	}
	t.Fatalf("no role %s in %+v", key, c.Roles)
	return shortlistRole{}
}

func TestJobsShortlistCountsApplicationsAgainstStatedLimits(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state,
		shortSeed{key: "gh:acme:1", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(100)},
		shortSeed{key: "gh:acme:2", company: "Acme", title: "Data Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(100)},
		shortSeed{key: "gh:acme:3", company: "Acme", title: "ML Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(100)},
		shortSeed{key: "gh:acme:9", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(2)},
		shortSeed{key: "gh:acme:8", company: "Acme", title: "Platform Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(3)},
		shortSeed{key: "gh:zenith:1", company: "Zenith", title: "Platform Engineer", firstSeen: sameDaysAgo(1)},
	)
	markAppliedAt(t, state, "gh:acme:1", sameDaysAgo(20))
	markAppliedAt(t, state, "gh:acme:2", sameDaysAgo(60))
	markAppliedAt(t, state, "gh:acme:3", sameDaysAgo(80))

	out := shortlistJSON(t)
	if out.View != "new" || out.Caveat == "" || len(out.Companies) != 2 {
		t.Fatalf("reply %+v", out)
	}
	acme := companyNamed(t, out, "Acme")
	if acme.Applications != 3 || len(acme.Recent) != 3 || acme.Recent[0].Key != "gh:acme:1" {
		t.Fatalf("applications %d recent %+v", acme.Applications, acme.Recent)
	}
	if acme.PostingsRead != 5 {
		t.Errorf("postings read %d, want every Acme posting (5)", acme.PostingsRead)
	}
	if len(acme.Limits) != 1 || len(acme.RoleLimits) != 1 {
		t.Fatalf("limits %+v role limits %+v", acme.Limits, acme.RoleLimits)
	}
	cp, cd := acme.Limits[0], acme.RoleLimits[0]
	if cp.Postings != 5 || cp.Superseded || cd.Postings != 5 {
		t.Fatalf("postings stating: cap %d cooldown %d", cp.Postings, cd.Postings)
	}
	if cp.Kind != applylimit.Cap || cp.Max != 3 || cp.WindowDays != 90 || cp.Used != 3 || cp.Left == nil || *cp.Left != 0 ||
		!cp.FreesAt.Equal(sameDaysAgo(80).Add(90*24*time.Hour)) || !strings.Contains(cp.Quote, "up to 3 total applications") {
		t.Fatalf("cap %+v", cp)
	}
	if cd.Kind != applylimit.Cooldown || cd.Scope != applylimit.Role || cd.WindowDays != 180 {
		t.Fatalf("cooldown %+v", cd)
	}
	if !acme.Full || !acme.FullUntil.Equal(cp.FreesAt) {
		t.Fatalf("full %v until %v", acme.Full, acme.FullUntil)
	}
	// Flagged, never left out: both open Acme roles are listed.
	backend := roleKeyed(t, acme, "gh:acme:9")
	if !slices.Contains(backend.Flags, flagLimitFull) || !slices.Contains(backend.Flags, flagSameRoleLimit) ||
		!backend.CooldownUntil.Equal(sameDaysAgo(20).Add(180*24*time.Hour)) {
		t.Fatalf("backend role %+v", backend)
	}
	platform := roleKeyed(t, acme, "gh:acme:8")
	if !slices.Contains(platform.Flags, flagLimitFull) || slices.Contains(platform.Flags, flagSameRoleLimit) || !platform.CooldownUntil.IsZero() {
		t.Fatalf("platform role %+v", platform)
	}
	z := companyNamed(t, out, "Zenith")
	if len(z.Limits) != 0 || z.Limits == nil || z.RoleLimits == nil || z.PostingsRead != 1 || z.Full || z.Applications != 0 {
		t.Fatalf("zenith %+v", z)
	}
	if r := roleKeyed(t, z, "gh:zenith:1"); len(r.Flags) != 0 {
		t.Fatalf("zenith role flagged: %+v", r)
	}
	if s := out.Summary; s != (shortlistSummary{Companies: 2, WithLimits: 1, NoneStated: 1, Full: 1, RolesFlagged: 2}) {
		t.Fatalf("summary %+v", s)
	}
}

// Room left: no company flag, and an application to the same title long ago
// is named but is past the wait.
func TestJobsShortlistRoomLeftAndAnOldSameRoleApplication(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state,
		shortSeed{key: "gh:acme:1", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(300)},
		shortSeed{key: "gh:acme:9", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(2)},
	)
	markAppliedAt(t, state, "gh:acme:1", sameDaysAgo(200))
	acme := companyNamed(t, shortlistJSON(t), "Acme")
	if acme.Full || acme.Limits[0].Used != 0 || *acme.Limits[0].Left != 3 || !acme.Limits[0].FreesAt.IsZero() {
		t.Fatalf("acme %+v", acme)
	}
	r := roleKeyed(t, acme, "gh:acme:9")
	if !slices.Equal(r.Flags, []string{flagAppliedSameRole}) {
		t.Fatalf("flags %v", r.Flags)
	}
}

func TestJobsShortlistBoundsCompaniesAndRoles(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	var seeds []shortSeed
	for _, co := range []string{"Acme", "Beta", "Gamma"} {
		for _, n := range []string{"1", "2", "3", "4"} {
			seeds = append(seeds, shortSeed{key: "gh:" + strings.ToLower(co) + ":" + n, company: co, title: co + " Role " + n, firstSeen: sameDaysAgo(1)})
		}
	}
	seedShort(t, state, seeds...)
	out := shortlistJSON(t, "--companies", "2", "--per-company", "2")
	if len(out.Companies) != 2 || out.Total != 12 {
		t.Fatalf("companies %d total %d", len(out.Companies), out.Total)
	}
	for _, c := range out.Companies {
		if len(c.Roles) != 2 {
			t.Errorf("%s: %d roles", c.Company, len(c.Roles))
		}
	}
	for _, bad := range [][]string{{"--companies", "0"}, {"--companies", "101"}, {"--per-company", "0"}, {"--per-company", "21"}, {"--view", "pending"}} {
		mustCode(t, exitUsage, append([]string{"jobs", "shortlist", "--json"}, bad...)...)
	}
}

// Only a marked view lists a closed role (a saved one the board took down).
// A company's roles come from the whole selection, not from a page of it:
// its later roles sit below many of another company's, and still fill it.
func TestJobsShortlistFillsACompanyFromTheWholeSelection(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seeds := []shortSeed{{key: "gh:acme:1", company: "Acme", title: "Acme Role 1", firstSeen: sameDaysAgo(1)}}
	for i := range 30 {
		seeds = append(seeds, shortSeed{key: fmt.Sprintf("gh:beta:%d", i), company: "Beta", title: fmt.Sprintf("Beta Role %d", i), firstSeen: sameDaysAgo(2)})
	}
	for i := 2; i <= 5; i++ {
		seeds = append(seeds, shortSeed{key: fmt.Sprintf("gh:acme:%d", i), company: "Acme", title: fmt.Sprintf("Acme Role %d", i), firstSeen: sameDaysAgo(60)})
	}
	seedShort(t, state, seeds...)
	out := shortlistJSON(t, "--companies", "1", "--per-company", "3")
	if len(out.Companies) != 1 {
		t.Fatalf("companies %+v", out.Companies)
	}
	acme := out.Companies[0]
	if acme.Company != "Acme" || acme.RolesInSelection != 5 || len(acme.Roles) != 3 || acme.Roles[0].Key != "gh:acme:1" {
		t.Fatalf("acme: %d in selection, roles %+v", acme.RolesInSelection, acme.Roles)
	}
}

// One employer under two spellings on two boards is one entry, and its limit
// counts the applications made under either.
func TestJobsShortlistOneCompanyUnderTwoSpellings(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state,
		shortSeed{key: "gh:acme:1", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(50)},
		shortSeed{key: "ab:acme:2", company: "ACME, Inc.", title: "Data Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(50)},
		shortSeed{key: "gh:acme:3", company: "Acme", title: "ML Engineer", firstSeen: sameDaysAgo(2)},
		shortSeed{key: "ab:acme:4", company: "ACME, Inc.", title: "Platform Engineer", firstSeen: sameDaysAgo(2)},
	)
	markAppliedAt(t, state, "gh:acme:1", sameDaysAgo(10))
	markAppliedAt(t, state, "ab:acme:2", sameDaysAgo(20))
	out := shortlistJSON(t)
	if len(out.Companies) != 1 {
		t.Fatalf("two entries for one employer: %+v", out.Companies)
	}
	c := out.Companies[0]
	if c.RolesInSelection != 2 || c.Applications != 2 || len(c.Limits) != 1 || c.Limits[0].Used != 2 || *c.Limits[0].Left != 1 {
		t.Fatalf("entry %+v", c)
	}
}

func TestJobsShortlistLeavesClosedRolesOutUnlessAsked(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state,
		shortSeed{key: "gh:acme:1", company: "Acme", title: "Open Role", firstSeen: sameDaysAgo(2)},
		shortSeed{key: "gh:acme:2", company: "Acme", title: "Gone Role", firstSeen: sameDaysAgo(2), status: posting.Dead},
	)
	for _, k := range []string{"gh:acme:1", "gh:acme:2"} {
		if _, err := marks.SetMark(marks.Dir(state), posting.Key(k), marks.Saved, sameDaysAgo(1)); err != nil {
			t.Fatal(err)
		}
	}
	if c := companyNamed(t, shortlistJSON(t, "--view", "saved"), "Acme"); len(c.Roles) != 1 || c.Roles[0].Key != "gh:acme:1" {
		t.Fatalf("default: %+v", c.Roles)
	}
	c := companyNamed(t, shortlistJSON(t, "--view", "saved", "--open=false"), "Acme")
	if len(c.Roles) != 2 || !slices.Contains(roleKeyed(t, c, "gh:acme:2").Flags, flagClosed) {
		t.Fatalf("--open=false: %+v", c.Roles)
	}
}

// A selection with nothing in it is an empty reply; no ledger at all is a
// failure, as it is for jobs list, never an empty list.
func TestJobsShortlistEmptySelection(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	o, _ := mustCode(t, exitRuntime, "jobs", "shortlist", "--json")
	if !strings.Contains(o, "read the ledger") {
		t.Fatalf("no ledger: %s", o)
	}
	seedShort(t, state, shortSeed{key: "gh:acme:1", company: "Acme", title: "Dropped", firstSeen: sameDaysAgo(2), status: posting.Dropped})
	out := shortlistJSON(t)
	if out.Companies == nil || len(out.Companies) != 0 || out.Total != 0 {
		t.Fatalf("empty: %+v", out)
	}
	if o, _ := mustCode(t, 0, "jobs", "shortlist"); !strings.Contains(o, "0 companies") {
		t.Fatalf("text: %q", o)
	}
}

// The text reply names the limit, its count and the flags.
func TestJobsShortlistText(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state, shortSeed{key: "gh:acme:9", company: "Acme", title: "Backend Engineer", desc: shortlistPolicy, firstSeen: sameDaysAgo(2)})
	o, _ := mustCode(t, 0, "jobs", "shortlist")
	for _, want := range []string{"Acme  (1 role(s) here; applied 0)", "3 per 90d (used 0, 3 left)", "wait 180d after an application, to reapply to the same role", "gh:acme:9"} {
		if !strings.Contains(o, want) {
			t.Errorf("text lacks %q:\n%s", want, o)
		}
	}
}

func TestShortlistPostingsBoundsTheRead(t *testing.T) {
	var recs []ledger.Record
	n := 2 * shortlistLimitPostings
	for i := range n {
		k := posting.Key(fmt.Sprintf("gh:acme:%d", i))
		recs = append(recs, ledger.Record{Key: k, FirstSeen: jobsT0.Add(time.Duration(i) * time.Hour), Posting: posting.Posting{Company: "Acme"}})
	}
	recs = append(recs, ledger.Record{Key: "gh:other:1", Posting: posting.Posting{Company: "Other"}})
	shown := map[string][]posting.Key{"name:acme": {recs[0].Key}}
	pick := shortlistPostings(recs, shown, shortlistGroupOf(nil))
	if len(pick) != shortlistLimitPostings || !pick[recs[0].Key] || !pick[recs[n-1].Key] || pick[recs[n-shortlistLimitPostings].Key] || pick["gh:other:1"] {
		t.Fatalf("picked %d: shown %v newest %v oldest-past-bound %v other %v", len(pick), pick[recs[0].Key], pick[recs[n-1].Key],
			pick[recs[n-shortlistLimitPostings].Key], pick["gh:other:1"])
	}
}

func setStage(t *testing.T, stateDir, key string, s marks.Stage, at time.Time) {
	t.Helper()
	if _, err := marks.SetStage(marks.Dir(stateDir), posting.Key(key), s, at); err != nil {
		t.Fatal(err)
	}
}

// Recorded stages change the count: a cap with no window counts open
// applications only, and a wait from a rejection runs from the rejection.
func TestJobsShortlistCountsWithRecordedStages(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	const tiktokish = "Candidates can apply to a maximum of two positions and will be considered in the order they apply."
	const figmaish = "Candidates may not reapply to the same role within 90 days of receiving a rejection."
	seedShort(t, state,
		shortSeed{key: "gh:tt:1", company: "Tok", title: "Backend Engineer", desc: tiktokish, firstSeen: sameDaysAgo(400)},
		shortSeed{key: "gh:tt:2", company: "Tok", title: "Data Engineer", desc: tiktokish, firstSeen: sameDaysAgo(400)},
		shortSeed{key: "gh:tt:9", company: "Tok", title: "Platform Engineer", desc: tiktokish, firstSeen: sameDaysAgo(2)},
		shortSeed{key: "gh:fg:1", company: "Fig", title: "Backend Engineer", desc: figmaish, firstSeen: sameDaysAgo(200)},
		shortSeed{key: "gh:fg:9", company: "Fig", title: "Backend Engineer", desc: figmaish, firstSeen: sameDaysAgo(2)},
	)
	markAppliedAt(t, state, "gh:tt:1", sameDaysAgo(300))
	markAppliedAt(t, state, "gh:tt:2", sameDaysAgo(200))
	markAppliedAt(t, state, "gh:fg:1", sameDaysAgo(150))
	setStage(t, state, "gh:tt:1", marks.StageRejected, sameDaysAgo(250))
	setStage(t, state, "gh:fg:1", marks.StageRejected, sameDaysAgo(30))

	out := shortlistJSON(t)
	tok := companyNamed(t, out, "Tok")
	if tok.Full || tok.Limits[0].Used != 1 || *tok.Limits[0].Left != 1 || !strings.Contains(tok.Limits[0].Counts, "open") {
		t.Fatalf("no-window cap counted a rejected application: %+v", tok.Limits)
	}
	if tok.Recent[1].Stage != "rejected" {
		t.Errorf("recent %+v", tok.Recent)
	}
	fig := companyNamed(t, out, "Fig")
	if len(fig.RoleLimits) != 1 || fig.RoleLimits[0].From != applylimit.FromRejection {
		t.Fatalf("role limits %+v", fig.RoleLimits)
	}
	r := roleKeyed(t, fig, "gh:fg:9")
	if !slices.Contains(r.Flags, flagSameRoleLimit) || !r.CooldownUntil.Equal(sameDaysAgo(30).Add(90*24*time.Hour)) {
		t.Fatalf("applied 150 days ago, rejected 30 days ago: %+v", r)
	}
}

// An employer that changed its wording keeps old postings up: the older
// limit is shown as superseded and does not close the company.
func TestJobsShortlistOlderWordingIsSuperseded(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	seedShort(t, state,
		shortSeed{key: "gh:acme:1", company: "Acme", title: "Old Role", desc: "Candidates may submit up to 1 application within a 90-day period.", firstSeen: sameDaysAgo(200), status: posting.Dead},
		shortSeed{key: "gh:acme:9", company: "Acme", title: "New Role", desc: "Candidates may submit up to 5 applications within a 90-day period.", firstSeen: sameDaysAgo(2)},
		shortSeed{key: "gh:acme:2", company: "Acme", title: "Applied Role", firstSeen: sameDaysAgo(50)},
	)
	markAppliedAt(t, state, "gh:acme:2", sameDaysAgo(10))
	acme := companyNamed(t, shortlistJSON(t), "Acme")
	if len(acme.Limits) != 2 || acme.Full {
		t.Fatalf("acme %+v", acme)
	}
	for _, l := range acme.Limits {
		if want := l.Max == 1; l.Superseded != want {
			t.Errorf("limit %d per %dd superseded %v, want %v", l.Max, l.WindowDays, l.Superseded, want)
		}
	}
}
