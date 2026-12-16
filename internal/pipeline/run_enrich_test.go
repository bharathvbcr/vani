package pipeline

import (
	"context"
	"slices"
	"testing"
)

func TestRunExecutesEnrichBetweenBoardsAndNearDups(t *testing.T) {
	var order []string
	err := Run(context.Background(), RunStages{
		Start: func(context.Context) (func(), error) {
			order = append(order, "start")
			return nil, nil
		},
		Boards: func(context.Context) (BoardCounts, error) {
			order = append(order, "boards")
			return BoardCounts{Configured: 1, Read: 1}, nil
		},
		Enrich: func(context.Context) {
			order = append(order, "enrich")
		},
		NearDups: func(context.Context) error {
			order = append(order, "neardups")
			return nil
		},
		Plan: func() AdvancePlan {
			return AdvancePlan{Skip: true}
		},
		Deps: func() AdvanceDeps {
			return AdvanceDeps{}
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{"start", "boards", "enrich", "neardups"}
	if !slices.Equal(order, want) {
		t.Fatalf("stage order = %v, want %v", order, want)
	}
}

func TestRunEnrichRespectsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	nearDupsCalled := false
	err := Run(ctx, RunStages{
		Start:  func(context.Context) (func(), error) { return nil, nil },
		Boards: func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
		Enrich: func(context.Context) { cancel() },
		NearDups: func(context.Context) error {
			nearDupsCalled = true
			return nil
		},
		Plan: func() AdvancePlan { return AdvancePlan{Skip: true} },
		Deps: func() AdvanceDeps { return AdvanceDeps{} },
	})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if nearDupsCalled {
		t.Fatalf("NearDups must not run after context cancellation in Enrich")
	}
}
