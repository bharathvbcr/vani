package autofill

import "testing"

func TestWordsFoldsFullwidth(t *testing.T) {
	if got := words("Hello \uFF3A\uFF51\uFF41\uFF44\uFF41"); got != "hello zqada" {
		t.Errorf("words of a fullwidth spelling = %q", got)
	}
}
