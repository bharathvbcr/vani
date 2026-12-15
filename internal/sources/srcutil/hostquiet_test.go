package srcutil

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// quietRun is one run through the cooldown file at clk's time: load, one
// request to host answered by h, save. It returns the requests the host had.
func quietRun(t *testing.T, p string, clk *fakeClock, host string, h func(string, int) srctest.Reply) (int, error) {
	t.Helper()
	prior, warn := LoadCooldowns(p, clk.now())
	if warn != "" {
		t.Fatalf("load: %s", warn)
	}
	th := NewHostThrottle(prior, clk.now)
	f := newFakeHosts(h)
	err := getFrom(WithHostThrottle(boardCtx(WithRunRetryBudget(t.Context(), RunRetryBudget)), th), f, host)
	if err := SaveCooldowns(p, th.Cooldowns(), clk.now()); err != nil {
		t.Fatal(err)
	}
	return f.count(host), err
}

// Characterisation (passes on the code before the stated-until change): a
// host whose 429s name no Retry-After, and one whose Retry-After is short
// enough to wait out in a run, leave exactly the version-1 record they always
// did, with no until.
func TestCooldownFileBytesWithoutALongRetryAfter(t *testing.T) {
	for name, reply := range map[string]srctest.Reply{
		"no Retry-After":    {Status: 429},
		"short Retry-After": retryAfterReply("6"),
		"garbage":           retryAfterReply("soon"),
		"negative":          retryAfterReply("-5"),
		"zero":              retryAfterReply("0"),
	} {
		t.Run(name, func(t *testing.T) {
			noWait(t)
			noJitter(t)
			p := cooldownPath(t)
			clk := &fakeClock{t: t0}
			if _, err := quietRun(t, p, clk, "wd.test", func(string, int) srctest.Reply { return reply }); err == nil {
				t.Fatal("an always-429 host read")
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			want := "{\n  \"version\": 1,\n  \"hosts\": {\n    \"wd.test\": {\n      \"runs\": 1,\n      \"last\": \"2026-10-22T12:00:00Z\"\n    }\n  }\n}\n"
			if string(raw) != want {
				t.Errorf("file\n%s\nwant\n%s", raw, want)
			}
		})
	}
}

// A host's 429 named when it reopens (Himalayas, 2026-12-06: Retry-After
// 22874, a daily quota): the runs inside that time send it nothing.
func TestStatedRetryAfterSilencesLaterRuns(t *testing.T) {
	for name, c := range map[string]struct {
		prior string // the file before the first run ("" none)
	}{
		"first rate-limited run":   {""},
		"host already in cooldown": {`{"version":1,"hosts":{"hq.test":{"runs":2,"last":"2026-10-21T12:00:00Z"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			noWait(t)
			noJitter(t)
			p := cooldownPath(t)
			if c.prior != "" {
				writeRaw(t, p, c.prior)
			}
			clk := &fakeClock{t: t0}
			n, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return retryAfterReply("22874") })
			if n != 1 || err == nil {
				t.Fatalf("first run: %d requests, err %v", n, err)
			}
			clk.advance(time.Hour)
			n, err = quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 })
			if n != 0 {
				t.Fatalf("an hour later, inside the host's stated time: %d requests, err %v", n, err)
			}
		})
	}
}

// Attempts 1-4 return 429 with no Retry-After and attempt 5 returns 429 with a
// long Retry-After while retry budgets are attached: fetchLoop stops on attempt
// 5 (no stretch wait, no 6th request), HostThrottle blocks the host for the
// rest of the run, and HostCooldown.Until is persisted from attempt 5.
func TestStatedRetryAfterOnFifthAttemptPersistsCooldown(t *testing.T) {
	noWait(t)
	noJitter(t)
	p := cooldownPath(t)
	clk := &fakeClock{t: t0}
	useClock(t, clk)

	f := newFakeHosts(func(_ string, call int) srctest.Reply {
		if call == maxAttempts {
			return retryAfterReply("22874")
		}
		return srctest.Reply{Status: 429}
	})
	run, th := coolRun(clk)

	wantWhy(t, getFrom(boardCtx(run), f, "hq.test"), "asked to retry after 6h21m14s, over the 30s limit")
	if got := f.count("hq.test"); got != maxAttempts {
		t.Fatalf("first board sent %d requests, want %d (no 6th stretch request)", got, maxAttempts)
	}

	// HostThrottle blocks the host for the rest of the run.
	rl := wantWhy(t, getFrom(boardCtx(run), f, "hq.test"), "asked to retry after 6h21m14s, over the 2m0s a run waits")
	if !rl.noRequest || f.count("hq.test") != maxAttempts {
		t.Errorf("second board: noRequest=%v requests=%d, want refused unsent at %d", rl.noRequest, f.count("hq.test"), maxAttempts)
	}

	// HostCooldown.Until is persisted from the fifth response.
	if err := SaveCooldowns(p, th.Cooldowns(), clk.now()); err != nil {
		t.Fatal(err)
	}
	got, warn := LoadCooldowns(p, clk.now())
	if warn != "" {
		t.Fatal(warn)
	}
	wantUntil := t0.Add(maxStatedQuiet)
	if g := got["hq.test"]; g.Runs != 1 || !g.Last.Equal(t0) || !g.Until.Equal(wantUntil) {
		t.Fatalf("persisted %+v, want runs 1, last %v, until %v", g, t0, wantUntil)
	}

	// A later run inside the persisted window sends nothing.
	clk.advance(time.Hour)
	n, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 })
	if n != 0 {
		t.Fatalf("next run inside stated window: %d requests, err %v", n, err)
	}
	wantWhy(t, err, "the host asked not to be asked before "+wantUntil.Format("2006-01-02 15:04:05 UTC"))
}

// useClock points the package clock (which reads a Retry-After date) at clk.
func useClock(t *testing.T, clk *fakeClock) {
	t.Helper()
	old := now
	now = clk.now
	t.Cleanup(func() { now = old })
}

// A 429's Retry-After, in each form, against what the file keeps and what the
// next runs send. at is when the next run is, after the 429 at t0.
func TestStatedRetryAfterForms(t *testing.T) {
	date := func(d time.Duration) string { return t0.Add(d).Format(http.TimeFormat) }
	for name, c := range map[string]struct {
		header    string
		wantUntil time.Duration // after t0; 0 for none
		at        time.Duration // the next run
		wantSends int
	}{
		"seconds, long (held for the bound)":   {"22874", maxStatedQuiet, time.Hour, 0},
		"seconds, long, run after the bound":   {"22874", maxStatedQuiet, maxStatedQuiet + time.Second, 1},
		"a day, run at +5h":                    {"86400", maxStatedQuiet, 5 * time.Hour, 0},
		"a day, run at +6h01m":                 {"86400", maxStatedQuiet, 6*time.Hour + time.Minute, 1},
		"a day, next daily run probes":         {"86400", maxStatedQuiet, 23*time.Hour + 55*time.Minute, 1},
		"http-date, long":                      {date(5 * time.Hour), 5 * time.Hour, 4 * time.Hour, 0},
		"http-date, long, run after":           {date(5 * time.Hour), 5 * time.Hour, 5*time.Hour + time.Second, 1},
		"absurd seconds (ten years)":           {"315360000", maxStatedQuiet, 5 * time.Hour, 0},
		"absurd seconds, after the bound":      {"315360000", maxStatedQuiet, maxStatedQuiet + time.Second, 1},
		"absurd http-date (ten years)":         {date(10 * 365 * 24 * time.Hour), maxStatedQuiet, 5 * time.Hour, 0},
		"absurd http-date, after the bound":    {date(10 * 365 * 24 * time.Hour), maxStatedQuiet, maxStatedQuiet + time.Second, 1},
		"just over a run's wait":               {"121", 121 * time.Second, time.Minute, 0},
		"exactly a run's wait":                 {"120", 0, time.Minute, 1},
		"between a request's and a run's wait": {"90", 0, time.Minute, 1},
		"zero":                                 {"0", 0, time.Hour, 1},
		"negative":                             {"-22874", 0, time.Hour, 1},
		"garbage":                              {"tomorrow", 0, time.Hour, 1},
		"date in the past":                     {date(-time.Hour), 0, time.Hour, 1},
	} {
		t.Run(name, func(t *testing.T) {
			noWait(t)
			noJitter(t)
			p := cooldownPath(t)
			clk := &fakeClock{t: t0}
			useClock(t, clk)
			if _, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return retryAfterReply(c.header) }); err == nil {
				t.Fatal("first run read an always-429 host")
			}
			got, warn := LoadCooldowns(p, clk.now())
			if warn != "" {
				t.Fatal(warn)
			}
			want := time.Time{}
			if c.wantUntil > 0 {
				want = t0.Add(c.wantUntil)
			}
			if g := got["hq.test"]; g.Runs != 1 || !g.Last.Equal(t0) || !g.Until.Equal(want) {
				t.Fatalf("on file %+v, want runs 1, last %v, until %v", g, t0, want)
			}
			clk.advance(c.at)
			n, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 })
			if n != c.wantSends {
				t.Fatalf("next run at +%v: %d requests, want %d (err %v)", c.at, n, c.wantSends, err)
			}
			if n == 0 {
				rl := wantWhy(t, err, "the host asked not to be asked before "+want.Format("2006-01-02 15:04:05 UTC"))
				if !rl.noRequest {
					t.Error("a refused request is marked as sent")
				}
			}
		})
	}
}

// The run's own message names the duration the host asked for, not a cap.
func TestStatedRetryAfterInRunMessage(t *testing.T) {
	noWait(t)
	noJitter(t)
	clk := &fakeClock{t: t0}
	useClock(t, clk)
	f := newFakeHosts(func(string, int) srctest.Reply { return retryAfterReply("22874") })
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "hq.test"), "asked to retry after 6h21m14s, over the 30s limit")
	rl := wantWhy(t, getFrom(boardCtx(run), f, "hq.test"), "asked to retry after 6h21m14s, over the 2m0s a run waits")
	if !rl.noRequest || f.count("hq.test") != 1 {
		t.Errorf("second board: noRequest %v, %d requests; want refused unsent", rl.noRequest, f.count("hq.test"))
	}
	// The message states what the host asked; the memory keeps the bound.
	if c := th.Cooldowns()["hq.test"]; !c.Until.Equal(t0.Add(maxStatedQuiet)) {
		t.Errorf("stored %+v, want until clamped to %v", c, t0.Add(maxStatedQuiet))
	}
}

// Runs refused inside the stated time leave the cooldown as it was: they saw
// nothing of the host. The first run after it probes.
func TestStatedUntilSurvivesRefusedRuns(t *testing.T) {
	noWait(t)
	noJitter(t)
	p := cooldownPath(t)
	clk := &fakeClock{t: t0}
	useClock(t, clk)
	if _, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return retryAfterReply("22874") }); err == nil {
		t.Fatal("read")
	}
	first, _ := LoadCooldowns(p, clk.now())
	for i := 0; i < 3; i++ {
		clk.advance(time.Hour)
		if n, _ := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 }); n != 0 {
			t.Fatalf("refused run %d sent %d", i+1, n)
		}
		if got, _ := LoadCooldowns(p, clk.now()); got["hq.test"] != first["hq.test"] {
			t.Fatalf("refused run %d changed the cooldown: %+v, was %+v", i+1, got["hq.test"], first["hq.test"])
		}
	}
	clk.advance(4 * time.Hour) // past t0+22874s
	if n, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 }); n != 1 || err != nil {
		t.Fatalf("after the stated time: %d requests, err %v", n, err)
	}
	if got, _ := LoadCooldowns(p, clk.now()); len(got) != 0 {
		t.Errorf("a 200 left %v on file", got)
	}
}

// What a loaded until is worth, as the file holds it.
func TestLoadCooldownsStatedUntil(t *testing.T) {
	const last = "2026-10-22T11:00:00Z" // an hour before t0
	lastT := t0.Add(-time.Hour)
	for name, c := range map[string]struct {
		rec       string
		wantUntil time.Time
		warn      string
	}{
		"old format":  {`{"runs":1,"last":"` + last + `"}`, time.Time{}, ""},
		"until ahead": {`{"runs":1,"last":"` + last + `","until":"2026-10-22T16:00:00Z"}`, t0.Add(4 * time.Hour), ""},
		"until 7h after last (an earlier build's 24h bound)": {`{"runs":1,"last":"` + last + `","until":"2026-10-22T18:00:00Z"}`, lastT.Add(maxStatedQuiet), ""},
		"until in the past": {`{"runs":1,"last":"` + last + `","until":"2026-10-22T11:30:00Z"}`, time.Time{}, ""},
		"until before last": {`{"runs":1,"last":"` + last + `","until":"2026-10-21T00:00:00Z"}`, time.Time{}, ""},
		"until years ahead": {`{"runs":1,"last":"` + last + `","until":"2036-01-01T00:00:00Z"}`, lastT.Add(maxStatedQuiet), ""},
		"empty until":       {`{"runs":1,"last":"` + last + `","until":""}`, time.Time{}, ""},
		"garbage until":     {`{"runs":1,"last":"` + last + `","until":"midnight"}`, time.Time{}, "1 unreadable until"},
		"until wrong type":  {`{"runs":1,"last":"` + last + `","until":5}`, time.Time{}, "unusable or surplus"},
		"clock set back":    {`{"runs":1,"last":"2026-10-23T12:00:00Z","until":"2026-10-23T18:00:00Z"}`, time.Time{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := cooldownPath(t)
			writeRaw(t, p, `{"version":1,"hosts":{"hq.test":`+c.rec+`}}`)
			got, warn := LoadCooldowns(p, t0)
			if !strings.Contains(warn, c.warn) || (c.warn == "" && warn != "") {
				t.Errorf("warning %q, want %q", warn, c.warn)
			}
			if c.warn == "unusable or surplus" {
				if len(got) != 0 {
					t.Errorf("a malformed record was kept: %v", got)
				}
				return
			}
			g, ok := got["hq.test"]
			if !ok || g.Runs != 1 || !g.Until.Equal(c.wantUntil) {
				t.Errorf("loaded %+v (present %v), want until %v", g, ok, c.wantUntil)
			}
		})
	}
}

// A file written with an until reads back the same; one without until is
// written byte for byte as before (the characterisation test), and a reader of
// the old record shape still reads the new file.
func TestCooldownsStatedUntilRoundTrip(t *testing.T) {
	p := cooldownPath(t)
	in := map[string]HostCooldown{
		"hq.test":  {Runs: 2, Last: t0, Until: t0.Add(6 * time.Hour)},
		"wd.test":  {Runs: 3, Last: t0.Add(-time.Hour)},
		"far.test": {Runs: 1, Last: t0, Until: t0.Add(30 * 24 * time.Hour)}, // clamped on save
	}
	if err := SaveCooldowns(p, in, t0); err != nil {
		t.Fatal(err)
	}
	got, warn := LoadCooldowns(p, t0)
	if warn != "" {
		t.Fatal(warn)
	}
	want := map[string]HostCooldown{
		"hq.test":  {Runs: 2, Last: t0, Until: t0.Add(6 * time.Hour)},
		"wd.test":  {Runs: 3, Last: t0.Add(-time.Hour)},
		"far.test": {Runs: 1, Last: t0, Until: t0.Add(maxStatedQuiet)},
	}
	for h, w := range want {
		if g := got[h]; g.Runs != w.Runs || !g.Last.Equal(w.Last) || !g.Until.Equal(w.Until) {
			t.Errorf("%s = %+v, want %+v", h, g, w)
		}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Version int
		Hosts   map[string]struct {
			Runs int    `json:"runs"`
			Last string `json:"last"`
		}
	}
	if err := json.Unmarshal(raw, &old); err != nil || old.Version != cooldownVer || old.Hosts["hq.test"].Runs != 2 || old.Hosts["wd.test"].Runs != 3 {
		t.Errorf("the previous reader's shape: %+v, %v", old, err)
	}
	if strings.Count(string(raw), "\"until\"") != 2 {
		t.Errorf("until written for a host with none:\n%s", raw)
	}
}

// Invariant: a host is always probed again within maxProbeGap of its last 429,
// and of now, whatever the stored until and clock say, so a daily run always
// probes it.
func TestStatedUntilNeverSilencesBeyondTheBound(t *testing.T) {
	offsets := []time.Duration{-10 * 365 * 24 * time.Hour, -48 * time.Hour, -25 * time.Hour, -24 * time.Hour, -7 * time.Hour, -6 * time.Hour, -5 * time.Hour, -time.Hour, 0,
		time.Second, time.Hour, 5 * time.Hour, 6 * time.Hour, 7 * time.Hour, 23 * time.Hour, 24 * time.Hour, 25 * time.Hour, 48 * time.Hour, 10 * 365 * 24 * time.Hour}
	if maxStatedQuiet > maxProbeGap {
		t.Fatalf("maxStatedQuiet %v is over maxProbeGap %v: a daily run would not always probe", maxStatedQuiet, maxProbeGap)
	}
	for _, runs := range []int{1, 2, 7, MaxCooldownRuns} {
		for _, lo := range offsets {
			for _, uo := range offsets {
				last, until := t0.Add(lo), t0.Add(uo)
				th := NewHostThrottle(map[string]HostCooldown{"hq.test": {Runs: runs, Last: last, Until: until}}, (&fakeClock{t: t0}).now)
				e := th.hosts["hq.test"]
				if e.until.After(t0.Add(maxProbeGap)) || (!last.After(t0) && e.until.After(last.Add(maxProbeGap))) {
					t.Errorf("runs %d last %+v until %+v: not probed until %v", runs, lo, uo, e.until)
				}
				if last.After(t0) && !e.until.IsZero() {
					t.Errorf("runs %d last %+v (clock set back) until %+v: not probed at once (%v)", runs, lo, uo, e.until)
				}
				// Saved and loaded again, it holds the same bound.
				p := cooldownPath(t)
				if err := SaveCooldowns(p, th.Cooldowns(), t0); err != nil {
					t.Fatal(err)
				}
				got, _ := LoadCooldowns(p, t0)
				if c, ok := got["hq.test"]; ok && !c.Until.IsZero() && (c.Until.After(c.Last.Add(maxProbeGap)) || c.Until.After(t0.Add(maxProbeGap))) {
					t.Errorf("runs %d last %+v until %+v: file holds %+v", runs, lo, uo, c)
				}
			}
		}
	}
}

// Two hosts: the one that stated a time is left alone, the other (no
// Retry-After, a Workday tenant) is probed on today's schedule.
func TestStatedUntilIsPerHost(t *testing.T) {
	noWait(t)
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(map[string]HostCooldown{
		"hq.test": {Runs: 1, Last: t0.Add(-time.Hour), Until: t0.Add(5 * time.Hour)},
		"wd.test": {Runs: 1, Last: t0.Add(-time.Hour)},
	}, clk.now)
	f := newFakeHosts(always429)
	ctx := WithHostThrottle(t.Context(), th)
	wantWhy(t, getFrom(ctx, f, "hq.test"), "the host asked not to be asked before 2026-10-22 17:00:00 UTC")
	wantWhy(t, getFrom(ctx, f, "wd.test"), "host in cooldown after 2 rate-limited runs; probed once")
	if f.count("hq.test") != 0 || f.count("wd.test") != 1 {
		t.Errorf("requests hq %d wd %d, want 0 and 1", f.count("hq.test"), f.count("wd.test"))
	}
	c := th.Cooldowns()
	if c["hq.test"].Runs != 1 || !c["hq.test"].Until.Equal(t0.Add(5*time.Hour)) || c["wd.test"].Runs != 2 || !c["wd.test"].Until.IsZero() {
		t.Errorf("cooldowns %+v", c)
	}
	// A backoff window that ends later than the stated time keeps its own message.
	th = NewHostThrottle(map[string]HostCooldown{"hq.test": {Runs: 13, Last: t0.Add(-time.Hour), Until: t0.Add(time.Hour)}}, clk.now)
	wantWhy(t, getFrom(WithHostThrottle(t.Context(), th), f, "hq.test"), "host in cooldown after 13 rate-limited runs; not probed until 2026-10-22 17:00 UTC")
}

// A 200 clears a stated time with the rest of the cooldown.
func TestStatedUntilClearedByAnswer(t *testing.T) {
	th := NewHostThrottle(map[string]HostCooldown{"hq.test": {Runs: 3, Last: t0.Add(-time.Hour), Until: t0.Add(time.Hour)}}, (&fakeClock{t: t0}).now)
	th.limitedBy("hq.test", testTicket(true), &RateLimitedError{ra: 6 * time.Hour, hasRA: true})
	if c := th.Cooldowns()["hq.test"]; !c.Until.Equal(t0.Add(6 * time.Hour)) {
		t.Fatalf("after a long 429: %+v", c)
	}
	th.answered("hq.test")
	if c := th.Cooldowns(); len(c) != 0 {
		t.Errorf("cooldowns %+v after a 200", c)
	}
}

// A 429 that names no time does not erase the time another 429 stated: two
// requests in flight together end in either order. A shorter long Retry-After
// replaces it (the latest stated time is the host's word), and a stated time
// that has passed is dropped.
func TestStatedUntilSurvivesA429ThatNamesNoTime(t *testing.T) {
	long := &RateLimitedError{ra: 5 * time.Hour, hasRA: true}
	for name, later := range map[string]*RateLimitedError{
		"no Retry-After":    nil,
		"short Retry-After": {ra: 30 * time.Second, hasRA: true},
		"header absent":     {},
	} {
		for _, probe := range []bool{false, true} {
			th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
			th.limitedBy("hq.test", admitTicket{}, long)
			th.limitedBy("hq.test", testTicket(probe), later)
			if c := th.Cooldowns()["hq.test"]; !c.Until.Equal(t0.Add(5 * time.Hour)) {
				t.Errorf("%s (probe %v): until %v, want the stated %v", name, probe, c.Until, t0.Add(5*time.Hour))
			}
		}
	}

	th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
	th.limitedBy("hq.test", admitTicket{}, long)
	th.limitedBy("hq.test", testTicket(true), &RateLimitedError{ra: 3 * time.Hour, hasRA: true})
	if c := th.Cooldowns()["hq.test"]; !c.Until.Equal(t0.Add(3 * time.Hour)) {
		t.Errorf("a shorter stated time did not replace the longer: %+v", c)
	}

	clk := &fakeClock{t: t0}
	th = NewHostThrottle(nil, clk.now)
	th.limitedBy("hq.test", admitTicket{}, long)
	clk.t = t0.Add(5*time.Hour + time.Minute)
	th.limitedBy("hq.test", testTicket(true), nil)
	if c := th.Cooldowns()["hq.test"]; !c.Until.IsZero() {
		t.Errorf("a stated time already past was kept: %+v", c)
	}

	// Kept or not, the bound holds: never later than 6 h after the last 429.
	clk = &fakeClock{t: t0}
	th = NewHostThrottle(nil, clk.now)
	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 24 * time.Hour, hasRA: true})
	clk.t = t0.Add(time.Hour)
	th.limitedBy("hq.test", testTicket(true), nil)
	c := th.Cooldowns()["hq.test"]
	if c.Until.After(c.Last.Add(maxProbeGap)) || !c.Until.Equal(t0.Add(maxProbeGap)) {
		t.Errorf("until %v with last %v, want %v", c.Until, c.Last, t0.Add(maxProbeGap))
	}
}

// Requests at once to a host inside its stated time: none is sent.
func TestStatedUntilConcurrentRequestsAllRefused(t *testing.T) {
	noWait(t)
	th := NewHostThrottle(map[string]HostCooldown{"hq.test": {Runs: 1, Last: t0.Add(-time.Hour), Until: t0.Add(time.Hour)}}, (&fakeClock{t: t0}).now)
	f := newFakeHosts(func(string, int) srctest.Reply { return ok200 })
	ctx := WithHostThrottle(t.Context(), th)
	var wg sync.WaitGroup
	errs := make([]error, 32)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				errs[i] = getFrom(ctx, f, "hq.test")
			} else {
				errs[i] = HostBlocked(ctx, "HQ.test", "GET", hostURL("hq.test"))
			}
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if rl := wantWhy(t, err, "the host asked not to be asked before"); !rl.noRequest {
			t.Errorf("request %d marked as sent", i)
		}
	}
	if f.count("hq.test") != 0 {
		t.Errorf("%d requests sent inside the stated time", f.count("hq.test"))
	}
}

// A clock set back between runs: how long ago the 429 was cannot be told, so
// its stated time is not trusted and the host is probed, as a future-stamped
// cooldown always was.
func TestStatedUntilClockSetBackBetweenRuns(t *testing.T) {
	noWait(t)
	noJitter(t)
	p := cooldownPath(t)
	clk := &fakeClock{t: t0}
	useClock(t, clk)
	if _, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return retryAfterReply("22874") }); err == nil {
		t.Fatal("read")
	}
	clk.advance(-2 * time.Hour)
	if n, err := quietRun(t, p, clk, "hq.test", func(string, int) srctest.Reply { return ok200 }); n != 1 || err != nil {
		t.Fatalf("after the clock went back: %d requests, err %v; want the one probe, answered", n, err)
	}
}

// Folding legacy per-tenant records into their family keeps an unexpired
// stated reopening time even when a later record (the one whose Last wins)
// names none: tenant A said "not before t0+50m", tenant B was limited later
// without a time, and the family must not be probed before A's time.
func TestLegacyFamilyMergeKeepsStatedUntil(t *testing.T) {
	noWait(t)
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(map[string]HostCooldown{
		"a.wd5.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-10 * time.Minute), Until: t0.Add(50 * time.Minute)},
		"b.wd1.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-5 * time.Minute)},
	}, clk.now)
	f := newFakeHosts(always429)
	ctx := WithHostThrottle(t.Context(), th)
	if err := getFrom(ctx, f, "a.wd5.myworkdayjobs.com"); err == nil {
		t.Fatal("a request before the stated time was answered")
	}
	if n := f.count("a.wd5.myworkdayjobs.com") + f.count("b.wd1.myworkdayjobs.com"); n != 0 {
		t.Errorf("%d requests sent before the stated time, want 0", n)
	}
	c := th.Cooldowns()["Workday"]
	if c.Runs != 1 || !c.Last.Equal(t0.Add(-5*time.Minute)) || !c.Until.Equal(t0.Add(50*time.Minute)) {
		t.Errorf("Workday cooldown %+v, want runs 1, B's last, A's until", c)
	}

	// Neither record states a time: the latest record wins as before, and
	// its one probe goes out.
	th = NewHostThrottle(map[string]HostCooldown{
		"a.wd5.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-10 * time.Minute)},
		"b.wd1.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-5 * time.Minute)},
	}, clk.now)
	f = newFakeHosts(always429)
	_ = getFrom(WithHostThrottle(t.Context(), th), f, "a.wd5.myworkdayjobs.com")
	if f.count("a.wd5.myworkdayjobs.com") != 1 {
		t.Errorf("%d requests without a stated time, want the one probe", f.count("a.wd5.myworkdayjobs.com"))
	}
	if c := th.Cooldowns()["Workday"]; !c.Until.IsZero() {
		t.Errorf("Workday cooldown %+v, want no stated time", c)
	}

	// A stated time already past is not carried.
	th = NewHostThrottle(map[string]HostCooldown{
		"a.wd5.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-90 * time.Minute), Until: t0.Add(-time.Minute)},
		"b.wd1.myworkdayjobs.com": {Runs: 1, Last: t0.Add(-5 * time.Minute)},
	}, clk.now)
	if c := th.Cooldowns()["Workday"]; !c.Until.IsZero() {
		t.Errorf("Workday cooldown %+v, want an expired stated time dropped", c)
	}
}

// A non-probe 429 with Retry-After: 30 followed by a same-epoch non-probe 429
// with Retry-After: 18000 (5h) escalates the host to hostBlocked, closes
// WatchHost channels, and refuses subsequent requests immediately.
func TestConcurrentNonProbeShortThenLongRetryAfterEscalatesToBlocked(t *testing.T) {
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	ctx := WithHostThrottle(t.Context(), th)
	watch := WatchHost(ctx, "hq.test")

	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 30 * time.Second, hasRA: true})
	select {
	case <-watch:
		t.Fatal("WatchHost closed after short in-run Retry-After")
	default:
	}

	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 18000 * time.Second, hasRA: true})

	select {
	case <-watch:
	default:
		t.Fatal("WatchHost did not close when same-epoch 429 escalated to hostBlocked")
	}

	e := th.hosts["hq.test"]
	if e.phase != hostBlocked {
		t.Fatalf("phase = %v, want hostBlocked", e.phase)
	}
	if e.fails != 1 {
		t.Errorf("fails = %d, want 1 (same-epoch non-probe must not increment fails)", e.fails)
	}
	if c := th.Cooldowns()["hq.test"]; !c.Until.Equal(t0.Add(5 * time.Hour)) {
		t.Errorf("cooldown Until = %v, want %v", c.Until, t0.Add(5*time.Hour))
	}

	f := newFakeHosts(func(string, int) srctest.Reply { return ok200 })
	rl := wantWhy(t, getFrom(ctx, f, "hq.test"), "asked to retry after 5h0m0s, over the 2m0s a run waits")
	if !rl.noRequest || f.count("hq.test") != 0 {
		t.Errorf("after escalation: noRequest=%v, sent=%d; want immediate refusal with 0 requests", rl.noRequest, f.count("hq.test"))
	}
}

// A non-probe 429 with Retry-After: 20 followed by a same-epoch non-probe 429
// with Retry-After: 90 extends e.until to t0+90s without incrementing e.fails;
// a later shorter or headerless 429 does not shrink e.until.
func TestConcurrentNonProbeLongerInRunRetryAfterExtendsUntilWithoutCountingFail(t *testing.T) {
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	ctx := WithHostThrottle(t.Context(), th)
	watch := WatchHost(ctx, "hq.test")

	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 20 * time.Second, hasRA: true})
	e := th.hosts["hq.test"]
	if e.phase != hostProbe || !e.until.Equal(t0.Add(20*time.Second)) || e.fails != 1 {
		t.Fatalf("after 20s 429: phase=%v until=%v fails=%d", e.phase, e.until, e.fails)
	}

	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 90 * time.Second, hasRA: true})
	if e.phase != hostProbe || !e.until.Equal(t0.Add(90*time.Second)) || e.fails != 1 {
		t.Fatalf("after 90s 429: phase=%v until=%v fails=%d; want hostProbe, t0+90s, fails=1", e.phase, e.until, e.fails)
	}

	// Shorter or headerless same-epoch 429 must not shrink e.until or bump fails.
	th.limitedBy("hq.test", admitTicket{}, &RateLimitedError{ra: 10 * time.Second, hasRA: true})
	th.limitedBy("hq.test", admitTicket{}, nil)
	if e.phase != hostProbe || !e.until.Equal(t0.Add(90*time.Second)) || e.fails != 1 {
		t.Fatalf("after shorter/nil 429s: phase=%v until=%v fails=%d; want hostProbe, t0+90s, fails=1", e.phase, e.until, e.fails)
	}

	select {
	case <-watch:
		t.Fatal("WatchHost closed while still in hostProbe")
	default:
	}
}
