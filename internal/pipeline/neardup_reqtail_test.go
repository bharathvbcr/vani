package pipeline

import "testing"

// TestStripTrailingReqIDTakesTheWholeID: the separator form of the trailing
// requisition match must not split an id at its own hyphen. "r-20431" read as
// "r" + "-20431" left "r" behind, so two titles made only of different
// requisition ids reduced to the same role title "r" and Repost matched them.
func TestStripTrailingReqIDTakesTheWholeID(t *testing.T) {
	cases := []struct{ in, want string }{
		{"r-20431", ""},
		{"jr-20431", ""},
		{"abc-20431", ""},
		{"a/r-20431", "a/"},
		{"platform engineer - remote - r-20431", "platform engineer - remote"},
		{"platform engineer r-20431", "platform engineer"},
		{"platform engineer, r-20431", "platform engineer"},
		{"platform engineer (r-20431)", "platform engineer"},
		{"platform engineer-20431", "platform engineer"},
		{"intern 2027", "intern 2027"},
		{"backend engineer", "backend engineer"},
		{"", ""},
	}
	for _, c := range cases {
		if got := stripTrailingReqID(c.in); got != c.want {
			t.Errorf("stripTrailingReqID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestRoleTitleOfOnlyARequisitionIsEmpty: a title that is nothing but a
// requisition id names no role, so it must reduce to "" (which never matches),
// and two such titles must not share a role title.
func TestRoleTitleOfOnlyARequisitionIsEmpty(t *testing.T) {
	for _, s := range []string{"R-20431", "R-20432", "JR-20431", "20431"} {
		if got := roleTitle(s); got != "" {
			t.Errorf("roleTitle(%q) = %q, want empty", s, got)
		}
		if got := normRoleTitle(s); got != "" {
			t.Errorf("normRoleTitle(%q) = %q, want empty", s, got)
		}
	}
	if got := roleTitle("Backend Engineer R-20431"); got != "backend engineer" {
		t.Errorf("roleTitle with a trailing id = %q, want %q", got, "backend engineer")
	}
}
