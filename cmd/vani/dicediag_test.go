package main

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
)

func TestDiceShortLine(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "ml"}
	if got := diceShortLine(b, dice.Stats{Listed: 9, Matched: 9, Read: 9}); got != "" {
		t.Fatalf("a whole listing logged %q", got)
	}
	line := diceShortLine(b, dice.Stats{Matched: 301, Read: 299, Tolerated: 1, Repeated: 3, ShortSearches: 1,
		Searches: []dice.SearchNote{{Term: "go", Counted: 201, Read: 200, Tolerated: 1, Repeated: 2}}})
	for _, want := range []string{"board dc/ml:", "read 299 of 301 counted", "1 tolerated in 1 short search(es)", "3 repeated", `"go" counted 201 read 200 tolerated 1 repeated 2`} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
	if strings.Contains(line, "\n") {
		t.Fatalf("line %q spans lines", line)
	}
	if got := diceShortLine(b, dice.Stats{Repeated: 1}); got == "" {
		t.Fatal("a repeat alone logged nothing")
	}
}
