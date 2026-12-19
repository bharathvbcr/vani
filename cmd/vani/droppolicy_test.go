package main

import (
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
)

func TestDropPolicyWiresRequiredSlots(t *testing.T) {
	base := dropPolicy(config.Config{}, "d1-ultra")
	wantBase := []string{"role_fit", "category"}
	if !slices.Equal(base.RequiredSlots, wantBase) {
		t.Fatalf("RequiredSlots (DomainFit=false) = %v, want %v", base.RequiredSlots, wantBase)
	}

	withDomain := dropPolicy(config.Config{
		Decide: config.Decide{DomainFit: true},
	}, "d1-ultra")
	wantDomain := []string{"role_fit", "category", "domain_fit"}
	if !slices.Equal(withDomain.RequiredSlots, wantDomain) {
		t.Fatalf("RequiredSlots (DomainFit=true) = %v, want %v", withDomain.RequiredSlots, wantDomain)
	}
}

func TestDropPolicyWiresExcludeReadsDescriptions(t *testing.T) {
	titleOnly := dropPolicy(config.Config{
		Exclude: config.Exclude{Titles: []string{"intern"}},
	}, "d1-ultra")
	if titleOnly.ExcludeReadsDescriptions == nil {
		t.Fatal("ExcludeReadsDescriptions is nil for non-empty Exclude")
	}
	if titleOnly.ExcludeReadsDescriptions() {
		t.Fatal("ExcludeReadsDescriptions() = true for title-only Exclude, want false")
	}

	withDesc := dropPolicy(config.Config{
		Exclude: config.Exclude{
			Titles:       []string{"intern"},
			Descriptions: []string{"security clearance"},
		},
	}, "d1-ultra")
	if withDesc.ExcludeReadsDescriptions == nil {
		t.Fatal("ExcludeReadsDescriptions is nil when descriptions are configured")
	}
	if !withDesc.ExcludeReadsDescriptions() {
		t.Fatal("ExcludeReadsDescriptions() = false when descriptions are configured, want true")
	}

	empty := dropPolicy(config.Config{}, "d1-ultra")
	if empty.Exclude != nil || empty.ExcludeReadsDescriptions != nil {
		t.Fatalf("empty config unexpectedly wired Exclude functions: %+v", empty)
	}
}
