package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/rankfit"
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

func TestDropPolicyLoadsRankfitCalibration(t *testing.T) {
	if p := dropPolicy(config.Config{}, "d1-ultra"); len(p.Calibration) != 0 || len(p.SlotCalibration) != 0 {
		t.Fatalf("empty config unexpectedly loaded calibration: %+v %+v", p.Calibration, p.SlotCalibration)
	}

	path := filepath.Join(t.TempDir(), "rank-weights.json")
	wf := rankfit.File{
		V:        rankfit.FileVersion,
		FittedAt: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		Calibration: map[string]jobinsight.Calibration{
			"d1-ultra": {A: 0.8, B: -0.2, UsesP: true},
		},
		SlotCalibration: map[string]map[string]jobinsight.Calibration{
			"d1-ultra": {
				"role_fit": {A: 1.1, B: -0.5, UsesP: true},
			},
		},
	}
	if err := rankfit.Write(path, wf); err != nil {
		t.Fatalf("rankfit.Write: %v", err)
	}

	p := dropPolicy(config.Config{RankWeightsFile: path}, "d1-ultra")
	if got := p.Calibration["d1-ultra"]; got != (jobinsight.Calibration{A: 0.8, B: -0.2, UsesP: true}) {
		t.Fatalf("Calibration[d1-ultra] = %+v", got)
	}
	if got := p.SlotCalibration[jobinsight.CalibrationKey{Backend: "d1-ultra", Slot: "role_fit"}]; got != (jobinsight.Calibration{A: 1.1, B: -0.5, UsesP: true}) {
		t.Fatalf("SlotCalibration[(d1-ultra, role_fit)] = %+v", got)
	}
}
