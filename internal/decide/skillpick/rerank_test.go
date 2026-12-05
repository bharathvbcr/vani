package skillpick

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
)

// recRanker records every query and document it is given, then ranks with the
// offline fake embedder (kubernetes and k8s are synonyms).
type recRanker struct {
	mu    sync.Mutex
	calls int
	docs  []string
	qs    []string
	err   error
	inner *semantic.Ranker
}

func newRecRanker(dir string) *recRanker {
	e := semantic.NewFakeEmbedder(256, [][]string{{"kubernetes", "k8s"}, {"postgres", "postgresql"}})
	return &recRanker{inner: semantic.NewRanker(e, dir, semantic.KindQuery, semantic.KindDocument)}
}

func (r *recRanker) Rank(ctx context.Context, q string, docs []string) ([]float64, error) {
	r.mu.Lock()
	r.calls++
	r.qs = append(r.qs, q)
	r.docs = append(r.docs, docs...)
	err := r.err
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return r.inner.Rank(ctx, q, docs)
}

const synReq = "Production experience running k8s"

// skillsWithSynonym is 20 distinct skills, the synonym of the requirement's
// "k8s" last, so word overlap (ties in list order) cuts it.
func skillsWithSynonym() []string {
	s := names(19)
	return append(s, "Kubernetes")
}

func TestRerankedShortlistKeepsASkillWordOverlapCuts(t *testing.T) {
	skills := skillsWithSynonym()
	if slices.Contains(Shortlist(synReq, skills), "Kubernetes") {
		t.Fatal("the lexical shortlist already keeps the synonym: the test proves nothing")
	}
	rr := newRecRanker("")
	a := newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
	got, tok := a.shortlist(context.Background(), synReq, skills)
	if tok != fielddecide.RankEmbedding || len(got) != MaxOptions || got[0] != "Kubernetes" {
		t.Fatalf("shortlist = %v token %q", got, tok)
	}
}

func TestRerankedShortlistIsAPermutationSubsetAndDeterministic(t *testing.T) {
	skills := names(60)
	own := map[string]bool{}
	for _, s := range skills {
		own[s] = true
	}
	var first []string
	for i := 0; i < 3; i++ {
		a := newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, newRecRanker("")))
		got, tok := a.shortlist(context.Background(), synReq, skills)
		if tok != fielddecide.RankEmbedding || len(got) != MaxOptions {
			t.Fatalf("%v %q", got, tok)
		}
		seen := map[string]bool{}
		for _, s := range got {
			if !own[s] || seen[s] {
				t.Fatalf("%q is not a distinct skill of the list", s)
			}
			seen[s] = true
		}
		if i == 0 {
			first = got
		} else if !slices.Equal(first, got) {
			t.Fatalf("order differs between runs: %v vs %v", first, got)
		}
	}
}

func TestRerankAtOrUnderTheCapIsNeverRankedAndOffIsTheLexicalPath(t *testing.T) {
	dir := t.TempDir()
	rr := newRecRanker(filepath.Join(dir, "semantic"))
	rr.err = errors.New("must not be called")
	skills := skillsWithSynonym()
	for name, a := range map[string]*Asker{
		"flag off":   newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(false, rr)),
		"no ranker":  newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, nil)),
		"nil rerank": newAsker(true, &fake{reply: pick(0)}).WithRerank(nil),
		"never set":  newAsker(true, &fake{reply: pick(0)}),
	} {
		got, tok := a.shortlist(context.Background(), synReq, skills)
		if tok != "" || !slices.Equal(got, Shortlist(synReq, skills)) {
			t.Errorf("%s: %v %q, want the lexical shortlist and no token", name, got, tok)
		}
	}
	on := newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
	if got, tok := on.shortlist(context.Background(), synReq, names(MaxOptions)); tok != "" || len(got) != MaxOptions {
		t.Errorf("a list at the cap: %v %q", got, tok)
	}
	off := newAsker(false, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
	if r := off.PickFrom(context.Background(), synReq, eligibleOnly("e1"), bankOf(map[string]string{"e1": "Go, Rust"})); r.Detail != "disabled" || r.Rank != "" {
		t.Errorf("disabled asker: %+v", r)
	}
	if rr.calls != 0 {
		t.Fatalf("the ranker was called %d times", rr.calls)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("%d entries written with re-rank off", len(ents))
	}
}

// unserved is a backend whose task Lappi does not serve (not trained yet).
type unserved struct{ *fake }

func (unserved) Serves(string) bool { return false }

// A question that will not be asked is not embedded for: no backend, a sensitive
// requirement, an invalid one or an unserved task read not_asked before the
// ranker (and so the model and the cache) is touched.
func TestNothingIsEmbeddedForAQuestionThatWillNotBeAsked(t *testing.T) {
	bank := bankOf(map[string]string{
		"e1": strings.Join(names(10), ", "), "e2": strings.Join(names(20)[10:], ", "),
	})
	el := eligibleOnly("e1", "e2")
	for name, c := range map[string]struct {
		a    func(rr *recRanker) *Asker
		req  string
		want string
	}{
		"no backend": {func(rr *recRanker) *Asker {
			return newAsker(true, nil).WithRerank(fielddecide.NewRerank(true, rr))
		}, synReq, "no_backend"},
		"sensitive requirement": {func(rr *recRanker) *Asker {
			return newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
		}, "Must have work authorization in the United States", "sensitive"},
		"invalid requirement": {func(rr *recRanker) *Asker {
			return newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
		}, "  ", "invalid_requirement"},
		"task not served": {func(rr *recRanker) *Asker {
			return newAsker(true, unserved{&fake{reply: pick(0)}}).WithRerank(fielddecide.NewRerank(true, rr))
		}, synReq, "not_served"},
	} {
		dir := t.TempDir()
		rr := newRecRanker(dir)
		r := c.a(rr).PickFrom(context.Background(), c.req, el, bank)
		if r.Reading != decide.NotAsked || r.Detail != c.want {
			t.Errorf("%s: %+v, want not_asked %s", name, r.Proposal, c.want)
		}
		if rr.calls != 0 {
			t.Errorf("%s: the ranker was called %d times for a question that was not asked", name, rr.calls)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%s: %d files written", name, len(ents))
		}
	}
}

func TestRerankFailureKeepsTheLexicalShortlistAndNamesTheCause(t *testing.T) {
	skills := skillsWithSynonym()
	want := Shortlist(synReq, skills)
	for name, c := range map[string]struct {
		err   error
		token string
	}{
		"unavailable": {semantic.ErrUnavailable, fielddecide.RankUnavailable},
		"bad rows":    {semantic.ErrEmbed, fielddecide.RankFailed},
		"timeout":     {context.DeadlineExceeded, fielddecide.RankFailed},
	} {
		rr := newRecRanker("")
		rr.err = errors.Join(c.err, errors.New("ZQXV echoed "+synReq))
		a := newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
		got, tok := a.shortlist(context.Background(), synReq, skills)
		if tok != c.token || !slices.Equal(got, want) {
			t.Errorf("%s: %v %q, want the lexical shortlist and %q", name, got, tok, c.token)
		}
	}
}

// Only the eligible skills reach the ranker, and the requirement is the query.
func TestOnlyEligibleSkillsReachTheRanker(t *testing.T) {
	e1 := names(10)
	e2 := names(20)[10:]
	bank := bankOf(map[string]string{
		"e1": strings.Join(e1, ", "),
		"e2": strings.Join(e2, ", "),
		"e3": "ZQXV-ineligible-a, ZQXV-ineligible-b, ZQXV-ineligible-c, ZQXV-ineligible-d, ZQXV-ineligible-e, ZQXV-ineligible-f",
	})
	rr := newRecRanker("")
	b := &fake{reply: pick(0)}
	a := newAsker(true, b).WithRerank(fielddecide.NewRerank(true, rr))
	r := a.PickFrom(context.Background(), synReq, eligibleOnly("e1", "e2"), bank)
	// 20 eligible skills exceed the cap, so the shortlist is ranked.
	if r.Rank != fielddecide.RankEmbedding || r.Options != MaxOptions {
		t.Fatalf("%+v", r.Proposal)
	}
	if rr.calls != 1 || len(rr.docs) != 20 || rr.qs[0] != synReq {
		t.Fatalf("calls %d, %d docs, queries %q", rr.calls, len(rr.docs), rr.qs)
	}
	for _, d := range rr.docs {
		if strings.Contains(d, "ZQXV") {
			t.Errorf("an ineligible skill reached the ranker: %q", d)
		}
	}
	for _, o := range b.asked[0].Slots[0].Options {
		if strings.Contains(o, "ZQXV") {
			t.Errorf("an ineligible skill was offered: %q", o)
		}
	}
}

func TestRerankNoSeededTextLeavesThePicker(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevSlog := log.Writer(), slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(prevLog); slog.SetDefault(prevSlog) })

	dir := t.TempDir()
	skills := make([]string, 20)
	for i := range skills {
		skills[i] = fmt.Sprintf("%s-%02d", secretSkill, i)
	}
	var out [][]byte
	for name, rr := range map[string]*recRanker{"ok": newRecRanker(dir), "echoing error": {err: errors.New(secretSkill + secretReq)}} {
		a := newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr))
		got, tok := a.shortlist(context.Background(), secretReq, skills)
		if name == "ok" && tok != fielddecide.RankEmbedding {
			t.Fatalf("ok: %v %q: the cache path was not exercised", got, tok)
		}
		raw, err := json.Marshal(a.Pick(context.Background(), secretReq, got))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw, []byte(tok))
	}
	out = append(out, logs.Bytes())
	files := 0
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		files++
		raw, _ := os.ReadFile(p)
		out = append(out, raw, []byte(p))
		return nil
	})
	if files == 0 {
		t.Fatal("no vector cache was written: the test is not exercising it")
	}
	for i, raw := range out {
		if bytes.Contains(raw, []byte("ZQXV")) {
			t.Errorf("seeded text found in sink %d: %.200s", i, raw)
		}
	}
}
