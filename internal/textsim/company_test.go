package textsim

import (
	"strings"
	"testing"
)

func TestLooseAndNormCompany(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Inc.":               "acme",
		"ACME, Inc":               "acme",
		"Acme Co., Ltd.":          "acme",
		"Acme GmbH":               "acme",
		"Inc":                     "inc",
		"Co Op Bank":              "co op bank",
		"Ünï Corporation":         "ünï",
		"":                        "",
		strings.Repeat("a", 5000): strings.Repeat("a", MaxLooseCompanyBytes),
	} {
		if got := LooseCompany(in); got != want {
			t.Errorf("LooseCompany(%q) = %q, want %q", in[:min(len(in), 20)], got, want)
		}
	}

	for in, want := range map[string]string{
		"Acme":               "acme",
		"Acme, Inc.":         "acme",
		"ACME LLC":           "acme",
		"Acme Incorporated":  "acme",
		"Acme Corporation":   "acme",
		"Acme PLC":           "acme",
		"Ünï Corporation":    "uni",
		"São Paulo, Ltd.":    "sao paulo",
		"Ａｃｍｅ, Inc.":         "acme",
		"Zoe\u0308 Corp":     "zoe",
		"Inc":                "inc",
		"   ":                "",
		"---":                "",
		"":                   "",
	} {
		if got := NormCompany(in); got != want {
			t.Errorf("NormCompany(%q) = %q, want %q", in, got, want)
		}
	}
}
