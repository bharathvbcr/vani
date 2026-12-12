package posting

import "testing"

func TestCapabilitiesOf(t *testing.T) {
	if got := CapabilitiesOf(Himalayas); got.TitleCutRunes != 80 || !got.ListProvidesCountry || got.DefaultOriginTier != OriginJobBoard {
		t.Fatalf("CapabilitiesOf(Himalayas) = %+v, want TitleCutRunes=80 ListProvidesCountry=true DefaultOriginTier=OriginJobBoard", got)
	}
	if got := CapabilitiesOf(BambooHR); got.TitleCutRunes != 0 || got.ListProvidesCountry || got.DefaultOriginTier != OriginEmployer {
		t.Fatalf("CapabilitiesOf(BambooHR) = %+v, want TitleCutRunes=0 ListProvidesCountry=false DefaultOriginTier=OriginEmployer", got)
	}
	for _, ats := range []ATS{RemoteOK, ZipRecruiter, Dice, Adzuna} {
		got := CapabilitiesOf(ats)
		if got.TitleCutRunes != 0 || !got.ListProvidesCountry || got.DefaultOriginTier != OriginJobBoard {
			t.Errorf("CapabilitiesOf(%q) = %+v, want job-board defaults", ats, got)
		}
	}
	for _, ats := range []ATS{Greenhouse, Lever, Ashby, Workday, Page, Feed, Other, ""} {
		got := CapabilitiesOf(ats)
		if got.TitleCutRunes != 0 || !got.ListProvidesCountry || got.DefaultOriginTier != OriginEmployer {
			t.Errorf("CapabilitiesOf(%q) = %+v, want employer defaults", ats, got)
		}
	}
}
