package config

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestSuccessFactorsBoards(t *testing.T) {
	good := []sources.Board{
		{ATS: posting.SuccessFactors, Token: "seagate", Company: "Seagate", Host: "seagatecareers.com"},
		{ATS: posting.SuccessFactors, Token: "AcmeCorp", Company: "Acme", Host: "career4.successfactors.com"},
		{ATS: posting.SuccessFactors, Token: "Acme_EU.1", Company: "Acme", Host: "career5.successfactors.eu"},
		{ATS: posting.SuccessFactors, Token: "GlobalCo", Company: "Global", Host: "career8.sapsf.com"},
		{ATS: posting.SuccessFactors, Token: "EuroCo", Company: "Euro", Host: "career2.sapsf.eu"},
	}
	for _, b := range good {
		if err := ValidBoard(b); err != nil {
			t.Errorf("ValidBoard(%+v) = %v, want nil", b, err)
		}
		h, ok := BoardHost(b)
		if !ok || h != strings.ToLower(b.Host) {
			t.Errorf("BoardHost(%+v) = (%q, %v), want (%q, true)", b, h, ok, strings.ToLower(b.Host))
		}
	}

	if h, ok := BoardHost(sources.Board{ATS: posting.SuccessFactors, Token: "seagate"}); ok {
		t.Errorf("BoardHost without host = (%q, true), want false", h)
	}

	bad := []sources.Board{
		{ATS: posting.SuccessFactors, Token: "seagate"},
		{ATS: posting.SuccessFactors, Token: "Seagate", Host: "seagatecareers.com"},
		{ATS: posting.SuccessFactors, Token: "bad/tok", Host: "career4.successfactors.com"},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: "https://seagatecareers.com"},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", Search: "rust"},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", Region: "eu"},
	}
	for _, b := range bad {
		if err := ValidBoard(b); err == nil {
			t.Errorf("ValidBoard(%+v) = nil, want error", b)
		}
	}
}

func TestUnknownATSMessageNamesSuccessFactors(t *testing.T) {
	err := ValidBoard(sources.Board{ATS: "nope", Token: "x"})
	if err == nil || !strings.Contains(err.Error(), "sf") {
		t.Fatalf("ValidBoard(nope) = %v, want error mentioning sf", err)
	}
}
