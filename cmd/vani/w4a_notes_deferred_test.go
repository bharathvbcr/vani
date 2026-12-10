package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// w4aDeferredLedger holds two scored postings whose note is waiting, one for
// each reason, one explained posting and one scored posting not yet gated.
func w4aDeferredLedger(t *testing.T) *memLedger {
	t.Helper()
	at := time.Date(2026, 10, 18, 15, 0, 0, 0, time.UTC)
	mk := func(key string, st posting.Status, ann map[string]string) *ledger.Record {
		return &ledger.Record{Key: posting.Key(key), Status: st, FirstSeen: at, LastEvent: at,
			Posting:     posting.Posting{Company: "Acme", Title: "Eng " + key, URL: "https://x.example/" + key},
			Annotations: ann}
	}
	m := &memLedger{recs: map[posting.Key]*ledger.Record{}}
	for _, r := range []*ledger.Record{
		mk("gh:a:unknown", posting.Scored, map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferUnknownRelevance}),
		mk("gh:a:budget", posting.Scored, map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget}),
		mk("gh:a:ready", posting.Explained, map[string]string{"score.total": "70"}),
		mk("gh:a:fresh", posting.Scored, nil),
	} {
		m.recs[r.Key] = r
	}
	return m
}

// w4aListed is whether the digest lists the posting k, by its link.
func w4aListed(md, k string) bool { return strings.Contains(md, "<https://x.example/"+k+">") }

func w4aPublishDigest(t *testing.T, l ledger.Ledger) string {
	t.Helper()
	_, stateDir := setup(t)
	e := &env{stateDir: stateDir, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	pub, err := e.publishDigest(context.Background(), &App{Ledger: l}, time.Date(2026, 10, 18, 16, 0, 0, 0, time.UTC), time.UTC, digestOptionsForTest())
	if err != nil || pub.path == "" {
		t.Fatalf("publish: %v, path %q", err, pub.path)
	}
	raw, err := os.ReadFile(pub.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A scored posting deferred for unknown relevance is held back from the digest
// and counted under "Notes deferred". A scored posting deferred because the
// daily notes budget was spent is published immediately with a note-pending
// indicator, counted under "Notes pending budget", and marked Digested while
// keeping AnnNotesDeferred = DeferBudget for post-rollover backfill (without
// being re-listed as new once backfilled).
func TestW4aDigestCountsPostingsWithDeferredNotes(t *testing.T) {
	l := w4aDeferredLedger(t)
	md := w4aPublishDigest(t, l)
	for _, k := range []string{"gh:a:unknown", "gh:a:fresh"} {
		if w4aListed(md, k) {
			t.Errorf("%s was digested before it should be:\n%s", k, md)
		}
	}
	for _, k := range []string{"gh:a:ready", "gh:a:budget"} {
		if !w4aListed(md, k) {
			t.Fatalf("%s is missing from the digest:\n%s", k, md)
		}
	}
	if !strings.Contains(md, "Note: pending daily notes budget") {
		t.Fatalf("budget-deferred role missing note-pending indicator:\n%s", md)
	}
	if !strings.Contains(md, "Notes deferred: 1 scored posting(s)") {
		t.Fatalf("the footer does not count the 1 unknown-relevance posting held back:\n%s", md)
	}
	if !strings.Contains(md, "Notes pending budget: 1 role(s)") {
		t.Fatalf("the footer does not count the 1 budget-deferred role listed without notes:\n%s", md)
	}
	if got := l.recs["gh:a:budget"]; got.Status != posting.Digested || got.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferBudget {
		t.Fatalf("budget-deferred role after MarkDigested: status=%s ann=%v", got.Status, got.Annotations)
	}

	// The later run: unknown relevance is resolved and explained; the already-digested
	// budget-deferred role is backfilled in place (status stays Digested).
	unk := l.recs["gh:a:unknown"]
	unk.Status, unk.Annotations = posting.Explained, map[string]string{"score.total": "70", pipeline.AnnNotesDeferred: ""}
	bud := l.recs["gh:a:budget"]
	bud.Annotations = map[string]string{"score.total": "70", ledger.AnnExplanation: "Strong fit.", pipeline.AnnNotesDeferred: ""}

	md = w4aPublishDigest(t, l)
	if !w4aListed(md, "gh:a:unknown") {
		t.Errorf("gh:a:unknown was not digested once explained:\n%s", md)
	}
	if w4aListed(md, "gh:a:budget") {
		t.Errorf("gh:a:budget was re-listed as new after note backfill:\n%s", md)
	}
	if strings.Contains(md, "Notes deferred") || strings.Contains(md, "Notes pending budget") {
		t.Errorf("the footer still counts postings whose notes were written:\n%s", md)
	}
}

// A day with nothing held back or pending says nothing about it.
func TestW4aDigestFooterOmitsZeroNotesDeferred(t *testing.T) {
	md, _ := digest.Render(nil, nil, time.Date(2026, 10, 18, 16, 0, 0, 0, time.UTC), digest.Counts{})
	if strings.Contains(md, "Notes deferred") || strings.Contains(md, "Notes pending budget") {
		t.Fatalf("digest:\n%s", md)
	}
}
