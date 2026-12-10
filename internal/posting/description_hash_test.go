package posting

import (
	"strings"
	"testing"
)

func TestDescriptionHashMatchesReference(t *testing.T) {
	cases := []string{
		"",
		"   \t\n\r\v\f  ",
		"hello",
		"  hello   world \n\t foo  ",
		"unicode\u00a0space\u2003here\u3000end",
		strings.Repeat("word ", 1000),
		strings.Repeat("a", 4096),
		"bad\xffutf8\xfe  tabs\t\tnewlines\n\nend",
	}
	for _, s := range cases {
		got := Posting{Description: s}.DescriptionHash()
		want := hashOf(strings.Join(strings.Fields(s), " "))
		if got != want {
			t.Errorf("DescriptionHash(%q) = %s, want %s", s, got, want)
		}
	}
}
