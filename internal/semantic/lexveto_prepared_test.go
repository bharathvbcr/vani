package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// vetoCorpus is every label the veto's fixtures name plus adversarial wordings.
func vetoCorpus(t *testing.T) []string {
	t.Helper()
	var texts []string
	for _, p := range loadLabelPairs(t) {
		texts = append(texts, p.A, p.B)
	}
	raw, err := os.ReadFile(filepath.FromSlash(tokenVectorsPath))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Label string `json:"label"`
		} `json:"cases"`
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		texts = append(texts, c.Label)
	}
	return append(texts,
		"", " ", "\t\n\u00a0", "the of and", "*", "(required)", "First name (required)", "First name *", "first   NAME",
		"Last name", "Current employer", "Previous employer", "Former employer",
		"Straße der Größe", "名前を入力してください", "ＦＩＲＳＴ ｎａｍｅ", "e-mail", "Email", "Mobile", "Cell phone",
		"Are you a U.S. citizen?", "Are you a United States citizen?", "résumé", "résumé!",
		strings.Repeat("alpha beta gamma ", 40)[:512], strings.Repeat("alpha beta gamma ", 40)[:511]+"x",
		strings.Repeat("é", 256), "First name", "First name",
	)
}

// The prepared veto returns what LexicalVeto returned before it was prepared,
// for every ordered pair of the corpus (oracleLexicalVeto is the old body).
func TestPreparedVetoMatchesTheOldLexicalVeto(t *testing.T) {
	texts := vetoCorpus(t)
	prep := make([]PreparedLabel, len(texts))
	for i, s := range texts {
		prep[i] = PrepareLabel(s)
	}
	vetoed := 0
	for i, a := range texts {
		for j, b := range texts {
			want := oracleLexicalVeto(a, b)
			if got := prep[i].Veto(prep[j]); got != want {
				t.Fatalf("Veto(%q, %q) = %q, old LexicalVeto %q", a, b, got, want)
			}
			if got := LexicalVeto(a, b); got != want {
				t.Fatalf("LexicalVeto(%q, %q) = %q, old %q", a, b, got, want)
			}
			if want != "" {
				vetoed++
			}
		}
	}
	if vetoed == 0 || vetoed == len(texts)*len(texts) {
		t.Fatalf("%d of %d pairs vetoed: the corpus does not exercise both answers", vetoed, len(texts)*len(texts))
	}
}

// TierPairs returns TierPair's tier for each pair, at every cosine band.
func TestTierPairsMatchesTierPair(t *testing.T) {
	texts := vetoCorpus(t)
	if len(texts) > 150 {
		texts = texts[len(texts)-150:]
	}
	cos := []float64{1, 0.99, 0.96, LikelyCos, 0.949, 0.9, PossibleCos, 0.5}
	var pairs []Pair
	for i := range texts {
		for j := i + 1; j < len(texts); j++ {
			pairs = append(pairs, Pair{A: i, B: j, Cos: cos[(i+j)%len(cos)]})
		}
	}
	got, err := TierPairs(context.Background(), texts, pairs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(pairs) {
		t.Fatalf("%d tiers for %d pairs", len(got), len(pairs))
	}
	for i, p := range pairs {
		if want := oracleTierPair(texts[p.A], texts[p.B], p.Cos); got[i] != want {
			t.Fatalf("pair %d (%q, %q, cos %v): %q, old TierPair %q", i, texts[p.A], texts[p.B], p.Cos, got[i], want)
		}
	}
	if none, err := TierPairs(context.Background(), nil, nil); err != nil || len(none) != 0 {
		t.Errorf("no pairs: %v, %v", none, err)
	}
}

// errAfter is a context that expires after n calls to Err: the call after the
// n-th reports DeadlineExceeded and closes Done at that moment, as a real
// deadline does, so a check by Err() or by Done() sees the same expiry.
type errAfter struct {
	n    int
	done chan struct{}
	once sync.Once
}

func newErrAfter(n int) *errAfter { return &errAfter{n: n, done: make(chan struct{})} }

func (c *errAfter) Err() error {
	if c.n > 0 {
		c.n--
		return nil
	}
	c.once.Do(func() { close(c.done) })
	return context.DeadlineExceeded
}

func (c *errAfter) Done() <-chan struct{}       { return c.done }
func (c *errAfter) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *errAfter) Value(any) any               { return nil }

// A deadline that passes mid-pass returns the error and no tiers, not the ones
// computed so far.
func TestTierPairsStopsAtTheDeadlineWithNoPartialList(t *testing.T) {
	texts := nearIdenticalTexts(40)
	var pairs []Pair
	for i := range texts {
		for j := i + 1; j < len(texts); j++ {
			pairs = append(pairs, Pair{A: i, B: j, Cos: 0.99})
		}
	}
	if len(pairs) < 4*tierCheckEvery {
		t.Fatalf("%d pairs is too few to cross several checks", len(pairs))
	}
	for _, live := range []int{0, 1, 3} {
		tiers, err := TierPairs(newErrAfter(live), texts, pairs)
		if !errors.Is(err, context.DeadlineExceeded) || tiers != nil {
			t.Errorf("expiring after %d checks: tiers %d, err %v", live, len(tiers), err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tiers, err := TierPairs(ctx, texts, pairs); !errors.Is(err, context.Canceled) || tiers != nil {
		t.Errorf("cancelled: tiers %d, err %v", len(tiers), err)
	}
}

// A deadline that passes after the last periodic check, in the final partial
// block, is still reported.
func TestTierPairsChecksAfterTheFinalBlock(t *testing.T) {
	texts := nearIdenticalTexts(4)
	pairs := make([]Pair, 2*tierCheckEvery+50) // checks at pairs 0, 128 and 256, then 50 more
	for i := range pairs {
		pairs[i] = Pair{A: i % 3, B: 3, Cos: 0.99}
	}
	ctx := newErrAfter(3) // the three periodic checks pass, the final one expires
	tiers, err := TierPairs(ctx, texts, pairs)
	if !errors.Is(err, context.DeadlineExceeded) || tiers != nil {
		t.Fatalf("tiers %d, err %v", len(tiers), err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Error("Done is not closed once Err reports the deadline")
	}
}

// With no pairs there is no periodic check; the result still follows the context.
func TestTierPairsWithNoPairsFollowsTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tiers, err := TierPairs(ctx, nil, nil); !errors.Is(err, context.Canceled) || tiers != nil {
		t.Errorf("cancelled: tiers %v, err %v", tiers, err)
	}
	if tiers, err := TierPairs(context.Background(), nil, []Pair{}); err != nil || tiers == nil || len(tiers) != 0 {
		t.Errorf("live: tiers %v, err %v", tiers, err)
	}
}

// A label with no content words is prepared once, not once per pair.
func TestTierPairsPreparesAnEmptyTokenLabelOnce(t *testing.T) {
	texts := []string{"the of and", "the of and", "the of and"}
	pairs := []Pair{{0, 1, 0.99}, {0, 2, 0.99}, {1, 2, 0.99}}
	tiers, err := TierPairs(context.Background(), texts, pairs)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range pairs {
		if want := oracleTierPair(texts[p.A], texts[p.B], p.Cos); tiers[i] != want {
			t.Errorf("pair %d: %q, want %q", i, tiers[i], want)
		}
	}
}
