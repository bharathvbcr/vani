package posting

import "testing"

func TestStatusBrowsable(t *testing.T) {
	want := map[Status]bool{
		Discovered: false,
		Live:       false,
		Triaged:    true,
		Unsure:     true,
		Scored:     true,
		Explained:  true,
		Digested:   true,
		Dead:       false,
		Duplicate:  false,
		Dropped:    false,
		"":         false,
		"unknown":  false,
	}
	for st, exp := range want {
		if got := st.Browsable(); got != exp {
			t.Errorf("Status(%q).Browsable() = %v, want %v", st, got, exp)
		}
	}
}
