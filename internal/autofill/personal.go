package autofill

import (
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/contacts"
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
	if fieldtriage.Personal(a.Key) || residenceWording(a.Key) {
		return true
	}
	for _, v := range a.Value {
		if personalValueText(v) {
			return true
		}
	}
	for _, l := range a.Labels {
		if fieldtriage.Personal(l) || residenceWording(l) {
			return true
		}
		named = named || strings.TrimSpace(l) != ""
	}
	return !named
}

// residenceRE is a wording (as words) that asks where the applicant lives or
// is based without naming an address word fieldtriage reads ("Where do you
// live?", "Where will you be working from?", "Your current location",
// "Hometown"): the answer is the applicant's city or address all the same.
// The extension's RESIDENCE (autofilljob.ts) is the same pattern;
// residence_wordings in extension/test/vectors/personal-containment.json is
// the check.
var residenceRE = regexp.MustCompile(`(?:^| )(?:where (?:do|did) you (?:currently )?(?:live|reside)|where (?:are|were) you (?:currently )?(?:located|based|living|residing)|where you (?:currently )?(?:live|reside)|where (?:you ll|youll|you will|will you) (?:be )?(?:work|working|based)(?: from)?|address from which you|(?:your|current) (?:current )?(?:location|residence)|(?:city|state|country|place|county|province|region) of residence|home ?town|current city)(?: |$)`)

// residenceWording reports whether a wording asks where the applicant lives (residenceRE).
// A camelCase name attribute ("cityOfResidence") is read as its words.
func residenceWording(w string) bool {
	return residenceRE.MatchString(words(camelWords(w)))
}

// utf16Len is s's length in UTF-16 code units: a letter past U+FFFF is two.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// camelBreak is a lowercase letter or digit followed by an uppercase one.
var camelBreak = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)

// camelWords reads a machine name's camelCase as words ("streetAddress" is
// "street Address"), as a page's name attribute often spells a question.
func camelWords(w string) string {
	return camelBreak.ReplaceAllString(w, "$1 $2")
}

// jarvisContactKinds maps Jarvis catalog keys to their field kinds so
// ContactAnswers synthesizes the same containment inputs as extension/src/autofilljob.ts.
var jarvisContactKinds = map[string]string{
	"email":    "email",
	"phone":    "tel",
	"linkedin": "url",
	"github":   "url",
	"website":  "url",
}

// ContactAnswers converts a Jarvis catalog key->value map into local-only
// personal Answer entries for containment (withheldIn, UserPrompt, Check,
// Withheld). Keys are mapped through contacts.AnswerKeys ("given_name" ->
// "first name", etc.) and never emitted into saved_answers.
func ContactAnswers(values map[string]string) []Answer {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]Answer, 0, len(keys))
	for _, jarvisKey := range keys {
		raw := values[jarvisKey]
		if strings.TrimSpace(raw) == "" {
			continue
		}
		key := jarvisKey
		if mapped, ok := contacts.AnswerKeys[jarvisKey]; ok {
			key = mapped
		}
		kind := "text"
		if k, ok := jarvisContactKinds[jarvisKey]; ok {
			kind = k
		}
		out = append(out, Answer{
			Key:    key,
			Labels: []string{key},
			Kind:   kind,
			Value:  []string{raw},
		})
	}
	return out
}

// withholding is what one request keeps from the model: the saved answers
// whose values are personal, by key, and the fields whose current values are.
type withholding struct {
	answers map[string]bool
	// extraKeys are keys of local-only containment entries (such as Jarvis
	// contacts) that are not in req.Bank and never counted in len(answers).
	extraKeys map[string]bool
	fields    map[string]bool
	// omitted are fields whose question or name attribute has the shape of a
	// contact value, or whose question, name or any option holds an
	// identifying word: the field is left out of the prompt whole.
	omitted map[string]bool
	// heldValues are the personal answers' values (norm), for a field that
	// holds one under a wording that does not say so.
	heldValues map[string]bool
	// leftOut are the answers whose key has the shape of a contact value or
	// holds an identifying word: the answer is left out of the prompt whole (the
	// model cannot name it; Fill still fills it by its own match).
	leftOut map[string]bool
	// idents are the identifying answers' values as words (identWords): a
	// field whose question, name or option holds one is left out whole, and
	// a value that holds one is withheld.
	idents []string
}

// Bounds on the identifying words: at most maxIdents, each between
// minIdentLen and maxIdentLen long in UTF-16 code units (utf16Len, as the
// extension's string length counts, so both sides cut and fail closed on the
// same values); a name is split into its words only when it is at most
// maxNameRunes long.
const (
	maxIdents    = 2000
	minIdentLen  = 3
	maxIdentLen  = 200
	maxNameRunes = 60
)

// identOverflow stands alone in identWords' list when the bank held more
// identifying words than maxIdents: nothing can then be checked against all of
// them, so every non-empty text holds one (holds fails closed).
const identOverflow = "\x00overflow"

// words lowercases s (after compatFold and foldAccents, so a lookalike or
// accented spelling reads as the extension's NFKD reads it) and keeps its letters and digits, one space
// between runs: what a whole-word comparison reads ("ada" is not in "adapt").
func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(foldAccents(compatFold(s))), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// identifying reports whether a personal answer's values identify the person
// wherever they appear: a contact kind, a value with a contact shape, or a
// wording that names a contact detail of the applicant or the applicant's own
// name (identifyingWording). A place, a work-authorization "Yes" or a contact
// word in another wording ("Phone Device Type") is everyday text elsewhere.
func identifying(a Answer) bool {
	if slices.Contains(contactKinds, a.Kind) || slices.ContainsFunc(a.Value, contactShaped) {
		return true
	}
	return slices.ContainsFunc(append([]string{a.Key}, a.Labels...), identifyingWording)
}

// The allow-lists. Which saved answers are looked for inside other text (as
// whole words, each word of a name too) is decided by allow-list, never by the
// words fieldtriage reads as personal: that reading withholds a value as an
// answer, and "Phone Device Type" = "Mobile" is withheld but must not hide a
// "Mobile development experience?" field. A wording with a name word names the
// APPLICANT'S OWN NAME when it is just "name", or carries an own-name
// qualifier, and names no other person or party. A wording with no name word
// names a contact detail of the applicant when it is, whole, one of
// contactDetailRE (email, phone, street address, postal code, profile link,
// website; an autocomplete token such as "address-line1" reads as its words);
// a value with a contact shape is searched for whatever it is filed under
// (identifying). Only these decide what is searched for; the value of any
// answer fieldtriage reads as personal is withheld whatever they say. The
// extension's copy (extension/src/autofilljob.ts: OWN_NAME_QUALIFIERS,
// OWN_NAME_WORDS, NAME_WORDS, OTHER_PARTY, CONTACT_DETAIL) must match these
// word for word; extension/test/vectors/personal-containment.json (own_names,
// scenarios) is the check.
var (
	// ownNameQualifiers make "<qualifier> name" the applicant's name ("your" is
	// read anywhere in the wording: "Name as shown on your ID").
	ownNameQualifiers = []string{"first", "last", "given", "family", "middle", "full", "legal", "preferred", "additional", "your"}
	// ownNameWords are the applicant's name by themselves.
	ownNameWords = []string{"surname", "forename", "nickname", "firstname", "lastname", "fullname"}
	// nameWords are the words that make a wording a name wording at all.
	nameWords = []string{"name", "names", "username"}
	// otherParty words make a name wording somebody else's or something else's.
	otherParty = []string{
		"contact", "emergency", "reference", "referee", "referrer", "referring", "referral", "employee", "employer",
		"manager", "supervisor", "recruiter", "spouse", "partner", "parent", "guardian", "mother", "father", "relative",
		"friend", "company", "school", "university", "college", "institution", "organisation", "organization",
		"position", "role", "job", "title", "file", "document", "user", "username", "login",
	}
)

// nameWording reports whether the wording's words (words) make it a name wording.
func nameWording(ps []string) bool {
	return slices.ContainsFunc(ps, func(p string) bool { return slices.Contains(nameWords, p) || slices.Contains(ownNameWords, p) })
}

// ownNameWording reports whether a wording names the applicant's own name: it is
// just "name", or has an own-name word, or a name word with an own-name
// qualifier, and it names no other person or party (otherParty).
func ownNameWording(w string) bool {
	ps := strings.Fields(words(w))
	if slices.ContainsFunc(ps, func(p string) bool { return slices.Contains(otherParty, p) }) {
		return false
	}
	switch {
	case len(ps) == 1 && ps[0] == "name":
		return true
	case slices.ContainsFunc(ps, func(p string) bool { return slices.Contains(ownNameWords, p) }):
		return true
	}
	return slices.ContainsFunc(ps, func(p string) bool { return p == "name" || p == "names" }) &&
		slices.ContainsFunc(ps, func(p string) bool { return slices.Contains(ownNameQualifiers, p) })
}

// contactDetailRE is a whole wording (as words) that names a contact detail of
// the applicant: optional lead words ("what is your", "home", "preferred"), the
// detail, optional trailing words ("number", "address", "profile", "line 2",
// "optional"), brackets left out. Whole, so "Phone Device Type", "Address type",
// "Preferred contact method" and "Work site" are not.
var contactDetailRE = regexp.MustCompile(`^(?:(?:your|my|primary|secondary|personal|home|current|mailing|permanent|residential|billing|work|business|preferred|legal|contact|alternate|main|what|is|the|please|enter|provide|a|an|optional|required) )*(?:e ?mail|emails|contact number|(?:phone|telephone|tel|mobile|cell|cellphone|fax)|(?:street )?address|street|(?:zip|postal)(?: (?:or )?(?:zip|postal))?(?: ?code)?|(?:post|pin) ?code|linked ?in|git ?hub|git ?lab|twitter|instagram|facebook|mastodon|bluesky|skype|telegram|whatsapp|discord|handle|contact (?:info|information|details?)|web ?site|personal site|homepage|home page|portfolio|url|link|links)(?: (?:optional|required|number|no|phone|handle|address|url|link|profile|page|account|national|line ?[0-9]|[0-9]))*$`)

// asides are the bracketed parts of a wording ("Street address (optional)").
var asides = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)

// identifyingWording reports whether one wording of an answer makes its value
// searchable inside other text: a name wording by the own-name rule, any other
// when it names a contact detail of the applicant (contactDetailRE).
func identifyingWording(w string) bool {
	if nameWording(strings.Fields(words(w))) {
		return ownNameWording(w)
	}
	return contactDetailRE.MatchString(words(asides.ReplaceAllString(w, " ")))
}

// Reading long text. fieldtriage reads text of at most MaxLabelRunes and calls
// longer text unreadable, which is right for a label and wrong for an essay. A
// value is read here up to MaxValueChars, a posting line up to
// MaxDescriptionChars, in windows of MaxLabelRunes that overlap by half, so a
// match of up to half a window (an email address, a phone number) lies whole in
// one window. Each pass is linear in its window (RE2), so the cost is at most
// MaxDescriptionChars/readStep+1 windows: a bound, not a quadratic scan.
const (
	readWindow = fieldtriage.MaxLabelRunes
	readStep   = readWindow / 2
)

// windowed applies shape to s, or to each window of s when it is longer than
// one; text that is not UTF-8 or longer than MaxDescriptionChars is unreadable.
func windowed(s string, shape func(string) bool) bool {
	if !utf8.ValidString(s) {
		return true
	}
	r := []rune(s)
	if len(r) <= readWindow {
		return shape(s)
	}
	if len(r) > MaxDescriptionChars {
		return true
	}
	for start := 0; ; start += readStep {
		end := min(start+readWindow, len(r))
		if shape(string(r[start:end])) {
			return true
		}
		if end == len(r) {
			return false
		}
	}
}

// contactShaped is fieldtriage.PersonalShape over text of any length up to MaxDescriptionChars.
func contactShaped(s string) bool { return windowed(s, fieldtriage.PersonalShape) }

// contactToken is fieldtriage.ContactShape (email or phone, not a web address) over the same.
func contactToken(s string) bool { return windowed(s, fieldtriage.ContactShape) }

var valueSeps = strings.NewReplacer("_", " ", "-", " ", ".", " ")

// personalValueText is fieldtriage.PersonalValue for a value of up to
// MaxValueChars, long ones included: its shape over windows and the guarded
// subjects over the whole text. A longer value is unreadable, so personal.
func personalValueText(v string) bool {
	n := utf8.RuneCountInString(v)
	switch {
	case n > MaxValueChars:
		return true
	case n <= fieldtriage.MaxLabelRunes:
		return fieldtriage.PersonalValue(v)
	}
	return contactShaped(v) || fieldtriage.Sensitive(v) != "" || fieldtriage.Sensitive(valueSeps.Replace(v)) != ""
}

// identWords are the identifying answers' values as words, longest first:
// each value, and each word of a name of three letters or more, so "ada" is
// found in "Thanks, Ada" when "Ada Lovelace" is saved under a name.
func identWords(bank []Answer) []string {
	return IdentifyingWords(bank)
}

// IdentifyingWords normalizes identifying answers (such as ContactAnswers from
// Jarvis) plus any extra raw terms (such as owner terms from identifying-words.txt)
// into deduplicated whole-word identifying strings, sorted longest first with
// lexicographic tie-breaking for deterministic revision hashing. Fails closed
// with a single overflow sentinel when the cap is exceeded or a term has no
// word break within maxIdentLen.
func IdentifyingWords(bank []Answer, extraTerms ...string) []string {
	seen := map[string]bool{}
	var out []string
	overflow := false
	add := func(s string) {
		w := words(s)
		// A value longer than the bound is looked for by its leading whole words
		// up to the bound (a page that repeats it holds them); one with no word
		// break inside the bound cannot be, so nothing is checked against a
		// partial list: holds fails closed.
		if utf16Len(w) > maxIdentLen {
			cut, cutLen, n := -1, 0, 0
			for i, r := range w {
				if n > maxIdentLen {
					break
				}
				if r == ' ' {
					cut, cutLen = i, n
				}
				n += utf16.RuneLen(r)
			}
			if cut < 0 || cutLen < minIdentLen {
				overflow = true
				return
			}
			w = w[:cut]
		}
		if utf16Len(w) < minIdentLen || seen[w] {
			return
		}
		if len(out) >= maxIdents {
			overflow = true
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
			named = named || ownNameWording(w)
		}
		for _, v := range a.Value {
			add(v)
			if !named || len([]rune(v)) > maxNameRunes {
				continue
			}
			// Its words as words reads them, so "Ada," in "Ada, Lovelace" is "ada".
			for _, p := range strings.Fields(words(v)) {
				if len([]rune(p)) >= minIdentLen && !strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsLetter(r) }) {
					add(p)
				}
			}
		}
	}
	for _, term := range extraTerms {
		add(term)
	}
	if overflow {
		return []string{identOverflow}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// HoldsIdentifying reports whether text holds any identifying word in idents
// as a whole word, in any case. Fails closed on the overflow sentinel.
func HoldsIdentifying(text string, idents []string) bool {
	if len(idents) == 0 {
		return false
	}
	if len(idents) == 1 && idents[0] == identOverflow {
		return strings.TrimSpace(text) != ""
	}
	t := " " + words(text) + " "
	return slices.ContainsFunc(idents, func(id string) bool { return strings.Contains(t, " "+id+" ") })
}

// holds reports whether text holds one of the identifying words as a whole
// word, in any case.
func (w withholding) holds(text string) bool {
	return HoldsIdentifying(text, w.idents)
}

func withheldIn(req Request, extra ...Answer) withholding {
	w := withholding{answers: map[string]bool{}, extraKeys: map[string]bool{}, fields: map[string]bool{}, omitted: map[string]bool{}, heldValues: map[string]bool{}, leftOut: map[string]bool{}}
	personal := make([]Answer, 0, len(req.Bank)+len(extra))
	for _, a := range req.Bank {
		if PersonalAnswer(a) {
			personal = append(personal, a)
		}
	}
	for _, a := range extra {
		if PersonalAnswer(a) {
			personal = append(personal, a)
		}
		if a.Key != "" {
			w.extraKeys[a.Key] = true
		}
		for _, v := range a.Value {
			if n := norm(v); len([]rune(n)) >= minHeldRunes {
				w.heldValues[n] = true
			}
		}
	}
	w.idents = identWords(personal)
	for _, a := range req.Bank {
		if fieldtriage.PersonalShape(a.Key) || w.holds(a.Key) {
			w.leftOut[a.Key] = true
		}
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
			w.holds(f.Label) || w.holds(f.Name) || slices.ContainsFunc(f.Options, w.holds) || w.identityLeaks(f) {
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
	if fieldtriage.Personal(f.Label) || fieldtriage.Personal(f.Name) || fieldtriage.Personal(camelWords(f.Name)) || fieldtriage.Personal(f.Autocomplete) || residenceWording(f.Label) || residenceWording(f.Name) {
		return true
	}
	if k := f.Fill.Key; k != "" && (w.answers[k] || w.extraKeys[k] || w.leftOut[k] || fieldtriage.Personal(k)) {
		return true
	}
	for _, v := range f.Value {
		if personalValueText(v) || w.heldValues[norm(v)] || w.holds(v) {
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
	for k := range w.leftOut {
		if !w.answers[k] {
			n++
		}
	}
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
func Withheld(req Request, extra ...Answer) int { return withheldIn(req, extra...).count(req) }

// withheldOption stands in the prompt for an option shaped like a contact
// value (an email address, a web address or a phone number), so the other
// options keep their indexes.
const withheldOption = "[withheld: a contact detail]"

// leaks reports whether a string of the request would put a saved identifying
// value (as whole words) or an email- or phone-shaped token into the prompt.
func (w withholding) leaks(s string) bool { return w.holds(s) || contactToken(s) }

// identityLeaks reports whether a string that names the field (its id, kind,
// autocomplete token, question, name or an option) holds an identifying word.
// Its current value and what Fill did (Fill) have their own routes.
func (w withholding) identityLeaks(f Field) bool {
	var leaves []reflect.Value
	stringLeavesExcept(reflect.ValueOf(&f).Elem(), []string{"Value", "Fill"}, &leaves)
	return slices.ContainsFunc(leaves, func(v reflect.Value) bool { return w.holds(v.String()) })
}

// stringLeavesExcept collects every string under v at any depth, except under
// a struct field named in skip.
func stringLeavesExcept(v reflect.Value, skip []string, out *[]reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		*out = append(*out, v)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !slices.Contains(skip, v.Type().Field(i).Name) {
				stringLeavesExcept(v.Field(i), skip, out)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			stringLeavesExcept(v.Index(i), skip, out)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			stringLeavesExcept(v.Elem(), skip, out)
		}
	}
}

// scrub is the one place every string of the page passes before the prompt is
// written: any string that still leaks (leaks) is blanked, whichever field of
// the request it came from. The reads above decide what is left out whole (a
// field, an answer, a wording, a posting line); this is what holds when a new
// field is added and none of them knows it. v must be addressable.
func (w withholding) scrub(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() && w.leaks(v.String()) {
			v.SetString("")
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			w.scrub(v.Field(i))
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			w.scrub(v.Index(i))
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			w.scrub(v.Elem())
		}
	}
}

// wordings are an answer's labels that may go: one with the shape of a contact
// value, or holding an identifying word, is dropped.
func (w withholding) wordings(labels []string) []string {
	return slices.DeleteFunc(slices.Clone(labels), func(l string) bool { return fieldtriage.PersonalShape(l) || w.holds(l) })
}

// posting is the job as the prompt reads it: a company or title that leaks is
// empty, and each description line that leaks is dropped (a web address alone
// does not leak: postings are full of company links).
func (w withholding) posting(j Job) Job {
	if w.leaks(j.Company) {
		j.Company = ""
	}
	if w.leaks(j.Title) {
		j.Title = ""
	}
	j.Description = strings.Join(slices.DeleteFunc(strings.Split(j.Description, "\n"), w.leaks), "\n")
	return j
}
