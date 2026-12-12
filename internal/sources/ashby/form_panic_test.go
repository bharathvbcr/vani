package ashby

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// panicDoer panics on every request, standing in for a broken injected Doer.
type panicDoer struct{ calls atomic.Int32 }

func (p *panicDoer) Do(context.Context, *http.Request) (*http.Response, error) {
	p.calls.Add(1)
	panic("form doer exploded")
}

// A panic inside a form worker reaches the goroutine that called read, after
// every worker has stopped, so the board-level recovery can turn it into one
// board's error instead of the process ending.
func TestFormWorkerPanicReachesCaller(t *testing.T) {
	d := &panicDoer{}
	s := &source{d: d, now: time.Now}
	r := &formReader{opt: FormOptions{Known: func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false }}}
	r.left.Store(MaxFormsPerRun)
	out := make([]posting.Posting, 8)
	ids := make([]string, len(out))
	for i := range out {
		out[i].Key = posting.Key("ashby:board:id" + string(rune('a'+i)))
		ids[i] = "id" + string(rune('a'+i))
	}
	var got any
	func() {
		defer func() { got = recover() }()
		_ = r.read(context.Background(), s, sources.Board{Token: "board"}, out, ids)
	}()
	if got != "form doer exploded" {
		t.Fatalf("recovered %v, want the worker's panic on the caller's goroutine", got)
	}
	if n := d.calls.Load(); n < 1 || n > int32(formFanOut) {
		t.Fatalf("%d form requests after the first panic, want 1..%d (dispatch stops)", n, formFanOut)
	}
}
