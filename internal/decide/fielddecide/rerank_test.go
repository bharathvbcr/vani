package fielddecide

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
)

// recRanker records every query and document a re-rank was given, then ranks
// with the offline fake embedder (education, degree and diploma are synonyms).
type recRanker struct {
	mu      sync.Mutex
	queries []string
	docs    []string
	calls   int
	err     error
	inner   *semantic.Ranker
}

func newRecRanker(dir string) *recRanker {
	e := semantic.NewFakeEmbedder(256, [][]string{{"education", "degree", "diploma"}, {"salary", "pay", "compensation"}})
	return &recRanker{inner: semantic.NewRanker(e, dir, semantic.KindQuery, semantic.KindDocument)}
}

func (r *recRanker) Rank(ctx context.Context, query string, docs []string) ([]float64, error) {
	r.mu.Lock()
	r.calls++
	r.queries = append(r.queries, query)
	r.docs = append(r.docs, docs...)
	err := r.err
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return r.inner.Rank(ctx, query, docs)
}

func textField(label string) fieldtriage.Field {
	return fieldtriage.Field{ID: "f1", Label: label, Kind: fieldtriage.KindText}
}

func ans(key, value string, labels ...string) autofill.Answer {
	return autofill.Answer{Key: key, Labels: labels, Value: []string{value}}
}

func values(cs []Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Value
	}
	return out
}

func standardBank() []autofill.Answer {
	return []autofill.Answer{
		ans("favourite_colour", "teal"),
		ans("degree", "Bachelor of Science"),
		ans("years_experience", "five"),
		ans("notice_period", "two weeks"),
	}
}

func TestRerankFindsTheAnswerWordOverlapCannotSee(t *testing.T) {
	bank := standardBank()
	label := "Level of education"
	if got := retrieve(label, bank); len(got) != 0 {
		t.Fatalf("the lexical baseline already finds %v: the test proves nothing", values(got))
	}
	b := &fake{reply: pick(0)}
	rr := newRecRanker("")
	a := newAsker(true, b, t.TempDir()).WithRerank(NewRerank(true, rr))
	res := a.Input(context.Background(), textField(label), bank)
	if res.Reading != decide.Answered || res.Rank != RankEmbedding {
		t.Fatalf("proposal = %+v", res.Proposal)
	}
	if got := values(res.Candidates); got[0] != "Bachelor of Science" || len(got) != 4 {
		t.Fatalf("candidates = %v, want the education answer first of all four", got)
	}
	if got := b.asked[0].Slots[0].Options; !slices.Equal(got, values(res.Candidates)) {
		t.Fatalf("options asked %v differ from candidates %v", got, values(res.Candidates))
	}
}

func TestRerankOffIsTheLexicalPathAndTouchesNothing(t *testing.T) {
	bank := append(standardBank(), ans("education_level", "Master", "Level of education"), ans("degree_title", "MSc", "Level of education"))
	label := "Level of education"
	dir := t.TempDir()
	rr := newRecRanker(filepath.Join(dir, "semantic"))
	rr.err = errors.New("must not be called")
	for name, a := range map[string]*Asker{
		"flag off":     newAsker(true, &fake{reply: pick(0)}, dir).WithRerank(NewRerank(false, rr)),
		"no ranker":    newAsker(true, &fake{reply: pick(0)}, dir).WithRerank(NewRerank(true, nil)),
		"nil rerank":   newAsker(true, &fake{reply: pick(0)}, dir).WithRerank(nil),
		"never set":    newAsker(true, &fake{reply: pick(0)}, dir),
		"asker is off": newAsker(false, &fake{reply: pick(0)}, dir).WithRerank(NewRerank(true, rr)),
	} {
		res := a.Input(context.Background(), textField(label), bank)
		if res.Rank != "" {
			t.Errorf("%s: rank token %q with re-rank off", name, res.Rank)
		}
		if name != "asker is off" && !slices.Equal(values(res.Candidates), values(retrieve(label, bank))) {
			t.Errorf("%s: candidates %v differ from the lexical path %v", name, values(res.Candidates), values(retrieve(label, bank)))
		}
	}
	if rr.calls != 0 {
		t.Fatalf("the ranker was called %d times with re-rank off", rr.calls)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("re-rank off wrote %d entries to the state dir", len(ents))
	}
	var nilRerank *Rerank
	if s, tok := nilRerank.Scores(context.Background(), "q", []string{"d"}); s != nil || tok != "" {
		t.Fatalf("nil Rerank scored: %v %q", s, tok)
	}
}

// Whatever the embedder says, the list is a subset of the bank's own answers:
// no duplicate value, no more than MaxCandidates, the same order every run.
func TestRerankedCandidatesArePermutedBankAnswersAndDeterministic(t *testing.T) {
	var bank []autofill.Answer
	for i := 0; i < 40; i++ {
		bank = append(bank, ans(fmt.Sprintf("topic_%02d", i), fmt.Sprintf("value %d", i%30), "preferred topic"))
	}
	own := map[string]bool{}
	for _, a := range bank {
		own[a.Value[0]] = true
	}
	var first []string
	for run := 0; run < 3; run++ {
		a := newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, newRecRanker("")))
		res := a.Input(context.Background(), textField("Preferred topic"), bank)
		got := values(res.Candidates)
		if len(got) != MaxCandidates {
			t.Fatalf("%d candidates, want %d", len(got), MaxCandidates)
		}
		seen := map[string]bool{}
		for _, v := range got {
			if !own[v] || seen[v] {
				t.Fatalf("candidate %q is not a distinct bank value", v)
			}
			seen[v] = true
		}
		if run == 0 {
			first = got
		} else if !slices.Equal(first, got) {
			t.Fatalf("run %d order %v differs from %v", run, got, first)
		}
	}
}

// unserved is a backend whose task Lappi does not serve (not trained yet).
type unserved struct{ *fake }

func (unserved) Serves(string) bool { return false }

func TestNothingIsEmbeddedForAQuestionThatWillNotBeAsked(t *testing.T) {
	// Two answers that word overlap finds, so the question reaches the backend.
	bank := append(standardBank(), ans("education_level", "Master", "Level of education"), ans("degree_title", "MSc", "Level of education"))
	for name, c := range map[string]struct {
		a     func(rr *recRanker) *Asker
		field fieldtriage.Field
		want  string
	}{
		"no backend": {func(rr *recRanker) *Asker {
			return newAsker(true, nil, t.TempDir()).WithRerank(NewRerank(true, rr))
		}, textField("Level of education"), "no_backend"},
		"sensitive label": {func(rr *recRanker) *Asker {
			return newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, rr))
		}, textField("Are you legally authorized to work in the United States?"), "sensitive"},
		"task not served": {func(rr *recRanker) *Asker {
			return newAsker(true, unserved{&fake{reply: pick(0)}}, t.TempDir()).WithRerank(NewRerank(true, rr))
		}, textField("Level of education"), "not_served"},
	} {
		dir := t.TempDir()
		rr := newRecRanker(dir)
		res := c.a(rr).Input(context.Background(), c.field, bank)
		if res.Reading != decide.NotAsked || res.Detail != c.want {
			t.Errorf("%s: %+v, want not_asked %s", name, res.Proposal, c.want)
		}
		if rr.calls != 0 {
			t.Errorf("%s: the ranker was called %d times for a question that was not asked", name, rr.calls)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%s: %d files written", name, len(ents))
		}
	}
}

func TestRerankFailureKeepsTheLexicalCandidatesAndNamesTheCause(t *testing.T) {
	bank := []autofill.Answer{
		ans("education_level", "Master", "Level of education"),
		ans("degree_title", "MSc", "Level of education"),
		ans("favourite_colour", "teal"),
	}
	label := "Level of education"
	want := values(retrieve(label, bank))
	if len(want) != 2 {
		t.Fatalf("lexical baseline = %v", want)
	}
	for name, c := range map[string]struct {
		err   error
		token string
	}{
		"unavailable": {semantic.ErrUnavailable, RankUnavailable},
		"bad rows":    {semantic.ErrEmbed, RankFailed},
		"timeout":     {context.DeadlineExceeded, RankFailed},
		"bounds":      {semantic.ErrBounds, RankFailed},
	} {
		rr := newRecRanker("")
		rr.err = errors.Join(c.err, errors.New("ZQXV echoed "+label))
		res := newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, rr)).Input(context.Background(), textField(label), bank)
		if res.Rank != c.token || res.Reading != decide.Answered {
			t.Errorf("%s: %+v, want rank %q and the question still asked", name, res.Proposal, c.token)
		}
		if got := values(res.Candidates); !slices.Equal(got, want) {
			t.Errorf("%s: candidates %v, want the lexical %v", name, got, want)
		}
	}
}

// Only wordings of answers the rules allow reach the ranker, and never a value.
func TestOnlyAllowedWordingsReachTheRanker(t *testing.T) {
	bank := []autofill.Answer{
		ans("preferred_topic", "VALUE-SEED-ok"),
		{Key: "notes", Labels: []string{"Anything else"}, Value: []string{"VALUE-SEED-ok-2"}},
		ans("ZQXV_email", "VALUE-SEED-mail@example.test", "ZQXV Email address"),
		{Key: "ZQXV_contact", Value: []string{"VALUE-SEED-1"}, Kind: "tel"},
		ans("ZQXV_phone_number", "VALUE-SEED-2"),
		ans("ZQXV_first_name", "VALUE-SEED-3", "ZQXV first name"),
		ans("ZQXV_home_address", "VALUE-SEED-4"),
		ans("ZQXV_current_employer", "VALUE-SEED-5"),
		ans("ZQXV_school", "VALUE-SEED-6"),
		ans("ZQXV_graduation_date", "VALUE-SEED-7"),
		ans("ZQXV_linkedin", "VALUE-SEED-8", "ZQXV LinkedIn profile"),
		ans("ZQXV_work_authorization", "VALUE-SEED-9", "Are you legally authorized to work"),
		ans("ZQXV_home_city", "VALUE-SEED-10"),
		{Key: "ZQXV_review", Value: []string{"VALUE-SEED-11"}, Review: true},
		{Key: "ZQXV_secret", Value: []string{"VALUE-SEED-12"}, Kind: "password"},
		{Key: "ZQXV_multi", Value: []string{"VALUE-SEED-13", "VALUE-SEED-14"}},
		{Key: "ZQXV_birth", Labels: []string{"ZQXV date of birth"}, Value: []string{"VALUE-SEED-15"}},
		{Key: "ZQXV_role", Labels: []string{"Current role employer"}, Value: []string{"VALUE-SEED-16"}},
	}
	rr := newRecRanker("")
	a := newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, rr))
	res := a.Input(context.Background(), textField("Preferred topic"), bank)
	if rr.calls == 0 {
		t.Fatal("the ranker was never called: the test proves nothing")
	}
	for _, d := range append(rr.docs, rr.queries...) {
		if strings.Contains(d, "ZQXV") || strings.Contains(d, "VALUE-SEED") {
			t.Errorf("a barred wording or a value reached the ranker: %q", d)
		}
	}
	if got := values(res.Candidates); len(got) < 2 || got[0] != "VALUE-SEED-ok" {
		t.Fatalf("candidates = %v", got)
	}
	// An answer barred from the embedder but not personal (an employer) is still
	// found by word overlap, ahead of the ranked ones.
	res = a.Input(context.Background(), textField("Current role"), bank)
	if got := values(res.Candidates); res.Rank != RankEmbedding || len(got) < 2 || got[0] != "VALUE-SEED-16" {
		t.Fatalf("the lexical match for a barred answer is not first: rank %q, %v", res.Rank, got)
	}
	// A personal field (email) is not asked: nothing is retrieved, ranked or
	// offered for it.
	calls := rr.calls
	res = a.Input(context.Background(), textField("ZQXV Email address"), bank)
	if res.Reading != decide.NotAsked || res.Detail != "personal_field" || res.Candidates != nil || rr.calls != calls {
		t.Fatalf("an email field: %+v, candidates %v, %d ranker calls", res.Proposal, values(res.Candidates), rr.calls-calls)
	}
	for _, d := range append(rr.docs, rr.queries...) {
		if strings.Contains(d, "ZQXV") || strings.Contains(d, "VALUE-SEED") {
			t.Errorf("a barred wording or a value reached the ranker: %q", d)
		}
	}
	// A field label is read with its separators as spaces too.
	a.Input(context.Background(), textField("ZQXV_home_city"), bank)
	for _, q := range rr.queries {
		if strings.Contains(q, "ZQXV") {
			t.Errorf("a barred field label reached the ranker: %q", q)
		}
	}
}

func TestRerankNoSeededTextLeavesTheAsker(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevSlog := log.Writer(), slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(prevLog); slog.SetDefault(prevSlog) })

	dir := t.TempDir()
	bank := []autofill.Answer{
		{Key: canaryKey, Labels: []string{canaryLabel + " degree"}, Value: []string{canaryValue}},
		{Key: canaryKey + "2", Labels: []string{canaryLabel + " degree"}, Value: []string{canaryValue + "-b"}},
		{Key: canaryKey + "3", Labels: []string{canaryLabel + " education"}, Value: []string{canaryValue + "-c"}},
	}
	field := fieldtriage.Field{ID: canaryID, Label: canaryLabel + " education", Kind: fieldtriage.KindText}
	var out [][]byte
	var errs []string
	for name, rr := range map[string]*recRanker{"ok": newRecRanker(filepath.Join(dir, "semantic")), "echoing error": {err: errors.New(canaryValue + canaryLabel + canaryKey)}} {
		a := newAsker(true, &fake{reply: pick(1)}, dir).WithRerank(NewRerank(true, rr))
		res := a.Input(context.Background(), field, bank)
		if name == "ok" && res.Rank != RankEmbedding {
			t.Fatalf("ok: rank %q: the cache path was not exercised", res.Rank)
		}
		b, err := json.Marshal(res.Proposal)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
		if err := a.Record(res.Proposal, 0); err != nil {
			errs = append(errs, err.Error())
		}
	}
	hay := append(out, []byte(strings.Join(errs, "\n")), logs.Bytes())
	evs, skipped, err := ReadEvents(dir)
	if err != nil || len(evs) == 0 || skipped != 0 {
		t.Fatalf("events: %v %d (skipped %d)", err, len(evs), skipped)
	}
	eb, _ := json.Marshal(evs)
	hay = append(hay, eb)
	files := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		raw, _ := os.ReadFile(p)
		hay = append(hay, raw, []byte(p))
		return nil
	})
	if files < 2 {
		t.Fatalf("%d files written: the vector cache and the event log should both exist", files)
	}
	for i, h := range hay {
		if bytes.Contains(h, []byte("ZQXV")) {
			t.Errorf("seeded text found in sink %d: %.200s", i, h)
		}
	}
}

// Every key and label of an answer decides whether its wordings may be
// embedded, read with its separators as spaces: a barred word in a fifth label
// or behind an underscore keeps the whole answer away from the ranker.
func TestEveryWordingOfAnAnswerIsCheckedBeforeItIsEmbedded(t *testing.T) {
	bank := append(standardBank(),
		autofill.Answer{Key: "zqxv_later", Labels: []string{"zqxv one", "zqxv two", "zqxv three", "zqxv four", "zqxv five", "Email"}, Value: []string{"VALUE-SEED-a"}},
		autofill.Answer{Key: "zqxv_reach", Labels: []string{"zqxv_email_address"}, Value: []string{"VALUE-SEED-b"}},
		autofill.Answer{Key: "zqxv_where", Labels: []string{"zqxv-home-city"}, Value: []string{"VALUE-SEED-c"}},
	)
	rr := newRecRanker("")
	a := newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, rr))
	a.Input(context.Background(), textField("Preferred topic"), bank)
	if rr.calls == 0 {
		t.Fatal("the ranker was never called: the test proves nothing")
	}
	for _, d := range rr.docs {
		if strings.Contains(strings.ToLower(d), "zqxv") {
			t.Errorf("a wording of an answer with a barred label reached the ranker: %q", d)
		}
	}
}

// A field with fewer than two distinct allowed values is not asked, so it is
// not ranked either: the model is not loaded and the vector cache not written
// for a question that will never be put.
func TestAFieldThatWillNotBeAskedIsNotRanked(t *testing.T) {
	for name, bank := range map[string][]autofill.Answer{
		"one answer":      {ans("degree", "Bachelor of Science")},
		"one value twice": {ans("degree", "Bachelor of Science"), ans("highest_degree", "Bachelor of Science")},
	} {
		rr := newRecRanker(t.TempDir())
		a := newAsker(true, &fake{reply: pick(0)}, t.TempDir()).WithRerank(NewRerank(true, rr))
		res := a.Input(context.Background(), textField("Level of education"), bank)
		if res.Proposal.Reading != decide.NotAsked || res.Proposal.Detail != "too_few_candidates" {
			t.Errorf("%s: reading %s %q, want not_asked too_few_candidates", name, res.Proposal.Reading, res.Proposal.Detail)
		}
		if rr.calls != 0 {
			t.Errorf("%s: the ranker was called %d times for a field that is not asked", name, rr.calls)
		}
	}
}
