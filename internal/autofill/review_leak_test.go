package autofill

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The checks below cover one bug's shape: a string of the request that reaches
// the prompt without passing the personal-data check. Fixtures are synthetic.

// promptPage is the page block of a prompt, decoded.
type promptPage struct {
	Posting struct {
		Company     string `json:"company"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"posting"`
	Fields []struct {
		ID       string   `json:"id"`
		Question string   `json:"question"`
		Value    []string `json:"current_value"`
		Withheld bool     `json:"value_withheld"`
	} `json:"fields"`
	Bank []struct {
		Key      string   `json:"key"`
		Labels   []string `json:"labels"`
		Value    []string `json:"value"`
		Withheld bool     `json:"value_withheld"`
	} `json:"saved_answers"`
}

func pageOf(t *testing.T, req Request) (promptPage, string) {
	t.Helper()
	p, err := UserPrompt(req)
	if err != nil {
		t.Fatal(err)
	}
	const open, shut = "<page>\n", "</page>"
	var got promptPage
	if err := json.Unmarshal([]byte(p[strings.Index(p, open)+len(open):strings.LastIndex(p, shut)]), &got); err != nil {
		t.Fatalf("page block: %v", err)
	}
	return got, p
}

// stringLeaves are every settable string in v, at any depth (struct fields,
// slice elements), so a field added to Request later is planted too.
func stringLeaves(v reflect.Value, out *[]reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			*out = append(*out, v)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			stringLeaves(v.Field(i), out)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			stringLeaves(v.Index(i), out)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			stringLeaves(v.Elem(), out)
		}
	}
}

// sentinelRequest fills every string of the request with a harmless value and
// saves one first name, the sentinel, so planting it anywhere is a leak.
func sentinelRequest() Request { return sentinelRequestAs("first name", "First name") }

// sentinelRequestAs saves the sentinel name under one wording.
func sentinelRequestAs(key, label string) Request {
	return Request{V: 1, Provider: "claude-code", Model: "m",
		Job: Job{Company: "Acme", Title: "Engineer", Description: "Build things.\nSecond line.", URL: "https://boards.example.invalid/acme/1"},
		Fields: []Field{
			{ID: "a0", Label: "Years of Go", Kind: "text", Value: []string{"7"}, Autocomplete: "off", Name: "yog",
				Fill: Fill{State: StateConfident, Via: "label", Score: 0.9, Key: "years of go", Note: "a note", Reason: "a reason"}},
			{ID: "a1", Label: "Work arrangement", Kind: "select", Options: []string{"Hybrid", "Remote"}, Value: []string{"Remote"},
				Fill: Fill{State: StateReview, Via: "fuzzy", Key: "arrangement", Note: "reworded", Reason: "r"}},
		},
		Bank: []Answer{
			{Key: key, Labels: []string{label}, Value: []string{"Zqsentinel"}, Kind: "text", UpdatedAt: "2026-11-01T00:00:00.000Z"},
			{Key: "years of go", Labels: []string{"Years of Go", "Experience with Go"}, Value: []string{"7"}, Kind: "text", UpdatedAt: "2026-11-01T00:00:00.000Z"},
			{Key: "arrangement", Labels: []string{"Preferred work arrangement"}, Value: []string{"Remote"}, Kind: "text", UpdatedAt: "2026-11-01T00:00:00.000Z"},
		}}
}

// Whatever string of the request holds a saved name, the prompt does not.
func TestPromptHoldsNoSentinelInAnyRequestString(t *testing.T) {
	const sentinel = "Zqsentinel"
	// The name is saved under each kind of own-name wording, so the walk covers the rule for each.
	for _, w := range [][2]string{{"first name", "First name"}, {"name", "Name"}, {"full name as shown on your license", "Full name as shown on your license"}} {
		base := sentinelRequestAs(w[0], w[1])
		var leaves []reflect.Value
		stringLeaves(reflect.ValueOf(&base).Elem(), &leaves)
		if len(leaves) < 30 {
			t.Fatalf("only %d string fields found; the walk is not reaching the request", len(leaves))
		}
		for i := range leaves {
			req := sentinelRequestAs(w[0], w[1])
			var ls []reflect.Value
			stringLeaves(reflect.ValueOf(&req).Elem(), &ls)
			ls[i].SetString("ping " + sentinel + " pong")
			p, err := UserPrompt(req)
			if err != nil {
				t.Fatalf("string %d: %v", i, err)
			}
			if strings.Contains(strings.ToLower(p), strings.ToLower(sentinel)) {
				t.Errorf("saved as %q: string %d of the request (%s) reaches the prompt", w[1], i, describeLeaf(req, i))
			}
		}
	}
}

// The own-name rule's word lists are pinned to the extension's by the shared vector.
func TestOwnNameWordingVector(t *testing.T) {
	v := loadContainment(t)
	if len(v.OwnNames) < 100 {
		t.Fatalf("vector has %d own-name cases", len(v.OwnNames))
	}
	for _, c := range v.OwnNames {
		if got := ownNameWording(c.Text); got != c.Own {
			t.Errorf("ownNameWording(%q) = %v, want %v", c.Text, got, c.Own)
		}
	}
}

// Which saved answers are searched for inside other text is decided by the own-name rule, in both directions.
func TestOwnNameScenariosVector(t *testing.T) {
	v := loadContainment(t)
	if len(v.Scenarios) < 7 {
		t.Fatalf("vector has %d scenarios", len(v.Scenarios))
	}
	for _, c := range v.Scenarios {
		var fields []Field
		for i, q := range c.Questions {
			fields = append(fields, Field{ID: "a" + string(rune('0'+i)), Label: q.Text, Kind: "text", Fill: Fill{State: StateNone}})
		}
		var lines []string
		for _, l := range c.Lines {
			lines = append(lines, l.Text)
		}
		page, _ := pageOf(t, Request{V: 1, Job: Job{Company: "Acme", Title: "Engineer", Description: strings.Join(lines, "\n")}, Fields: fields, Bank: c.Bank})
		sent := map[string]bool{}
		for _, f := range page.Fields {
			sent[f.Question] = true
		}
		for _, q := range c.Questions {
			if sent[q.Text] != q.Sent {
				t.Errorf("saved as %q: question %q sent %v, want %v", c.Bank[0].Labels[0], q.Text, sent[q.Text], q.Sent)
			}
		}
		got := strings.Split(page.Posting.Description, "\n")
		for _, l := range c.Lines {
			if slices.Contains(got, l.Text) != l.Kept {
				t.Errorf("saved as %q: description line %q kept %v, want %v", c.Bank[0].Labels[0], l.Text, !l.Kept, l.Kept)
			}
		}
	}
}

// describeLeaf names string i of req by its value's place, for a failure line.
func describeLeaf(req Request, i int) string {
	var path []string
	var walk func(v reflect.Value, name string)
	walk = func(v reflect.Value, name string) {
		switch v.Kind() {
		case reflect.String:
			path = append(path, name)
		case reflect.Struct:
			for j := 0; j < v.NumField(); j++ {
				walk(v.Field(j), name+"."+v.Type().Field(j).Name)
			}
		case reflect.Slice:
			for j := 0; j < v.Len(); j++ {
				walk(v.Index(j), name+"["+string(rune('0'+j))+"]")
			}
		}
	}
	walk(reflect.ValueOf(req), "Request")
	if i < len(path) {
		return path[i]
	}
	return "?"
}

type containmentVector struct {
	OwnNames []struct {
		Text string `json:"text"`
		Own  bool   `json:"own"`
	} `json:"own_names"`
	Scenarios []struct {
		Bank      []Answer `json:"bank"`
		Questions []struct {
			Text string `json:"text"`
			Sent bool   `json:"sent"`
		} `json:"questions"`
		Lines []struct {
			Text string `json:"text"`
			Kept bool   `json:"kept"`
		} `json:"description_lines"`
	} `json:"scenarios"`
	Bank    []Answer `json:"bank"`
	Answers []struct {
		Key        string   `json:"key"`
		Labels     []string `json:"labels"`
		Value      []string `json:"value"`
		KeySent    bool     `json:"key_sent"`
		LabelsSent []string `json:"labels_sent"`
	} `json:"answers"`
	Postings []struct {
		Job  Job `json:"job"`
		Sent Job `json:"sent"`
	} `json:"postings"`
}

func loadContainment(t *testing.T) containmentVector {
	t.Helper()
	raw, err := os.ReadFile("../../extension/test/vectors/personal-containment.json")
	if err != nil {
		t.Fatal(err)
	}
	var v containmentVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func yearsOfGo() []Field {
	return []Field{{ID: "a0", Label: "Years of Go", Kind: "text", Fill: Fill{State: StateNone}}}
}

// Finding 1: a saved answer's key and wordings are read like any other text.
func TestAnswerKeysAndWordingsVector(t *testing.T) {
	v := loadContainment(t)
	if len(v.Answers) < 6 {
		t.Fatalf("vector has %d answer cases", len(v.Answers))
	}
	for _, c := range v.Answers {
		bank := append(append([]Answer{}, v.Bank...), Answer{Key: c.Key, Labels: c.Labels, Value: c.Value})
		page, p := pageOf(t, Request{V: 1, Fields: yearsOfGo(), Bank: bank})
		var got *struct {
			Key      string   `json:"key"`
			Labels   []string `json:"labels"`
			Value    []string `json:"value"`
			Withheld bool     `json:"value_withheld"`
		}
		for i := range page.Bank {
			if page.Bank[i].Key == c.Key {
				got = &page.Bank[i]
			}
		}
		if (got != nil) != c.KeySent {
			t.Errorf("%q: sent %v, want %v", c.Key, got != nil, c.KeySent)
			continue
		}
		if got != nil && !reflect.DeepEqual(append([]string{}, got.Labels...), append([]string{}, c.LabelsSent...)) {
			t.Errorf("%q: wordings %q, want %q", c.Key, got.Labels, c.LabelsSent)
		}
		for _, s := range []string{"zqadaname", "zqbeaname", "zq7mail", "zq7other"} {
			if strings.Contains(strings.ToLower(p), s) {
				t.Errorf("%q: the prompt holds %q", c.Key, s)
			}
		}
	}
}

// Finding 2: the posting passes the same check.
func TestPostingVector(t *testing.T) {
	v := loadContainment(t)
	if len(v.Postings) < 4 {
		t.Fatalf("vector has %d posting cases", len(v.Postings))
	}
	for _, c := range v.Postings {
		page, _ := pageOf(t, Request{V: 1, Job: c.Job, Fields: yearsOfGo(), Bank: v.Bank})
		got := Job{Company: page.Posting.Company, Title: page.Posting.Title, Description: page.Posting.Description}
		want := Job{Company: c.Sent.Company, Title: c.Sent.Title, Description: c.Sent.Description}
		if got != want {
			t.Errorf("posting %+v\n got %+v\nwant %+v", c.Job, got, want)
		}
	}
}

// Finding 3: a school, company or employer name is not a person's name, so it is not looked for inside other text.
func TestOrganisationNamesAreNotIdentifying(t *testing.T) {
	bank := []Answer{
		{Key: "school name", Labels: []string{"School name"}, Value: []string{"Zqstate University"}},
		{Key: "company name", Labels: []string{"Current company name"}, Value: []string{"Zqcompanyco"}},
		{Key: "employer name", Labels: []string{"Employer name"}, Value: []string{"Zqemployerco"}},
		{Key: "reference name", Labels: []string{"Reference name"}, Value: []string{"Zqrefperson"}},
		{Key: "program name", Labels: []string{"Program name"}, Value: []string{"Zqprogram"}},
		{Key: "first name", Labels: []string{"First name"}, Value: []string{"Zqadaname"}},
	}
	fields := []Field{
		{ID: "a0", Label: "Which university did you attend?", Kind: "text"},
		{ID: "a1", Label: "Highest degree", Kind: "select", Options: []string{"High school", "University degree", "Other"}},
		{ID: "a2", Label: "Have you worked at Zqcompanyco before?", Kind: "radio", Options: []string{"Yes", "No"}},
		{ID: "a3", Label: "Describe a project", Kind: "textarea", Value: []string{"Built a tool at university"}},
		{ID: "a4", Label: "Thanks Zqadaname, what is your notice period?", Kind: "text"},
	}
	page, _ := pageOf(t, Request{V: 1, Fields: fields, Bank: bank})
	var sent []string
	for _, f := range page.Fields {
		sent = append(sent, f.ID)
		if f.ID == "a3" && (f.Withheld || len(f.Value) != 1) {
			t.Errorf("a3: a typed sentence with the word university is withheld: %+v", f)
		}
	}
	if want := []string{"a0", "a1", "a2", "a3"}; !reflect.DeepEqual(sent, want) {
		t.Errorf("fields sent %v, want %v (only the one holding the person's name is left out)", sent, want)
	}
}

// Known limit, decided: withholding wins over a name that is also a common word.
func TestFirstNameThatIsACommonWordLeavesTheFieldOut(t *testing.T) {
	page, _ := pageOf(t, Request{V: 1,
		Fields: []Field{{ID: "a0", Label: "Will you relocate?", Kind: "radio", Options: []string{"Yes", "No"}}, {ID: "a1", Label: "Years of Go", Kind: "text"}},
		Bank:   []Answer{{Key: "first name", Labels: []string{"First name"}, Value: []string{"Will"}}}})
	if len(page.Fields) != 1 || page.Fields[0].ID != "a1" {
		t.Errorf("fields sent %+v, want only a1", page.Fields)
	}
}

// Finding 4: a long value is read like any other, up to the 8000-character bound.
func TestLongValuesAreReadNotWithheld(t *testing.T) {
	essay := strings.Repeat("I enjoy building reliable tools. ", 250)[:7000]
	f := Field{ID: "a0", Label: "Summary", Kind: "textarea", Value: []string{essay}, Fill: Fill{State: StateTyped}}
	req := Request{V: 1, Fields: []Field{f}, Bank: []Answer{{Key: "experience summary", Labels: []string{"Summary"}, Value: []string{essay}}}}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	page, _ := pageOf(t, req)
	if page.Fields[0].Withheld || len(page.Fields[0].Value) != 1 || page.Fields[0].Value[0] != essay {
		t.Errorf("a 7000-character essay in a field was not sent whole (withheld %v)", page.Fields[0].Withheld)
	}
	if page.Bank[0].Withheld || len(page.Bank[0].Value) != 1 {
		t.Errorf("a 7000-character saved essay was withheld")
	}
	// A contact detail anywhere in it, including across a window edge, is still withheld.
	for _, at := range []int{10, 960, 3500, 6900} {
		long := essay[:at] + " write to zq7long@example.invalid " + essay[at:]
		f.Value = []string{long}
		page, p := pageOf(t, Request{V: 1, Fields: []Field{f}})
		if !page.Fields[0].Withheld || strings.Contains(p, "zq7long") {
			t.Errorf("an email at %d of a long value is not withheld", at)
		}
	}
	// The bound is MaxValueChars: one more fails validation.
	over := Request{V: 1, Fields: []Field{{ID: "a0", Label: "Summary", Kind: "textarea", Value: []string{strings.Repeat("v", MaxValueChars+1)}}}}
	if err := over.Validate(); err == nil {
		t.Error("a value over MaxValueChars passed validation")
	}
}
