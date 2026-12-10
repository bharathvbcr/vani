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
		{"one generic token", "Systems", "Acme Systems"},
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
		{"unrelated company", "Globex", "Acme", "Engineer", "Austin, TX", jd},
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

// Widenings apply to board-onto-employer and cross-board (different ATS) pairs
// only: two employer postings, or two postings from the same job board, keep
// the strict rule.
func TestNearDupWideningsAreOnlyBoardOntoEmployer(t *testing.T) {
	jd := words("duty", 100)
	wrapped := words("wrapper", 80) + jd
	for _, tc := range []struct {
		name, kindA, kindB string
		coA, coB           string
		locA, locB         string
		descA, descB       string
	}{
		{"employer onto employer, related company", "gh", "gh", "Acme", "Acme Systems", "Austin, TX", "Austin, TX", jd, jd},
		{"employer onto employer, place written another way", "gh", "gh", "Acme", "Acme", "United States, Washington, Redmond", "Redmond, Washington, USA", jd, jd},
		{"employer onto employer, wrapped text", "gh", "gh", "Acme", "Acme", "Austin, TX", "Austin, TX", jd, wrapped},
		{"same job board (dc onto dc), related company", "dc", "dc", "Acme", "Acme Systems", "Austin, TX", "Austin, TX", jd, jd},
		{"same job board (dc onto dc), place written another way", "dc", "dc", "Acme", "Acme", "United States, Washington, Redmond", "Redmond, Washington, USA", jd, jd},
		{"same job board (dc onto dc), wrapped text", "dc", "dc", "Acme", "Acme", "Austin, TX", "Austin, TX", jd, wrapped},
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
		{"reversed order", "Redmond, Washington, USA", "United States, Washington, Redmond"},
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
		// A city named as its state, where the other side parsed no area: the
		// state's own name is not taken for the city, so the copy is kept apart.
		{"New York, New York, USA", "United States - NY New York", false},
		{"San Francisco, California, USA", "New York City", false},
		{"Hoboken, New Jersey, USA", "Jersey City, NJ", false},
		{"Sunnyvale, California, USA", "San Francisco, CA - US", false},
		{"Texas, USA", "Hawthorne, CA", false},
		{"Portland, Oregon, USA", "Portland, ME", false},
		{"New York, New York, USA", "Yorktown Heights, New York, United States", false},
		{"London, United Kingdom", "London, Ontario, Canada", false},
		{"Toronto, Canada", "Toronto, Ohio, USA", false},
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

// Cross-board pairs (different job boards) fold across all four widenings
// (company, place, text, title) and populate AnnDupMethod, AnnDupWidened, and
// AnnDupContainment.
func TestNearDupCrossBoardWideningsFold(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	bracket := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
	for _, tc := range []struct {
		name               string
		kindA, kindB       string
		coA, coB           string
		titleA, titleB     string
		locA, locB         string
		descA, descB       string
		wantWidened        string
		wantContainmentSet bool
	}{
		{"company", "hm", "dc", "Acme", "Acme Systems", "Engineer", "Engineer", "Austin, TX", "Austin, TX", jd, jd, "company", false},
		{"place", "hm", "dc", "Acme", "Acme", "Engineer", "Engineer", "United States, Washington, Redmond", "Redmond, Washington, USA", jd, jd, "place", false},
		{"text wrapped on later board", "hm", "dc", "Acme", "Acme", "Engineer", "Engineer", "Austin, TX", "Austin, TX", jd, words("wrapper", 60) + jd, "text", true},
		{"text wrapped on earlier board", "hm", "dc", "Acme", "Acme", "Engineer", "Engineer", "Austin, TX", "Austin, TX", words("wrapper", 60) + jd, jd, "text", true},
		{"cut title", "dc", "hm", "Acme", "Acme", full, cutTitle(t, full, 80), "Santa Clara, CA", "Santa Clara, CA", jd, jd, "title", false},
		{"cut title inside bracket", "dc", "hm", "Acme", "Acme", bracket, cutTitle(t, bracket, 80), "Santa Clara, CA", "Santa Clara, CA", jd, jd, "title", false},
		{"company, place, text combined", "hm", "dc", "Snap", "Snapchat", "Engineer", "Engineer", "Bellevue, Washington; Sunnyvale, California", "Washington, USA", jd, words("wrapper", 60) + jd, "company,place,text", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.kindA, "1"), tc.coA, tc.titleA, tc.locA, tc.descA, t0, posting.Digested)
			second := ndPut(t, l, boardKey(t, tc.kindB, "1"), tc.coB, tc.titleB, tc.locB, tc.descB, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			r := wantWidened(t, l, second, first, tc.wantWidened)
			if tc.wantContainmentSet && r.Annotations[AnnDupContainment] != "1.00" {
				t.Fatalf("containment %q, want 1.00", r.Annotations[AnnDupContainment])
			}
			if !tc.wantContainmentSet && r.Annotations[AnnDupContainment] != "" {
				t.Fatalf("unexpected containment %q", r.Annotations[AnnDupContainment])
			}
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// Adversarial cross-board cases: conflicting cities/states/countries,
// unrelated staffing agencies, short excerpts in either direction (symmetric
// NearDupContainMinRatio and NearDupContainMinWords), cut titles where another
// job board holds the cut title as a full role, and Protected/WorkedOn guards.
func TestNearDupCrossBoardAdversarialGuards(t *testing.T) {
	jd := words("duty", 100)
	t.Run("conflicting places and unrelated agencies stay separate", func(t *testing.T) {
		for _, tc := range []struct {
			name, coA, coB, locA, locB, descA, descB string
		}{
			{"different cities with related company", "Acme", "Acme Systems", "Austin, TX", "Seattle, WA", jd, jd},
			{"different states same city", "Acme", "Acme Systems", "Springfield, MO (HQ)", "Springfield, IL", jd, jd},
			{"different countries", "Acme", "Acme Systems", "Austin, TX", "Germany", jd, jd},
			{"unrelated staffing agency", "Apex Staffing", "Acme", "Austin, TX", "Austin, TX", jd, jd},
			// Symmetric containment ratio: 130 words < 0.4 * 900 words in EITHER direction.
			{"short excerpt on later board", "Acme", "Acme", "Austin, TX", "Austin, TX", words("duty", 900), words("duty", 130)},
			{"short excerpt on earlier board", "Acme", "Acme", "Austin, TX", "Austin, TX", words("duty", 130), words("duty", 900)},
			{"short boilerplate under NearDupContainMinWords on earlier board", "Acme", "Acme", "Austin, TX", "Austin, TX", words("boiler", 40), words("boiler", 40) + words("other", 300)},
			{"short boilerplate under NearDupContainMinWords on later board", "Acme", "Acme", "Austin, TX", "Austin, TX", words("boiler", 40) + words("other", 300), words("boiler", 40)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "hm", "1"), tc.coA, "Engineer", tc.locA, tc.descA, t0, posting.Digested)
				second := ndPut(t, l, boardKey(t, "dc", "1"), tc.coB, "Engineer", tc.locB, tc.descB, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
			})
		}
	})
	t.Run("cut title blocked when another board holds cut title as full role (open or closed)", func(t *testing.T) {
		engI := "Widget Platform Team, Rendering and Pipeline Tuning Groups - Software Engineer I"
		for _, st := range []posting.Status{posting.Digested, posting.Dead} {
			t.Run(string(st), func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "dc", "1"), "Acme", engI+"I", "Santa Clara, CA", jd, t0, posting.Digested)
				ndPut(t, l, boardKey(t, "dc", "2"), "Acme", engI, "Denver, CO", jd, t0.Add(time.Minute), st)
				copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", engI, "Santa Clara, CA", jd, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.TitleWidened != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})
	t.Run("Protected and WorkedOn keep digested board posting from cross-board fold", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opt  NearDupOptions
		}{
			{"Protected", NearDupOptions{Protected: func(k posting.Key) bool { return true }}},
			{"WorkedOn", NearDupOptions{WorkedOn: func(posting.Key, posting.Key) bool { return true }}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
				second := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Engineer", "Austin, TX", jd, t1, posting.Digested)
				rep := annotate(t, l, t1, tc.opt)
				if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
			})
		}
	})
}

// Regression test: noisy job-board company names must never widen or evict
// employer keys in relIndex or increase RelatedSkipped for employer-board pairs.
func TestNearDupNoisyBoardNamesDoNotAffectEmployerRelatedSkipped(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	// One employer posting for "Acme" and its Dice copy "Acme Systems".
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Engineer", "Austin, TX", jd, t1, posting.Digested)
	// Many noisy job-board postings sharing "Acme" and "Systems" words.
	for i := range NearDupRelatedMaxNames + 5 {
		ndPut(t, l, boardKey(t, "hm", fmt.Sprintf("n%d", i)), fmt.Sprintf("Acme Staffing%d Systems", i), "Engineer", "Boston, MA",
			words(fmt.Sprintf("noise%dw", i), 100), t0.Add(time.Duration(i+1)*time.Second), posting.Digested)
	}
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 0 {
		t.Fatalf("noisy job-board names increased RelatedSkipped: %+v", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	if rep.Duplicates != 1 || rep.CompanyWidened != 1 {
		t.Fatalf("report %+v", rep)
	}
}
