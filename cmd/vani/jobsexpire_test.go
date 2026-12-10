package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func runExpireScrapes(t *testing.T, stateDir string, at time.Time, args ...string) (string, string, error) {
	t.Helper()
	oldNow := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = oldNow })
	var out, errBuf bytes.Buffer
	e := &env{stateDir: stateDir, stdout: &out, stderr: &errBuf}
	err := e.cmdJobs(append([]string{"expire-scrapes"}, args...))
	return out.String(), errBuf.String(), err
}

func seedExpirePosting(t *testing.T, l ledger.Ledger, k posting.Key, title, url string, at time.Time, st posting.Status) {
	t.Helper()
	p := posting.Posting{
		Key:         k,
		ATS:         k.ATS(),
		Company:     "Acme",
		Title:       title,
		Location:    "Remote",
		URL:         url,
		Description: "Build distributed systems in Go.",
		SeenAt:      at,
	}
	ctx := context.Background()
	if err := l.Append(ctx, ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     k,
		Status:  posting.Live,
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	if st != posting.Live {
		if err := l.Append(ctx, ledger.Event{
			V:      ledger.SchemaVersion,
			At:     at,
			Key:    k,
			Status: st,
			Reason: "test",
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJobsExpireScrapesAgeFilteringDryRunAndJSON(t *testing.T) {
	state := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	oldAgg := posting.Key("pg:www-linkedin-com-scrape:old1")
	oldDirect := posting.Key("pg:careers-acme-com-scrape:old2")
	freshScrape := posting.Key("pg:www-indeed-com-scrape:fresh1")
	watchedPage := posting.Key("pg:acme:watched1")
	watchedATS := posting.Key("gh:acme:1")
	alreadyDead := posting.Key("pg:www-glassdoor-com-scrape:dead1")

	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	seedExpirePosting(t, l, oldAgg, "Secret Staff Role Alpha", "https://www.linkedin.com/jobs/view/111", base.Add(-40*24*time.Hour), posting.Digested)
	seedExpirePosting(t, l, oldDirect, "Secret Staff Role Beta", "https://careers.acme.com/jobs/222", base.Add(-31*24*time.Hour), posting.Live)
	seedExpirePosting(t, l, freshScrape, "Fresh Role", "https://www.indeed.com/viewjob?jk=333", base.Add(-10*24*time.Hour), posting.Digested)
	seedExpirePosting(t, l, watchedPage, "Watched Page Role", "https://careers.acme.com/jobs/444", base.Add(-60*24*time.Hour), posting.Digested)
	seedExpirePosting(t, l, watchedATS, "Watched ATS Role", "https://boards.greenhouse.io/acme/jobs/1", base.Add(-60*24*time.Hour), posting.Digested)
	seedExpirePosting(t, l, alreadyDead, "Dead Scrape", "https://www.glassdoor.com/job/555", base.Add(-60*24*time.Hour), posting.Dead)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Dry-run JSON preview must not mutate the ledger and must not leak titles/URLs.
	stdout, stderr, err := runExpireScrapes(t, state, base, "--dry-run", "--json")
	if err != nil {
		t.Fatalf("dry-run failed: %v (stderr=%s)", err, stderr)
	}
	for _, secret := range []string{"Secret Staff Role Alpha", "Secret Staff Role Beta", "linkedin.com", "careers.acme.com"} {
		if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
			t.Fatalf("output leaked %q: stdout=%q stderr=%q", secret, stdout, stderr)
		}
	}
	var dry expireScrapesJSON
	if err := json.Unmarshal([]byte(stdout), &dry); err != nil {
		t.Fatalf("decode dry-run json: %v (%s)", err, stdout)
	}
	if !dry.DryRun || dry.OlderThan != "30d" || dry.Checked != 3 || dry.Expired != 2 || dry.Fresh != 1 || dry.Protected != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}

	// Verify ledger was not mutated by --dry-run.
	snap, err := ledger.ReadSnapshot(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	if byKey[oldAgg].Status != posting.Digested || byKey[oldDirect].Status != posting.Live {
		t.Fatalf("dry-run mutated ledger: oldAgg=%s oldDirect=%s", byKey[oldAgg].Status, byKey[oldDirect].Status)
	}

	// Live run with default 30d expires oldAgg and oldDirect, leaving fresh/watched/dead untouched.
	stdout, stderr, err = runExpireScrapes(t, state, base, "--json")
	if err != nil {
		t.Fatalf("live expire-scrapes failed: %v (stderr=%s)", err, stderr)
	}
	var live expireScrapesJSON
	if err := json.Unmarshal([]byte(stdout), &live); err != nil {
		t.Fatalf("decode live json: %v (%s)", err, stdout)
	}
	if live.DryRun || live.Checked != 3 || live.Expired != 2 || live.Fresh != 1 || live.Protected != 0 {
		t.Fatalf("unexpected live result: %+v", live)
	}

	snap, err = ledger.ReadSnapshot(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey = map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	if r := byKey[oldAgg]; r.Status != posting.Dead || r.Annotations[pipeline.DiedFromKey] != string(posting.Digested) {
		t.Fatalf("oldAgg = %s (died_from=%q), want dead (digested)", r.Status, r.Annotations[pipeline.DiedFromKey])
	}
	if r := byKey[oldDirect]; r.Status != posting.Dead || r.Annotations[pipeline.DiedFromKey] != string(posting.Live) {
		t.Fatalf("oldDirect = %s (died_from=%q), want dead (live)", r.Status, r.Annotations[pipeline.DiedFromKey])
	}
	if byKey[freshScrape].Status != posting.Digested {
		t.Fatalf("freshScrape = %s, want digested", byKey[freshScrape].Status)
	}
	if byKey[watchedPage].Status != posting.Digested || byKey[watchedATS].Status != posting.Digested {
		t.Fatalf("watched records changed: page=%s ats=%s", byKey[watchedPage].Status, byKey[watchedATS].Status)
	}

	// Custom --older-than (7d) now expires freshScrape (10d old).
	stdout, stderr, err = runExpireScrapes(t, state, base, "--older-than", "7d")
	if err != nil {
		t.Fatalf("custom older-than failed: %v (stderr=%s)", err, stderr)
	}
	if !strings.Contains(stdout, "expired 1 scrape(s) older than 7d") {
		t.Fatalf("unexpected text output: %q", stdout)
	}
}

func TestJobsExpireScrapesProtectsMarkedAndWorkedOn(t *testing.T) {
	state := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := base.Add(-45 * 24 * time.Hour)

	savedK := posting.Key("pg:www-linkedin-com-scrape:saved")
	appliedK := posting.Key("pg:www-linkedin-com-scrape:applied")
	notedK := posting.Key("pg:www-linkedin-com-scrape:noted")
	labeledK := posting.Key("pg:www-linkedin-com-scrape:labeled")
	resumeK := posting.Key("pg:www-linkedin-com-scrape:resume")
	letterK := posting.Key("pg:www-linkedin-com-scrape:letter")
	unmarkedK := posting.Key("pg:www-linkedin-com-scrape:unmarked")

	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []posting.Key{savedK, appliedK, notedK, labeledK, resumeK, letterK, unmarkedK} {
		seedExpirePosting(t, l, k, "Engineer", "https://www.linkedin.com/jobs/view/"+string(k), old, posting.Digested)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := marks.SetMark(marks.Dir(state), savedK, marks.Saved, old); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetMark(marks.Dir(state), appliedK, marks.Applied, old); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetNote(marks.Dir(state), notedK, "follow up", old); err != nil {
		t.Fatal(err)
	}
	putEntry(t, state, eval.Entry{Key: labeledK, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	rvSave(t, state, string(resumeK), nil)
	ls, err := letterstore.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Save(context.Background(), string(letterK), "Cover letter text.", "", nil); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runExpireScrapes(t, state, base, "--json")
	if err != nil {
		t.Fatalf("expire-scrapes failed: %v (stderr=%s)", err, stderr)
	}
	var out expireScrapesJSON
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode json: %v (%s)", err, stdout)
	}
	if out.Checked != 7 || out.Protected != 6 || out.Expired != 1 || out.Fresh != 0 {
		t.Fatalf("unexpected counts: %+v", out)
	}

	snap, err := ledger.ReadSnapshot(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	for _, k := range []posting.Key{savedK, appliedK, notedK, labeledK, resumeK, letterK} {
		if byKey[k].Status != posting.Digested {
			t.Errorf("protected key %s changed to %s", k, byKey[k].Status)
		}
	}
	if byKey[unmarkedK].Status != posting.Dead {
		t.Errorf("unmarked key %s = %s, want dead", unmarkedK, byKey[unmarkedK].Status)
	}
}

func TestJobsExpireScrapesRevivesOnRescrape(t *testing.T) {
	state := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := base.Add(-45 * 24 * time.Hour)

	k, err := posting.PageKey("www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/999")
	if err != nil {
		t.Fatal(err)
	}

	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	seedExpirePosting(t, l, k, "Staff Engineer", "https://www.linkedin.com/jobs/view/999", old, posting.Digested)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	if _, stderr, err := runExpireScrapes(t, state, base); err != nil {
		t.Fatalf("expire failed: %v (%s)", err, stderr)
	}

	// Re-scrape the same posting via ReconcilePartial: it should revive to Digested.
	rescrapeAt := base.Add(24 * time.Hour)
	l, err = ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	rec := pipeline.NewReconciler(l)
	board := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "Acme"}
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Page,
		Company:     "Acme",
		Title:       "Staff Engineer",
		Location:    "Remote",
		URL:         "https://www.linkedin.com/jobs/view/999",
		Description: "Build distributed systems in Go.",
		SeenAt:      rescrapeAt,
	}
	sum, err := rec.ReconcilePartial(context.Background(), board, []posting.Posting{p}, rescrapeAt)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reappeared != 1 {
		t.Fatalf("expected Reappeared=1, got %+v", sum)
	}
	got, ok := l.Get(k)
	if !ok {
		t.Fatalf("missing revived record %s", k)
	}
	if got.Status != posting.Digested || got.Annotations[pipeline.DiedFromKey] != "" {
		t.Fatalf("revived record = %s (died_from=%q), want digested with empty died_from", got.Status, got.Annotations[pipeline.DiedFromKey])
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Running expire-scrapes right after revival treats it as fresh, not expired.
	stdout, _, err := runExpireScrapes(t, state, rescrapeAt.Add(time.Hour), "--json")
	if err != nil {
		t.Fatalf("post-revival expire-scrapes failed: %v", err)
	}
	var out expireScrapesJSON
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Expired != 0 || out.Fresh != 1 {
		t.Fatalf("expected revived scrape to be fresh, got %+v", out)
	}
}

func TestJobsExpireScrapesLockContentionAndBadFlags(t *testing.T) {
	state := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	held, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	// Live run while locked must report ErrLocked in text mode and code:busy in --json mode.
	if _, _, err := runExpireScrapes(t, state, base); !errors.Is(err, ledger.ErrLocked) {
		t.Fatalf("text mode: expected ledger.ErrLocked, got %v", err)
	}
	stdout, _, err := runExpireScrapes(t, state, base, "--json")
	if err == nil {
		t.Fatalf("json mode: expected error while locked")
	}
	if !strings.Contains(stdout, `"code":"busy"`) {
		t.Fatalf("expected busy code in json error, got %s", stdout)
	}

	// Dry-run works even while the ledger is locked.
	if _, _, err := runExpireScrapes(t, state, base, "--dry-run", "--json"); err != nil {
		t.Fatalf("dry-run should succeed while locked, got %v", err)
	}

	// Bad --older-than values fail with usage error.
	for _, bad := range []string{"0d", "-5d", "abc", "0h", "-1h", "9999999999999d"} {
		if _, _, err := runExpireScrapes(t, state, base, "--dry-run", "--older-than", bad); err == nil {
			t.Errorf("expected error for --older-than=%q", bad)
		}
	}
}
