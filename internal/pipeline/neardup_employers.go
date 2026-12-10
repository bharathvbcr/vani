package pipeline

import (
	"cmp"
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// EmployerDedupOptions configures FoldDigestedEmployers; the zero value is valid.
type EmployerDedupOptions struct {
	// Protected names postings that must never be demoted (the owner's marks).
	Protected func(posting.Key) bool
	// WorkedOn reports whether a digested employer copy the owner worked on
	// (marks, labels, manual triage, resumes, cover letters) must stay rather
	// than fold onto survivor. Nil protects nothing beyond Protected.
	WorkedOn func(copy, survivor posting.Key) bool
	// DryRun previews folds and mirror board overlaps without appending any
	// events to the ledger.
	DryRun bool
}

// BoardRef identifies an employer board by its ATS and board token.
type BoardRef struct {
	ATS   posting.ATS `json:"ats"`
	Token string      `json:"token"`
}

// MirrorBoardPair summarizes strict duplicate matches between two distinct
// employer boards (for example, ab:shield and ab:shieldai).
type MirrorBoardPair struct {
	// Keep is the board that survived more often (or has more digested
	// postings, tie-broken lexicographically).
	Keep BoardRef `json:"keep"`
	// Drop is the redundant mirror board suggested for removal.
	Drop BoardRef `json:"drop"`
	// Shared is the number of strict digested duplicate matches between the
	// two boards (including foldable and kept matches).
	Shared int `json:"shared"`
	// Folded is the number of those matches that are foldable (or were folded).
	Folded int `json:"folded"`
	// KeepTotal is the total number of open digested postings on Keep.
	KeepTotal int `json:"keep_total"`
	// DropTotal is the total number of open digested postings on Drop.
	DropTotal int `json:"drop_total"`
	// Overlap is Shared / min(KeepTotal, DropTotal), capped at 1.0.
	Overlap float64 `json:"overlap"`
}

// EmployerDedupReport describes what FoldDigestedEmployers found and wrote.
type EmployerDedupReport struct {
	// Records is the number of open employer postings indexed (non-empty
	// company and title).
	Records int
	// Subjects is the number of digested employer postings in Records.
	Subjects int
	// Examined is the number of Subjects evaluated (equals Subjects on
	// completion).
	Examined int
	// Compared is the number of candidate pairs scored by shingle Jaccard.
	Compared int
	// Skipped is the number of candidate pairs with a description under
	// NearDupMinWords.
	Skipped int
	// CandidatesCapped counts subjects whose title matches exceeded
	// NearDupMaxCandidates.
	CandidatesCapped int
	// Foldable is the number of digested employer postings that strictly match
	// a digested employer survivor and are not protected or worked on.
	Foldable int
	// Kept is the number of digested employer postings that strictly match a
	// digested employer survivor but were kept by Protected or WorkedOn.
	Kept int
	// Waiting is the number of digested employer postings that strictly match
	// an open non-digested employer posting ranked before them and no digested
	// employer survivor.
	Waiting int
	// Written is the number of ledger events appended (always 0 in DryRun).
	Written int
	// Shingled is the number of descriptions read and shingled.
	Shingled int
	// Mirrors lists distinct employer board pairs with strict digested
	// duplicate matches, sorted by Shared desc, Overlap desc, Keep asc, Drop asc.
	Mirrors []MirrorBoardPair
	// SetupTook and CompareTook record wall-clock durations of the setup and
	// comparison phases.
	SetupTook, CompareTook time.Duration
}

// boardOfKey extracts the employer board reference (ATS, token) from a posting
// key. Workday and Oracle HCM keys have the form "ats:tenant:site:id" and map
// to token "tenant/site" (the inverse of sources.Board.KeyPrefix). Other ATS
// keys have the form "ats:token:id". Fallback ("x:...") and malformed keys
// return ok=false.
func boardOfKey(k posting.Key) (BoardRef, bool) {
	ats := k.ATS()
	if ats == "" || ats == posting.Other {
		return BoardRef{}, false
	}
	rest := strings.TrimPrefix(string(k), string(ats)+":")
	switch ats {
	case posting.Workday, posting.OracleHCM:
		tenant, after, ok := strings.Cut(rest, ":")
		if !ok || tenant == "" {
			return BoardRef{}, false
		}
		site, id, ok := strings.Cut(after, ":")
		if !ok || site == "" || id == "" {
			return BoardRef{}, false
		}
		return BoardRef{ATS: ats, Token: tenant + "/" + site}, true
	default:
		tok, id, ok := strings.Cut(rest, ":")
		if !ok || tok == "" || id == "" {
			return BoardRef{}, false
		}
		return BoardRef{ATS: ats, Token: tok}, true
	}
}

func compareBoardRef(a, b BoardRef) int {
	return cmp.Or(cmp.Compare(a.ATS, b.ATS), cmp.Compare(a.Token, b.Token))
}

type mirrorKey struct {
	a, b BoardRef // canonical order: compareBoardRef(a, b) < 0
}

type mirrorAccum struct {
	shared   int
	folded   int
	demotedA int // times a posting on a matched a survivor on b
	demotedB int // times a posting on b matched a survivor on a
}

// FoldDigestedEmployers runs an unbounded, fold-only sweep over all open
// digested employer postings in led. It reuses nearDupRank, titleMatches,
// strict DupMethodShingle matching (same loose company, title overlap >=
// NearDupTitleMin, same roleTitle, same looseLocation, shingle Jaccard >=
// NearDupDuplicate), and duplicateEvent (with DuplicateFromKey = "digested" so
// reviveDuplicate restores a folded posting as Digested if its survivor closes).
//
// Unlike AnnotateNearDuplicates, it has no NearDupDeadline (respecting ctx
// cancellation instead), never writes dup.candidate_of or dup.sibling_of
// annotations, never invokes Similarity, and never applies job-board widenings.
// Every fold targets a posting.Digested employer survivor; postings protected
// by Protected or WorkedOn are kept, and postings whose only match is an open
// non-digested employer posting are counted in Waiting. Distinct employer
// board pairs that share strict digested duplicates are aggregated into
// report.Mirrors. Ledger writes are batched through appendBatched (skipped in
// DryRun).
func FoldDigestedEmployers(ctx context.Context, led ledger.Ledger, now time.Time, opt EmployerDedupOptions) (EmployerDedupReport, error) {
	var rep EmployerDedupReport
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	setupStart := time.Now()

	var raw []ledger.Record
	for _, r := range led.All() {
		if r.Posting.Company == "" || r.Posting.Title == "" {
			continue
		}
		if closed(r.Status) || tierOf(r.Key) != tierEmployer {
			continue
		}
		raw = append(raw, r)
	}

	recs := make([]*dupRec, len(raw))
	buildRec := func(i int) {
		r := raw[i]
		recs[i] = &dupRec{
			rec:     r,
			company: looseCompany(r.Posting.Company),
			title:   textsim.TokenSet(looseTitleWords(r.Posting.Title)),
			role:    roleTitle(r.Posting.Title),
			loc:     looseLocation(r.Posting),
			tier:    tierEmployer,
		}
	}
	if workers := min(runtime.GOMAXPROCS(0), 8, len(raw)); workers <= 1 || len(raw) < 32 {
		for i := range raw {
			buildRec(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(raw) {
						return
					}
					buildRec(i)
				}
			}()
		}
		wg.Wait()
	}

	slices.SortFunc(recs, nearDupRank)
	rep.Records = len(recs)

	boardTotals := map[BoardRef]int{}
	index := map[titleToken][]int{}
	for i, a := range recs {
		if a.rec.Status == posting.Digested {
			rep.Subjects++
			if br, ok := boardOfKey(a.rec.Key); ok {
				boardTotals[br]++
			}
		}
		if a.company == "" || len(a.title) == 0 {
			continue
		}
		for h := range a.title {
			index[titleToken{a.company, h}] = append(index[titleToken{a.company, h}], i)
		}
	}
	rep.SetupTook = time.Since(setupStart)
	if err := ctx.Err(); err != nil {
		return rep, err
	}

	compareStart := time.Now()
	demoted := make([]bool, len(recs))
	written := map[posting.Key]bool{}
	mirrors := map[mirrorKey]*mirrorAccum{}
	var evs []ledger.Event

	recordMirror := func(copyKey, survKey posting.Key, folded bool) {
		cb, cok := boardOfKey(copyKey)
		sb, sok := boardOfKey(survKey)
		if !cok || !sok || cb == sb {
			return
		}
		var mk mirrorKey
		copyIsA := compareBoardRef(cb, sb) < 0
		if copyIsA {
			mk = mirrorKey{a: cb, b: sb}
		} else {
			mk = mirrorKey{a: sb, b: cb}
		}
		acc := mirrors[mk]
		if acc == nil {
			acc = &mirrorAccum{}
			mirrors[mk] = acc
		}
		acc.shared++
		if folded {
			acc.folded++
		}
		if copyIsA {
			acc.demotedA++
		} else {
			acc.demotedB++
		}
	}

	// Evaluate in rank order (0..len-1): every candidate j returned by
	// titleMatches has j < i, so j's demoted status is already settled.
	for i, a := range recs {
		if err := ctx.Err(); err != nil {
			rep.CompareTook = time.Since(compareStart)
			return rep, err
		}
		if a.rec.Status != posting.Digested {
			continue
		}
		rep.Examined++
		if a.company == "" || len(a.title) == 0 {
			continue
		}
		cands, capped := titleMatches(a, i, recs, index)
		if capped {
			rep.CandidatesCapped++
		}
		var dup, shown dupMatch
		var haveDup, haveShown bool
		for _, tm := range cands {
			if demoted[tm.j] {
				continue
			}
			b := recs[tm.j]
			if a.role != b.role || a.loc != b.loc {
				continue
			}
			a.text()
			b.text()
			if a.shingle == nil || b.shingle == nil {
				rep.Skipped++
				continue
			}
			rep.Compared++
			score := textsim.Jaccard(a.shingle, b.shingle)
			if score < NearDupDuplicate {
				continue
			}
			m := dupMatch{j: tm.j, score: score}
			if !haveDup || m.j < dup.j {
				dup, haveDup = m, true
			}
			if b.rec.Status == posting.Digested && (!haveShown || m.j < shown.j) {
				shown, haveShown = m, true
			}
		}
		if !haveDup {
			continue
		}
		if !haveShown {
			rep.Waiting++
			continue
		}
		survivor := recs[shown.j]
		protected := (opt.Protected != nil && opt.Protected(a.rec.Key)) ||
			(opt.WorkedOn != nil && opt.WorkedOn(a.rec.Key, survivor.rec.Key))
		if protected {
			rep.Kept++
			recordMirror(a.rec.Key, survivor.rec.Key, false)
			continue
		}
		demoted[i] = true
		rep.Foldable++
		recordMirror(a.rec.Key, survivor.rec.Key, true)
		if !opt.DryRun && !written[a.rec.Key] {
			written[a.rec.Key] = true
			evs = append(evs, *duplicateEvent(now, a, survivor, shown))
		}
	}

	rep.CompareTook = time.Since(compareStart)
	for _, r := range recs {
		if r.read {
			rep.Shingled++
		}
	}

	if len(mirrors) > 0 {
		rep.Mirrors = make([]MirrorBoardPair, 0, len(mirrors))
		for mk, acc := range mirrors {
			keep, drop := mk.a, mk.b
			switch {
			case acc.demotedA > acc.demotedB:
				keep, drop = mk.b, mk.a
			case acc.demotedB > acc.demotedA:
				keep, drop = mk.a, mk.b
			case boardTotals[mk.b] > boardTotals[mk.a]:
				keep, drop = mk.b, mk.a
			}
			keepTotal, dropTotal := boardTotals[keep], boardTotals[drop]
			var overlap float64
			if denom := min(keepTotal, dropTotal); denom > 0 {
				overlap = min(1.0, float64(acc.shared)/float64(denom))
			}
			rep.Mirrors = append(rep.Mirrors, MirrorBoardPair{
				Keep:      keep,
				Drop:      drop,
				Shared:    acc.shared,
				Folded:    acc.folded,
				KeepTotal: keepTotal,
				DropTotal: dropTotal,
				Overlap:   overlap,
			})
		}
		slices.SortFunc(rep.Mirrors, func(x, y MirrorBoardPair) int {
			return cmp.Or(
				cmp.Compare(y.Shared, x.Shared),
				cmp.Compare(y.Overlap, x.Overlap),
				compareBoardRef(x.Keep, y.Keep),
				compareBoardRef(x.Drop, y.Drop),
			)
		})
	}

	if opt.DryRun || len(evs) == 0 {
		return rep, nil
	}
	n, err := appendBatched(ctx, led, evs)
	rep.Written = n
	return rep, err
}
