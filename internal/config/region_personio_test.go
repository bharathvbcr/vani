package config

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestPersonioRegionalBoardHostAndValidation(t *testing.T) {
	de := sources.Board{ATS: posting.Personio, Token: "deskbird", Company: "Deskbird", Region: "de"}
	if err := ValidBoard(de); err != nil {
		t.Fatalf("ValidBoard(personio de) refused: %v", err)
	}
	if host, ok := BoardHost(de); !ok || host != "deskbird.jobs.personio.de" {
		t.Fatalf("BoardHost(personio de) = (%q, %v), want (%q, true)", host, ok, "deskbird.jobs.personio.de")
	}

	// Unsupported region on Personio is refused by both ValidBoard and BoardHost.
	bad := sources.Board{ATS: posting.Personio, Token: "deskbird", Company: "Deskbird", Region: "eu"}
	if err := ValidBoard(bad); err == nil {
		t.Fatal("ValidBoard(personio eu) accepted, want error")
	}
	if host, ok := BoardHost(bad); ok {
		t.Fatalf("BoardHost(personio eu) = (%q, true), want false", host)
	}

	// Region "de" on non-Personio ATS is refused.
	for _, b := range []sources.Board{
		{ATS: posting.Lever, Token: "acme", Company: "Acme", Region: "de"},
		{ATS: posting.Recruitee, Token: "acme", Company: "Acme", Region: "de"},
		{ATS: posting.Greenhouse, Token: "acme", Company: "Acme", Region: "de"},
	} {
		if err := ValidBoard(b); err == nil {
			t.Errorf("ValidBoard(%s/%s region=de) accepted, want error", b.ATS, b.Token)
		}
	}
}
