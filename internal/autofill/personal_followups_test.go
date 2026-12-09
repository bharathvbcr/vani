package autofill

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Follow-ups from PR #43's last review pass (2026-12-09). Synthetic values only.

// TestCamelCaseNameIsPersonal: a camelCase name attribute is read as words, so
// a contact name under a generic label withholds the field's value.
func TestCamelCaseNameIsPersonal(t *testing.T) {
	for _, name := range []string{"streetAddress", "homePhoneNumber"} {
		f := Field{ID: "f1", Label: "Required response", Name: name, Kind: "text", Value: []string{"Zqhouse Zqroad"}}
		if !(withholding{}).personalField(f) {
			t.Errorf("a field named %q is sent with its value", name)
		}
	}
	for _, name := range []string{"yearsOfGo", "favouriteTool"} {
		if (withholding{}).personalField(Field{ID: "f2", Label: "Required response", Name: name, Kind: "text", Value: []string{"7"}}) {
			t.Errorf("an unrelated field %q is withheld", name)
		}
	}
}

// TestLongIdentStillLookedFor: a saved value past maxIdentLen is looked for
// by its leading whole words; one with no word break inside the bound makes
// every non-empty text hold one.
func TestLongIdentStillLookedFor(t *testing.T) {
	site := "https://zqexample.test/" + strings.Repeat("zqsegment-", 40)
	w := withholding{idents: identWords([]Answer{{Key: "website", Labels: []string{"Website"}, Kind: "url", Value: []string{site}}})}
	if len(w.idents) != 1 || utf8.RuneCountInString(w.idents[0]) > maxIdentLen {
		t.Fatalf("idents = %q", w.idents)
	}
	if !w.holds("Portfolio: " + site + " (see there)") {
		t.Error("a text that repeats a long saved URL is not found")
	}
	if w.holds("We build developer tools.") {
		t.Error("everyday text holds the long URL's words")
	}
	unbroken := withholding{idents: identWords([]Answer{{Key: "website", Labels: []string{"Website"}, Kind: "url", Value: []string{strings.Repeat("z", 300)}}})}
	if !unbroken.holds("We build developer tools.") || unbroken.holds("   ") {
		t.Error("an unbroken value past the bound must fail closed")
	}
}

// TestLongIdentCountsAsTheExtension: the bound is in UTF-16 code units, so a
// value of 150 letters past U+FFFF (300 units, no word break) fails closed in
// vani as it does in the extension, where it would have been kept whole as 150 runes.
func TestLongIdentCountsAsTheExtension(t *testing.T) {
	gothic := strings.Repeat("\U00010330", 150) // GOTHIC LETTER AHSA: a letter compatFold leaves alone
	w := withholding{idents: identWords([]Answer{{Key: "q_1", Labels: []string{"Full name"}, Kind: "text", Value: []string{gothic}}})}
	if !w.holds("We build developer tools.") {
		t.Errorf("a 300-unit value with no word break must fail closed: idents %d", len(w.idents))
	}
}

// TestAccentFoldPastLatin: Greek, Cyrillic and Devanagari precomposed letters
// read as their decomposed spellings (the table covers every script).
func TestAccentFoldPastLatin(t *testing.T) {
	for _, p := range [][2]string{{"Zq\u03acda", "Zq\u03b1\u0301da"}, {"Zq\u0439da", "Zq\u0438\u0306da"}, {"Zq\u0958da", "Zq\u0915\u093cda"}} {
		if words(p[0]) != words(p[1]) {
			t.Errorf("words(%q) = %q, words(%q) = %q", p[0], words(p[0]), p[1], words(p[1]))
		}
	}
	w := withholding{idents: identWords([]Answer{{Key: "q_1", Labels: []string{"Full name"}, Kind: "text", Value: []string{"Zq\u03acda Zqlovel"}}})}
	if !w.holds("Hello Zq\u03b1\u0301da") {
		t.Error("a decomposed Greek spelling of a saved name is not found")
	}
}
