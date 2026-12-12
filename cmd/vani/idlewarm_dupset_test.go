package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// A ledger with more distinct duplicate texts than the vector cache keeps must
// not make the idle warm embed forever: each window's saves evict vectors the
// next check then finds missing and warms again. The warm keeps to a stable
// working set (the newest texts, within the cache's cap) and then reports
// nothing to do, without loading the model.
func TestIdleWarmDupVectorsStayWithinTheCacheWorkingSet(t *testing.T) {
	f := newIdleFixture(t, 0)
	idleChunkDocs = 3
	oldCap := idleVectorEntries
	idleVectorEntries = 10
	t.Cleanup(func() { idleVectorEntries = oldCap })
	ctx := context.Background()
	base := now().Add(-48 * time.Hour)
	for i := 0; i < 25; i++ {
		f.addDupPosting(fmt.Sprintf("dc:acme:w%02d", i), posting.Digested, "Acme", fmt.Sprintf("Role %d", i), fmt.Sprintf("Working set duty %d", i))
		f.led.recs[posting.Key(fmt.Sprintf("dc:acme:w%02d", i))].FirstSeen = base.Add(time.Duration(i) * time.Minute)
	}
	if rep := warmSemantic(ctx, f.cfg, f.state, f.led.All(), nil, 40); rep.Note != "" {
		t.Fatalf("setup warmSemantic: %+v", rep)
	}
	var dupEmbeds atomic.Int32
	f.emb.hook = func(_ context.Context, texts []string) ([][]float32, error, bool) {
		for _, tx := range texts {
			if strings.Contains(tx, "Working set duty") {
				dupEmbeds.Add(1)
			}
		}
		return nil, nil, false
	}
	opens := f.opens.Load()

	f.w.step(ctx)
	st := f.state_(t)
	if st.Kind != idleDone || st.Last.DupWarmed == 0 {
		t.Fatalf("first window: %+v\n%s", st, f.log.String())
	}
	if st.Last.DupWarmed > idleVectorEntries {
		t.Errorf("the first window warmed %d duplicate vectors into a cache that keeps %d", st.Last.DupWarmed, idleVectorEntries)
	}
	warmed := dupEmbeds.Load()
	for i := 0; i < 3; i++ {
		f.w.step(ctx)
	}
	if st := f.state_(t); st.Kind != idleNothing || st.DupBacklog != 0 {
		t.Errorf("an unchanged ledger still has a duplicate backlog after a window: %+v", st)
	}
	if again := dupEmbeds.Load() - warmed; again != 0 {
		t.Errorf("an unchanged ledger embedded %d duplicate vectors again after the first window", again)
	}
	if got := f.opens.Load() - opens; got != 1 {
		t.Errorf("model loaded %d times for an unchanged ledger, want 1", got)
	}
	// The set kept is the newest postings.
	vc, err := semantic.OpenVectorCache(semanticDir(f.state), 0)
	if err != nil {
		t.Fatal(err)
	}
	lookup := semantic.NewCachedDupVectorLookup(f.emb, vc)
	for i := 24; i > 24-min(int(st.Last.DupWarmed), idleVectorEntries); i-- {
		if _, ok := lookup(fmt.Sprintf("Role %d", i), fmt.Sprintf("Working set duty %d", i)); !ok {
			t.Errorf("newest posting %d has no cached vector", i)
		}
	}
	if !strings.Contains(f.log.String(), "not warmed") {
		t.Errorf("the postings left out of the working set were not said:\n%s", f.log.String())
	}
}

// A ledger that fits the working set is warmed whole.
func TestIdleWarmDupVectorsWarmEverythingThatFits(t *testing.T) {
	f := newIdleFixture(t, 0)
	idleChunkDocs = 3
	oldCap := idleVectorEntries
	idleVectorEntries = 10
	t.Cleanup(func() { idleVectorEntries = oldCap })
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		f.addDupPosting(fmt.Sprintf("dc:acme:f%02d", i), posting.Digested, "Acme", fmt.Sprintf("Role %d", i), fmt.Sprintf("Fitting duty %d", i))
	}
	if rep := warmSemantic(ctx, f.cfg, f.state, f.led.All(), nil, 20); rep.Note != "" {
		t.Fatalf("setup warmSemantic: %+v", rep)
	}
	f.w.step(ctx)
	if st := f.state_(t); st.Kind != idleDone || st.Last.DupWarmed != 6 {
		t.Fatalf("state %+v\n%s", st, f.log.String())
	}
	f.w.step(ctx)
	if st := f.state_(t); st.Kind != idleNothing || st.DupBacklog != 0 {
		t.Fatalf("second step %+v", st)
	}
	if strings.Contains(f.log.String(), "not warmed") {
		t.Errorf("a ledger that fits said postings were left out:\n%s", f.log.String())
	}
}
