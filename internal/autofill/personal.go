package autofill

import (
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

// Personal data under the repository rule (CLAUDE.md: name, contact and work
// authorization never enter a model prompt) is read here, for every caller
// that offers saved answers or field values to a model. The words are
// fieldtriage's (Personal, PersonalValue, PersonalShape), the one classifier;
// the extension's copy (extension/src/legal.ts) is pinned to them by
// extension/test/vectors/personal.json.

// contactKinds hold a contact detail whatever their wording says.
var contactKinds = []string{"email", "tel", "url"}

// minHeldRunes is the shortest personal value a field's current value is
// compared with: shorter ones ("Yes", "No", "USA") are also everyday options.
const minHeldRunes = 4

// PersonalAnswer reports whether a saved answer is personal data: the
// extension marked its value withheld, its kind is a contact kind, its key or
// any label names personal data (fieldtriage.Personal, which reads separators
// as spaces), or any of its values has a contact shape or names a guarded
// subject (fieldtriage.PersonalValue). It fails closed: an answer with no key
// or label to read, or one the classifier cannot read, is personal.
func PersonalAnswer(a Answer) bool {
	if a.ValueWithheld || slices.Contains(contactKinds, a.Kind) {
		return true
	}
	named := strings.TrimSpace(a.Key) != ""
	if fieldtriage.Personal(a.Key) {
		return true
	}
	for _, v := range a.Value {
		if fieldtriage.PersonalValue(v) {
			return true
		}
	}
	for _, l := range a.Labels {
		if fieldtriage.Personal(l) {
			return true
		}
		named = named || strings.TrimSpace(l) != ""
	}
	return !named
}

// withholding is what one request keeps from the model: the saved answers
// whose values are personal, by key, and the fields whose current values are.
type withholding struct {
	answers map[string]bool
	fields  map[string]bool
	// omitted are fields whose question or name attribute has the shape of a
	// contact value, or whose question, name or any option holds an
	// identifying word: the field is left out of the prompt whole.
	omitted map[string]bool
	// heldValues are the personal answers' values (norm), for a field that
	// holds one under a wording that does not say so.
	heldValues map[string]bool
	// idents are the identifying answers' values as words (identWords): a
	// field whose question, name or option holds one is left out whole, and
	// a value that holds one is withheld.
	idents []string
}

// places are wordings whose saved value is a place: a city or country is an
// option in many lists, so it is withheld as an answer but not looked for
// inside other text.
var places = []string{"city", "state", "country"}

// Bounds on the identifying words: at most maxIdents, each between
// minIdentRunes and maxIdentRunes long; a name is split into its words only
// when it is at most maxNameRunes long.
const (
	maxIdents     = 200
	minIdentRunes = 3
	maxIdentRunes = 200
	maxNameRunes  = 60
)

// words lowercases s and keeps its letters and digits, one space between
// runs: what a whole-word comparison reads ("ada" is not in "adapt").
func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// identifying reports whether a personal answer's values identify the person
// wherever they appear: a contact kind, a value with a contact shape, or a
// wording that, its place words left out, names personal data for a reason
// other than a guarded subject (a work-authorization "Yes" is everyday text
// elsewhere). A place alone is not.
func identifying(a Answer) bool {
	if slices.Contains(contactKinds, a.Kind) || slices.ContainsFunc(a.Value, fieldtriage.PersonalShape) {
		return true
	}
	return slices.ContainsFunc(append([]string{a.Key}, a.Labels...), func(w string) bool {
		t := withoutPlaces(w)
		return fieldtriage.Personal(t) && fieldtriage.Sensitive(t) == ""
	})
}

// withoutPlaces is a wording as words with its place words left out, so
// "City" names nothing identifying and "Name as shown on your state ID"
// still names a name.
func withoutPlaces(w string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(words(w)), func(p string) bool { return slices.Contains(places, p) }), " ")
}

// identWords are the identifying answers' values as words, longest first:
// each value, and each word of a name of three letters or more, so "ada" is
// found in "Thanks, Ada" when "Ada Lovelace" is saved under a name.
func identWords(bank []Answer) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		w := words(s)
		if n := len([]rune(w)); n < minIdentRunes || n > maxIdentRunes || seen[w] || len(out) >= maxIdents {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	for _, a := range bank {
		if !identifying(a) {
			continue
		}
		named := false
		for _, w := range append([]string{a.Key}, a.Labels...) {
			named = named || slices.ContainsFunc(strings.Fields(words(w)), func(p string) bool { return p == "name" || p == "names" })
		}
		for _, v := range a.Value {
			add(v)
			if !named || len([]rune(v)) > maxNameRunes {
				continue
			}
			for _, p := range strings.Fields(v) {
				if len([]rune(p)) >= minIdentRunes && !strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsLetter(r) }) {
					add(p)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// holds reports whether text holds one of the identifying words as a whole
// word, in any case.
func (w withholding) holds(text string) bool {
	if len(w.idents) == 0 {
		return false
	}
	t := " " + words(text) + " "
	return slices.ContainsFunc(w.idents, func(id string) bool { return strings.Contains(t, " "+id+" ") })
}

func withheldIn(req Request) withholding {
	w := withholding{answers: map[string]bool{}, fields: map[string]bool{}, omitted: map[string]bool{}, heldValues: map[string]bool{}}
	w.idents = identWords(slices.DeleteFunc(slices.Clone(req.Bank), func(a Answer) bool { return !PersonalAnswer(a) }))
	for _, a := range req.Bank {
		if !PersonalAnswer(a) && !slices.ContainsFunc(a.Value, w.holds) {
			continue
		}
		w.answers[a.Key] = true
		for _, v := range a.Value {
			if n := norm(v); len([]rune(n)) >= minHeldRunes {
				w.heldValues[n] = true
			}
		}
	}
	for _, f := range req.Fields {
		if fieldtriage.PersonalShape(f.Label) || (f.Name != "" && fieldtriage.PersonalShape(f.Name)) ||
			w.holds(f.Label) || w.holds(f.Name) || slices.ContainsFunc(f.Options, w.holds) {
			w.omitted[f.ID] = true
		}
		if w.personalField(f) {
			w.fields[f.ID] = true
		}
	}
	return w
}

// personalField reports whether a field's current value is personal data:
// the extension marked it withheld; its kind is a contact kind; its question,
// name attribute or autocomplete token names personal data; Fill wrote it from
// a personal answer (or a key that names personal data); or a value it holds
// has a contact shape, names a guarded subject, or is a personal answer's
// value. A value typed by the person is read the same way.
func (w withholding) personalField(f Field) bool {
	if f.ValueWithheld || slices.Contains(contactKinds, f.Kind) {
		return true
	}
	if fieldtriage.Personal(f.Label) || fieldtriage.Personal(f.Name) || fieldtriage.Personal(f.Autocomplete) {
		return true
	}
	if k := f.Fill.Key; k != "" && (w.answers[k] || fieldtriage.Personal(k)) {
		return true
	}
	for _, v := range f.Value {
		if fieldtriage.PersonalValue(v) || w.heldValues[norm(v)] || w.holds(v) {
			return true
		}
	}
	return false
}

// count is how many personal values the request carried or marked: each
// personal answer, each personal field that holds or is marked to hold a
// value, each field left out whole, and each option shaped like a contact
// value. Counts only: no key, label or value.
func (w withholding) count(req Request) int {
	n := len(w.answers)
	for _, f := range req.Fields {
		switch {
		case w.omitted[f.ID]:
			n++
			continue
		case w.fields[f.ID] && (len(f.Value) > 0 || f.ValueWithheld):
			n++
		}
		for _, o := range f.Options {
			if fieldtriage.PersonalShape(o) {
				n++
			}
		}
	}
	return n
}

// Withheld is how many personal values in req are kept out of its prompt.
func Withheld(req Request) int { return withheldIn(req).count(req) }

// withheldOption stands in the prompt for an option shaped like a contact
// value (an email address, a web address or a phone number), so the other
// options keep their indexes.
const withheldOption = "[withheld: a contact detail]"
