package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// errSyntheticClose is an ordinary close error, neither closer sentinel.
var errSyntheticClose = errors.New("synthetic model close failure")

// closeFailing makes openEmbedder return the fake embedder with a close that
// fails at once with errSyntheticClose.
func closeFailing(t *testing.T) {
	t.Helper()
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return semantic.NewFakeEmbedder(256, semSynonyms), func() error { return errSyntheticClose }, nil
	}
}

// wantOneCloseLine checks text has exactly one line with prefix and that it
// names the close error.
func wantOneCloseLine(t *testing.T, text, prefix string) {
	t.Helper()
	var hits []string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, prefix) && strings.Contains(l, errSyntheticClose.Error()) {
			hits = append(hits, l)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("%d lines name the close error under %q, want 1:\n%s", len(hits), prefix, text)
	}
}

// answers similar: an ordinary close error leaves the reply as it was and is
// one stderr line.
func TestEmbedCloseErrorAnswersSimilarOneLine(t *testing.T) {
	_, _ = semanticSetup(t)
	req := reqJSON(t, []string{"LinkedIn URL", "LinkedIn profile URL"}, nil)
	_, clean, _ := askSimilar(t, req, 0)
	closeFailing(t)
	r, out, errOut := askSimilar(t, req, 0)
	if !r.Available || out != clean {
		t.Fatalf("reply changed by a close error:\n%s\nwas:\n%s", out, clean)
	}
	wantOneCloseLine(t, errOut, "vani: answers similar: ")
}

// relevance --what-if-summary: an ordinary close error is one stderr line.
func TestEmbedCloseErrorSummaryWhatIfOneLine(t *testing.T) {
	semanticAuditedState(t)
	isolateTemp(t)
	closeFailing(t)
	_, errOut := mustCode(t, 0, "relevance", "--json", "--what-if-summary", writeDraft(t, "Data analyst roles in SQL"))
	wantOneCloseLine(t, errOut, "vani: summary what-if: ")
}

// kbmatch run: an ordinary error from the focus closer is one stderr line.
func TestEmbedCloseErrorKBMatchOneLine(t *testing.T) {
	k := twoPostings(t)
	f := &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core", "Marketing Lead": "adjacent"})}
	useFake(t, f)
	k.cfg.Semantic.Snapshot = filepath.Join(filepath.Dir(k.cfgPath), "snapshot")
	k.save(t)
	kbmatchFocus = func(context.Context, config.Config, string, semantic.Profile) (func(context.Context, posting.Posting) ([]kbmatch.Focus, error), func() error, error) {
		return func(context.Context, posting.Posting) ([]kbmatch.Focus, error) {
			return []kbmatch.Focus{{Label: "Synthetic", Text: "Synthetic line"}}, nil
		}, func() error { return errSyntheticClose }, nil
	}
	_, errOut := mustCode(t, 0, "kbmatch", "run")
	wantOneCloseLine(t, errOut, "vani: kbmatch: ")
}

// The idle warm logs an ordinary close error.
func TestEmbedCloseErrorIdleWarmLogged(t *testing.T) {
	f := newIdleFixture(t, 2)
	f.w.step(context.Background())
	if f.closes.Load() != 1 {
		t.Fatalf("setup: %d closes", f.closes.Load())
	}
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return f.emb, func() error { return errSyntheticClose }, nil
	}
	f.addPosting(5)
	f.w.step(context.Background())
	wantOneCloseLine(t, f.log.String(), "vani: idle warm: ")
}

// The near-duplicate finish warns of an ordinary close error.
func TestEmbedCloseErrorNearDupFinishWarns(t *testing.T) {
	f := ndSetup(t)
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return semantic.NewFakeEmbedder(256, semSynonyms), func() error { return errSyntheticClose }, nil
	}
	sim, finish := f.w.nearDupSimilarity(context.Background())
	if sim == nil {
		t.Fatalf("no similarity; warnings: %s", f.warn.String())
	}
	finish()
	wantOneCloseLine(t, f.warn.String(), "near-duplicate cosine: ")
}

// semantic warm carries an ordinary close error in its report note.
func TestEmbedCloseErrorWarmNoted(t *testing.T) {
	cfgPath, state := semanticSetup(t)
	closeFailing(t)
	rep, _ := runWarmBounded(t, cfgPath, state, 30*time.Second)
	if !strings.Contains(rep.Note, errSyntheticClose.Error()) {
		t.Fatalf("report note %q does not carry the close error", rep.Note)
	}
}
