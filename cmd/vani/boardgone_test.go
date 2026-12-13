package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/smartrecruiters"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const goneSays = "the ATS no longer has this board"

func goneStale(ats, token, outcome, why string, fails int) staleBoard {
	last := bhNow.Add(-304 * time.Hour)
	return staleBoard{ATS: ats, Token: token, Company: token, LastOK: &last, Since: last, Fails: fails, Outcome: outcome, Error: why}
}

// A stale board whose last attempt answered "board not found" says the ATS no
// longer has it and what to do; a transient failure, a rate limit, a board no
// run has tried and a board with no good read on record do not get that advice.
func TestStaleBoardLineSaysWhenTheBoardIsGone(t *testing.T) {
	notFound := srcutil.ErrBoardNotFound.Error() + ": https://boards-api.greenhouse.io/v1/boards/xai/jobs?content=true"
	noGood := goneStale("gh", "xai", boardFailed, notFound, 4)
	noGood.LastOK = nil
	cases := []struct {
		name    string
		s       staleBoard
		advice  bool
		contain []string
	}{
		{"not found", goneStale("gh", "xai", boardFailed, notFound, 56), true,
			[]string{"vani watchlist remove --ats gh --token xai", "add it where it moved", "stored postings stay open until then", "56 attempt(s) since"}},
		{"not found, never read well", noGood, true, []string{"--token xai"}},
		{"timeout", goneStale("gh", "xai", boardFailed, "Get https://x: context deadline exceeded", 3), false, nil},
		{"5xx", goneStale("gh", "xai", boardFailed, "sources: unexpected status 503", 3), false, nil},
		{"rate limited", goneStale("gh", "xai", boardRateLimited, "sources: rate limited (429)", 3), false, nil},
		{"not found text but rate limited outcome", goneStale("gh", "xai", boardRateLimited, notFound, 3), false, nil},
		{"zero attempts", goneStale("gh", "xai", boardRead, "", 0), false, nil},
		{"zero attempts with stale not-found text", goneStale("gh", "xai", boardFailed, notFound, 0), false, nil},
	}
	for _, c := range cases {
		line := staleBoardLine(c.s, bhNow)
		if got := strings.Contains(line, goneSays); got != c.advice {
			t.Errorf("%s: advice = %v, want %v: %q", c.name, got, c.advice, line)
		}
		for _, w := range c.contain {
			if !strings.Contains(line, w) {
				t.Errorf("%s: line lacks %q: %q", c.name, w, line)
			}
		}
	}
}

// Names are bounded like the other board lines, and a token the CLI would need
// quoting for gets no copy-paste command (never a shell-looking string from a
// board name).
func TestStaleBoardLineGoneStaysBounded(t *testing.T) {
	notFound := srcutil.ErrBoardNotFound.Error() + ": " + strings.Repeat("u", 500)
	huge := strings.Repeat("é", 5000)
	s := goneStale("gh", huge, boardFailed, notFound, 9)
	s.Token, s.Company = oneLine(huge, maxBoardNameRunes), oneLine(huge, maxBoardNameRunes) // as staleOf bounds them
	line := staleBoardLine(s, bhNow)
	if !strings.Contains(line, goneSays) || utf8.RuneCountInString(line) > 900 || !utf8.ValidString(line) {
		t.Fatalf("%d runes: %q", utf8.RuneCountInString(line), line)
	}
	odd := goneStale("gh", "a b; rm -rf", boardFailed, notFound, 9)
	line = staleBoardLine(odd, bhNow)
	if !strings.Contains(line, goneSays) || strings.Contains(line, "--token") {
		t.Fatalf("an odd token must not be put into a command: %q", line)
	}
}

// An empty board on an ATS that answers an unknown board as an empty one says
// so; one on an ATS that tells them apart is unchanged.
func TestEmptyBoardLineSaysWhenUnknownReadsEmpty(t *testing.T) {
	sr := emptyBoardLine(emptyBoard{ATS: string(posting.SmartRecruiters), Token: "servicenow", Company: "ServiceNow", Held: 226})
	for _, w := range []string{"remove it from the watchlist if it closed for good", "answers an unknown company the same way", "another job board"} {
		if !strings.Contains(sr, w) {
			t.Errorf("sr line lacks %q: %q", w, sr)
		}
	}
	gh := emptyBoardLine(emptyBoard{ATS: string(posting.Greenhouse), Token: "acme", Closed: 2})
	if strings.Contains(gh, "unknown") || !strings.HasSuffix(gh, "remove it from the watchlist if it closed for good") {
		t.Errorf("gh line changed: %q", gh)
	}
	if empty := emptyBoardLine(emptyBoard{ATS: "", Token: ""}); strings.Contains(empty, "unknown") {
		t.Errorf("empty names: %q", empty)
	}
	_ = sources.Board{}
}

// TestUnknownReadsEmptyNoteParity verifies that the adapter capability the
// empty-board line reads (BoardCapabilities.UnknownReadsEmpty) stays in sync
// with adapter-owned silent-empty constants (SmartRecruiters and Oracle HCM),
// and that the note it adds is not blank.
func TestUnknownReadsEmptyNoteParity(t *testing.T) {
	if smartrecruiters.UnknownCompanyReadsEmpty && !sourceCapabilities(posting.SmartRecruiters).UnknownReadsEmpty {
		t.Fatal("smartrecruiters.UnknownCompanyReadsEmpty is true, but its capability does not declare UnknownReadsEmpty")
	}
	if oraclehcm.UnknownSiteReadsEmpty && !sourceCapabilities(posting.OracleHCM).UnknownReadsEmpty {
		t.Fatal("oraclehcm.UnknownSiteReadsEmpty is true, but its capability does not declare UnknownReadsEmpty")
	}
	oh := emptyBoardLine(emptyBoard{ATS: string(posting.OracleHCM), Token: "acme/CX_1", Company: "Acme", Closed: 5})
	if !strings.Contains(oh, unknownReadsEmptyNoteText) {
		t.Errorf("Oracle HCM emptyBoardLine missing UnknownReadsEmpty note: %q", oh)
	}
	if strings.TrimSpace(unknownReadsEmptyNoteText) == "" {
		t.Error("unknownReadsEmptyNoteText is blank")
	}
}

func TestGoneAdviceReflectsAutomaticExpirySetting(t *testing.T) {
	goneAt := bhNow.Add(-5 * 24 * time.Hour)
	// Disabled (default): postings stay open until removed.
	disabled := goneAdviceWith("gh", "acme", &goneAt, 0, bhNow)
	if !strings.Contains(disabled, "its stored postings stay open until then") {
		t.Errorf("disabled advice = %q", disabled)
	}
	// Enabled, before expiry date: names the close date.
	before := goneAdviceWith("gh", "acme", &goneAt, 14, bhNow)
	wantDate := goneAt.Add(14 * 24 * time.Hour).UTC().Format("2006-01-02")
	if !strings.Contains(before, "will close automatically after "+wantDate) || !strings.Contains(before, "gone_board_expiry_days=14") {
		t.Errorf("enabled-before advice = %q, want date %s", before, wantDate)
	}
	// Enabled, past expiry date: states postings are due to expire.
	after := goneAdviceWith("gh", "acme", &goneAt, 3, bhNow)
	if !strings.Contains(after, "due to expire automatically") || !strings.Contains(after, "gone_board_expiry_days=3") {
		t.Errorf("enabled-after advice = %q", after)
	}
	// Enabled, missing GoneSince: states the configured day count.
	noDate := goneAdviceWith("gh", "acme", nil, 14, bhNow)
	if !strings.Contains(noDate, "close automatically after 14 day(s) gone") {
		t.Errorf("enabled-no-date advice = %q", noDate)
	}
}
