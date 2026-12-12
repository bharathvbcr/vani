package main

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
)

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
