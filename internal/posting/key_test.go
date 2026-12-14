package posting

import (
	"errors"
	"strings"
	"testing"
)

func TestKeysAreStableAndCaseFolded(t *testing.T) {
	a, err := GreenhouseKey("Anthropic", "4012345")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := GreenhouseKey(" anthropic ", "4012345")
	if a != b || a != "gh:anthropic:4012345" {
		t.Fatalf("got %q and %q, want both gh:anthropic:4012345", a, b)
	}
	if a.ATS() != Greenhouse {
		t.Fatalf("ATS() = %q", a.ATS())
	}
}

func TestKeyRejectsEmptyAndSeparator(t *testing.T) {
	for _, tc := range []struct{ board, id string }{{"", "1"}, {"x", ""}, {"a:b", "1"}, {"a", "1:2"}, {"  ", "1"}} {
		if _, err := GreenhouseKey(tc.board, tc.id); !errors.Is(err, ErrKeyPart) {
			t.Errorf("GreenhouseKey(%q,%q) err = %v, want ErrKeyPart", tc.board, tc.id, err)
		}
	}
}

func TestFallbackKeyIgnoresPunctuationAndCase(t *testing.T) {
	a, err := FallbackKey("Acme, Inc.", "Senior  ML Engineer", "San Francisco, CA")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := FallbackKey("acme inc", "senior ml engineer", "san francisco ca")
	if a != b {
		t.Fatalf("%q != %q", a, b)
	}
	c, _ := FallbackKey("acme inc", "senior ml engineer", "")
	if a == c {
		t.Fatal("location must be part of the fallback key")
	}
	if _, err := FallbackKey("", "x", ""); !errors.Is(err, ErrKeyPart) {
		t.Fatalf("empty company: err = %v", err)
	}
	if a.ATS() != Other {
		t.Fatalf("ATS() = %q", a.ATS())
	}
}

func TestSearchSiteKeys(t *testing.T) {
	for _, tc := range []struct {
		mk   func(string, string) (Key, error)
		a, b string
		want Key
		ats  ATS
	}{
		{AmazonKey, "Amazon", "10578742", "az:amazon:10578742", Amazon},
		{GoogleKey, "google", "124910793232655046", "gg:google:124910793232655046", Google},
		{AppleKey, "apple", "200677962", "ap:apple:200677962", Apple},
		{EightfoldKey, "Microsoft.com", "1970393556991825", "ef:microsoft.com:1970393556991825", Eightfold},
		{JibeKey, "AMD", "93574", "jb:amd:93574", Jibe},
		{GemKey, "Groq", "am9icG9zdDqAUz7G7JlGLHQawWv7Sec2", "gm:groq:am9icg9zddqauz7g7jlglhqawwv7sec2", Gem},
		{SmartRecruitersKey, "ServiceNow", "744000158170259", "sr:servicenow:744000158170259", SmartRecruiters},
		{IBMKey, "Confluent", "135407", "ib:confluent:135407", IBM},
		{AvatureKey, "TwoSigma", "14291", "av:twosigma:14291", Avature},
		{DEShawKey, "DEShaw", "2646", "ds:deshaw:2646", DEShaw},
		{AtlassianKey, "Atlassian", "25480", "at:atlassian:25480", Atlassian},
		{RipplingKey, "Aalo", "8D4783FB-B22C-4CFD-AE34-81D4B2AD628F", "rp:aalo:8d4783fb-b22c-4cfd-ae34-81d4b2ad628f", Rippling},
		{WorkableKey, "HuggingFace", "81B46579FE", "wk:huggingface:81b46579fe", Workable},
		{RecruiteeKey, "Syrve", "2778249", "rc:syrve:2778249", Recruitee},
		{PinpointKey, "WorkWithUs", "559663", "pp:workwithus:559663", Pinpoint},
		{BambooHRKey, "Sortitt", "76", "bh:sortitt:76", BambooHR},
		{PersonioKey, "Deskbird", "2759612", "ps:deskbird:2759612", Personio},
		{BreezyKey, "ThirdChannel-Inc", "E9D983BBC5B2", "bz:thirdchannel-inc:e9d983bbc5b2", Breezy},
		{TeamtailorKey, "Polestar", "2370D02D-914F-44E0-ABF2-8EC6EB860415", "tm:polestar:2370d02d-914f-44e0-abf2-8ec6eb860415", Teamtailor},
		{HireHiveKey, "AMCSGroup", "job_zo9SLD", "hv:amcsgroup:job_zo9sld", HireHive},
		{HiBobKey, "Corlytics", "D1C264EA-1AB6-4FF8-BE27-227FA82F179A", "hb:corlytics:d1c264ea-1ab6-4ff8-be27-227fa82f179a", HiBob},
		{ManatalKey, "Performacentric", "RY787VY6", "mn:performacentric:ry787vy6", Manatal},
		{TikTokKey, "TikTok", "7680987768009754885", "tt:tiktok:7680987768009754885", TikTok},
		{TalentBrewKey, "Intuit", "102521439872", "tb:intuit:102521439872", TalentBrew},
		{SuccessFactorsKey, "Seagate", "1234567890", "sf:seagate:1234567890", SuccessFactors},
		{MetaKey, "Meta", "2486789151677735", "mt:meta:2486789151677735", Meta},
		{JobviteKey, "nutanix", "ohorAfwq", "jv:nutanix:ohor_afwq", Jobvite},
		{JobviteKey, "nutanix", "ohorafwq", "jv:nutanix:ohorafwq", Jobvite},
		{JazzHRKey, "brightvisiontechnologies", "lG7sK1aBcD", "jz:brightvisiontechnologies:l_g7s_k1a_bc_d", JazzHR},
		{JazzHRKey, "brightvisiontechnologies", "lg7sk1abcd", "jz:brightvisiontechnologies:lg7sk1abcd", JazzHR},
		{ICIMSKey, "careers-simventions", "1234", "ic:careers-simventions:1234", ICIMS},
		{FeedKey, "Shopify", "1AFFB074-F055-4F5A-A97E-80D97D77DA6E", "fd:shopify:1affb074-f055-4f5a-a97e-80d97d77da6e", Feed},
		{RemoteOKKey, "remoteok", "1137796", "ro:remoteok:1137796", RemoteOK},
		{DiceKey, "dice", "46F0D513-ff59-4049-b4ab-9b45d8002fbe", "dc:dice:46f0d513-ff59-4049-b4ab-9b45d8002fbe", Dice},
		{AdzunaKey, "us", "5012345678", "ad:us:5012345678", Adzuna},
	} {
		k, err := tc.mk(tc.a, tc.b)
		if err != nil || k != tc.want || k.ATS() != tc.ats {
			t.Errorf("%s: %q %v (ATS %q), want %q", tc.want, k, err, k.ATS(), tc.want)
		}
		for _, bad := range [][2]string{{"", "1"}, {tc.a, ""}, {"a:b", "1"}, {tc.a, "1:2"}} {
			if _, err := tc.mk(bad[0], bad[1]); !errors.Is(err, ErrKeyPart) {
				t.Errorf("%s(%q,%q) err = %v, want ErrKeyPart", tc.ats, bad[0], bad[1], err)
			}
		}
	}
}

func TestHimalayasKey(t *testing.T) {
	k, err := HimalayasKey("himalayas", "Acme-Labs", "ML-Engineer-12345")
	if err != nil || k != "hm:himalayas:acme-labs:ml-engineer-12345" || k.ATS() != Himalayas {
		t.Fatalf("%q %v (ATS %q), want hm:himalayas:acme-labs:ml-engineer-12345", k, err, k.ATS())
	}
	for _, bad := range [][3]string{{"", "a", "b"}, {"himalayas", "", "b"}, {"himalayas", "a", ""}, {"himalayas", "a:b", "c"}, {"himalayas", "a", "b:c"}} {
		if _, err := HimalayasKey(bad[0], bad[1], bad[2]); !errors.Is(err, ErrKeyPart) {
			t.Errorf("HimalayasKey(%q,%q,%q) err = %v, want ErrKeyPart", bad[0], bad[1], bad[2], err)
		}
	}
}

func TestOracleHCMKey(t *testing.T) {
	k, err := OracleHCMKey("JPMC", "CX_1001", "210791916")
	if err != nil || k != "oc:jpmc:cx_1001:210791916" || k.ATS() != OracleHCM {
		t.Fatalf("%q %v (ATS %q), want oc:jpmc:cx_1001:210791916", k, err, k.ATS())
	}
	for _, bad := range [][3]string{{"", "s", "1"}, {"t", "", "1"}, {"t", "s", ""}, {"a:b", "s", "1"}, {"t", "a:b", "1"}, {"t", "s", "1:2"}} {
		if _, err := OracleHCMKey(bad[0], bad[1], bad[2]); !errors.Is(err, ErrKeyPart) {
			t.Errorf("OracleHCMKey(%q,%q,%q) err = %v, want ErrKeyPart", bad[0], bad[1], bad[2], err)
		}
	}
}

func TestMalformedKeyHasNoATS(t *testing.T) {
	for _, k := range []Key{"", "nocolon", "zz:a:b"} {
		if k.ATS() != "" {
			t.Errorf("%q.ATS() = %q, want empty", k, k.ATS())
		}
	}
}

func TestDescriptionHashIgnoresWhitespace(t *testing.T) {
	a := Posting{Description: "Build  things\n\nwell"}
	b := Posting{Description: " Build things well "}
	if a.DescriptionHash() != b.DescriptionHash() {
		t.Fatal("whitespace-only differences must not change the hash")
	}
	c := Posting{Description: "Build things better"}
	if a.DescriptionHash() == c.DescriptionHash() {
		t.Fatal("a content change must change the hash")
	}
}

func TestStatusTerminalAndValid(t *testing.T) {
	for _, s := range []Status{Dead, Duplicate, Dropped, Digested} {
		if !s.Terminal() {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []Status{Discovered, Live, Triaged, Unsure, Scored, Explained} {
		if s.Terminal() {
			t.Errorf("%s should not be terminal", s)
		}
	}
	if Status("bogus").Valid() {
		t.Error("unknown status reported valid")
	}
}

func TestPageKeyCanonicalises(t *testing.T) {
	a, err := PageKey("acme", "https://Careers.Acme.com/jobs/123/?utm_source=x&id=7#apply")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := PageKey("ACME", "https://careers.acme.com/jobs/123?id=7")
	if a != b {
		t.Fatalf("%q != %q", a, b)
	}
	if a.ATS() != Page || !strings.HasPrefix(string(a), "pg:acme:") {
		t.Fatalf("key %q", a)
	}
	c, _ := PageKey("acme", "https://careers.acme.com/jobs/124?id=7")
	if a == c {
		t.Fatal("different postings must not collide")
	}
	for _, bad := range []string{"", "/jobs/1", "ftp://x/y", "javascript:alert(1)", "https:///nohost"} {
		if _, err := PageKey("acme", bad); !errors.Is(err, ErrKeyPart) {
			t.Errorf("PageKey(%q) err = %v", bad, err)
		}
	}
	if _, err := PageKey("a:b", "https://x.com/1"); !errors.Is(err, ErrKeyPart) {
		t.Error("board with separator accepted")
	}
}

func TestSitemapKeyCanonicalises(t *testing.T) {
	a, err := SitemapKey("acme", "https://Careers.Acme.com/jobs/123/?utm_source=x&id=7#apply")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := SitemapKey("ACME", "https://careers.acme.com/jobs/123?id=7")
	if a != b {
		t.Fatalf("%q != %q", a, b)
	}
	if a.ATS() != Sitemap || !strings.HasPrefix(string(a), "sm:acme:") {
		t.Fatalf("key %q", a)
	}
	c, _ := SitemapKey("acme", "https://careers.acme.com/jobs/124?id=7")
	if a == c {
		t.Fatal("different postings must not collide")
	}
	for _, bad := range []string{"", "/jobs/1", "ftp://x/y", "https:///nohost"} {
		if _, err := SitemapKey("acme", bad); !errors.Is(err, ErrKeyPart) {
			t.Errorf("SitemapKey(%q) err = %v", bad, err)
		}
	}
	if _, err := SitemapKey("a:b", "https://x.com/1"); !errors.Is(err, ErrKeyPart) {
		t.Error("board with separator accepted")
	}
}

func TestZipRecruiterKey(t *testing.T) {
	// Live listing keys (2026-11-24), one with '_'.
	k, err := ZipRecruiterKey("ziprecruiter", "MBgmmSHgNLagbiJrIbkQMQ")
	if err != nil || k != "zr:ziprecruiter:3018269921e034b6a06e226b21b91031" || k.ATS() != ZipRecruiter {
		t.Fatalf("key = %q, %v (ATS %q)", k, err, k.ATS())
	}
	a, err := ZipRecruiterKey("ziprecruiter", "pc0_CB4QZt8KuWWeBQI0yQ")
	if err != nil {
		t.Fatal(err)
	}
	// Keys that differ only in case are two rows, and stay two keys.
	b, err := ZipRecruiterKey("ziprecruiter", "PC0_cb4qzT8kUwwEbqi0Yq")
	if err != nil || a == b {
		t.Fatalf("case-folded listing keys collided: %q %q %v", a, b, err)
	}
	if strings.ContainsAny(string(a)[len("zr:ziprecruiter:"):], "_-ABCDEF") {
		t.Fatalf("id part is not lower-case hex: %q", a)
	}
	for _, bad := range []string{"", "   ", "has space", "a:b", "####", strings.Repeat("A", 100), "MBgmmSHgNLagbiJrIbkQMQ=="} {
		if _, err := ZipRecruiterKey("ziprecruiter", bad); !errors.Is(err, ErrKeyPart) {
			t.Errorf("ZipRecruiterKey(%q) err = %v, want ErrKeyPart", bad, err)
		}
	}
	if _, err := ZipRecruiterKey("", "MBgmmSHgNLagbiJrIbkQMQ"); !errors.Is(err, ErrKeyPart) {
		t.Errorf("empty board err = %v", err)
	}
}
