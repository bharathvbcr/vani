package autofill

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// Review findings on PR #43, each with the extension's twin in
// extension/test/autofill-review43.test.ts.

// TestResidenceWordingVector: a saved answer to "Where do you live?" is the
// applicant's city however it is worded (residence_wordings).
func TestResidenceWordingVector(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/personal-containment.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Residence []struct {
			Text      string `json:"text"`
			Residence bool   `json:"residence"`
		} `json:"residence_wordings"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Residence) < 5 {
		t.Fatalf("vector: %v (%d)", err, len(v.Residence))
	}
	for _, c := range v.Residence {
		if got := residenceWording(c.Text); got != c.Residence {
			t.Errorf("residenceWording(%q) = %v, want %v", c.Text, got, c.Residence)
		}
	}
	a := Answer{Key: "q_1", Labels: []string{"Where do you live?"}, Kind: "text", Value: []string{"Zqtown"}}
	if !PersonalAnswer(a) {
		t.Error("an answer to Where do you live? is not withheld")
	}
	f := Field{ID: "f1", Label: "Where are you currently located?", Kind: "text", Value: []string{"Zqtown"}}
	if !(withholding{}).personalField(f) {
		t.Error("a field asking where the applicant is located is sent with its value")
	}
}

// TestIdentWordsOverflowFailsClosed: past maxIdents identifying words, every
// non-empty text holds one; under it, the last saved value is still found.
func TestIdentWordsOverflowFailsClosed(t *testing.T) {
	bank := func(n int) []Answer {
		out := make([]Answer, n)
		for i := range out {
			out[i] = Answer{Key: fmt.Sprintf("q_%d", i), Labels: []string{"Email"}, Kind: "text", Value: []string{fmt.Sprintf("zqcontact%dvalue", i)}}
		}
		return out
	}
	under := withholding{idents: identWords(bank(maxIdents))}
	if !under.holds(fmt.Sprintf("write to zqcontact%dvalue", maxIdents-1)) {
		t.Error("the last value under the bound is not found")
	}
	if under.holds("Years of Go") {
		t.Error("everyday text holds an identifying word under the bound")
	}
	over := withholding{idents: identWords(bank(maxIdents + 1))}
	if !over.holds("Years of Go") || over.holds("  ") {
		t.Error("past the bound, every non-empty text must hold one, and blank text none")
	}
}
