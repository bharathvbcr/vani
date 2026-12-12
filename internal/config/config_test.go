package config

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/testutil/fakepath"
	"github.com/bharathvbcr/Vani/internal/testutil/ownermode"
)

func valid() Config {
	c := Default()
	// Default names no llm; these rules are checked with one configured.
	c.LLM = LLM{Provider: "gemini", Model: "gemini-3.8-flash"}
	c.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
		{ATS: posting.Lever, Token: "globex", Company: "Globex", Region: "eu"},
		{ATS: posting.Ashby, Token: "initech", Company: "Initech"},
	}
	c.AllowedHosts = []string{"boards-api.greenhouse.io", "api.eu.lever.co", "api.ashbyhq.com", "jobs.ashbyhq.com", "openrouter.ai"}
	return c
}

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("Default invalid: %v", err)
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid invalid: %v", err)
	}
}

func TestSemanticDupBoardShareValidation(t *testing.T) {
	c := valid()
	if got := c.SemanticDupBoardShare(); got != DefaultSemanticDupBoardShare {
		t.Fatalf("default SemanticDupBoardShare = %d, want %d", got, DefaultSemanticDupBoardShare)
	}
	for _, okShare := range []int{0, MinSemanticDupBoardShare, 50, MaxSemanticDupBoardShare} {
		c := valid()
		c.Semantic.DupBoardShare = okShare
		if err := c.Validate(); err != nil {
			t.Errorf("dup_board_share=%d unexpectedly failed validation: %v", okShare, err)
		}
		want := okShare
		if want == 0 {
			want = DefaultSemanticDupBoardShare
		}
		if got := c.SemanticDupBoardShare(); got != want {
			t.Errorf("dup_board_share=%d: SemanticDupBoardShare() = %d, want %d", okShare, got, want)
		}
	}
	for _, badShare := range []int{-1, 1, MinSemanticDupBoardShare - 1, MaxSemanticDupBoardShare + 1, 100} {
		c := valid()
		c.Semantic.DupBoardShare = badShare
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "semantic.dup_board_share") {
			t.Errorf("dup_board_share=%d: got err=%v, want semantic.dup_board_share validation error", badShare, err)
		}
	}
}

// TestDailyUSDCeilingIsHundred: the owner runs both caps at $100 a day
// (2026-11-17), so exactly 100 must validate for each and the ceiling must
// not drift back below it.
func TestDailyUSDCeilingIsHundred(t *testing.T) {
	if MaxDailyUSD != 100 {
		t.Fatalf("MaxDailyUSD = %v, want 100", MaxDailyUSD)
	}
	c := valid()
	c.Decide.DailyUSD.OpenRouter = 100
	c.Decide.DailyUSD.LLM = 100
	if err := c.Validate(); err != nil {
		t.Fatalf("both caps at 100 refused: %v", err)
	}
}

func TestValidateRules(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Config)
		want string
	}{
		{"version", func(c *Config) { c.Version = 2 }, "version is 2"},
		{"bad ats", func(c *Config) { c.Watchlist[0].ATS = "zz" }, "not one of gh, lv, ab, wd"},
		{"empty token", func(c *Config) { c.Watchlist[0].Token = "  " }, "empty token"},
		{"slash token", func(c *Config) { c.Watchlist[0].Token = "a/b" }, "must not contain"},
		{"bad region", func(c *Config) { c.Watchlist[0].Region = "eu" }, "lever only"},
		{"duplicate", func(c *Config) { c.Watchlist = append(c.Watchlist, c.Watchlist[0]) }, "duplicate board gh/acme"},
		{"bad time", func(c *Config) { c.Schedule.DailyAt = "25:00" }, "not HH:MM"},
		{"bad time format", func(c *Config) { c.Schedule.DailyAt = "8:30" }, "not HH:MM"},
		{"bad zone", func(c *Config) { c.Schedule.Timezone = "Mars/Base" }, "timezone"},
		{"local zone", func(c *Config) { c.Schedule.Timezone = "Local" }, "explicit IANA"},
		{"negative usd", func(c *Config) { c.Decide.DailyUSD.OpenRouter = -1 }, "daily_usd.openrouter"},
		{"huge usd", func(c *Config) { c.Decide.DailyUSD.LLM = MaxDailyUSD + 0.01 }, "daily_usd.llm"},
		{"huge openrouter usd", func(c *Config) { c.Decide.DailyUSD.OpenRouter = MaxDailyUSD + 0.01 }, "daily_usd.openrouter"},
		{"bad provider", func(c *Config) { c.LLM.Provider = "openai" }, "llm.provider"},
		{"workday without host", func(c *Config) { c.Watchlist = []sources.Board{{ATS: posting.Workday, Token: "acme/Ext"}} }, "needs host"},
		{"workday host of another tenant", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Workday, Token: "acme/Ext", Host: "globex.wd5.myworkdayjobs.com"}}
		}, "does not belong to tenant"},
		{"workday host not workday", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Workday, Token: "acme/Ext", Host: "acme.evil.com"}}
		}, "needs host"},
		{"workday host missing from allowlist", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Workday, Token: "acme/Ext", Host: "acme.wd5.myworkdayjobs.com"}}
		}, "allowed_hosts is missing: acme.wd5.myworkdayjobs.com"},
		{"search on non-workday", func(c *Config) { c.Watchlist[0].Search = "ml" }, "search applies to wd, oc, az, gg, ap, ef, jb, hm, zr, ad, dc, ib and tt only"},
		{"page http url", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Page, Token: "acme", URL: "http://acme.example/jobs", LinkPattern: "/jobs/"}}
		}, "needs an https url"},
		{"page bad regexp", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Page, Token: "acme", URL: "https://acme.example/jobs", LinkPattern: "("}}
		}, "link_pattern"},
		{"page missing pattern", func(c *Config) {
			c.Watchlist = []sources.Board{{ATS: posting.Page, Token: "acme", URL: "https://acme.example/jobs"}}
		}, "needs a link_pattern"},
		{"url on ats board", func(c *Config) { c.Watchlist[0].URL = "https://x.example" }, "page boards only"},
		{"bad shadow", func(c *Config) { c.Decide.Shadow = "lappi" }, "decide.shadow"},
		{"shadow llm without llm", func(c *Config) { c.LLM.Provider = ""; c.LLM.Model = ""; c.Decide.Shadow = "llm" }, "needs llm.provider"},
		{"zero openrouter budget with openrouter", func(c *Config) { c.Decide.OpenRouterModel = "liquid/d1-ultra"; c.Decide.DailyUSD.OpenRouter = 0 }, "daily_usd.openrouter must be above 0"},
		{"zero llm budget with llm", func(c *Config) { c.LLM = LLM{Provider: "gemini", Model: "m"}; c.Decide.DailyUSD.LLM = 0 }, "daily_usd.llm must be above 0"},
		{"anthropic without prices", func(c *Config) { c.LLM = LLM{Provider: "anthropic", Model: "m"} }, "needs input_nano_usd_per_token"},
		{"absurd price", func(c *Config) { c.LLM.InputNanoUSDPerToken = 2_000_000 }, "per-token price above"},
		{"relative selection", func(c *Config) {
			c.KB.Bank = fakepath.Abs("/b/bank.json")
			c.KB.Selections = []string{"resumes/a.json"}
		}, "must be an absolute path"},
		{"duplicate selection", func(c *Config) {
			c.KB.Bank = fakepath.Abs("/b/bank.json")
			c.KB.Selections = []string{fakepath.Abs("/b/resumes/a.json"), fakepath.Abs("/b/resumes/../resumes/a.json")}
		}, "twice"},
		{"base not a selection", func(c *Config) {
			c.KB.Bank = fakepath.Abs("/b/bank.json")
			c.KB.Selections = []string{fakepath.Abs("/b/resumes/a.json")}
			c.KB.BaseSelection = fakepath.Abs("/b/resumes/b.json")
		}, "must be one of kb.selections"},
		{"selections without bank", func(c *Config) { c.KB.Selections = []string{fakepath.Abs("/b/resumes/a.json")} }, "needs kb.bank"},
		{"too many selections", func(c *Config) {
			c.KB.Bank = fakepath.Abs("/b/bank.json")
			for i := 0; i <= MaxKBSelections; i++ {
				c.KB.Selections = append(c.KB.Selections, fakepath.Abs(fmt.Sprintf("/b/resumes/%d.json", i)))
			}
		}, "at most"},
		{"relative eval_labels_dirs", func(c *Config) { c.EvalLabelsDirs = []string{"eval/jd_triage"} }, "eval_labels_dirs[0]"},
		{"duplicate eval_labels_dirs", func(c *Config) {
			c.EvalLabelsDirs = []string{fakepath.Abs("/repo/eval/jd_triage"), fakepath.Abs("/repo/eval/../eval/jd_triage")}
		}, "twice"},
		{"control char in eval_labels_dirs", func(c *Config) {
			c.EvalLabelsDirs = []string{fakepath.Abs("/repo/eval/\x00labels")}
		}, "control character"},
		{"too many eval_labels_dirs", func(c *Config) {
			for i := 0; i <= MaxEvalLabelsDirs; i++ {
				c.EvalLabelsDirs = append(c.EvalLabelsDirs, fakepath.Abs(fmt.Sprintf("/repo/eval/%d", i)))
			}
		}, "at most"},
		{"negative price", func(c *Config) { c.LLM.OutputNanoUSDPerToken = -1 }, "needs input_nano_usd_per_token"},
		{"drop rule", func(c *Config) { c.DropRules = []DropRule{{Slot: "", MinOpenRouterProb: 2}} }, "drop_rules[0]"},
		{"drop rule slot typo", func(c *Config) {
			c.DropRules = []DropRule{{Slot: "seniority_level", Values: []string{"manager"}, MinOpenRouterProb: 0.9}}
		}, `drop_rules[0]: slot "seniority_level" is not a triage slot (want one of `},
		{"drop rule unknown value", func(c *Config) {
			c.DropRules = []DropRule{{Slot: "seniority", Values: []string{"manager", "boss"}, MinOpenRouterProb: 0.9}}
		}, `drop_rules[0]: "boss" is not a seniority value`},
		{"rank penalty empty slot", func(c *Config) { c.RankPenalties = []RankPenalty{{Values: []string{"senior"}}} }, "rank_penalties[0]: slot is empty"},
		{"rank penalty slot typo", func(c *Config) {
			c.RankPenalties = []RankPenalty{{Slot: "seniority_level", Values: []string{"senior"}}}
		}, `rank_penalties[0]: slot "seniority_level" is not a triage slot`},
		{"rank penalty unknown value", func(c *Config) {
			c.RankPenalties = []RankPenalty{{Slot: "seniority", Values: []string{"senior", "boss"}}}
		}, `rank_penalties[0]: "boss" is not a seniority value`},
		{"rank penalty no values", func(c *Config) { c.RankPenalties = []RankPenalty{{Slot: "seniority"}} }, "rank_penalties[0]: values is empty"},
		{"too many rank penalties", func(c *Config) {
			c.RankPenalties = make([]RankPenalty, MaxRankPenalties+1)
			for i := range c.RankPenalties {
				c.RankPenalties[i] = RankPenalty{Slot: "seniority", Values: []string{"senior"}}
			}
		}, "rank_penalties has 33 entries, max 32"},
		{"age neutral blank name", func(c *Config) { c.AgeNeutralCompanies = []string{"Google", "  "} }, "age_neutral_companies[1]: name is empty"},
		{"age neutral control character", func(c *Config) { c.AgeNeutralCompanies = []string{"Goo\x00gle"} }, "age_neutral_companies[0]: name contains a control character"},
		{"age neutral long name", func(c *Config) { c.AgeNeutralCompanies = []string{strings.Repeat("g", MaxAgeNeutralNameBytes+1)} }, "age_neutral_companies[0]: name is 81 bytes"},
		{"too many age neutral companies", func(c *Config) {
			c.AgeNeutralCompanies = make([]string, MaxAgeNeutralCompanies+1)
			for i := range c.AgeNeutralCompanies {
				c.AgeNeutralCompanies[i] = "Company"
			}
		}, "age_neutral_companies has 65 entries, max 64"},
		{"kbmatch unknown backend", func(c *Config) { c.KBMatch.Backend = "gpt" }, `kbmatch.backend "gpt" must be "llm" or "openrouter"`},
		{"kbmatch openrouter without openrouter", func(c *Config) { c.Decide.OpenRouterModel = ""; c.KBMatch.Backend = KBMatchOpenRouter }, "needs decide.openrouter_model"},
		{"kbmatch model on openrouter", func(c *Config) {
			c.Decide.OpenRouterModel = "m/x"
			c.KBMatch = KBMatch{Backend: KBMatchOpenRouter, Model: "claude-haiku-5-5"}
		}, `applies to the "llm" backend only`},
		{"kbmatch model without provider", func(c *Config) { c.LLM = LLM{}; c.KBMatch.Model = "claude-haiku-5-5" }, "kbmatch.model needs llm.provider"},
		{"kbmatch model with space", func(c *Config) { c.LLM = LLM{Provider: "gemini", Model: "m"}; c.KBMatch.Model = "a b" }, "kbmatch.model"},
		{"kbmatch model too long", func(c *Config) {
			c.LLM = LLM{Provider: "gemini", Model: "m"}
			c.KBMatch.Model = strings.Repeat("m", MaxModelName+1)
		}, "kbmatch.model"},
		{"negative page interval", func(c *Config) { c.PageIntervalMS = -1 }, "page_interval_ms -1"},
		{"page interval over max", func(c *Config) { c.PageIntervalMS = 10_001 }, "page_interval_ms 10001 must be within 0..10000"},
		{"huge page interval", func(c *Config) { c.PageIntervalMS = math.MaxInt }, "page_interval_ms"},
		{"negative advance per run", func(c *Config) { c.AdvancePerRun = -1 }, "advance_per_run -1 must be within 0..5000"},
		{"advance per run over max", func(c *Config) { c.AdvancePerRun = 5001 }, "advance_per_run 5001"},
		{"huge advance per run", func(c *Config) { c.AdvancePerRun = math.MaxInt }, "advance_per_run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := valid()
			tc.mut(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestUSDBoundsInclusive(t *testing.T) {
	c := valid()
	c.Decide.OpenRouterModel = "" // a zero cap is only valid with the OpenRouter model switched off
	c.Decide.DailyUSD = DailyUSD{OpenRouter: 0, LLM: 20}
	if err := c.Validate(); err != nil {
		t.Fatalf("0 and 20 must be valid: %v", err)
	}
}

func TestMissingHostsListed(t *testing.T) {
	c := valid()
	c.AllowedHosts = []string{"api.ashbyhq.com"}
	err := c.Validate()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, h := range []string{"boards-api.greenhouse.io", "api.eu.lever.co", "openrouter.ai"} {
		if !strings.Contains(err.Error(), h) {
			t.Errorf("error %q does not list %s", err, h)
		}
	}
	if strings.Contains(err.Error(), "missing: api.ashbyhq.com") {
		t.Errorf("present host reported missing: %v", err)
	}
}

func TestBoardDomain(t *testing.T) {
	for _, bad := range []string{"https://www.acme.com", "www.acme.com/", "www.acme.com:443", "WWW.Acme.com",
		" www.acme.com", "acme", "..acme.com", "acme..com", "www.acme.com.", "1.2.3.4", "../logos", "acme com"} {
		b := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme", Domain: bad}
		if err := ValidBoard(b); err == nil || !strings.Contains(err.Error(), "domain") {
			t.Errorf("domain %q: got %v, want a domain error", bad, err)
		}
	}
	c := valid()
	c.Watchlist[0].Domain = "www.acme.com"
	c.Watchlist[1].Domain = "www.acme.com" // two boards may share one site
	if got := c.RequiredHosts(); !slices.Contains(got, "www.acme.com") || !slices.Contains(got, "jobs.ashbyhq.com") || len(got) != 6 {
		t.Fatalf("RequiredHosts = %v, want the domain once and the Ashby job host", got)
	}
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "allowed_hosts is missing: www.acme.com") {
		t.Fatalf("an unallowed domain: got %v", err)
	}
	c.AllowedHosts = append(c.AllowedHosts, "www.acme.com")
	if err := c.Validate(); err != nil {
		t.Fatalf("an allowed domain: %v", err)
	}
	c.Watchlist[0].Domain, c.Watchlist[1].Domain = "", ""
	if err := c.Validate(); err != nil {
		t.Fatalf("a board without a domain stays valid: %v", err)
	}
}

func TestBoardIcon(t *testing.T) {
	const icon = "https://cdn.acme-assets.com/brand/icon.png?v=3"
	board := func(domain, icon string) sources.Board {
		return sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme", Domain: domain, Icon: icon}
	}
	if err := ValidBoard(board("", icon)); err == nil || !strings.Contains(err.Error(), "no domain") {
		t.Errorf("an icon without a domain: got %v", err)
	}
	for _, bad := range []string{"http://cdn.acme.com/i.png", "https://cdn.acme.com:8443/i.png", "https://u:p@cdn.acme.com/i.png",
		"https://cdn.acme.com/i.png#frag", "https://cdn.acme.com/i.png#", "https://CDN.acme.com/i.png", "cdn.acme.com/i.png",
		"//cdn.acme.com/i.png", " https://cdn.acme.com/i.png", "https://cdn.acme.com/a b.png", "https://cdn.acme.com/a\\b",
		"https://1.2.3.4/i.png", "https:cdn.acme.com/i.png", "https:///i.png", "https://cdn.acme.com/" + strings.Repeat("a", MaxIconURL)} {
		if err := ValidBoard(board("www.acme.com", bad)); err == nil || !strings.Contains(err.Error(), "icon") {
			t.Errorf("icon %q: got %v, want an icon error", bad, err)
		}
	}
	if h, ok := IconHost(icon); !ok || h != "cdn.acme-assets.com" {
		t.Fatalf("IconHost = %q, %v", h, ok)
	}

	c := valid()
	c.Watchlist[0].Domain, c.Watchlist[0].Icon = "www.acme.com", icon
	c.AllowedHosts = append(c.AllowedHosts, "www.acme.com")
	if got := c.RequiredHosts(); !slices.Contains(got, "cdn.acme-assets.com") {
		t.Fatalf("RequiredHosts = %v, want the icon host", got)
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "allowed_hosts is missing: cdn.acme-assets.com") {
		t.Fatalf("an unallowed icon host: got %v", err)
	}
	c.AllowedHosts = append(c.AllowedHosts, "cdn.acme-assets.com")
	if err := c.Validate(); err != nil {
		t.Fatalf("an allowed icon: %v", err)
	}
	// Boards sharing a domain share its one cached icon.
	c.Watchlist[1].Domain = "www.acme.com"
	if err := c.Validate(); err != nil {
		t.Fatalf("a second board on the domain with no icon: %v", err)
	}
	c.Watchlist[1].Icon = icon
	if err := c.Validate(); err != nil {
		t.Fatalf("a second board naming the same icon: %v", err)
	}
	c.Watchlist[1].Icon = "https://cdn.acme-assets.com/other.png"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "already has icon") {
		t.Fatalf("two icons for one domain: got %v", err)
	}
}

func TestLeverUSHost(t *testing.T) {
	c := valid()
	c.Watchlist = []sources.Board{{ATS: posting.Lever, Token: "g", Company: "G"}}
	c.AllowedHosts = []string{"api.eu.lever.co", "openrouter.ai"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "api.lever.co") {
		t.Fatalf("us lever host should be required, got %v", err)
	}
}

func TestNoOpenRouterModelNoOpenRouterRequirement(t *testing.T) {
	c := valid()
	c.Decide.OpenRouterModel = ""
	c.AllowedHosts = []string{"boards-api.greenhouse.io", "api.eu.lever.co", "api.ashbyhq.com", "jobs.ashbyhq.com"}
	if err := c.Validate(); err != nil {
		t.Fatalf("openrouter must not be required without an openrouter model: %v", err)
	}
}

func TestLoadRejectsUnknownFieldAndTrailing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	if err := Save(p, valid()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	bad := strings.Replace(string(data), `"version": 1,`, `"version": 1, "surprise": true,`, 1)
	if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "surprise") {
		t.Fatalf("unknown field accepted: %v", err)
	}
	if err := os.WriteFile(p, append(data, []byte(`{}`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("trailing data accepted")
	}
	if _, err := Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing file accepted")
	}
}

// rank_penalties accepts legal slot values, is omitted when unset, and
// survives a save and load.
func TestRankPenaltiesRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, valid()); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(p); strings.Contains(string(data), "rank_penalties") {
		t.Fatal("unset rank_penalties written")
	}
	c := valid()
	c.RankPenalties = []RankPenalty{{Slot: "seniority", Values: []string{"senior", "staff_plus"}}}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.RankPenalties) != 1 || got.RankPenalties[0].Slot != "seniority" || !slices.Equal(got.RankPenalties[0].Values, []string{"senior", "staff_plus"}) {
		t.Fatalf("rank_penalties = %+v", got.RankPenalties)
	}
}

// age_neutral_companies is omitted when unset and survives a save and load.
func TestAgeNeutralCompaniesRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, valid()); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(p); strings.Contains(string(data), "age_neutral_companies") {
		t.Fatal("unset age_neutral_companies written")
	}
	c := valid()
	c.AgeNeutralCompanies = []string{"Google", "Alphabet"}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.AgeNeutralCompanies, []string{"Google", "Alphabet"}) {
		t.Fatalf("age_neutral_companies = %v", got.AgeNeutralCompanies)
	}
}

// kbmatch is omitted when unset, survives a save and load, and picks the model
// without touching llm.triage_model.
func TestKBMatchSettingsRoundTripAndModel(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	c := valid()
	c.LLM = LLM{Provider: "anthropic", Model: "claude-opus-5-5", InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(p); strings.Contains(string(data), "kbmatch") {
		t.Fatal("unset kbmatch written")
	}
	if got := c.KBMatchModel(); got != "claude-opus-5-5" {
		t.Errorf("default model %q, want llm.model", got)
	}
	c.LLM.TriageModel = "claude-sonnet-5-5"
	if got := c.KBMatchModel(); got != "claude-sonnet-5-5" {
		t.Errorf("model %q, want llm.triage_model when kbmatch sets none", got)
	}
	c.KBMatch = KBMatch{Model: "claude-haiku-5-5"}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.KBMatchModel() != "claude-haiku-5-5" || got.LLM.TriageModel != "claude-sonnet-5-5" || got.KBMatch.EffectiveBackend() != KBMatchLLM {
		t.Errorf("round trip: model %q, triage %q, backend %q", got.KBMatchModel(), got.LLM.TriageModel, got.KBMatch.EffectiveBackend())
	}
	c.Decide.OpenRouterModel = "liquid/d1-ultra"
	c.KBMatch = KBMatch{Backend: KBMatchOpenRouter}
	if err := Save(p, c); err != nil {
		t.Fatalf("an openrouter kbmatch with openrouter configured should save: %v", err)
	}
}

// page_interval_ms is off by default, accepts 1..page.MaxInterval in ms, and
// survives a save and load.
func TestPageInterval(t *testing.T) {
	c := valid()
	if c.PageIntervalMS != 0 || c.PageInterval() != 0 {
		t.Fatalf("default page interval %d", c.PageIntervalMS)
	}
	for _, ms := range []int{0, 1, 5000, int(page.MaxInterval / time.Millisecond)} {
		c.PageIntervalMS = ms
		if err := c.Validate(); err != nil {
			t.Errorf("page_interval_ms %d: %v", ms, err)
		}
	}
	c.PageIntervalMS = 5000
	if c.PageInterval() != 5*time.Second {
		t.Fatalf("PageInterval %s", c.PageInterval())
	}
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), `"page_interval_ms": 5000`) {
		t.Fatalf("saved config lacks page_interval_ms:\n%s", data)
	}
	got, err := Load(p)
	if err != nil || got.PageIntervalMS != 5000 {
		t.Fatalf("loaded %d, %v", got.PageIntervalMS, err)
	}
	over := strings.Replace(string(data), `"page_interval_ms": 5000`, `"page_interval_ms": 60000`, 1)
	if err := os.WriteFile(p, []byte(over), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "page_interval_ms") {
		t.Fatalf("over-max interval loaded: %v", err)
	}
}

func TestSaveAtomicAndMode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "config.json")
	if err := Save(p, valid()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if ownermode.Enforced(t) && st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Watchlist) != 3 {
		t.Errorf("round trip lost boards: %+v", got.Watchlist)
	}

	// An invalid save must leave the existing file intact and no temp files behind.
	bad := valid()
	bad.Version = 9
	if err := Save(p, bad); err == nil {
		t.Fatal("invalid save accepted")
	}
	if _, err := Load(p); err != nil {
		t.Fatalf("existing config damaged: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	var stray []os.DirEntry
	for _, en := range entries {
		if en.Name() != filepath.Base(p) && en.Name() != filepath.Base(p)+".lock" { // the lock file stays by design
			stray = append(stray, en)
		}
	}
	if len(stray) != 0 {
		t.Errorf("stray files after save: %v", stray)
	}
}

func TestPathsEnvOverride(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	c, s := pathsFor("darwin", get, "/home/u")
	if c != filepath.FromSlash("/home/u/Library/Application Support/Vani/config.json") || s != filepath.FromSlash("/home/u/Library/Application Support/Vani/state") {
		t.Fatalf("defaults wrong: %s %s", c, s)
	}
	env["VANI_CONFIG"] = "/x/c.json"
	env["VANI_STATE_DIR"] = "/x/state"
	c, s = Paths(get, "/home/u")
	if c != "/x/c.json" || s != "/x/state" {
		t.Fatalf("overrides ignored: %s %s", c, s)
	}
}

// Linux used to get the macOS layout (~/Library/Application Support/Vani).
// It follows the XDG base directories, and the VANI_* overrides still win.
func TestLinuxPathsFollowXDG(t *testing.T) {
	for name, tc := range map[string]struct {
		env          map[string]string
		config, stat string
	}{
		"spec defaults": {map[string]string{}, filepath.FromSlash("/home/u/.config/vani/config.json"), filepath.FromSlash("/home/u/.local/state/vani")},
		// An XDG value must be absolute on the host (filepath.IsAbs).
		"xdg set": {map[string]string{"XDG_CONFIG_HOME": fakepath.Abs("/c"), "XDG_STATE_HOME": fakepath.Abs("/s")},
			filepath.Join(fakepath.Abs("/c"), "vani", "config.json"), filepath.Join(fakepath.Abs("/s"), "vani")},
		// The spec: a relative value is invalid and is ignored.
		"relative xdg ignored": {map[string]string{"XDG_CONFIG_HOME": "rel", "XDG_STATE_HOME": "./s"}, filepath.FromSlash("/home/u/.config/vani/config.json"), filepath.FromSlash("/home/u/.local/state/vani")},
		"vani overrides win": {map[string]string{"XDG_CONFIG_HOME": "/c", "VANI_CONFIG": "/x/c.json", "VANI_STATE_DIR": "/x/state"},
			"/x/c.json", "/x/state"},
	} {
		get := func(k string) string { return tc.env[k] }
		c, s := pathsFor("linux", get, "/home/u")
		if c != tc.config || s != tc.stat {
			t.Errorf("%s: %s %s, want %s %s", name, c, s, tc.config, tc.stat)
		}
	}
	// Windows: %AppData%\Vani, or the profile's Roaming folder without it;
	// the VANI_* overrides still win.
	for name, tc := range map[string]struct {
		env          map[string]string
		config, stat string
	}{
		"appdata": {map[string]string{"APPDATA": `C:\Users\u\AppData\Roaming`},
			filepath.Join(`C:\Users\u\AppData\Roaming`, "Vani", "config.json"), filepath.Join(`C:\Users\u\AppData\Roaming`, "Vani", "state")},
		"no appdata": {map[string]string{},
			filepath.Join(`C:\Users\u`, "AppData", "Roaming", "Vani", "config.json"), filepath.Join(`C:\Users\u`, "AppData", "Roaming", "Vani", "state")},
		"vani overrides win": {map[string]string{"APPDATA": `C:\A`, "VANI_CONFIG": `D:\c.json`, "VANI_STATE_DIR": `D:\s`}, `D:\c.json`, `D:\s`},
	} {
		get := func(k string) string { return tc.env[k] }
		c, s := pathsFor("windows", get, `C:\Users\u`)
		if c != tc.config || s != tc.stat {
			t.Errorf("windows %s: %s %s, want %s %s", name, c, s, tc.config, tc.stat)
		}
	}
	// XDG variables do not move the macOS layout.
	c, _ := pathsFor("darwin", func(k string) string { return map[string]string{"XDG_CONFIG_HOME": "/c"}[k] }, "/Users/u")
	if c != filepath.FromSlash("/Users/u/Library/Application Support/Vani/config.json") {
		t.Errorf("darwin config %s", c)
	}
}

func TestGeminiPriceDefaults(t *testing.T) {
	in, out, err := LLM{Provider: "gemini", Model: "m"}.Prices()
	if err != nil || in != GeminiInputNanoUSD || out != GeminiOutputNanoUSD {
		t.Fatalf("got %d %d %v", in, out, err)
	}
	in, out, err = LLM{Provider: "anthropic", Model: "m", InputNanoUSDPerToken: 3000, OutputNanoUSDPerToken: 15000}.Prices()
	if err != nil || in != 3000 || out != 15000 {
		t.Fatalf("explicit prices: got %d %d %v", in, out, err)
	}
}

func TestLappiConfigRules(t *testing.T) {
	ok := func(c Config) {
		t.Helper()
		if err := c.Validate(); err != nil {
			t.Fatalf("rejected: %v", err)
		}
	}
	bad := func(c Config, frag string) {
		t.Helper()
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), frag) {
			t.Fatalf("err = %v, want %q", err, frag)
		}
	}
	c := valid()
	c.Decide.Shadow = "lappi"
	bad(c, "decide.shadow lappi needs decide.lappi")
	c.Decide.Lappi = &Lappi{}
	ok(c)
	c.Decide.Lappi = &Lappi{Socket: "qd.sock"}
	bad(c, "decide.lappi.socket")
	c.Decide.Lappi = &Lappi{TimeoutMS: 10_001}
	bad(c, "timeout_ms")
	c.Decide.Lappi = &Lappi{Primary: true}
	bad(c, "exclusive")
	c.Decide.Shadow = ""
	ok(c)
	c.Decide.Lappi = &Lappi{Socket: "/tmp/qd.sock", TimeoutMS: 2000}
	bad(c, "configured but unused")
}

func TestLocalConfigRules(t *testing.T) {
	check := func(c Config, frag string) {
		t.Helper()
		err := c.Validate()
		if frag == "" && err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if frag != "" && (err == nil || !strings.Contains(err.Error(), frag)) {
			t.Fatalf("err = %v, want %q", err, frag)
		}
	}
	good := &Local{Endpoint: "http://127.0.0.1:8791/v1/systemone", Model: "LiquidAI/d1-3B-GGUF:Q8_0"}
	c := valid()
	c.Decide.Shadow = "local"
	check(c, "decide.shadow local needs decide.local")
	c.Decide.Local = good
	check(c, "")
	for _, ep := range []string{"http://localhost:8791/v1/systemone", "http://[::1]:8791/v1/systemone", "https://127.0.0.1/x"} {
		c.Decide.Local = &Local{Endpoint: ep, Model: "m"}
		check(c, "")
	}
	// Postings never leave this Mac through the local backend.
	for _, ep := range []string{"https://openrouter.ai/api/alpha/decisions", "http://10.0.0.2:8791/v1/systemone",
		"http://127.0.0.1.example.com/x", "http://localhost.example.com/x"} {
		c.Decide.Local = &Local{Endpoint: ep, Model: "m"}
		check(c, "loopback host")
	}
	for ep, frag := range map[string]string{"": "absolute URL", "127.0.0.1:8791": "", "ftp://127.0.0.1/x": "http or https", "http://u:p@127.0.0.1/x": "credentials"} {
		c.Decide.Local = &Local{Endpoint: ep, Model: "m"}
		if frag == "" {
			if c.Validate() == nil {
				t.Errorf("endpoint %q accepted", ep)
			}
			continue
		}
		check(c, frag)
	}
	c.Decide.Local = &Local{Endpoint: good.Endpoint}
	check(c, "decide.local.model is required")
	c.Decide.Local = &Local{Endpoint: good.Endpoint, Model: "m", TimeoutMS: MaxLocalTimeoutMS + 1}
	check(c, "decide.local.timeout_ms")
	for _, q := range []string{"", "combined", "per_slot"} {
		c.Decide.Local = &Local{Endpoint: good.Endpoint, Model: "m", Questions: q}
		check(c, "")
	}
	c.Decide.Local = &Local{Endpoint: good.Endpoint, Model: "m", Questions: "perslot"}
	check(c, "decide.local.questions")

	srv := &LocalServer{Binary: fakepath.Abs("/opt/homebrew/bin/llama-server"), ModelPath: fakepath.Abs("/m/d1.gguf")}
	c.Decide.Local = &Local{Model: "m", Server: srv}
	check(c, "")
	c.Decide.Local = &Local{Model: "m", Server: srv, Endpoint: good.Endpoint}
	check(c, "not both")
	for frag, s := range map[string]*LocalServer{
		"server.binary":           {Binary: "llama-server", ModelPath: fakepath.Abs("/m/d1.gguf")},
		"server.model_path":       {Binary: fakepath.Abs("/b"), ModelPath: "d1.gguf"},
		"server.context_size":     {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), ContextSize: 100},
		"server.start_timeout_ms": {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), StartTimeoutMS: 300_001},
		"server.batch_size":       {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), BatchSize: 16},
		"within 32..8192":         {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), BatchSize: 8193},
		"within 32..4096":         {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), ContextSize: 4096, BatchSize: 8192},
		"server.parallel":         {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), Parallel: 17},
		"parallel -1":             {Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m"), Parallel: -1},
	} {
		c.Decide.Local = &Local{Model: "m", Server: s}
		check(c, frag)
	}
	// vllm-d3 as the shadow: the whole prompt in one 8192-token batch, one slot.
	c.Decide.Local = &Local{Model: "m", Server: &LocalServer{Binary: fakepath.Abs("/b"), ModelPath: fakepath.Abs("/m/d3.gguf"), BatchSize: 8192, Parallel: 1}}
	check(c, "")
	c.Decide.Local = good
	c.Decide.Shadow = ""
	check(c, "decide.local is configured but unused")
}

func TestToolPathsMustBeAbsolute(t *testing.T) {
	for name, set := range map[string]func(*Config){
		"kb.bank":           func(c *Config) { c.KB.Bank = "bank.json" },
		"kb.rkb":            func(c *Config) { c.KB.RKB = "bin/rkb" },
		"kb.code_root":      func(c *Config) { c.KB.CodeRoot = "Code" },
		"lightpanda_binary": func(c *Config) { c.LightpandaBinary = "lightpanda" },
		"devprism.binary":   func(c *Config) { c.DevPrism.Binary = "devprism" },
	} {
		c := valid()
		set(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s relative: err = %v", name, err)
		}
	}
	c := valid()
	c.KB = KB{Bank: fakepath.Abs("/a/bank.json"), RKB: fakepath.Abs("/a/rkb"), CodeRoot: fakepath.Abs("/a")}
	c.LightpandaBinary = fakepath.Abs("/a/lightpanda")
	if err := c.Validate(); err != nil {
		t.Fatalf("absolute paths rejected: %v", err)
	}
}

func TestSearchSiteBoards(t *testing.T) {
	good := []sources.Board{
		{ATS: posting.Amazon, Token: "amazon", Company: "Amazon", Searches: []string{"LLM inference", "machine learning"},
			Filters: map[string][]string{"normalized_country_code[]": {"USA"}, "category[]": {"machine-learning-science"}}},
		{ATS: posting.Google, Token: "google", Company: "Google", Search: "LLM", Filters: map[string][]string{"target_level": {"EARLY", "MID"}}},
		{ATS: posting.Apple, Token: "apple", Company: "Apple", Search: `"LLM inference"`, Filters: map[string][]string{"location": {"united-states-USA"}}},
		{ATS: posting.Eightfold, Token: "qualcomm.com", Company: "Qualcomm", Host: "careers.qualcomm.com", Search: "machine learning"},
		{ATS: posting.Workday, Token: "nvidia/NVIDIAExternalCareerSite", Company: "NVIDIA", Host: "nvidia.wd5.myworkdayjobs.com",
			Searches: []string{"TensorRT", "new college grad"}},
		{ATS: posting.Jibe, Token: "amd", Company: "AMD", Host: "careers.amd.com", Search: "machine learning",
			Filters: map[string][]string{"location": {"United States", "Canada"}}},
		// Jibe, like Workday, lists the whole site without a search.
		{ATS: posting.Jibe, Token: "acme", Company: "Acme", Host: "careers.acme.example"},
		{ATS: posting.Workday, Token: "intel/External", Company: "Intel", Host: "intel.wd1.myworkdayjobs.com",
			Search: "LLM", MaxPostings: sources.MaxPostingsCeiling},
		// Oracle HCM (8, 9): tenant/site, a host whose first label is the tenant,
		// with or without a region label; a search is optional, like Workday's.
		{ATS: posting.OracleHCM, Token: "jpmc/CX_1001", Company: "JPMorgan Chase", Host: "jpmc.fa.oraclecloud.com",
			Searches: []string{"software engineer", "data scientist"}, MaxPostings: 2000},
		{ATS: posting.OracleHCM, Token: "eeho/CX_45001", Company: "Oracle", Host: "EEHO.fa.us2.oraclecloud.com"},
	}
	c := valid()
	c.Watchlist = append(c.Watchlist, good...)
	c.AllowedHosts = append(c.AllowedHosts, "www.amazon.jobs", "www.google.com", "jobs.apple.com", "careers.qualcomm.com", "nvidia.wd5.myworkdayjobs.com",
		"careers.amd.com", "careers.acme.example", "intel.wd1.myworkdayjobs.com", "jpmc.fa.oraclecloud.com", "eeho.fa.us2.oraclecloud.com")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"www.amazon.jobs", "www.google.com", "jobs.apple.com", "careers.qualcomm.com", "careers.amd.com", "jpmc.fa.oraclecloud.com", "eeho.fa.us2.oraclecloud.com"} {
		if !slices.Contains(c.RequiredHosts(), h) {
			t.Errorf("RequiredHosts lacks %s", h)
		}
	}

	long := strings.Repeat("x", sources.MaxSearchLen+1)
	many := make([]string, sources.MaxSearches+1)
	for i := range many {
		many[i] = fmt.Sprint("term", i)
	}
	mod := func(i int, f func(*sources.Board)) sources.Board { b := good[i]; f(&b); return b }
	for name, tc := range map[string]struct {
		b    sources.Board
		want string
	}{
		"amazon without search":     {mod(0, func(b *sources.Board) { b.Searches = nil }), "needs at least one search"},
		"blank searches only":       {mod(1, func(b *sources.Board) { b.Search, b.Searches = " ", []string{""} }), "needs at least one search"},
		"too many searches":         {mod(1, func(b *sources.Board) { b.Searches = many }), "searches, more than"},
		"search too long":           {mod(1, func(b *sources.Board) { b.Search = long }), "at most"},
		"control char in search":    {mod(1, func(b *sources.Board) { b.Search = "a\nb" }), "control"},
		"unverified filter":         {mod(1, func(b *sources.Board) { b.Filters = map[string][]string{"degree": {"MASTERS"}} }), "is not one of"},
		"unverified eightfold":      {mod(3, func(b *sources.Board) { b.Filters = map[string][]string{"department": {"x"}} }), "is not one of"},
		"filter on workday":         {mod(4, func(b *sources.Board) { b.Filters = map[string][]string{"x": {"y"}} }), "not supported"},
		"empty filter values":       {mod(1, func(b *sources.Board) { b.Filters = map[string][]string{"target_level": {}} }), "values"},
		"blank filter value":        {mod(1, func(b *sources.Board) { b.Filters = map[string][]string{"target_level": {" "}} }), "value"},
		"search on greenhouse":      {sources.Board{ATS: posting.Greenhouse, Token: "acme", Search: "x"}, "search applies"},
		"host on amazon":            {mod(0, func(b *sources.Board) { b.Host = "www.amazon.jobs" }), "host applies"},
		"eightfold without host":    {mod(3, func(b *sources.Board) { b.Host = "" }), "needs host"},
		"eightfold ip host":         {mod(3, func(b *sources.Board) { b.Host = "10.0.0.1" }), "needs host"},
		"eightfold token not dns":   {mod(3, func(b *sources.Board) { b.Token = "qualcomm" }), "domain"},
		"jibe without host":         {mod(5, func(b *sources.Board) { b.Host = "" }), "needs host"},
		"jibe ip host":              {mod(5, func(b *sources.Board) { b.Host = "10.0.0.1" }), "needs host"},
		"jibe host with path":       {mod(5, func(b *sources.Board) { b.Host = "careers.amd.com/x" }), "needs host"},
		"jibe token not a code":     {mod(5, func(b *sources.Board) { b.Token = "amd.com" }), "client code"},
		"unverified jibe filter":    {mod(5, func(b *sources.Board) { b.Filters = map[string][]string{"country": {"Canada"}} }), "is not one of"},
		"url on jibe":               {mod(5, func(b *sources.Board) { b.URL = "https://careers.amd.com/careers-home/jobs" }), "page boards only"},
		"unknown ats":               {sources.Board{ATS: "zz", Token: "x"}, "is not one of"},
		"max_postings on amazon":    {mod(0, func(b *sources.Board) { b.MaxPostings = 300 }), "applies to wd, oc, ad, dc and hm only"},
		"max_postings on eightfold": {mod(3, func(b *sources.Board) { b.MaxPostings = 300 }), "applies to wd, oc, ad, dc and hm only"},
		"max_postings on jibe":      {mod(5, func(b *sources.Board) { b.MaxPostings = 300 }), "applies to wd, oc, ad, dc and hm only"},
		"max_postings negative":     {mod(4, func(b *sources.Board) { b.MaxPostings = -1 }), "must be within"},
		"max_postings over ceiling": {mod(4, func(b *sources.Board) { b.MaxPostings = sources.MaxPostingsCeiling + 1 }), "must be within"},

		"oc max_postings negative":     {mod(8, func(b *sources.Board) { b.MaxPostings = -1 }), "must be within"},
		"oc max_postings over ceiling": {mod(8, func(b *sources.Board) { b.MaxPostings = sources.MaxPostingsCeiling + 1 }), "must be within"},
		"oc without host":              {mod(8, func(b *sources.Board) { b.Host = "" }), "needs host"},
		"oc host of another tenant":    {mod(8, func(b *sources.Board) { b.Host = "chase.fa.oraclecloud.com" }), "does not belong to tenant"},
		"oc host not oracle":           {mod(8, func(b *sources.Board) { b.Host = "jpmc.fa.example.com" }), "needs host"},
		"oc host with suffix trick":    {mod(8, func(b *sources.Board) { b.Host = "jpmc.fa.oraclecloud.com.evil.test" }), "needs host"},
		"oc host with port":            {mod(8, func(b *sources.Board) { b.Host = "jpmc.fa.oraclecloud.com:443" }), "needs host"},
		"oc workday host":              {mod(8, func(b *sources.Board) { b.Host = "jpmc.wd5.myworkdayjobs.com" }), "needs host"},
		"oc token without site":        {mod(8, func(b *sources.Board) { b.Token = "jpmc" }), "must be tenant/site"},
		"oc token with two slashes":    {mod(8, func(b *sources.Board) { b.Token = "jpmc/CX_1001/x" }), "must be tenant/site"},
		"oc token finder syntax":       {mod(8, func(b *sources.Board) { b.Token = "jpmc/CX_1001,limit=1" }), "must be tenant/site"},
		"oc token dotdot":              {mod(8, func(b *sources.Board) { b.Token = "jpmc/.." }), "unsafe"},
		"oc token colon":               {mod(8, func(b *sources.Board) { b.Token = "jpmc/CX:1" }), "':'"},
		"oc filters":                   {mod(8, func(b *sources.Board) { b.Filters = map[string][]string{"location": {"US"}} }), "not supported"},
		"oc search too long":           {mod(8, func(b *sources.Board) { b.Search = long }), "at most"},
		"oc search with a quote":       {mod(8, func(b *sources.Board) { b.Searches = []string{"ok", `x",limit=5`} }), "quote or a backslash"},
		"oc search with a backslash":   {mod(8, func(b *sources.Board) { b.Search = `a\b` }), "quote or a backslash"},
		"oc url":                       {mod(8, func(b *sources.Board) { b.URL = "https://jpmc.fa.oraclecloud.com/x" }), "page boards only"},
	} {
		if err := ValidBoard(tc.b); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}

	// One board per single-tenant site: a second would key postings twice.
	c.Watchlist = append(c.Watchlist, sources.Board{ATS: posting.Google, Token: "google-2", Company: "Google", Search: "TPU"})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "second gg board") {
		t.Fatalf("second google board: %v", err)
	}
}

// Unsaved browser scrapes fold under "<host-slug>-scrape" (vani jobs ingest); a
// board with that token end would age those records out. A hand-edited
// config.json must be refused as well as `watchlist add`.
func TestBoardTokenCannotEndInTheScrapeSuffix(t *testing.T) {
	for _, tok := range []string{"careers-acme-com-scrape", "Acme-Scrape", "-scrape"} {
		b := sources.Board{ATS: posting.Page, Token: tok, URL: "https://careers.acme.com/jobs", LinkPattern: `^https://careers\.acme\.com/jobs/`}
		if err := ValidBoard(b); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("ValidBoard(%q) = %v, want the reserved-suffix refusal", tok, err)
		}
		c := valid()
		c.Watchlist = append(c.Watchlist, b)
		c.AllowedHosts = append(c.AllowedHosts, "careers.acme.com")
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("Validate with token %q = %v, want the reserved-suffix refusal", tok, err)
		}
	}
	// Only the end is reserved.
	for _, tok := range []string{"scrape", "scrape-acme", "acme-scraper"} {
		b := sources.Board{ATS: posting.Greenhouse, Token: tok}
		if err := ValidBoard(b); err != nil {
			t.Errorf("ValidBoard(%q) = %v", tok, err)
		}
	}
}

func TestRipplingWorkableAndFeedBoards(t *testing.T) {
	boards := []sources.Board{
		{ATS: posting.Rippling, Token: "aalo-atomics", Company: "Aalo"},
		{ATS: posting.Workable, Token: "huggingface", Company: "Hugging Face"},
		{ATS: posting.Feed, Token: "shopify", Company: "Shopify", URL: "https://www.shopify.com/careers/feed.xml"},
		{ATS: posting.Gem, Token: "groq", Company: "Groq"},
	}
	for _, b := range boards {
		if err := ValidBoard(b); err != nil {
			t.Errorf("%s/%s: %v", b.ATS, b.Token, err)
		}
	}
	hosts := []string{"api.rippling.com", "apply.workable.com", "www.shopify.com", "api.gem.com"}
	for i, want := range hosts {
		if h, ok := BoardHost(boards[i]); !ok || h != want {
			t.Errorf("%s host %q, %v", boards[i].ATS, h, ok)
		}
	}
	c := valid()
	c.Watchlist = append(c.Watchlist, boards...)
	c.AllowedHosts = append(c.AllowedHosts, hosts...)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		if !slices.Contains(c.RequiredHosts(), h) {
			t.Errorf("RequiredHosts lacks %s", h)
		}
	}
	bad := []struct {
		name, want string
		b          sources.Board
	}{
		{"http feed", "needs an https url", sources.Board{ATS: posting.Feed, Token: "shopify", URL: "http://www.shopify.com/feed.xml"}},
		{"feed userinfo", "needs an https url", sources.Board{ATS: posting.Feed, Token: "shopify", URL: "https://user@www.shopify.com/feed.xml"}},
		{"feed without url", "needs an https url", sources.Board{ATS: posting.Feed, Token: "shopify"}},
		{"feed link pattern", "link_pattern", sources.Board{ATS: posting.Feed, Token: "shopify", URL: "https://www.shopify.com/feed.xml", LinkPattern: "job"}},
		{"rippling url", "page boards only", sources.Board{ATS: posting.Rippling, Token: "acme", URL: "https://ats.rippling.com/acme"}},
		{"workable search", "search applies", sources.Board{ATS: posting.Workable, Token: "acme", Search: "engineer"}},
		{"gem search", "search applies", sources.Board{ATS: posting.Gem, Token: "groq", Search: "engineer"}},
		{"gem url", "page boards only", sources.Board{ATS: posting.Gem, Token: "groq", URL: "https://jobs.gem.com/groq"}},
		{"feed host field", "host applies", sources.Board{ATS: posting.Feed, Token: "shopify", URL: "https://www.shopify.com/feed.xml", Host: "www.shopify.com"}},
	}
	for _, tc := range bad {
		if err := ValidBoard(tc.b); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestWorkdayAndPageBoardsValid(t *testing.T) {
	c := valid()
	c.Watchlist = append(c.Watchlist,
		sources.Board{ATS: posting.Workday, Token: "acme/External", Host: "acme.wd5.myworkdayjobs.com", Search: "machine learning"},
		sources.Board{ATS: posting.Page, Token: "initech-careers", URL: "https://careers.initech.example/jobs", LinkPattern: `^https://careers\.initech\.example/jobs/\d+$`},
	)
	c.AllowedHosts = append(c.AllowedHosts, "acme.wd5.myworkdayjobs.com", "careers.initech.example")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

// advance_per_run: zero reads as the default, the bounds themselves are valid.
func TestAdvanceLimit(t *testing.T) {
	for _, tc := range []struct{ set, want int }{{0, DefaultAdvancePerRun}, {1, 1}, {MaxAdvancePerRun, MaxAdvancePerRun}} {
		c := valid()
		c.AdvancePerRun = tc.set
		if err := c.Validate(); err != nil {
			t.Fatalf("advance_per_run %d: %v", tc.set, err)
		}
		if got := c.AdvanceLimit(); got != tc.want {
			t.Fatalf("advance_per_run %d: limit %d, want %d", tc.set, got, tc.want)
		}
	}
}

// digest.*: absent reads as the default, an explicit 0 switches the section
// off, the bounds are valid and anything outside them is refused.
func TestDigestSectionKnobs(t *testing.T) {
	c := valid()
	if c.DigestTopOpen() != 20 || c.DigestExploreBelowFold() != 2 || c.DigestExploreDropped() != 1 {
		t.Fatalf("defaults %d/%d/%d, want 20/2/1", c.DigestTopOpen(), c.DigestExploreBelowFold(), c.DigestExploreDropped())
	}
	zero, top, explore := 0, MaxDigestTopOpen, MaxDigestExplore
	c.Digest = Digest{TopOpen: &zero, ExploreBelowFold: &explore, ExploreDropped: &zero}
	if err := c.Validate(); err != nil {
		t.Fatalf("bounds must be valid: %v", err)
	}
	if c.DigestTopOpen() != 0 || c.DigestExploreBelowFold() != MaxDigestExplore || c.DigestExploreDropped() != 0 {
		t.Fatalf("explicit values lost: %d/%d/%d", c.DigestTopOpen(), c.DigestExploreBelowFold(), c.DigestExploreDropped())
	}
	c.Digest = Digest{TopOpen: &top}
	if err := c.Validate(); err != nil || c.DigestTopOpen() != MaxDigestTopOpen {
		t.Fatalf("max top_open: %v", err)
	}
	over, neg := MaxDigestTopOpen+1, -1
	overE := MaxDigestExplore + 1
	for name, tc := range map[string]struct {
		d    Digest
		want string
	}{
		"top_open over":       {Digest{TopOpen: &over}, "digest.top_open 51 must be within 0..50"},
		"top_open negative":   {Digest{TopOpen: &neg}, "digest.top_open -1"},
		"below fold over":     {Digest{ExploreBelowFold: &overE}, "digest.explore_below_fold 11 must be within 0..10"},
		"below fold negative": {Digest{ExploreBelowFold: &neg}, "digest.explore_below_fold -1"},
		"dropped over":        {Digest{ExploreDropped: &overE}, "digest.explore_dropped 11"},
		"dropped negative":    {Digest{ExploreDropped: &neg}, "digest.explore_dropped -1"},
	} {
		c := valid()
		c.Digest = tc.d
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

func TestDigestKnobsLoadFromJSON(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"digest":{"top_open":0,"explore_dropped":3,"top_open_max_age_days":21,"partial_freshness_days":7}}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.DigestTopOpen() != 0 || c.DigestExploreDropped() != 3 || c.DigestExploreBelowFold() != 2 {
		t.Fatalf("%d/%d/%d", c.DigestTopOpen(), c.DigestExploreBelowFold(), c.DigestExploreDropped())
	}
	if c.DigestTopOpenMaxAge() != 21*24*time.Hour || c.PartialFreshnessTTL() != 7*24*time.Hour {
		t.Fatalf("age/ttl = %v/%v, want 21d/7d", c.DigestTopOpenMaxAge(), c.PartialFreshnessTTL())
	}

	def := valid()
	if def.DigestTopOpenMaxAge() != DefaultDigestTopOpenMaxAgeDays*24*time.Hour || def.PartialFreshnessTTL() != DefaultPartialFreshnessDays*24*time.Hour {
		t.Fatalf("defaults %v/%v", def.DigestTopOpenMaxAge(), def.PartialFreshnessTTL())
	}
	zero, over := 0, MaxDigestTopOpenMaxAgeDays+1
	for name, tc := range map[string]struct {
		d    Digest
		want string
	}{
		"top_open_max_age zero":  {Digest{TopOpenMaxAgeDays: &zero}, "digest.top_open_max_age_days 0"},
		"top_open_max_age over":  {Digest{TopOpenMaxAgeDays: &over}, "digest.top_open_max_age_days 366"},
		"partial_freshness zero": {Digest{PartialFreshnessDays: &zero}, "digest.partial_freshness_days 0"},
		"partial_freshness over": {Digest{PartialFreshnessDays: &over}, "digest.partial_freshness_days 366"},
	} {
		cc := valid()
		cc.Digest = tc.d
		if err := cc.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

// decide.shadow_every: zero reads as the default, the bounds themselves are
// valid, anything outside them is refused.
func TestShadowSampleEvery(t *testing.T) {
	for _, tc := range []struct{ set, want int }{{0, DefaultShadowEvery}, {1, 1}, {MaxShadowEvery, MaxShadowEvery}} {
		c := valid()
		c.Decide.ShadowEvery = tc.set
		if err := c.Validate(); err != nil {
			t.Fatalf("shadow_every %d: %v", tc.set, err)
		}
		if got := c.Decide.ShadowSampleEvery(); got != tc.want {
			t.Fatalf("shadow_every %d: every %d, want %d", tc.set, got, tc.want)
		}
	}
	for _, bad := range []int{-1, MaxShadowEvery + 1, math.MaxInt} {
		c := valid()
		c.Decide.ShadowEvery = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "decide.shadow_every") {
			t.Fatalf("shadow_every %d: err %v", bad, err)
		}
	}
}

// advance_concurrency: zero reads as the default, the bounds themselves are
// valid, anything outside them is refused.
func TestAdvanceWorkers(t *testing.T) {
	for _, tc := range []struct{ set, want int }{{0, DefaultAdvanceConcurrency}, {1, 1}, {MaxAdvanceConcurrency, MaxAdvanceConcurrency}} {
		c := valid()
		c.AdvanceConcurrency = tc.set
		if err := c.Validate(); err != nil {
			t.Fatalf("advance_concurrency %d: %v", tc.set, err)
		}
		if got := c.AdvanceWorkers(); got != tc.want {
			t.Fatalf("advance_concurrency %d: workers %d, want %d", tc.set, got, tc.want)
		}
	}
	for _, bad := range []int{-1, MaxAdvanceConcurrency + 1, math.MaxInt} {
		c := valid()
		c.AdvanceConcurrency = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "advance_concurrency") {
			t.Fatalf("advance_concurrency %d: err %v", bad, err)
		}
	}
}

func TestDevPrismWorkers(t *testing.T) {
	for _, tc := range []struct {
		adv, maxW, want int
	}{
		{0, 0, DefaultAdvanceConcurrency},
		{1, 0, 1},
		{6, 0, 6},
		{6, 2, 2},
		{2, 8, 8},
		{0, MaxAdvanceConcurrency, MaxAdvanceConcurrency},
	} {
		c := valid()
		c.AdvanceConcurrency = tc.adv
		c.DevPrism.MaxWorkers = tc.maxW
		if err := c.Validate(); err != nil {
			t.Fatalf("adv=%d max_workers=%d: %v", tc.adv, tc.maxW, err)
		}
		if got := c.DevPrismWorkers(); got != tc.want {
			t.Fatalf("adv=%d max_workers=%d: got %d, want %d", tc.adv, tc.maxW, got, tc.want)
		}
	}
	// Unvalidated out-of-range values are still clamped by DevPrismWorkers.
	c := valid()
	c.DevPrism.MaxWorkers = MaxAdvanceConcurrency + 5
	if got := c.DevPrismWorkers(); got != MaxAdvanceConcurrency {
		t.Fatalf("clamped high: got %d, want %d", got, MaxAdvanceConcurrency)
	}
	for _, bad := range []int{-1, MaxAdvanceConcurrency + 1, math.MaxInt} {
		c := valid()
		c.DevPrism.MaxWorkers = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "devprism.max_workers") {
			t.Fatalf("devprism.max_workers %d: err %v", bad, err)
		}
	}
}

func TestPageBoardHardeningOptions(t *testing.T) {
	pg := func() sources.Board {
		return sources.Board{
			ATS:         posting.Page,
			Token:       "acme-careers",
			Company:     "Acme",
			URL:         "https://careers.acme.example/jobs",
			LinkPattern: `^https://careers\.acme\.example/jobs/\d+$`,
		}
	}

	// Valid round-trip with all four fields set, and omitted when unset.
	b := pg()
	b.NextPattern = `\?page=\d+$`
	b.ScrollSteps = sources.MaxPageScrollSteps
	b.WaitSelector = ".job-card, [data-job]"
	b.Extract = &sources.PageExtract{
		Title:       "h1.job-title",
		Description: "main .job-description",
		Location:    ".job-location",
		Company:     ".company-name",
	}
	if err := ValidBoard(b); err != nil {
		t.Fatalf("valid pg hardening board refused: %v", err)
	}
	c := valid()
	c.Watchlist = append(c.Watchlist, b)
	c.AllowedHosts = append(c.AllowedHosts, "careers.acme.example")
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	gotPG := got.Watchlist[len(got.Watchlist)-1]
	if gotPG.NextPattern != b.NextPattern || gotPG.ScrollSteps != b.ScrollSteps ||
		gotPG.WaitSelector != b.WaitSelector || gotPG.Extract == nil || *gotPG.Extract != *b.Extract {
		t.Fatalf("round trip lost page options: %+v (extract %+v)", gotPG, gotPG.Extract)
	}

	// Unset fields stay omitted from JSON.
	cPlain := valid()
	cPlain.Watchlist = append(cPlain.Watchlist, pg())
	cPlain.AllowedHosts = append(cPlain.AllowedHosts, "careers.acme.example")
	pPlain := filepath.Join(t.TempDir(), "plain.json")
	if err := Save(pPlain, cPlain); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(pPlain)
	for _, key := range []string{"next_pattern", "scroll_steps", "wait_selector", `"extract"`} {
		if strings.Contains(string(raw), key) {
			t.Errorf("unset %s written to JSON", key)
		}
	}

	// Non-pg boards refuse all four fields.
	for _, mod := range []struct {
		name string
		fn   func(*sources.Board)
	}{
		{"next_pattern on gh", func(x *sources.Board) { x.NextPattern = `page=\d+` }},
		{"scroll_steps on gh", func(x *sources.Board) { x.ScrollSteps = 1 }},
		{"wait_selector on gh", func(x *sources.Board) { x.WaitSelector = ".card" }},
		{"extract on gh", func(x *sources.Board) { x.Extract = &sources.PageExtract{Title: "h1"} }},
	} {
		nonPG := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
		mod.fn(&nonPG)
		if err := ValidBoard(nonPG); err == nil || !strings.Contains(err.Error(), "pg boards only") {
			t.Errorf("%s: got %v, want pg-only refusal", mod.name, err)
		}
	}
	feed := sources.Board{ATS: posting.Feed, Token: "shopify", URL: "https://www.shopify.com/feed.xml", ScrollSteps: 2}
	if err := ValidBoard(feed); err == nil || !strings.Contains(err.Error(), "pg boards only") {
		t.Errorf("scroll_steps on feed: got %v", err)
	}

	// Invalid pg board field values.
	modPG := func(fn func(*sources.Board)) sources.Board { x := pg(); fn(&x); return x }
	badCases := []struct {
		name string
		b    sources.Board
		want string
	}{
		{"blank next_pattern", modPG(func(x *sources.Board) { x.NextPattern = "   " }), "next_pattern"},
		{"long next_pattern", modPG(func(x *sources.Board) { x.NextPattern = strings.Repeat("a", maxLinkPattern+1) }), "next_pattern"},
		{"bad next_pattern regexp", modPG(func(x *sources.Board) { x.NextPattern = "(" }), "next_pattern"},
		{"negative scroll_steps", modPG(func(x *sources.Board) { x.ScrollSteps = -1 }), "scroll_steps"},
		{"over max scroll_steps", modPG(func(x *sources.Board) { x.ScrollSteps = sources.MaxPageScrollSteps + 1 }), "scroll_steps"},
		{"blank wait_selector", modPG(func(x *sources.Board) { x.WaitSelector = " \t " }), "wait_selector"},
		{"long wait_selector", modPG(func(x *sources.Board) { x.WaitSelector = strings.Repeat("a", sources.MaxSelectorLen+1) }), "wait_selector"},
		{"ctrl wait_selector", modPG(func(x *sources.Board) { x.WaitSelector = ".a\nb" }), "wait_selector"},
		{"empty extract struct", modPG(func(x *sources.Board) { x.Extract = &sources.PageExtract{} }), "at least one selector"},
		{"blank extract title", modPG(func(x *sources.Board) { x.Extract = &sources.PageExtract{Title: "  "} }), "extract.title"},
		{"long extract desc", modPG(func(x *sources.Board) {
			x.Extract = &sources.PageExtract{Description: strings.Repeat("d", sources.MaxSelectorLen+1)}
		}), "extract.description"},
		{"ctrl extract location", modPG(func(x *sources.Board) { x.Extract = &sources.PageExtract{Location: ".loc\x00"} }), "extract.location"},
		{"ctrl extract company", modPG(func(x *sources.Board) { x.Extract = &sources.PageExtract{Company: ".co\x7f"} }), "extract.company"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidBoard(tc.b); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
			}
		})
	}
}
