package page

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// A board whose every posting is a bot wall read nothing: with a BadRowSink
// installed and MaxGone(1) == 1, skipping its one posting would list the board
// as empty and successful. It fails with ErrBotChallenge, as DetailStep fails a
// step whose every fetched row is bad with nothing reused.
func TestEveryPostingBotWalledFailsBoardEvenWithSink(t *testing.T) {
	r := &fakeRichBrowser{pages: map[string]PageDoc{
		listURL: {HTML: []byte(listing("/jobs/role-1"))},
		"https://careers.example.com/jobs/role-1": {
			HTML: []byte(`<html><head><title>Just a moment...</title></head><body><main><p>Verify you are human.</p></main></body></html>`),
		},
	}}
	var sinkCalls int
	ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { sinkCalls++ })
	got, err := newSrc(r).List(ctx, board())
	if !errors.Is(err, ErrBotChallenge) || got != nil {
		t.Fatalf("got=%+v err=%v, want nil and ErrBotChallenge", got, err)
	}
	if sinkCalls != 0 {
		t.Fatalf("sink called %d times, want none on board failure", sinkCalls)
	}
}
