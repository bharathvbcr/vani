package autofill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

// Synthetic sentinels: each is a personal value (name, contact, work
// authorization) that must never appear in the model's prompt. None is real.
var personalSentinels = []string{
	"Zqgivenanswer", "Zqfamilyanswer", "Zqpreferredanswer", "zq7mail@example.invalid", "+1 555 010 7777",
	"77 Zqsentinel Way", "https://www.linkedin.com/in/zq7link", "github.com/zq7gh", "Zqauthanswer",
	"Zqsponsoranswer", "Zqvisaanswer", "zq7reach@example.invalid",
	"Zqgivenfield", "zq7field@example.invalid", "Zqautofield", "Zqfillkeyfield", "zq7typed@example.invalid",
	"Zqauthfield", "zq7option@example.invalid",
}

// personalPage is a request that (wrongly, as an older extension would) carries
// personal values in its bank and in its fields' current values.
func personalPage() Request {
	return Request{V: 1, Job: Job{Company: "Acme", Title: "Engineer", Description: "Build things."},
		Fields: []Field{
			{ID: "p0", Label: "Legal first name", Kind: "text", Value: []string{"Zqgivenfield"}, Fill: Fill{State: StateConfident, Key: "first name"}},
			{ID: "p1", Label: "Email", Kind: "email", Value: []string{"zq7field@example.invalid"}, Fill: Fill{State: StateConfident, Key: "email"}},
			{ID: "p2", Label: "Q17", Kind: "text", Autocomplete: "given-name", Value: []string{"Zqautofield"}, Fill: Fill{State: StateTyped}},
			{ID: "p3", Label: "How did you hear about us?", Kind: "text", Value: []string{"Zqfillkeyfield"}, Fill: Fill{State: StateReview, Via: "fuzzy", Key: "first name"}},
			{ID: "p4", Label: "Anything else?", Kind: "textarea", Value: []string{"reach me at zq7typed@example.invalid"}, Fill: Fill{State: StateTyped}},
			{ID: "p5", Label: "Work authorization status", Kind: "text", Value: []string{"Zqauthfield"}, Fill: Fill{State: StateConfident, Key: "are you authorized to work in the us"}},
			{ID: "p6", Label: "Years of Go experience", Kind: "text", Value: []string{"Zqnonpersonalfield"}, Fill: Fill{State: StateConfident, Key: "years of go experience"}},
			{ID: "p7", Label: "Where should updates go?", Kind: "select", Options: []string{"zq7option@example.invalid", "Do not send updates"}, Fill: Fill{State: StateNone}},
		},
		Bank: []Answer{
			{Key: "first name", Labels: []string{"First name"}, Value: []string{"Zqgivenanswer"}},
			{Key: "last name", Labels: []string{"Last name"}, Value: []string{"Zqfamilyanswer"}},
			{Key: "preferred name", Labels: []string{"Preferred name"}, Value: []string{"Zqpreferredanswer"}},
			{Key: "email", Labels: []string{"Email"}, Kind: "email", Value: []string{"zq7mail@example.invalid"}},
			{Key: "phone", Labels: []string{"Phone"}, Kind: "tel", Value: []string{"+1 555 010 7777"}},
			{Key: "street address", Labels: []string{"Street address"}, Value: []string{"77 Zqsentinel Way"}},
			{Key: "linkedin", Labels: []string{"LinkedIn profile"}, Value: []string{"https://www.linkedin.com/in/zq7link"}},
			{Key: "q9", Labels: []string{"GitHub"}, Value: []string{"github.com/zq7gh"}},
			{Key: "are you authorized to work in the us", Labels: []string{"Are you legally authorized to work in the United States?"}, Value: []string{"Zqauthanswer"}},
			{Key: "will you require sponsorship", Labels: []string{"Will you now or in the future require visa sponsorship?"}, Value: []string{"Zqsponsoranswer"}},
			{Key: "visa status", Labels: []string{"Current visa status"}, Value: []string{"Zqvisaanswer"}},
			{Key: "how do we reach you", Labels: []string{"How do we reach you"}, Value: []string{"zq7reach@example.invalid"}},
			{Key: "years of go experience", Labels: []string{"Years of Go experience"}, Value: []string{"Zqnonpersonalanswer"}},
		}}
}

// The prompt for a request that carries personal values holds none of them,
// while the non-personal answer and field value still reach the model.
func TestUserPromptHoldsNoPersonalValue(t *testing.T) {
	req := personalPage()
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range personalSentinels {
		if strings.Contains(p, s) {
			t.Errorf("the prompt holds the personal value %q", s)
		}
	}
	for _, s := range []string{"Zqnonpersonalanswer", "Zqnonpersonalfield", "Legal first name", "Do not send updates"} {
		if !strings.Contains(p, s) {
			t.Errorf("the prompt lost the non-personal text %q", s)
		}
	}
}

// The prompt marks what it withheld, and the count is reported (counts only).
func TestUserPromptMarksWithheldAndCounts(t *testing.T) {
	req := personalPage()
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Fields []struct {
			ID       string   `json:"id"`
			Value    []string `json:"current_value"`
			Withheld bool     `json:"value_withheld"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"fields"`
		Bank []struct {
			Key      string   `json:"key"`
			Labels   []string `json:"labels"`
			Value    []string `json:"value"`
			Withheld bool     `json:"value_withheld"`
		} `json:"saved_answers"`
	}
	body := p[strings.Index(p, "<page>\n")+len("<page>\n") : strings.LastIndex(p, "</page>")]
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("page block: %v", err)
	}
	for _, f := range got.Fields {
		want := f.ID != "p6" && f.ID != "p7"
		if f.Withheld != want || (want && len(f.Value) != 0) {
			t.Errorf("field %s: withheld %v value %q", f.ID, f.Withheld, f.Value)
		}
		if f.ID == "p7" && (len(f.Options) != 2 || f.Options[0].Label != withheldOption || f.Options[1].Label != "Do not send updates") {
			t.Errorf("p7 options = %+v: a contact-shaped option is replaced in place, the rest kept", f.Options)
		}
	}
	for _, a := range got.Bank {
		want := a.Key != "years of go experience"
		if a.Withheld != want || (want && len(a.Value) != 0) || len(a.Labels) == 0 {
			t.Errorf("answer %s: withheld %v value %q labels %q", a.Key, a.Withheld, a.Value, a.Labels)
		}
	}
	// 12 personal answers, 6 personal field values, 1 contact-shaped option.
	if n := Withheld(req); n != 19 {
		t.Errorf("Withheld = %d, want 19", n)
	}
	r, err := Run(context.Background(), req, func(context.Context, string, string, json.RawMessage) (string, error) { return `{"fields":[]}`, nil })
	if err != nil || r.Withheld != 19 {
		t.Errorf("Run: withheld %d, err %v", r.Withheld, err)
	}
	// Withholding never drops the request, and a page with nothing personal withholds nothing.
	if n := Withheld(page()); n != 0 {
		t.Errorf("a page with no personal data withheld %d", n)
	}
}

// Each route by which an answer is personal, on its own.
func TestPersonalAnswerRoutes(t *testing.T) {
	for name, c := range map[string]struct {
		a    Answer
		want bool
	}{
		"key names it":           {Answer{Key: "first name", Value: []string{"Zq"}}, true},
		"key mixed case, padded": {Answer{Key: "  FIRST_NAME  ", Value: []string{"Zq"}}, true},
		"one wording of several": {Answer{Key: "q3", Labels: []string{"Team", "Your legal surname", "Q3"}, Value: []string{"Zq"}}, true},
		"contact kind only":      {Answer{Key: "q4", Labels: []string{"Q4"}, Kind: "tel", Value: []string{"12"}}, true},
		"value shape only":       {Answer{Key: "q5", Labels: []string{"Q5"}, Value: []string{"zq@example.invalid"}}, true},
		"work authorization":     {Answer{Key: "sponsorship", Value: []string{"No"}}, true},
		"marked by the page":     {Answer{Key: "q6", Labels: []string{"Q6"}, ValueWithheld: true}, true},
		"unnamed":                {Answer{Key: "  ", Value: []string{"x"}}, true},
		"long value, read":       {Answer{Key: "q7", Labels: []string{"Q7"}, Value: []string{strings.Repeat("v", 2000)}}, false},
		"value past the bound":   {Answer{Key: "q7", Labels: []string{"Q7"}, Value: []string{strings.Repeat("v", MaxValueChars+1)}}, true},
		"long value with email":  {Answer{Key: "q7", Labels: []string{"Q7"}, Value: []string{strings.Repeat("v ", 1500) + "zq@example.invalid"}}, true},
		"not personal":           {Answer{Key: "years of go", Labels: []string{"Years of Go"}, Value: []string{"7"}}, false},
	} {
		if got := PersonalAnswer(c.a); got != c.want {
			t.Errorf("%s: PersonalAnswer = %v, want %v", name, got, c.want)
		}
	}
}

// A reply may use a withheld answer only by naming its key alone, with no value.
func TestCheckWithheldPicks(t *testing.T) {
	req := personalPage()
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	ok := check(t, req, `{"fields":[{"id":"p3","action":"set","from":["first name"],"basis":"bank","confidence":"high","reason":"the saved first name"}]}`)
	if len(ok.Fields) != 1 || !ok.Fields[0].ValueWithheld || ok.Fields[0].Text != "" || len(ok.Fields[0].Values) != 0 || ok.Fields[0].Confidence != "high" {
		t.Fatalf("a pick by key = %+v rejected %+v", ok.Fields, ok.Rejected)
	}
	for name, c := range map[string]struct{ entry, why string }{
		"text for a withheld key":    {`{"id":"p3","action":"set","text":"Zqgivenanswer","from":["first name"],"basis":"bank"}`, "only its key"},
		"indexes for a withheld key": {`{"id":"p7","action":"set","option_indexes":[1],"from":["email"],"basis":"bank"}`, "only its key"},
		"derived from withheld":      {`{"id":"p3","action":"set","text":"Zq Zq","from":["first name","last name"],"basis":"derived"}`, "named alone"},
		"withheld beside another":    {`{"id":"p3","action":"set","from":["first name","years of go experience"],"basis":"bank"}`, "named alone"},
		"derived, one key":           {`{"id":"p3","action":"set","from":["first name"],"basis":"derived"}`, "built from"},
		"unknown key":                {`{"id":"p3","action":"set","from":["middle name"],"basis":"bank"}`, "does not exist"},
		"typed field":                {`{"id":"p2","action":"set","from":["first name"],"basis":"bank"}`, "typed"},
	} {
		r := check(t, req, `{"fields":[`+c.entry+`]}`)
		var id struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(c.entry), &id)
		if why := rejectedWhy(r, id.ID); !strings.Contains(why, c.why) || len(r.Fields) != 0 {
			t.Errorf("%s: rejected %+v fields %+v; want %q", name, r.Rejected, r.Fields, c.why)
		}
	}
}

// A field whose question has the shape of a contact value is left out of the prompt whole, and no reply may set it.
func TestContactShapedQuestionIsOmitted(t *testing.T) {
	req := Request{V: 1, Fields: []Field{
		{ID: "q0", Label: "Send updates to zq7label@example.invalid?", Kind: "text"},
		{ID: "q1", Label: "Years of Go", Kind: "text"},
	}, Bank: []Answer{{Key: "years", Labels: []string{"Years of Go"}, Value: []string{"7"}}}}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, "zq7label") || !strings.Contains(p, "Years of Go") {
		t.Errorf("prompt: %s", p)
	}
	r := check(t, req, `{"fields":[{"id":"q0","action":"set","text":"7","from":["years"],"basis":"bank"}]}`)
	if len(r.Fields) != 0 || rejectedWhy(r, "q0") != "no such field" {
		t.Errorf("an omitted field was set: %+v %+v", r.Fields, r.Rejected)
	}
	if Withheld(req) != 1 {
		t.Errorf("Withheld = %d", Withheld(req))
	}
}

// Malformed, oversized and repeated requests are refused as before; withholding does not change what Validate accepts.
func TestWithholdingKeepsValidation(t *testing.T) {
	big := personalPage()
	big.Bank[0].Value = []string{strings.Repeat("v", MaxValueChars+1)}
	dup := personalPage()
	dup.Bank[1].Key = dup.Bank[0].Key
	for name, r := range map[string]Request{"long value": big, "repeated key": dup} {
		if err := r.Validate(); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A withheld marker beside a value (an extension that marked and still sent it) is fine: the value is dropped.
	marked := personalPage()
	marked.Bank = append(marked.Bank, Answer{Key: "team", Labels: []string{"Team"}, Value: []string{"Zqmarkedvalue"}, ValueWithheld: true})
	if err := marked.Validate(); err != nil {
		t.Fatal(err)
	}
	if p, _ := UserPrompt(marked); strings.Contains(p, "Zqmarkedvalue") {
		t.Error("a marked value reached the prompt")
	}
	// The request decoder still refuses unknown keys, and knows value_withheld.
	var req Request
	dec := json.NewDecoder(strings.NewReader(`{"v":1,"fields":[{"id":"a","label":"Q","kind":"text","value_withheld":true,"fill":{"state":"none"}}],"bank":[{"key":"k","value_withheld":true}]}`))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !req.Fields[0].ValueWithheld || !req.Bank[0].ValueWithheld {
		t.Errorf("decode: %v %+v", err, req)
	}
	dec = json.NewDecoder(strings.NewReader(`{"v":1,"fields":[],"bank":[],"surprise":1}`))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err == nil {
		t.Error("an unknown key was accepted")
	}
}

// One classifier: the vectors the extension's copy is tested against hold for fieldtriage too.
func TestPersonalVectors(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/personal.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Wordings []struct {
			Text     string `json:"text"`
			Personal bool   `json:"personal"`
		} `json:"wordings"`
		Values []struct {
			Text     string `json:"text"`
			Personal bool   `json:"personal"`
		} `json:"values"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Wordings) < 20 || len(v.Values) < 10 {
		t.Fatalf("vectors: %v (%d wordings, %d values)", err, len(v.Wordings), len(v.Values))
	}
	for _, c := range v.Wordings {
		if got := fieldtriage.Personal(c.Text); got != c.Personal {
			t.Errorf("Personal(%.60q) = %v, want %v", c.Text, got, c.Personal)
		}
	}
	for _, c := range v.Values {
		if got := fieldtriage.PersonalValue(c.Text); got != c.Personal {
			t.Errorf("PersonalValue(%.60q) = %v, want %v", c.Text, got, c.Personal)
		}
	}
}

// The request the extension builds decodes strictly here, and the model's reply is checked into the reply vector.
func TestWithheldContractVector(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/autofill-withheld.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Request    json.RawMessage `json:"request"`
		ModelReply string          `json:"model_reply"`
		VaniReply  json.RawMessage `json:"vani_reply"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	var req Request
	dec := json.NewDecoder(bytes.NewReader(v.Request))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("the extension's request does not decode: %v", err)
	}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	res, err := Check(req, v.ModelReply)
	if err != nil {
		t.Fatal(err)
	}
	res.Withheld = Withheld(req)
	got, _ := json.Marshal(res)
	var a, b any
	_ = json.Unmarshal(got, &a)
	_ = json.Unmarshal(v.VaniReply, &b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("reply\n got %s\nwant %s", got, v.VaniReply)
	}
}

// TestIdentifyingValueContainment: a saved name or contact value that appears
// inside other text (a question, an option, a typed answer) is not sent there
// either. A place or a work-authorization value is not looked for inside text.
func TestIdentifyingValueContainment(t *testing.T) {
	req := Request{V: 1, Job: Job{Company: "Acme", Title: "Engineer", Description: "Build things."},
		Fields: []Field{
			{ID: "c0", Label: "Thanks Zqadaname, what is your notice period?", Kind: "text", Fill: Fill{State: StateNone}},
			{ID: "c1", Label: "Who referred you?", Kind: "select", Options: []string{"Zqadaname Zqlovesurname", "Nobody"}, Fill: Fill{State: StateNone}},
			{ID: "c2", Label: "Tell us about yourself", Kind: "textarea", Value: []string{"I am zqadaname and I build tools."}, Fill: Fill{State: StateTyped}},
			{ID: "c3", Label: "Preferred office", Kind: "select", Options: []string{"Zqtownplace", "Remote"}, Value: []string{"Remote"}, Fill: Fill{State: StateNone}},
			{ID: "c4", Label: "Anything else?", Kind: "textarea", Value: []string{"Yes, happy to relocate to Zqtownplace."}, Fill: Fill{State: StateTyped}},
			{ID: "c5", Label: "Reply to", Kind: "text", Value: []string{"see ZQ7NEUTRAL at example dot invalid"}, Fill: Fill{State: StateTyped}},
			{ID: "c6", Label: "Notes", Kind: "text", Value: []string{"Ada"}, Fill: Fill{State: StateTyped}},
		},
		Bank: []Answer{
			{Key: "q_1", Labels: []string{"Full name"}, Value: []string{"Zqadaname Zqlovesurname"}},
			{Key: "q_2", Labels: []string{"City"}, Value: []string{"Zqtownplace"}},
			{Key: "q_3", Labels: []string{"Are you legally authorized to work here?"}, Value: []string{"Yes"}},
			{Key: "q_4", Labels: []string{"Contact handle"}, Value: []string{"zq7neutral"}},
		}}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Zqadaname", "zqadaname", "Zqlovesurname", "Zqtownplace Zqlovesurname", "ZQ7NEUTRAL"} {
		if strings.Contains(p, s) {
			t.Errorf("prompt holds %q", s)
		}
	}
	for _, s := range []string{"Preferred office", "Remote", "relocate to Zqtownplace", "\"Ada\""} {
		if !strings.Contains(p, s) {
			t.Errorf("prompt lacks %q, which identifies no one", s)
		}
	}
	held := withheldIn(req)
	for _, id := range []string{"c0", "c1"} {
		if !held.omitted[id] {
			t.Errorf("%s: a question or option holding a saved name is not left out", id)
		}
	}
	for _, id := range []string{"c2", "c5"} {
		if !held.fields[id] {
			t.Errorf("%s: a value holding a saved name or contact is not withheld", id)
		}
	}
	for _, id := range []string{"c3", "c4", "c6"} {
		if held.omitted[id] || held.fields[id] {
			t.Errorf("%s: withheld though it holds only a place, or a name part too short to identify", id)
		}
	}
	res, err := Check(req, `{"fields":[{"id":"c0","action":"set","text":"2 weeks","basis":"derived","reason":"r"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fields) != 0 || len(res.Rejected) != 1 {
		t.Errorf("a proposal for a left-out field passed: %+v", res)
	}
}

// TestIdentWordsBounded: a large bank yields its words, each within its rune
// bounds, longest first; one past maxIdents yields only identOverflow, so
// every text holds one (fails closed) rather than later values going unchecked.
func TestIdentWordsBounded(t *testing.T) {
	bankOf := func(n int) []Answer {
		var bank []Answer
		for i := range n {
			bank = append(bank, Answer{Key: "name", Kind: "email", Value: []string{"zq" + strconv.Itoa(i), strings.Repeat("z", 1+i%maxIdentLen), "ab", ""}})
		}
		return bank
	}
	if ws := identWords(bankOf(2500)); len(ws) != 1 || ws[0] != identOverflow {
		t.Fatalf("past the bound: got %d words, want identOverflow alone", len(ws))
	}
	ws := identWords(bankOf(500))
	// 500 "zqN" values, and the z-runs of 3 to maxIdentLen (200) runes: 198.
	// (An unbroken run past the bound fails closed: TestLongIdentStillLookedFor.)
	if len(ws) != 500+198 {
		t.Fatalf("got %d identifying words, want %d", len(ws), 500+198)
	}
	for i, w := range ws {
		if n := len([]rune(w)); n < minIdentLen || n > maxIdentLen {
			t.Errorf("word %d has %d runes", i, n)
		}
		if i > 0 && len(w) > len(ws[i-1]) {
			t.Errorf("word %d is longer than the one before it", i)
		}
	}
	if identWords(nil) != nil {
		t.Error("an empty bank yields words")
	}
}

// TestContainmentVector: the shared containment cases
// (extension/test/vectors/personal-containment.json), which the extension
// reads too. A saved answer whose value holds a saved name is withheld
// whatever its key and wording say.
func TestContainmentVector(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/personal-containment.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Comment  string   `json:"_comment"`
		Bank     []Answer `json:"bank"`
		Withheld []string `json:"withheld_answers"`
		Texts    []struct {
			Text  string `json:"text"`
			Holds bool   `json:"holds"`
		} `json:"texts"`
		// Answers and Postings are read by review_leak_test.go.
		Answers  json.RawMessage `json:"answers"`
		Postings json.RawMessage `json:"postings"`
		// Scenarios and OwnNames are read by review_leak_test.go.
		Scenarios json.RawMessage `json:"scenarios"`
		OwnNames  json.RawMessage `json:"own_names"`
		// ContactWordings is read by review_leak_test.go.
		ContactWordings json.RawMessage `json:"contact_wordings"`
		// ResidenceWordings is read by personal_review43_test.go.
		ResidenceWordings json.RawMessage `json:"residence_wordings"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	if len(v.Texts) == 0 || len(v.Bank) == 0 {
		t.Fatal("the containment vector is empty")
	}
	req := Request{V: 1, Job: Job{Company: "Acme", Title: "Engineer", Description: "Build things."}, Bank: v.Bank}
	held := withheldIn(req)
	for _, c := range v.Texts {
		if got := held.holds(c.Text); got != c.Holds {
			t.Errorf("holds(%q) = %v, want %v", c.Text, got, c.Holds)
		}
	}
	var got []string
	for _, a := range v.Bank {
		if held.answers[a.Key] {
			got = append(got, a.Key)
		}
	}
	if !reflect.DeepEqual(got, v.Withheld) {
		t.Errorf("withheld answers %v, want %v", got, v.Withheld)
	}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Zqadaname", "Zqbeaname", "Zqcalname", "zq7mail"} {
		if strings.Contains(p, s) {
			t.Errorf("prompt holds %q", s)
		}
	}
	if n := Withheld(req); n != len(v.Withheld) {
		t.Errorf("Withheld = %d, want %d", n, len(v.Withheld))
	}
	res, err := Check(req, `{"fields":[]}`)
	if err != nil || len(res.Fields) != 0 {
		t.Errorf("Check of an empty reply: %+v, %v", res, err)
	}
}

// TestJarvisContactsContainment: contacts loaded from Jarvis (absent from Bank)
// expand w.idents and w.heldValues so UserPrompt omits leaking fields, withholds
// matching values, and scrubs posting lines without adding Jarvis entries to
// saved_answers or changing the Request JSON wire schema.
func TestJarvisContactsContainment(t *testing.T) {
	req := Request{
		V: 1,
		Job: Job{
			Company:     "Acme",
			Title:       "Engineer",
			Description: "Build distributed systems.\nPrepared for Zqjarvisgiven Zqjarvisfamily.\nContact zqjarvishandle or zq7jarvis@example.invalid.\nCall +1 555 010 9988 or visit https://zqjarvis.example.invalid/work.\nJoin our team.",
		},
		Fields: []Field{
			{ID: "j0", Label: "Welcome Zqjarvisgiven, years of Go?", Kind: "text", Fill: Fill{State: StateNone}},
			{ID: "j1", Label: "Who referred you?", Kind: "select", Options: []string{"zqjarvishandle", "Nobody"}, Fill: Fill{State: StateNone}},
			{ID: "j2", Label: "Notes", Kind: "textarea", Value: []string{"Ask Zqjarvisfamily for details"}, Fill: Fill{State: StateTyped}},
			{ID: "j3", Label: "Custom field", Kind: "text", Value: []string{"Zqtownjarvis"}, Fill: Fill{State: StateNone}},
			{ID: "j4", Label: "Portfolio note", Kind: "text", Value: []string{"See https://zqjarvis.example.invalid/work"}, Fill: Fill{State: StateTyped}},
			{ID: "j5", Label: "Years of Go", Kind: "text", Value: []string{"7"}, Fill: Fill{State: StateConfident, Key: "years of go"}},
		},
		Bank: []Answer{
			{Key: "years of go", Labels: []string{"Years of Go"}, Value: []string{"7"}},
			{Key: "intro", Labels: []string{"Short intro"}, Value: []string{"Hi, I am Zqjarvisgiven"}},
		},
		Contacts: []Answer{
			{Key: "first name", Labels: []string{"first name"}, Kind: "text", Value: []string{"Zqjarvisgiven"}},
			{Key: "last name", Labels: []string{"last name"}, Kind: "text", Value: []string{"Zqjarvisfamily"}},
			{Key: "email", Labels: []string{"email"}, Kind: "email", Value: []string{"zq7jarvis@example.invalid"}},
			{Key: "phone", Labels: []string{"phone"}, Kind: "tel", Value: []string{"+1 555 010 9988"}},
			{Key: "github", Labels: []string{"github"}, Kind: "url", Value: []string{"zqjarvishandle"}},
			{Key: "website", Labels: []string{"website"}, Kind: "url", Value: []string{"https://zqjarvis.example.invalid/work"}},
			{Key: "city", Labels: []string{"city"}, Kind: "text", Value: []string{"Zqtownjarvis"}},
		},
	}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"Zqjarvisgiven", "Zqjarvisfamily", "zq7jarvis@example.invalid",
		"555 010 9988", "zqjarvishandle", "zqjarvis.example.invalid", "Zqtownjarvis",
	} {
		if strings.Contains(p, secret) {
			t.Errorf("prompt leaked Jarvis-only value %q", secret)
		}
	}
	for _, keep := range []string{"Build distributed systems.", "Join our team.", "Years of Go"} {
		if !strings.Contains(p, keep) {
			t.Errorf("prompt lost non-personal text %q", keep)
		}
	}

	// Jarvis contacts must never be added to saved_answers.
	var page struct {
		Fields []struct {
			ID       string   `json:"id"`
			Value    []string `json:"current_value"`
			Withheld bool     `json:"value_withheld"`
		} `json:"fields"`
		Bank []struct {
			Key      string   `json:"key"`
			Value    []string `json:"value"`
			Withheld bool     `json:"value_withheld"`
		} `json:"saved_answers"`
	}
	body := p[strings.Index(p, "<page>\n")+len("<page>\n") : strings.LastIndex(p, "</page>")]
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if len(page.Bank) != 2 {
		t.Fatalf("saved_answers has %d entries, want 2 (bank only, no Jarvis contacts): %+v", len(page.Bank), page.Bank)
	}
	for _, a := range page.Bank {
		if a.Key == "intro" && (!a.Withheld || len(a.Value) != 0) {
			t.Errorf("bank answer holding Jarvis name was not withheld: %+v", a)
		}
	}
	byID := map[string]struct {
		Value    []string
		Withheld bool
	}{}
	for _, f := range page.Fields {
		byID[f.ID] = struct {
			Value    []string
			Withheld bool
		}{f.Value, f.Withheld}
	}
	for _, omitted := range []string{"j0", "j1"} {
		if _, ok := byID[omitted]; ok {
			t.Errorf("field %s matching Jarvis contact was not omitted", omitted)
		}
	}
	for _, heldID := range []string{"j2", "j3", "j4"} {
		f, ok := byID[heldID]
		if !ok || !f.Withheld || len(f.Value) != 0 {
			t.Errorf("field %s value matching Jarvis contact was not withheld: present=%v %+v", heldID, ok, f)
		}
	}
	if f, ok := byID["j5"]; !ok || f.Withheld || len(f.Value) != 1 || f.Value[0] != "7" {
		t.Errorf("non-personal field j5 altered: present=%v %+v", ok, f)
	}

	// Check must reject proposals targeting fields omitted due to Jarvis contacts.
	res, err := Check(req, `{"fields":[{"id":"j0","action":"set","text":"7","from":["years of go"],"basis":"bank","reason":"r"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fields) != 0 || rejectedWhy(res, "j0") != "no such field" {
		t.Errorf("proposal for Jarvis-omitted field was not rejected: %+v", res)
	}

	// Wire schema must remain unchanged: "contacts" in JSON is still rejected.
	var wire Request
	dec := json.NewDecoder(strings.NewReader(`{"v":1,"fields":[{"id":"a","label":"Q","kind":"text","fill":{"state":"none"}}],"bank":[],"contacts":[]}`))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err == nil {
		t.Error("wire schema unexpectedly accepted unknown \"contacts\" field")
	}
}
