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

// TestAccentFoldVector: words reads an accented or decomposed spelling as the
// extension's words does (accent-fold.json, made with the JS engine's NFKD).
func TestAccentFoldVector(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/accent-fold.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Texts []struct {
			Text  string `json:"text"`
			Words string `json:"words"`
		} `json:"texts"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Texts) < 5 {
		t.Fatalf("vector: %v (%d)", err, len(v.Texts))
	}
	for _, c := range v.Texts {
		if got := words(c.Text); got != c.Words {
			t.Errorf("words(%q) = %q, want %q", c.Text, got, c.Words)
		}
	}
	w := withholding{idents: identWords([]Answer{{Key: "q_1", Labels: []string{"Full name"}, Kind: "text", Value: []string{"Zq\u00e9da Zqlovel"}}})}
	if !w.holds("Hello Zqe\u0301da") {
		t.Error("a decomposed spelling of a saved name is not found")
	}
}

// TestResidenceFieldName: a field named for a residence is withheld whatever its label says.
func TestResidenceFieldName(t *testing.T) {
	for _, name := range []string{"hometown", "current_city", "cityOfResidence"} {
		f := Field{ID: "f1", Label: "Required response", Name: name, Kind: "text", Value: []string{"Zqtown"}}
		if !(withholding{}).personalField(f) {
			t.Errorf("a field named %q is sent with its value", name)
		}
	}
	if (withholding{}).personalField(Field{ID: "f2", Label: "Required response", Name: "yearsOfGo", Kind: "text", Value: []string{"7"}}) {
		t.Error("an unrelated field is withheld")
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
