package main

import (
	"testing"
	"unicode/utf8"
)

// The demo is only complete when some scenario puts every surface on screen,
// the labs scenario every opt-in one, and every caption stays long enough to read.
func TestScenariosCoverTheCatalog(t *testing.T) {
	c, err := embeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	all, err := builtinScenarios()
	if err != nil {
		t.Fatal(err)
	}
	seen, inLabs, used := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for name, s := range all {
		for i, st := range s.Steps {
			switch st.Op {
			case "set":
				if name == "labs" {
					used[st.Args.str("control")] = true
				}
			case "caption":
				if need := 1000 + 60*utf8.RuneCountInString(st.Args.str("text")); st.HoldMS < need {
					t.Errorf("%s step %d: caption held %d ms, needs %d", name, i+1, st.HoldMS, need)
				}
			case "show":
				for id := st.Args.str("surface"); id != ""; {
					v, err := c.surface(id)
					if err != nil {
						t.Fatalf("%s step %d: %v", name, i+1, err)
					}
					seen[v.ID] = true
					if name == "labs" {
						inLabs[v.ID] = true
					}
					id = v.Parent
				}
			}
		}
	}
	for _, v := range c.Surfaces {
		if !seen[v.ID] {
			t.Errorf("no scenario shows %s", v.ID)
		}
		if v.Labs && !inLabs[v.ID] {
			t.Errorf("the labs scenario does not show %s", v.ID)
		}
	}
	for _, v := range c.Controls {
		if v.Labs && !used[v.ID] {
			t.Errorf("the labs scenario does not use %s", v.ID)
		}
	}
}
