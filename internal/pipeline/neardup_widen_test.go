package pipeline

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// Stage 7 of the near-duplicate stage: a job board's copy of an employer's
// posting folds under a related company name, a place written another way,
// a text one side wraps, and a Himalayas title cut at 80 characters. Each
// widening is only for a job board's copy onto an employer's posting, and
// says which gates it widened (dup.widened).

// rerunWritesNothing runs the stage again on l and fails if it writes.
func rerunWritesNothing(t *testing.T, l ledger.Ledger, opt NearDupOptions) {
	t.Helper()
	before := l.All()
	if again := annotate(t, l, t1.Add(time.Hour), opt); again.Written != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("rerun wrote: %+v", again)
	}
}

func wantWidened(t *testing.T, l ledger.Ledger, k, of posting.Key, widened string) ledger.Record {
	t.Helper()
	wantDuplicate(t, l, k, of)
	r := rec(t, l, k)
	if want := boardFitMethod(widened); r.Annotations[AnnDupMethod] != want || r.Annotations[AnnDupWidened] != widened {
		t.Fatalf("%s: method %q widened %q, want %q %q", k, r.Annotations[AnnDupMethod], r.Annotations[AnnDupWidened], want, widened)
	}
	return r
}

func TestNearDupRelatedCompanyCopyFolds(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, board, employer string }{
		{"token subset", "Acme Systems", "Acme"},
		{"bracketed long name", "AMD (Advanced Micro Devices)", "AMD"},
		{"spaces removed", "PaloAlto Networks", "Palo Alto Networks"},
		{"squashed prefix", "Snapchat", "Snap"},
		{"first token", "Micron Technology, Inc.", "Micron Semiconductor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), tc.employer, "Engineer", "Austin, TX", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.board, "Engineer", "Austin, TX", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			r := wantWidened(t, l, copyK, own, "company")
			if r.Annotations[AnnDupScore] != "1.00" || r.Annotations[AnnDupContainment] != "" || r.Annotations[DuplicateFromKey] != string(posting.Digested) {
				t.Fatalf("annotations %v", r.Annotations)
			}
			if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.PlaceWidened != 0 || rep.TextWidened != 0 || rep.TitleWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantNoDupAnnotations(t, l, own)
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// A related company name still needs the same role, the text and a place
// that fits; missing any, the pair is left alone: a related-company pair
// never writes a candidate or sibling annotation.
func TestNearDupRelatedCompanyNeedsEveryOtherGate(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, board, employer, bTitle, bLoc, bDesc string }{
		{"unrelated company, different text", "Globex", "Acme", "Engineer", "Austin, TX", shares(70, 100)},
		{"empty company", "", "Acme", "Engineer", "Austin, TX", jd},
		{"another role", "Acme Systems", "Acme", "Senior Engineer", "Austin, TX", jd},
		{"text under the bar", "Acme Systems", "Acme", "Engineer", "Austin, TX", shares(70, 100)},
		{"another city", "Acme Systems", "Acme", "Engineer", "Seattle, WA", jd},
		{"another country", "Acme Systems", "Acme", "Engineer", "Germany", jd},
		{"generic token, another role", "Systems", "Acme Systems", "Manager", "Austin, TX", jd},
		{"short description", "Acme Systems", "Acme", "Engineer", "Austin, TX", words("duty", 20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), tc.employer, "Engineer", "Austin, TX", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.board, tc.bTitle, tc.bLoc, tc.bDesc, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.Candidates != 0 || rep.Siblings != 0 || rep.Written != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
			wantNoDupAnnotations(t, l, copyK)
			wantNoDupAnnotations(t, l, own)
		})
	}
}

// Employer-onto-employer and same-board pairs never widen. Cross-board pairs
// still never widen related company names (buildRelIndex stays tierEmployer).
func TestNearDupWideningsRestrictions(t *testing.T) {
	jd := words("duty", 100)
	wrapped := words("wrapper", 80) + jd
	for _, tc := range []struct {
		name, kindA, kindB string
		coA, coB           string
		locA, locB         string
		descA, descB       string
	}{
		{"employer onto employer, related company", "gh", "gh", "Acme", "Acme Systems", "Austin, TX", "Austin, TX", jd, jd},
		{"employer onto employer, place written another way", "gh", "gh", "Acme", "Acme", "Mountain View, California (HQ)", "Mountain View, CA", jd, jd},
		{"employer onto employer, wrapped text", "gh", "gh", "Acme", "Acme", "Austin, TX", "Austin, TX", jd, wrapped},
		{"same job board onto itself, related company", "dc", "dc", "Acme", "Acme Systems", "Austin, TX", "Austin, TX", jd, jd},
		{"same job board onto itself, place written another way", "dc", "dc", "Acme", "Acme", "Mountain View, California (HQ)", "Mountain View, CA", jd, jd},
		{"same job board onto itself, wrapped text", "dc", "dc", "Acme", "Acme", "Austin, TX", "Austin, TX", jd, wrapped},
		{"cross-board, related company stays separate", "hm", "dc", "Acme", "Acme Systems", "Austin, TX", "Austin, TX", jd, jd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.kindA, "1"), tc.coA, "Engineer", tc.locA, tc.descA, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, tc.kindB, "2"), tc.coB, "Engineer", tc.locB, tc.descB, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantLive(t, l, first, second)
		})
	}
}

// Full-text containment: a job board's copy that wraps the employer's text,
// or whose text the employer's prefix shifts, folds although the first 4,096
// bytes of the two differ; dup.score stays the window overlap and
// dup.containment carries the containment.
func TestNearDupContainedTextFolds(t *testing.T) {
	short := words("duty", 100)
	long := words("duty", 1000) // about 7 KB: past the 4,096-byte window
	for _, tc := range []struct {
		name, own, copyText string
		wantScore           string
	}{
		{"wrapper before", short, words("wrapper", 60) + short, "0.62"},
		{"wrapper after", short, short + words("skill", 60), "0.62"},
		{"employer-side prefix", words("level", 40) + short, short, "0.71"},
		{"wrapper before a long text", long, words("wrapper", 300) + long, ""},
		{"employer prefix on a long text", words("level", 300) + long, long, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", tc.own, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.copyText, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			r := wantWidened(t, l, copyK, own, "text")
			if tc.wantScore != "" && r.Annotations[AnnDupScore] != tc.wantScore {
				t.Fatalf("dup.score %q, want %q", r.Annotations[AnnDupScore], tc.wantScore)
			}
			if r.Annotations[AnnDupScore] >= "0.90" || r.Annotations[AnnDupContainment] != "1.00" {
				t.Fatalf("annotations %v", r.Annotations)
			}
			if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.CompanyWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// Containment is no help to a different posting that shares boilerplate, to
// an empty text or a text under NearDupMinWords; and the 64 KiB a board may
// send is read whole.
func TestNearDupContainmentBounds(t *testing.T) {
	boiler := words("boiler", 60)
	t.Run("different posting sharing 60 percent boilerplate", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", boiler+words("mine", 40), t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", boiler+words("theirs", 40), t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TextWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
	for _, tc := range []struct{ name, own, copyText string }{
		{"empty board text", words("duty", 100), ""},
		{"empty employer text", "", words("duty", 100)},
		{"board text under NearDupMinWords inside the employer's", words("duty", 100), words("duty", NearDupMinWords-1)},
		{"employer text under NearDupMinWords inside the board's", words("duty", NearDupMinWords-1), words("duty", 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", tc.own, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.copyText, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.Written != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})
	}
	// The employer's whole text sits inside the board's, however long the
	// board's wrapper: that direction has no size ratio, so it folds.
	t.Run("64 KiB board text that ends with the employer's", func(t *testing.T) {
		own := words("duty", 200)
		var b strings.Builder
		for i := 0; b.Len() < 64<<10-len(own); i++ {
			b.WriteString(words("pad", 1)[:4] + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26)) + " ")
		}
		big := b.String() + own
		if len(big) < 64<<10-16 {
			t.Fatalf("text %d bytes", len(big))
		}
		l := openLedger(t)
		ownK := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", own, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", big, t1, posting.Digested)
		annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, copyK, ownK, "text")
	})
}

// A place written another way folds a job board's copy (the state and
// area-text fits of boardPlaceFit).
func TestNearDupPlaceWrittenAnotherWayFolds(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, copyLoc, ownLoc string }{
		{"state of a multi-city posting", "Washington, USA", "Bellevue, Washington; Sunnyvale, California"},
		{"site suffix", "Austin, Texas, USA", "USA-TX-Austin - River Place"},
		{"HQ tag", "Mountain View, California, USA", "Mountain View, California (HQ)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", tc.ownLoc, jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", tc.copyLoc, jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			wantWidened(t, l, copyK, own, "place")
			if rep.Duplicates != 1 || rep.PlaceWidened != 1 || rep.PlaceFitWidened != 1 {
				t.Fatalf("report %+v", rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
	t.Run("all widenings at once", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Snap", "Engineer", "Bellevue, Washington; Sunnyvale, California", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Snapchat", "Engineer", "Washington, USA", words("wrapper", 60)+jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, copyK, own, "company,place,text")
		if rep.CompanyWidened != 1 || rep.PlaceFitWidened != 1 || rep.TextWidened != 1 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
	})
}

// cutTitle is a title of exactly n runes that is a strict prefix of full.
func cutTitle(t *testing.T, full string, n int) string {
	t.Helper()
	r := []rune(full)
	if len(r) <= n {
		t.Fatalf("title %q has %d runes", full, len(r))
	}
	return string(r[:n])
}

// A Himalayas title cut where that source cuts titles is the same role as
// the employer's full title, when every employer posting it would fold onto
// that way names one role.
func TestNearDupHimalayasCutTitle(t *testing.T) {
	jd := words("duty", 100)
	// Synthetic titles: full's first 80 runes end on a word ("... Campus
	// Graduate"); spaced's 80th rune is a space, so its cut trims to 79.
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	other := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2026"
	spaced := "Widget System Software Engineer, Rendering and Pipeline Tune - Campus Graduates 2027 Start"
	bracket := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
	for _, c := range []struct {
		title string
		n     int
	}{{full, 80}, {spaced, 79}, {bracket, 80}} {
		if got := utf8.RuneCountInString(strings.TrimSpace(cutTitle(t, c.title, 80))); got != c.n {
			t.Fatalf("cut of %q trims to %d runes, want %d", c.title, got, c.n)
		}
	}
	for _, tc := range []struct {
		name, kind, copyTitle string
		owns                  []string
		wantDup               bool
	}{
		{"80 runes", "hm", cutTitle(t, full, 80), []string{full}, true},
		{"79 runes after a trim", "hm", cutTitle(t, spaced, 80), []string{spaced}, true},
		{"two employer roles it could be", "hm", cutTitle(t, full, 80), []string{full, other}, false},
		{"one role posted twice", "hm", cutTitle(t, full, 80), []string{full, full}, true},
		{"a Dice title that is a prefix", "dc", cutTitle(t, full, 80), []string{full}, false},
		{"a 60-rune Himalayas prefix", "hm", cutTitle(t, full, 60), []string{full}, false},
		{"81 runes", "hm", cutTitle(t, "X"+full, 81), []string{"X" + full}, false},
		{"cut inside a bracket", "hm", cutTitle(t, bracket, 80), []string{bracket}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			var owns []posting.Key
			for i, title := range tc.owns {
				owns = append(owns, ndPut(t, l, boardKey(t, "gh", string(rune('1'+i))), "Acme", title, "Santa Clara, CA", jd, t0.Add(time.Duration(i)*time.Minute), posting.Digested))
			}
			copyK := ndPut(t, l, boardKey(t, tc.kind, "1"), "Acme", tc.copyTitle, "Santa Clara, CA", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantDup {
				if rep.Duplicates != 0 || rep.TitleWidened != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
				return
			}
			wantWidened(t, l, copyK, owns[0], "title")
			if rep.TitleWidened != 1 {
				t.Fatalf("report %+v", rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// The digested-subject rules hold for a widened fold: a survivor not yet
// digested makes the copy wait, and the owner's work keeps it. A
// related-company pair is counted but writes no candidate annotation; a
// same-company widened pair annotates as before.
func TestNearDupWidenedFoldKeepsTheDigestedRules(t *testing.T) {
	jd := words("duty", 100)
	all := func(posting.Key, posting.Key) bool { return true }
	for _, tc := range []struct {
		name               string
		coBoard, copyText  string
		ownStatus          posting.Status
		opt                NearDupOptions
		wantWait, wantKept bool
		wantCandidate      bool
	}{
		{"related company, survivor not digested", "Acme Systems", jd, posting.Live, NearDupOptions{}, true, false, false},
		{"related company, worked on", "Acme Systems", jd, posting.Digested, NearDupOptions{WorkedOn: all}, false, true, false},
		{"contained text, survivor not digested", "Acme", words("wrapper", 60) + jd, posting.Live, NearDupOptions{}, true, false, true},
		{"contained text, worked on", "Acme", words("wrapper", 60) + jd, posting.Digested, NearDupOptions{WorkedOn: all}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, tc.ownStatus)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.coBoard, "Engineer", "Austin, TX", tc.copyText, t1, posting.Digested)
			rep := annotate(t, l, t1, tc.opt)
			if rep.Duplicates != 0 || (rep.DigestedBoardWaiting == 1) != tc.wantWait || (rep.DigestedBoardKept == 1) != tc.wantKept {
				t.Fatalf("report %+v", rep)
			}
			r := wantStatus(t, l, copyK, posting.Digested)
			if got := r.Annotations[AnnDupCandidateOf]; (got == string(own)) != tc.wantCandidate || !tc.wantCandidate && got != "" {
				t.Fatalf("candidate_of %q (want candidate %v): %v", got, tc.wantCandidate, r.Annotations)
			}
			rerunWritesNothing(t, l, tc.opt)
		})
	}
	t.Run("waiting copy folds once the survivor is digested", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Engineer", "Austin, TX", jd, t1, posting.Digested)
		annotate(t, l, t1, NearDupOptions{})
		wantStatus(t, l, copyK, posting.Digested)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: own, Status: posting.Digested, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
		annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		wantWidened(t, l, copyK, own, "company")
	})
}

// A strict survivor is preferred to a widened one, so a fold the stage made
// before stage 7 is not moved.
func TestNearDupStrictSurvivorBeforeWidened(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	related := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	strict := ndPut(t, l, boardKey(t, "gh", "2"), "Acme Systems", "Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Engineer", "Austin, TX", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	wantDuplicate(t, l, copyK, strict)
	if r := rec(t, l, copyK); r.Annotations[AnnDupMethod] != DupMethodShingle || r.Annotations[AnnDupWidened] != "" {
		t.Fatalf("annotations %v", r.Annotations)
	}
	if rep.CompanyWidened != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantNoDupAnnotations(t, l, related)
}

// A spent deadline cuts the related-company work as any other: the digested
// copies are not decided (Partial, nothing written), and the newest open
// posting is still decided against its digested survivor under a related
// name (the copies under other names are not its title candidates).
func TestNearDupSpentDeadlineWithWidenedPairs(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "dc", "1"), "Acme Labs", "Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "dc", "2"), "Acme Group", "Engineer", "Austin, TX", words("wrapper", 60)+jd, t0.Add(2*time.Minute), posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{Deadline: -1})
	if !rep.Partial || rep.Written != 0 || rep.Duplicates != 0 {
		t.Fatalf("report %+v", rep)
	}
	newest := ndPut(t, l, boardKey(t, "dc", "3"), "Acme Systems", "Engineer", "Austin, TX", jd, t1, posting.Live)
	rep = annotate(t, l, t1, NearDupOptions{Deadline: -1})
	if !rep.Partial || rep.Duplicates != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantWidened(t, l, newest, own, "company")
}

// A revive clears every near-duplicate annotation, the new ones included.
func TestReviveClearsWidenedAnnotations(t *testing.T) {
	p := posting.Posting{Key: "dc:dice:guid-1", ATS: posting.Dice, Company: "Acme Systems", Title: "Engineer", Description: "x"}
	r := ledger.Record{Key: p.Key, Status: posting.Duplicate, Posting: p, Annotations: map[string]string{
		DuplicateOfKey: "gh:acme:1", AnnDupMethod: DupMethodShingleBoard, AnnDupScore: "0.61",
		AnnDupWidened: "company,text", AnnDupContainment: "1.00", DuplicateFromKey: string(posting.Digested)}}
	e := reviveEvent(r, p, "h", t1, "", "")
	for _, k := range []string{AnnDupWidened, AnnDupContainment, AnnDupMethod, AnnDupScore} {
		if v, ok := e.Annotations[k]; !ok || v != "" {
			t.Fatalf("%s not cleared: %v", k, e.Annotations)
		}
	}
}

func TestRelatedCompany(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Cerebras Systems", "Cerebras", true},                    // words within
		{"AMD (Advanced Micro Devices)", "AMD", true},             // words within
		{"PaloAlto Networks", "Palo Alto Networks", true},         // equal without spaces
		{"Snapchat", "Snap", true},                                // squashed prefix of 4
		{"Micron Technology, Inc.", "Micron Semiconductor", true}, // first word
		{"Systems", "Acme Systems", true},                         // a generic one-word name is still within
		{"Acme", "Acme", false},                                   // equal is the same company, not related
		{"", "Acme", false},                                       // empty
		{"Acme", "", false},
		{"", "", false},
		{"Globex", "Acme", false},                    // unrelated
		{"Snp", "Snapchat", false},                   // a prefix under 4 characters
		{"IBM", "IBMX Labs", false},                  // 3-character squashed prefix
		{"Acme Labs", "Globex Labs", false},          // a shared later word is not enough
		{"Über Technologies", "Über", true},          // non-ASCII
		{strings.Repeat("acme ", 200), "acme", true}, // oversized (looseCompany bounds it in the stage)
	} {
		a, b := looseCompany(tc.a), looseCompany(tc.b)
		if got := relatedCompany(a, b); got != tc.want {
			t.Errorf("relatedCompany(%q, %q) = %v, want %v", a, b, got, tc.want)
		}
		if got := relatedCompany(b, a); got != tc.want {
			t.Errorf("relatedCompany(%q, %q) = %v, want %v (symmetric)", b, a, got, tc.want)
		}
	}
}

// Every related pair shares an index key, so relatedMatches finds it without
// scanning every posting; an unrelated name under the same role is not
// returned, and the list is capped in rank order.
func TestRelatedMatchesIndex(t *testing.T) {
	mk := func(k posting.Key, co, title string) *dupRec {
		return &dupRec{rec: ledger.Record{Key: k}, company: looseCompany(co), role: roleTitle(title), tier: tierOf(k)}
	}
	recs := []*dupRec{
		mk(boardKey(t, "gh", "1"), "Snap", "Engineer"),
		mk(boardKey(t, "gh", "2"), "Palo Alto Networks", "Engineer"),
		mk(boardKey(t, "gh", "3"), "Globex", "Engineer"),
		mk(boardKey(t, "gh", "4"), "Snap", "Manager"),
		mk(boardKey(t, "dc", "1"), "Snap Inc", "Engineer"), // a job board is never a related survivor
		mk(boardKey(t, "dc", "2"), "Snapchat", "Engineer"),
		mk(boardKey(t, "dc", "3"), "PaloAlto Networks", "Engineer"),
	}
	idx := buildRelIndex(recs)
	for i, want := range map[int][]int{5: {0}, 6: {1}} {
		got, capped, _ := relatedMatches(recs[i], i, recs, idx)
		var js []int
		for _, m := range got {
			js = append(js, m.j)
		}
		if !reflect.DeepEqual(js, want) || capped {
			t.Errorf("relatedMatches(%d) = %v capped %v, want %v", i, js, capped, want)
		}
	}
	if got, _, _ := relatedMatches(recs[0], 0, recs, idx); got != nil {
		t.Errorf("an employer posting has related matches: %v", got)
	}
	var many []*dupRec
	for i := range NearDupMaxCandidates + 5 {
		many = append(many, mk(boardKey(t, "gh", fmt.Sprint(i)), "Acme", "Engineer"))
	}
	many = append(many, mk(boardKey(t, "dc", "x"), "Acme Systems", "Engineer"))
	got, capped, skipped := relatedMatches(many[len(many)-1], len(many)-1, many, buildRelIndex(many))
	if len(got) != NearDupMaxCandidates || !capped || skipped || got[0].j != 0 || got[len(got)-1].j != NearDupMaxCandidates-1 {
		t.Fatalf("capped list: %d capped %v skipped %v", len(got), capped, skipped)
	}
}

// The guard: a key more than NearDupRelatedMaxNames names share is not
// searched, and a name related to more employer names than that takes no
// related match; either says skipped, so it never reads as "no match".
func TestRelatedMatchesGuard(t *testing.T) {
	mk := func(k posting.Key, co string) *dupRec {
		return &dupRec{rec: ledger.Record{Key: k}, company: looseCompany(co), role: roleTitle("Engineer"), tier: tierOf(k)}
	}
	var recs []*dupRec
	for i := range NearDupRelatedMaxNames + 1 {
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("The Emp%d", i)))
	}
	recs = append(recs, mk(boardKey(t, "gh", "x"), "Acme"), mk(boardKey(t, "gh", "y"), "Beta"), mk(boardKey(t, "gh", "z"), "Gamma"))
	agency := mk(boardKey(t, "dc", "1"), "The Agency")
	acme := mk(boardKey(t, "dc", "2"), "Acme Systems")
	generic := mk(boardKey(t, "dc", "3"), "Acme Beta Gamma")
	recs = append(recs, agency, acme, generic)
	idx := buildRelIndex(recs)
	if !idx.wide[relKey{role: roleTitle("Engineer"), part: "the"}] {
		t.Fatalf("a word %d names share is not wide", NearDupRelatedMaxNames+1)
	}
	n := len(recs)
	if got, _, skipped := relatedMatches(agency, n-3, recs, idx); len(got) != 0 || !skipped {
		t.Errorf("generic first word: %v skipped %v", got, skipped)
	}
	if got, _, skipped := relatedMatches(acme, n-2, recs, idx); len(got) != 1 || recs[got[0].j].company != "acme" || skipped {
		t.Errorf("one related name: %v skipped %v", got, skipped)
	}
	if got, _, skipped := relatedMatches(generic, n-1, recs, idx); len(got) != 0 || !skipped {
		t.Errorf("a name related to %d employer names: %v skipped %v", NearDupRelatedMaxNames+1, got, skipped)
	}
}

func TestBoardPlaceFitWrittenAnotherWay(t *testing.T) {
	for _, tc := range []struct {
		board, employer string
		fits            bool
	}{
		{"San Francisco, California, USA", "San Francisco", true},
		{"Redmond, Washington, USA", "United States, Washington, Redmond", true},
		{"Bellevue, Washington, USA", "US-WA-Bellevue", true},
		{"Washington, USA", "Seattle, Washington, United States", true},
		{"Washington, USA", "Bellevue, Washington; Sunnyvale, California", true},
		{"Mountain View, California, USA", "Mountain View, California (HQ)", true},
		{"Salem, Oregon, USA", "Hybrid- Any Office (Fremont, CA, Salem, OR, or Pittsburgh, PA)", true},
		{"Boise, Idaho, USA", "Boise, ID - Main Site", true},
		{"Austin, Texas, USA", "USA-TX-Austin - River Place", true},
		{"New York, New York, USA", "San Mateo", false},
		// An area named in another state than the place searching for it.
		{"Springfield, Illinois, USA", "Springfield, MO; Chicago, IL", false},
		{"Columbia, South Carolina, USA", "Columbia, MD; Charleston, SC", false},
		{"Portland, Oregon, USA", "Portland, ME; Eugene, OR", false},
		{"Kansas City, Missouri, USA", "Kansas City, KS; St. Louis, MO", false},
		// A state written inside or before a tag is still that place's state.
		{"Springfield, IL", "Springfield, MO (HQ)", false},
		{"Springfield, Illinois, USA", "Springfield, MO (HQ)", false},
		{"Springfield, MO (HQ)", "Springfield, IL", false},
		{"Springfield, MO (HQ)", "Springfield, Illinois, USA", false},
		{"Springfield (Main Office)", "Springfield (HQ)", true},      // a tag that names no state, nothing conflicts
		{"Springfield, Missouri, USA", "Springfield (HQ)", false},    // the country rule: a place whose country cannot be told
		{"Springfield, Missouri, USA", "Springfield, MO (HQ)", true}, // one state, by name and by code
		{"Springfield, MO", "Springfield, Missouri (HQ)", true},
		// A city named as its state counts when the same place also names the
		// state by its USPS code, but not when the state name appears alone or
		// the code belongs to another place.
		{"New York, New York, USA", "United States - NY New York", true},
		{"New York, New York, USA", "United States - NY New York; San Francisco, CA", true},
		{"New York, New York, USA", "US-NY-New York", true},
		{"New York, New York, USA", "Albany, New York; Buffalo, NY", false},
		// A single place naming a distinct city with both state name and USPS
		// code does not fold against New York, NY in either direction.
		{"New York, NY", "Buffalo, New York (NY)", false},
		{"Buffalo, New York (NY)", "New York, NY", false},
		{"New York, NY", "Albany, New York, NY", false},
		{"Albany, New York, NY", "New York, NY", false},
		{"New York, NY", "Albany, NY (New York) (HQ)", false},
		{"Albany, NY (New York) (HQ)", "New York, NY", false},
		{"New York, NY", "Rochester, New York (NY) (HQ)", false},
		{"Rochester, New York (NY) (HQ)", "New York, NY", false},
		{"Buffalo, NY", "Buffalo, New York (NY)", true},
		{"Albany, NY", "Albany, New York, NY", true},
		// A hyphenated code area that names another city past the state code
		// does not let the repeated state name stand for New York City.
		{"New York, NY", "NY-Buffalo-New York; Austin, TX", false},
		{"NY-Buffalo-New York; Austin, TX", "New York, NY", false},
		// The state-name exception belongs to its state: a New York in another
		// state does not take it, even when another place of both sides fits.
		{"New York, TX; Austin, TX", "United States - NY New York; Austin, TX", false},
		// A shorter city name does not match inside a longer parsed city name.
		{"Kansas City, MO", "North Kansas City, MO", false},
		{"North Kansas City, MO", "Kansas City, MO", false},
		{"Kansas City, Missouri, USA", "North Kansas City, Missouri, USA", false},
		{"North Kansas City, Missouri, USA", "Kansas City, Missouri, USA", false},
		{"Kansas City, MO", "North Kansas City, MO (HQ)", false},
		{"North Kansas City, MO (HQ)", "Kansas City, MO", false},
		{"Salem, NC", "Winston-Salem, NC", false},
		{"Winston-Salem, NC", "Salem, NC", false},
		{"Salem, NC", "Winston-Salem, NC (HQ)", false},
		{"Winston-Salem, NC (HQ)", "Salem, NC", false},
		// Coded and state-prefixed locations must not match shorter city substrings.
		{"Kansas City, MO", "US-MO-North Kansas City (HQ)", false},
		{"US-MO-North Kansas City (HQ)", "Kansas City, MO", false},
		{"Kansas City, MO", "US-MO-North Kansas City-1", false},
		{"Kansas City, MO", "Missouri - North Kansas City (HQ)", false},
		{"Missouri - North Kansas City (HQ)", "Kansas City, MO", false},
		{"Salem, NC", "US-NC-Winston-Salem (HQ)", false},
		{"US-NC-Winston-Salem (HQ)", "Salem, NC", false},
		{"Salem, NC", "US-NC-Winston-Salem-1", false},
		{"Salem, NC", "North Carolina - Winston-Salem (HQ)", false},
		// Same-city coded and state-prefixed locations still match, including state-named cities.
		{"North Kansas City, MO", "US-MO-North Kansas City (HQ)", true},
		{"North Kansas City, MO", "US-MO-North Kansas City-1", true},
		{"North Kansas City, MO", "Missouri - North Kansas City (HQ)", true},
		{"Winston-Salem, NC", "US-NC-Winston-Salem (HQ)", true},
		{"Winston-Salem, NC", "US-NC-Winston-Salem-1", true},
		{"Winston-Salem, NC", "North Carolina - Winston-Salem (HQ)", true},
		{"New York, NY", "US-NY-New York (HQ)", true},
		{"New York, NY", "US-NY-New York-1", true},
		// Multi-place strings with both the longer city and the exact city still match.
		{"Kansas City, MO", "North Kansas City, MO; Kansas City, Missouri (HQ)", true},
		{"Kansas City, MO", "North Kansas City, MO; St. Louis, MO", false},
		{"San Francisco, California, USA", "New York City", false},
		{"Hoboken, New Jersey, USA", "Jersey City, NJ", false},
		{"Sunnyvale, California, USA", "San Francisco, CA - US", false},
		{"Texas, USA", "Hawthorne, CA", false},
		{"Portland, Oregon, USA", "Portland, ME", false},
		{"New York, New York, USA", "Yorktown Heights, New York, United States", false},
		{"London, United Kingdom", "London, Ontario, Canada", false},
		{"Toronto, Canada", "Toronto, Ohio, USA", false},
		// Cross-country multi-location postings that share a country via another
		// city must not fold distinct foreign cities through areaWrittenIn.
		{"Dublin, CA", "Dublin, Ireland; San Francisco, CA", false},
		{"Dublin, CA; San Francisco, CA", "Dublin, Ireland; San Francisco, CA", false},
		{"Ontario, CA", "Toronto, Ontario, Canada; San Francisco, CA", false},
		{"Paris, TX", "Paris, France; Austin, TX", false},
		{"Cambridge, MA", "Cambridge, United Kingdom; Boston, MA", false},
		{"Vancouver, WA", "Vancouver, BC, Canada; Seattle, WA", false},
		{"London, Ontario, Canada", "London, United Kingdom; Toronto, Ontario, Canada", false},
		// Foreign namesake skipped rather than early-conflicting so local match still fits.
		{"Dublin, CA", "Dublin, Ireland; Dublin, CA (HQ)", true},
		// Distinct non-US cities must not fold when one city's name matches another
		// city's province, state, county, or metro region, in either direction.
		{"Quebec, QC, Canada", "Montreal, Quebec, Canada", false},
		{"Montreal, Quebec, Canada", "Quebec, QC, Canada", false},
		{"Sao Paulo, Brazil", "Campinas, Sao Paulo, Brazil", false},
		{"Campinas, Sao Paulo, Brazil", "Sao Paulo, Brazil", false},
		{"Delhi, India", "Gurgaon, Delhi NCR, India", false},
		{"Gurgaon, Delhi NCR, India", "Delhi, India", false},
		{"Manchester, UK", "Bolton, Greater Manchester, UK", false},
		{"Bolton, Greater Manchester, UK", "Manchester, UK", false},
		{"Cork, Ireland", "Midleton, County Cork, Ireland", false},
		{"Midleton, County Cork, Ireland", "Cork, Ireland", false},
		// Same-city, reversed country-first, and multi-location non-US matches still fit.
		{"Quebec, QC, Canada", "Quebec, Quebec, Canada", true},
		{"Manchester, UK", "Manchester, Greater Manchester, UK", true},
		{"Sao Paulo, Brazil", "Sao Paulo, SP, Brazil", true},
		{"Delhi, India", "Delhi, Delhi NCR, India", true},
		{"Cork, Ireland", "Cork, County Cork, Ireland", true},
		{"Montreal, Quebec, Canada", "Canada, Quebec, Montreal", true},
		{"Quebec, QC, Canada", "Montreal, Quebec, Canada; Quebec, Quebec, Canada", true},
		{"Manchester, UK", "Bolton, Greater Manchester, UK; Manchester, Greater Manchester, UK", true},
		// Cross-state region text on another state's place does not match.
		{"Austin, MN", "Dallas, TX (Austin); Minneapolis, MN", false},
		{"Austin, TX; Seattle, WA", "Austin, TX", false},               // a board city the employer does not name
		{"Washington, USA; Oregon, USA", "Seattle, Washington", false}, // one state of two accounted for
		{"Washington, USA; Austin, TX", "Seattle, Washington; Austin, TX", true},
		{"", "", true},
		{"!!!", "Austin, TX", true}, // names nothing
		{strings.Repeat("Austin, TX; ", 50000), "Seattle, WA", false},
		{"Washington, USA", strings.Repeat("x ", 100000) + "Seattle, WA", false}, // past what the parse reads
	} {
		got := boardPlaceFit(posting.Posting{Location: tc.board}, posting.Posting{Location: tc.employer})
		if (got != placeConflict) != tc.fits {
			t.Errorf("boardPlaceFit(%.50q, %.50q) = %d, want fits=%v", tc.board, tc.employer, got, tc.fits)
		}
	}
	if !placeFitWidens(placeState) || !placeFitWidens(placeArea) || placeFitWidens(placeSubset) || placeFitWidens(placeEqual) {
		t.Fatal("placeFitWidens")
	}
}

func dupRecWithText(t *testing.T, kind, desc string) *dupRec {
	t.Helper()
	r := &dupRec{rec: ledger.Record{Key: boardKey(t, kind, "1"), Posting: posting.Posting{Description: desc}}}
	r.text()
	return r
}

func TestContainment(t *testing.T) {
	jd := words("duty", 200)
	long := words("duty", 1200) // past the window
	repWord := strings.Repeat("apply ", NearDupContainMinWords+20)
	repPhrase := strings.Repeat("alpha beta gamma delta epsilon zeta ", 25)
	// A cycle of k >= NearDupShingleWords distinct words repeated 3 times has
	// 3*k >= NearDupContainMinWords words and exactly k distinct shingles.
	belowFloor := strings.Repeat(words("cyc", NearDupContainMinShingles-1), 3)
	atFloor := strings.Repeat(words("cyc", NearDupContainMinShingles), 3)
	pad := func(n int) string {
		var b strings.Builder
		for i := 0; b.Len() < n; i++ {
			fmt.Fprintf(&b, "pad%d ", i)
		}
		return b.String()
	}
	for _, tc := range []struct {
		name    string
		a, b    string
		atLeast float64
		under   float64
	}{
		{"wrapper before", words("wrapper", 80) + jd, jd, 1, 0},
		{"wrapper after", jd + words("skill", 80), jd, 1, 0},
		{"employer-side prefix", jd, words("level", 60) + jd, 1, 0},
		{"long texts: the board's wrapper shifts its window", words("wrapper", 400) + long, long, 0.99, 0}, // the window's last word may be cut
		{"long texts: both sides prefixed, neither window inside the other", words("wrapper", 400) + long, words("level", 400) + long, 0, NearDupDuplicate},
		{"different posting sharing 60 percent boilerplate", words("boiler", 120) + words("mine", 80), words("boiler", 120) + words("theirs", 80), 0, NearDupDuplicate},
		// The employer's window inside the board's text has no size ratio.
		{"64 KiB board text ending with the employer's", pad(64<<10) + jd, jd, 1, 0},
		{"300-word employer text inside a 1,000-word board copy", words("wrapper", 700) + words("duty", 300), words("duty", 300), 1, 0},
		// The board's window inside the employer's text needs a board text of
		// NearDupContainMinRatio of the employer's (an excerpt is not the job).
		{"130-word board excerpt of a 900-word employer text", words("duty", 130), words("duty", 900), 0, 0.5},
		{"400-word board excerpt of a 900-word employer text", words("duty", 400), words("duty", 900), 1, 0},
		{"windows under NearDupContainMinWords", words("wrapper", 40) + words("duty", NearDupContainMinWords-41), words("duty", NearDupContainMinWords-41), 0, 0.01},
		{"employer text past the full-text bound", pad(NearDupFullTextMaxBytes+1024) + jd, jd, 0, 0.01},
		// Distinct-shingle floor: low-entropy text cannot pass containment in either direction.
		// In the asymmetric cases the high-entropy side still scores its small overlap
		// against the low-entropy full text, so the score stays well under 0.5 instead of 1.00.
		{"repeated single word in employer window", words("other", 200) + repWord, repWord, 0, 0.5},
		{"repeated single word in board window", repWord, words("other", 150) + repWord, 0, 0.5},
		{"repeated short phrase in employer window", words("other", 200) + repPhrase, repPhrase, 0, 0.5},
		{"repeated short phrase in board window", repPhrase, words("other", 150) + repPhrase, 0, 0.5},
		{"employer window one shingle under NearDupContainMinShingles", words("other", 200) + belowFloor, belowFloor, 0, 0.5},
		{"board window one shingle under NearDupContainMinShingles", belowFloor, words("other", 150) + belowFloor, 0, 0.5},
		{"both windows under NearDupContainMinShingles: repeated single word", repWord, repWord, 0, 0.01},
		{"both windows under NearDupContainMinShingles: repeated short phrase", repPhrase, repPhrase, 0, 0.01},
		{"both windows one shingle under NearDupContainMinShingles", belowFloor, belowFloor, 0, 0.01},
		{"employer window at NearDupContainMinShingles", words("other", 200) + atFloor, atFloor, 1, 0},
		{"board window at NearDupContainMinShingles", atFloor, words("other", 150) + atFloor, 1, 0},
		// Long shared preamble (> 4 KiB) with disjoint bodies must not pass containment.
		{"long shared preamble with disjoint bodies", words("acmepreamble", 410) + words("boardbody", 250), words("acmepreamble", 410) + words("empbody", 250), 0, NearDupDuplicate},
		// Long wrapped duplicate (> 4 KiB) still scores 1.00.
		{"long wrapped duplicate past 4 KiB", words("wrapper", 120) + words("acmepreamble", 410) + words("empbody", 250), words("acmepreamble", 410) + words("empbody", 250), 0.99, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := dupRecWithText(t, "dc", tc.a), dupRecWithText(t, "gh", tc.b)
			c := containment(a, b)
			if c < tc.atLeast || tc.under > 0 && c >= tc.under {
				t.Fatalf("containment %.3f, want at least %.2f and under %.2f", c, tc.atLeast, tc.under)
			}
		})
	}
	for _, desc := range []string{"", words("duty", NearDupMinWords-1)} {
		r := dupRecWithText(t, "gh", desc)
		if r.fullText() != nil || r.shingle != nil {
			t.Fatalf("%d words: a text under NearDupMinWords has shingles", len(strings.Fields(desc)))
		}
		if shareIn(dupRecWithText(t, "dc", jd).shingle, r.fullText()) != 0 || shareIn(nil, dupRecWithText(t, "dc", jd).fullText()) != 0 {
			t.Fatal("a share against nothing is not 0")
		}
	}
	// Defense in depth: shareIn enforces NearDupContainMinShingles directly,
	// and containment skips fullText when a window has too few distinct shingles.
	for _, desc := range []string{repWord, repPhrase, belowFloor} {
		low := dupRecWithText(t, "dc", desc)
		if len(low.shingle) >= NearDupContainMinShingles {
			t.Fatalf("test fixture has %d shingles, want under %d", len(low.shingle), NearDupContainMinShingles)
		}
		if got := shareIn(low.shingle, low.fullText()); got != 0 {
			t.Fatalf("shareIn(%d shingles) = %.3f, want 0", len(low.shingle), got)
		}
	}
	boardLow, empLow := dupRecWithText(t, "dc", repWord), dupRecWithText(t, "gh", repPhrase)
	if got := containment(boardLow, empLow); got != 0 {
		t.Fatalf("containment(low, low) = %.3f, want 0", got)
	}
	if boardLow.fullDone || empLow.fullDone {
		t.Fatalf("containment computed fullText despite failing distinct-shingle floor (board=%v emp=%v)", boardLow.fullDone, empLow.fullDone)
	}
	// crossBoardContainment also skips fullText on low-entropy windows and scores
	// full-text shingles on >4 KiB shared preambles.
	cbLowA, cbLowB := dupRecWithText(t, "dc", repWord), dupRecWithText(t, "ro", repPhrase)
	if got := crossBoardContainment(cbLowA, cbLowB); got != 0 {
		t.Fatalf("crossBoardContainment(low, low) = %.3f, want 0", got)
	}
	if cbLowA.fullDone || cbLowB.fullDone {
		t.Fatalf("crossBoardContainment computed fullText despite failing distinct-shingle floor (a=%v b=%v)", cbLowA.fullDone, cbLowB.fullDone)
	}
	longPreamble := words("acmepreamble", 410)
	cbA := dupRecWithText(t, "dc", longPreamble+words("paymentsrole", 250))
	cbB := dupRecWithText(t, "ro", longPreamble+words("infrastructurerole", 250))
	if got := crossBoardContainment(cbA, cbB); got >= NearDupDuplicate {
		t.Fatalf("crossBoardContainment(long shared preamble, disjoint bodies) = %.3f, want < %.2f", got, NearDupDuplicate)
	}
	// excerptContainment rejects a >4 KiB board posting whose shared preamble
	// extends past openingCutoffWords but whose full body is disjoint.
	exPreamble := words("sharedpre", 500)
	exBoard := dupRecWithText(t, "dc", exPreamble+words("boardotherrole", 250))
	exEmp := dupRecWithText(t, "gh", exPreamble+words("empprimarybody", 1400))
	if got := excerptContainment(exBoard, exEmp); got != 0 {
		t.Fatalf("excerptContainment(long shared preamble, disjoint body) = %.3f, want 0", got)
	}
}

func TestCutTitle(t *testing.T) {
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	mk := func(kind, title string) *dupRec {
		k := boardKey(t, kind, "1")
		return &dupRec{rec: ledger.Record{Key: k, Posting: posting.Posting{Title: title}}, company: "acme", role: roleTitle(title), tier: tierOf(k)}
	}
	nonASCII := "Ingénieur logiciel – apprentissage profond, inférence et optimisation de modèles (Senior)"
	for _, tc := range []struct {
		name, kind, cut, full string
		want                  bool
	}{
		{"80 runes", "hm", cutTitle(t, full, 80), full, true},
		// A cut at 80 leaves 79 only when the 80th rune is a space; this
		// 80th rune is a letter, so 79 runes is a title of its own.
		{"79 runes, not the cut", "hm", cutTitle(t, full, 79), full, false},
		{"case and spacing", "hm", strings.ToUpper(cutTitle(t, full, 80)), strings.ReplaceAll(full, " ", "  "), true},
		{"80 runes, more bytes", "hm", cutTitle(t, nonASCII, 80), nonASCII, true},
		{"78 runes", "hm", cutTitle(t, full, 78), full, false},
		{"81 runes", "hm", cutTitle(t, "X"+full, 81), "X" + full, false},
		{"81 runes ending in a space trim to 80", "hm", cutTitle(t, full, 81), full, true},
		{"60 runes", "hm", cutTitle(t, full, 60), full, false},
		{"a Dice title", "dc", cutTitle(t, full, 80), full, false},
		{"not a prefix", "hm", cutTitle(t, full, 80), "Senior " + full, false},
		{"equal, not a strict prefix", "hm", cutTitle(t, full, 80), cutTitle(t, full, 80), false},
		{"empty", "hm", "", full, false},
	} {
		a, b := mk(tc.kind, tc.cut), mk("gh", tc.full)
		markCutTitles([]*dupRec{a, b}, nil)
		if got := cutTitleOf(a, b); got != tc.want {
			t.Errorf("%s: cutTitleOf(%q, %q) = %v, want %v", tc.name, tc.cut, tc.full, got, tc.want)
		}
	}
	bracket := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
	cut := cutTitle(t, bracket, 80)
	if got := cutTitleLookup(boardKey(t, "hm", "1"), cut); got != "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout " {
		t.Fatalf("cutTitleLookup(%q) = %q", cut, got)
	}
	for _, k := range []posting.Key{boardKey(t, "dc", "1"), boardKey(t, "gh", "1")} {
		if got := cutTitleLookup(k, cut); got != cut {
			t.Fatalf("cutTitleLookup(%s) changed a title its source does not cut: %q", k, got)
		}
	}
	if got := cutTitleLookup(boardKey(t, "hm", "1"), bracket); got != bracket {
		t.Fatalf("a closed bracket is kept: %q", got)
	}
	if widenString(widenTitle|widenCompany|widenText|widenPlace) != "company,place,text,title" || widenString(0) != "" {
		t.Fatal("widenString order")
	}
}

// Names sharing a generic first word are all related to one another
// (relatedCompany's first-word kind), so a job-board posting under such a
// name would have many related employer postings of its role: the word is
// wide (NearDupRelatedMaxNames), not searched, and the skip is counted.
func TestNearDupGenericFirstWordIsBounded(t *testing.T) {
	l := openLedger(t)
	for i := range NearDupMaxCandidates + 10 {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("The Employer%d", i), "Engineer", "Austin, TX",
			words(fmt.Sprintf("e%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "The Agency", "Engineer", "Austin, TX", words("duty", 100), t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 1 || rep.RelatedCapped != 0 || rep.Compared != 0 || rep.Duplicates != 0 || rep.Written != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantStatus(t, l, copyK, posting.Digested)
	wantNoDupAnnotations(t, l, copyK)
}

// A posting with related-company candidates is not a leaf: past the
// deadline, the newest posting whose title candidate (a digested job-board
// copy) could still fold onto an employer under a related name is left
// undecided rather than folded onto that copy.
func TestNearDupRelatedCandidatesAreNotALeaf(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme Systems", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
	newest := ndPut(t, l, boardKey(t, "dc", "2"), "Acme", "Engineer", "Austin, TX", jd, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{Deadline: -1})
	if !rep.Partial || rep.Written != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantLive(t, l, newest)
}

// The cut-title lookup finds employer postings only: a job-board title cut
// inside a bracket matches another job board's posting by its title as
// served, as before the cut-title rule, so it gains no candidate there.
func TestNearDupCutTitleLookupIsForEmployerPostings(t *testing.T) {
	jd := words("duty", 100)
	src := "Gadget Modeling Engineer, Synthetic Inference Fabric (Senior Staff Principal Lead Architect)"
	cut := cutTitle(t, src, 80)
	if !strings.HasSuffix(cut, "(Senior Staff Principal Lea") {
		t.Fatalf("cut %q", cut)
	}
	l := openLedger(t)
	board := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Gadget Modeling Engineer, Synthetic Inference Fabric", "Santa Clara, CA", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "hm", "2"), "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Candidates != 0 || rep.Siblings != 0 {
		t.Fatalf("report %+v", rep)
	}
	for _, k := range []posting.Key{board, copyK} {
		r := wantStatus(t, l, k, posting.Digested)
		for a, v := range r.Annotations {
			if strings.HasPrefix(a, "dup.") {
				t.Fatalf("%s: %s=%q", k, a, v)
			}
		}
	}
}

// A Himalayas 80-character title cut inside an unclosed bracket still finds an
// identical 80-character employer title: titleMatches keeps the higher overlap
// of the served title and the words before the open bracket.
func TestNearDupOpenBracketExactTwinFolds(t *testing.T) {
	jd := words("duty", 100)
	src := "Gadget Modeling Engineer, Synthetic Inference Fabric (Senior Staff Principal Lead Architect)"
	cut := cutTitle(t, src, 80)
	if !strings.HasSuffix(cut, "(Senior Staff Principal Lea") {
		t.Fatalf("cut %q", cut)
	}
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", cut, "Santa Clara, CA", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	wantDuplicate(t, l, copyK, own)
	if r := rec(t, l, copyK); r.Annotations[AnnDupMethod] != DupMethodShingle || r.Annotations[AnnDupWidened] != "" {
		t.Fatalf("annotations %v", r.Annotations)
	}
	if rep.Duplicates != 1 || rep.TitleWidened != 0 {
		t.Fatalf("report %+v", rep)
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

// A Himalayas cut title folds onto a longer employer title under a related
// company name, carrying both company and title in dup.widened, and never
// writes dup.candidate_of or dup.sibling_of when waiting or kept.
func TestNearDupRelatedCompanyCutTitleFolds(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	spaced := "Widget System Software Engineer, Rendering and Pipeline Tune - Campus Graduates 2027 Start"
	bracket := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
	for _, tc := range []struct {
		name, kind, coBoard, coEmp, copyTitle, ownTitle string
		copyLoc, ownLoc, copyText, ownText              string
		wantWidened                                     string
	}{
		{"80 runes, related company", "hm", "Acme Systems", "Acme", cutTitle(t, full, 80), full,
			"Santa Clara, CA", "Santa Clara, CA", jd, jd, "company,title"},
		{"79 runes trimmed, related company", "hm", "Acme Systems", "Acme", cutTitle(t, spaced, 80), spaced,
			"Santa Clara, CA", "Santa Clara, CA", jd, jd, "company,title"},
		{"cut inside bracket, related company", "hm", "Acme Systems", "Acme", cutTitle(t, bracket, 80), bracket,
			"Santa Clara, CA", "Santa Clara, CA", jd, jd, "company,title"},
		{"all four widenings at once", "hm", "Snapchat", "Snap", cutTitle(t, full, 80), full,
			"Washington, USA", "Bellevue, Washington; Sunnyvale, California", words("wrapper", 60) + jd, jd, "company,place,text,title"},
		{"Dice 80-rune prefix under related company does not fold", "dc", "Acme Systems", "Acme", cutTitle(t, full, 80), full,
			"Santa Clara, CA", "Santa Clara, CA", jd, jd, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), tc.coEmp, tc.ownTitle, tc.ownLoc, tc.ownText, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, tc.kind, "1"), tc.coBoard, tc.copyTitle, tc.copyLoc, tc.copyText, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if tc.wantWidened == "" {
				if rep.Duplicates != 0 || rep.TitleWidened != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
				wantNoDupAnnotations(t, l, copyK)
				return
			}
			wantWidened(t, l, copyK, own, tc.wantWidened)
			if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TitleWidened != 1 {
				t.Fatalf("report %+v", rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
	t.Run("waiting and worked-on write no candidate or sibling annotation", func(t *testing.T) {
		all := func(posting.Key, posting.Key) bool { return true }
		for _, tc := range []struct {
			name      string
			ownStatus posting.Status
			opt       NearDupOptions
			wantWait  bool
			wantKept  bool
		}{
			{"survivor not digested", posting.Live, NearDupOptions{}, true, false},
			{"worked on", posting.Digested, NearDupOptions{WorkedOn: all}, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", full, "Santa Clara, CA", jd, t0, tc.ownStatus)
				copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Systems", cutTitle(t, full, 80), "Santa Clara, CA", jd, t1, posting.Digested)
				rep := annotate(t, l, t1, tc.opt)
				if rep.Duplicates != 0 || (rep.DigestedBoardWaiting == 1) != tc.wantWait || (rep.DigestedBoardKept == 1) != tc.wantKept {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
				wantNoDupAnnotations(t, l, copyK)
				rerunWritesNothing(t, l, tc.opt)
			})
		}
	})
}

// relatedMatches reads both exact-role and cut-title groups for a related
// company without double-counting that company against NearDupRelatedMaxNames,
// deduplicates returned indices, and shares NearDupMaxCandidates across both.
func TestRelatedMatchesCutTitleIndex(t *testing.T) {
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)
	mk := func(k posting.Key, co, title string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Title: title}},
			company: looseCompany(co), role: roleTitle(title), tier: tierOf(k),
		}
	}
	recs := []*dupRec{
		mk(boardKey(t, "gh", "1"), "Acme", cut),
		mk(boardKey(t, "gh", "2"), "Acme", full),
		mk(boardKey(t, "gh", "3"), "Acme Labs", full),
		mk(boardKey(t, "hm", "1"), "Acme Systems", cut),
	}
	markCutTitles(recs, nil)
	if !recs[3].cutOK {
		t.Fatal("expected cutOK on Himalayas posting")
	}
	idx := buildRelIndex(recs)
	got, capped, skipped := relatedMatches(recs[3], 3, recs, idx)
	var js []int
	for _, m := range got {
		js = append(js, m.j)
	}
	if !reflect.DeepEqual(js, []int{0, 1, 2}) || capped || skipped {
		t.Fatalf("relatedMatches = %v capped %v skipped %v, want [0 1 2] false false", js, capped, skipped)
	}

	// Shared NearDupMaxCandidates across exact-role and cut-title groups:
	// exact-role matches (even indices 0,2,...,2*(half-1)) rank ahead of
	// cut-title matches (odd indices) under the unified priority tiers.
	var many []*dupRec
	half := NearDupMaxCandidates/2 + 5
	for i := range half {
		many = append(many, mk(boardKey(t, "gh", fmt.Sprintf("e%d", i)), "Acme", cut))
		many = append(many, mk(boardKey(t, "gh", fmt.Sprintf("c%d", i)), "Acme", full))
	}
	subj := mk(boardKey(t, "hm", "x"), "Acme Systems", cut)
	many = append(many, subj)
	markCutTitles(many, nil)
	got, capped, skipped = relatedMatches(subj, len(many)-1, many, buildRelIndex(many))
	if len(got) != NearDupMaxCandidates || !capped || skipped {
		t.Fatalf("shared cap: len=%d capped=%v skipped=%v", len(got), capped, skipped)
	}
	for k := range half {
		if got[k].j != 2*k {
			t.Fatalf("exact-role slot %d = %d, want %d", k, got[k].j, 2*k)
		}
	}
	for k := half; k < NearDupMaxCandidates; k++ {
		want := 2*(k-half) + 1
		if got[k].j != want {
			t.Fatalf("cut-title slot %d = %d, want %d", k, got[k].j, want)
		}
	}
}

func TestNearDupRelatedMatchesPrioritizesLocationBeforeCap(t *testing.T) {
	jd := words("duty", 100)
	const decoys = NearDupMaxCandidates + 5
	for _, tc := range []struct {
		name          string
		decoyLoc      string
		twinLoc       string
		copyLoc       string
		wantRelCapped int
	}{
		{"exact location twin past conflicting decoys", "Seattle, WA", "Austin, TX", "Austin, TX", 0},
		{"boardPlaceFit twin past conflicting decoys", "Seattle, WA", "Austin, TX; Denver, CO", "Austin, TX", 0},
		{"exact location ranks ahead of boardPlaceFit when capped", "Austin, TX; Denver, CO", "Austin, TX", "Austin, TX", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			for i := range decoys {
				ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), "Acme", "Software Engineer", tc.decoyLoc,
					words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
			}
			twin := ndPut(t, l, boardKey(t, "gh", "twin"), "Acme", "Software Engineer", tc.twinLoc, jd,
				t0.Add(time.Duration(decoys+1)*time.Second), posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Software Engineer", tc.copyLoc, jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.RelatedCapped != tc.wantRelCapped || rep.Duplicates != 1 || rep.CompanyWidened != 1 {
				t.Fatalf("report %+v, want RelatedCapped=%d Duplicates=1 CompanyWidened=1", rep, tc.wantRelCapped)
			}
			wantDuplicate(t, l, copyK, twin)
			if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardFit {
				t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardFit)
			}
		})
	}
}

// Same-company cross-board containment is symmetric and ratio-guarded on both
// sides: wrappers that satisfy NearDupContainMinWords and
// NearDupContainMinRatio fold in either direction, while short excerpts or
// boilerplate under the guards do not fold in either direction.
func TestNearDupCrossBoardContainment(t *testing.T) {
	jd := words("duty", 100)
	boiler := words("boiler", 40)
	for _, tc := range []struct {
		name     string
		descA    string
		descB    string
		wantFold bool
	}{
		{"later board wraps earlier", jd, words("wrapper", 60) + jd, true},
		{"earlier board wraps later", words("wrapper", 60) + jd, jd, true},
		{"later board short excerpt of earlier", words("duty", 900), words("duty", 130), false},
		{"earlier board short excerpt of later", words("duty", 130), words("duty", 900), false},
		{"short boilerplate in earlier", boiler, boiler + words("other", 300), false},
		{"short boilerplate in later", words("other", 300) + boiler, boiler, false},
		{"300-word earlier inside 1000-word later (ratio 0.3 < 0.4)", words("duty", 300), words("wrapper", 700) + words("duty", 300), false},
		{"400-word earlier inside 900-word later (ratio 0.44 >= 0.4)", words("duty", 400), words("wrapper", 500) + words("duty", 400), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Austin, TX", tc.descA, t0, posting.Digested)
			second := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.descB, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantFold {
				if rep.Duplicates != 0 || rep.TextWidened != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
				return
			}
			r := wantWidened(t, l, second, first, "text")
			if r.Annotations[AnnDupContainment] != "1.00" || rep.TextWidened != 1 {
				t.Fatalf("annotations %v report %+v", r.Annotations, rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// Same-company cross-board cut-title matching: a Himalayas title cut at 80
// runes (including inside an open bracket) folds onto a Dice full title, while
// an open or closed Dice posting with the cut title's own role blocks the fold,
// and two distinct full roles on Dice keep it separate.
func TestNearDupCrossBoardCutTitle(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	other := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2026"
	bracket := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
	engI := "Widget Platform Team, Rendering and Pipeline Tuning Groups - Software Engineer I"

	t.Run("cut title folds onto Dice full title", func(t *testing.T) {
		l := openLedger(t)
		dc := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
		hm := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cutTitle(t, full, 80), "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, hm, dc, "title")
		if rep.TitleWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})
	t.Run("cut inside bracket folds onto Dice full title", func(t *testing.T) {
		l := openLedger(t)
		dc := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", bracket, "Santa Clara, CA", jd, t0, posting.Digested)
		hm := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cutTitle(t, bracket, 80), "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, hm, dc, "title")
		if rep.TitleWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
	})
	t.Run("two distinct Dice full roles block cut-title fold", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "dc", "1"), "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "dc", "2"), "Acme", other, "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Digested)
		hm := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cutTitle(t, full, 80), "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, hm, posting.Digested)
	})
	t.Run("closed Dice posting with cut title's own role blocks fold onto Engineer II", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "dc", "1"), "Acme", engI+"I", "Santa Clara, CA", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "dc", "2"), "Acme", engI, "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Dead)
		hm := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", engI, "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, hm, posting.Digested)
	})
	t.Run("cross-board place + text + title widenings together", func(t *testing.T) {
		l := openLedger(t)
		dc := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", full, "Redmond, Washington, USA", jd, t0, posting.Digested)
		hm := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cutTitle(t, full, 80), "Washington, USA", words("wrapper", 60)+jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, hm, dc, "place,text,title")
		if rep.PlaceFitWidened != 1 || rep.TextWidened != 1 || rep.TitleWidened != 1 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
	})
}

// buildRelIndex stays restricted to tierEmployer survivors: job-board postings
// never enter relIndex and cross-board pairs with variant company spellings
// never match via relatedMatches.
func TestBuildRelIndexExcludesJobBoards(t *testing.T) {
	mk := func(k posting.Key, co, title string) *dupRec {
		return &dupRec{rec: ledger.Record{Key: k}, company: looseCompany(co), role: roleTitle(title), tier: tierOf(k)}
	}
	recs := []*dupRec{
		mk(boardKey(t, "hm", "1"), "Snap", "Engineer"),
		mk(boardKey(t, "dc", "1"), "Snapchat", "Engineer"),
	}
	idx := buildRelIndex(recs)
	if len(idx.groups) != 0 || len(idx.wide) != 0 {
		t.Fatalf("buildRelIndex indexed job-board records: groups=%d wide=%d", len(idx.groups), len(idx.wide))
	}
	if got, capped, skipped := relatedMatches(recs[1], 1, recs, idx); len(got) != 0 || capped || skipped {
		t.Fatalf("relatedMatches returned %v capped=%v skipped=%v for cross-board pair", got, capped, skipped)
	}
}

// A job-board repost with a preamble past textsim.DefaultMaxBytes still folds
// onto its employer twin when ineligible employers (same company, related
// company, or conflicting location) share preamble shingles, including when
// more than nearDupAgencyMaxCandidates conflicting-location employers match.
func TestNearDupAgencyFullTextProbeIgnoresIneligiblePreambleHits(t *testing.T) {
	jd := words("employerduty", 140)
	shared := words("sharedpreamble", 160)
	preamble := shared + words("agencypreamble", 450)
	decoyDesc := shared + words("decoybody", 450)
	if len(preamble) <= textsim.DefaultMaxBytes {
		t.Fatalf("preamble is %d bytes, want > %d", len(preamble), textsim.DefaultMaxBytes)
	}
	decoyFPs := streamBottomKShingles("", decoyDesc, textsim.DefaultMaxBytes, nearDupAgencyFingerprints, nil)
	queryFPs := agencyQueryFingerprints("", preamble+jd, textsim.DefaultMaxBytes)
	sharedFP := false
	for _, h := range decoyFPs {
		for _, q := range queryFPs {
			if h == q {
				sharedFP = true
				break
			}
		}
	}
	if !sharedFP {
		t.Fatal("fixture decoy and board preamble share no first-window agency fingerprint")
	}

	for _, tc := range []struct {
		name     string
		decoyCo  string
		decoyLoc string
		boardCo  string
	}{
		{"same-company employer shares preamble", "Apex Staffing Partners", "Austin, TX", "Apex Staffing Partners"},
		{"related-company employer shares preamble", "Apex Staffing", "Austin, TX", "Apex Staffing Partners"},
		{"placeConflict employer shares preamble", "Globex", "Seattle, WA", "Apex Staffing Partners"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "decoy"), tc.decoyCo, "Senior Software Engineer", tc.decoyLoc, decoyDesc, t0, posting.Digested)
			own := ndPut(t, l, boardKey(t, "gh", "own"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.boardCo, "Senior Software Engineer", "Austin, TX", preamble+jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
				t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
			}
			wantDuplicate(t, l, copyK, own)
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}

	t.Run("placeConflict employers above candidate cap do not crowd out twin", func(t *testing.T) {
		l := openLedger(t)
		var wrapped strings.Builder
		const distractors = nearDupAgencyMaxCandidates + 4
		for i := range distractors {
			seg := words(fmt.Sprintf("conflictseg%dw", i), 380)
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("d%d", i)), fmt.Sprintf("ConflictCo%d", i), "Senior Software Engineer", "Seattle, WA", seg, t0.Add(time.Duration(i)*time.Second), posting.Digested)
			wrapped.WriteString(seg)
		}
		own := ndPut(t, l, boardKey(t, "gh", "own"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0.Add(time.Hour), posting.Digested)
		wrapped.WriteString(jd)
		if wrapped.Len() <= textsim.DefaultMaxBytes {
			t.Fatalf("wrapped description is %d bytes, want > %d", wrapped.Len(), textsim.DefaultMaxBytes)
		}
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", wrapped.String(), t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// Distinct employers whose names share only a generic word (such as "global",
// "american", "capital", or a single generic token like "systems") must not
// fold into terminal Duplicate under related-company widening without
// corroborating employer evidence.
func TestNearDupGenericPrefixEmployersDoNotFoldWithoutEvidence(t *testing.T) {
	jd := words("commonroletemplate", 120)

	for _, tc := range []struct {
		name           string
		employer       string
		board          string
		sharedTemplate bool
	}{
		{
			name:           "Global Staffing vs Global Payments with shared template",
			employer:       "Global Payments",
			board:          "Global Staffing",
			sharedTemplate: true,
		},
		{
			name:     "Global Payments board vs Global Staffing employer",
			employer: "Global Staffing",
			board:    "Global Payments",
		},
		{
			name:     "American Express vs American Airlines",
			employer: "American Airlines",
			board:    "American Express",
		},
		{
			name:     "Capital Group vs Capital One",
			employer: "Capital One",
			board:    "Capital Group",
		},
		{
			name:     "single generic token Systems vs Acme Systems",
			employer: "Acme Systems",
			board:    "Systems",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), tc.employer, "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
			if tc.sharedTemplate {
				// A second distinct employer using the same template makes the
				// agency-index shingles ambiguous so staffing-name alone cannot
				// trigger an evidence-free agency fold.
				ndPut(t, l, boardKey(t, "gh", "2"), "Globex Labs", "Senior Software Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
			}
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.board, "Senior Software Engineer", "Austin, TX", jd, t1, posting.Digested)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.CompanyWidened != 0 || rep.AgencyFolds != 0 {
				t.Fatalf("report %+v, want Duplicates=0 CompanyWidened=0 AgencyFolds=0", rep)
			}
			wantStatus(t, l, own, posting.Digested)
			wantStatus(t, l, copyK, posting.Digested)
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}

	t.Run("relatedAgencyMatches rejects generic-prefix employer pairs", func(t *testing.T) {
		mk := func(k posting.Key, co string) *dupRec {
			const title = "Senior Software Engineer"
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: jd}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		recs := []*dupRec{
			mk(boardKey(t, "gh", "1"), "Global Payments"),
			mk(boardKey(t, "gh", "2"), "American Airlines"),
			mk(boardKey(t, "gh", "3"), "Capital One"),
			mk(boardKey(t, "dc", "1"), "Global Staffing"),
			mk(boardKey(t, "dc", "2"), "American Express"),
			mk(boardKey(t, "dc", "3"), "Capital Group"),
		}
		ix := newAgencyIndex(recs)
		if !ix.ensureRole(recs[3].role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		for _, bi := range []int{3, 4, 5} {
			recs[bi].subj = subjDigestedBoard
			got, ok := relatedAgencyMatches(recs[bi], bi, recs, ix, NearDupFullTextMaxBytes, nil, nil)
			if !ok {
				t.Fatalf("relatedAgencyMatches(%q) stopped unexpectedly", recs[bi].company)
			}
			if len(got) != 0 {
				t.Fatalf("relatedAgencyMatches(%q) = %v, want empty", recs[bi].company, got)
			}
		}
	})
}
