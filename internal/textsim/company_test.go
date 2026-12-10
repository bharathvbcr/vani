package textsim

import (
	"strings"
	"testing"
)

func TestLooseAndCanonicalCompany(t *testing.T) {
	looseCases := map[string]string{
		"Acme Inc.":                       "acme",
		"ACME, Inc":                       "acme",
		"Acme LLC":                        "acme",
		"Acme Co., Ltd.":                  "acme",
		"Acme GmbH":                       "acme",
		"Inc":                             "inc",
		"Co Op Bank":                      "co op bank",
		"Ünï Corporation":                 "ünï",
		"":                                "",
		"---":                             "",
		strings.Repeat("a", 5000):         strings.Repeat("a", MaxLooseCompanyBytes),
	}
	for in, want := range looseCases {
		if got := LooseCompany(in); got != want {
			t.Errorf("LooseCompany(%q) = %q, want %q", in[:min(len(in), 24)], got, want)
		}
	}

	canonCases := map[string]string{
		"Acme":                            "acme",
		"Acme, Inc.":                      "acme",
		"Acme LLC":                        "acme",
		"Acmé Corporation":                "acme",
		"Ünï, Incorporated":               "uni",
		"ＡＣＭＥ Ltd.":                       "acme",
		"Inc.":                            "inc",
		"":                                "",
		"   !!!   ":                       "",
		strings.Repeat("é", 5000):         strings.Repeat("e", MaxLooseCompanyBytes),
	}
	for in, want := range canonCases {
		if got := CanonicalCompany(in); got != want {
			t.Errorf("CanonicalCompany(%q) = %q, want %q", in[:min(len(in), 24)], got, want)
		}
	}
}
