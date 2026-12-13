package main

import (
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// linkIndex is every record's stored links, normalised once, keyed for the
// three tiers matchPageURL matches a page on: exactly (url, else apply_url),
// as the posting an application sub-page belongs to, and as one Workday
// posting across its routes. It is built from the records' links and company
// names alone (nothing from the marks, the config or the descriptions), so one
// generation's index answers every find of that generation, whatever was
// marked since. A record is listed at most once per key, in record order.
type linkIndex struct {
	exact map[string][]exactRef
	// sub is the base of every link that was an application sub-page; plain
	// every link that was not (its own base).
	sub, plain map[string][]int32
	fold       map[string][]int32 // joburl.WorkdayPosting of every Workday link
	// company is each companyKey's records, for the row's company read.
	company map[string][]int32
}

// exactRef is a record whose link is a page exactly; apply: the apply_url is
// (and the url is not).
type exactRef struct {
	rec   int32
	apply bool
}

// pageHit is one record that claims a page, matched on the named link.
type pageHit struct {
	rec int32
	on  string
}

// newLinkIndex indexes recs (sorted by key, as a Snapshot holds them). A link
// that cannot be normalised matches nothing.
func newLinkIndex(recs []ledger.Record) *linkIndex {
	ix := &linkIndex{exact: map[string][]exactRef{}, sub: map[string][]int32{}, plain: map[string][]int32{},
		fold: map[string][]int32{}, company: map[string][]int32{}}
	for i := range recs {
		p := &recs[i].Posting
		rec := int32(i)
		ix.company[companyKey(p.Company)] = append(ix.company[companyKey(p.Company)], rec)
		nu, uerr := joburl.Normalize(p.URL)
		na, aerr := joburl.Normalize(p.ApplyURL)
		if uerr == nil {
			ix.exact[nu] = append(ix.exact[nu], exactRef{rec: rec})
		}
		if aerr == nil && (uerr != nil || na != nu) {
			ix.exact[na] = append(ix.exact[na], exactRef{rec: rec, apply: true})
		}
		for _, n := range [2]struct {
			link string
			ok   bool
		}{{nu, uerr == nil}, {na, aerr == nil}} {
			if !n.ok {
				continue
			}
			if b, isSub := joburl.ApplyBase(n.link); isSub {
				ix.sub[b] = appendOnce(ix.sub[b], rec)
			} else {
				ix.plain[n.link] = appendOnce(ix.plain[n.link], rec)
			}
			if f, ok := joburl.WorkdayPosting(n.link); ok {
				ix.fold[f] = appendOnce(ix.fold[f], rec)
			}
		}
	}
	return ix
}

// appendOnce appends rec unless it is already the last entry: records are
// indexed in order, so a record's second link under one key lands right
// after its first.
func appendOnce(s []int32, rec int32) []int32 {
	if n := len(s); n > 0 && s[n-1] == rec {
		return s
	}
	return append(s, rec)
}

// hits is every record that claims the normalised page on the first tier any
// record claims it on: its url or apply_url exactly; else, when the page or one
// of the record's links is an application sub-page, the two cut back to the
// same posting; else, for a Workday page, the same Workday posting.
func (ix *linkIndex) hits(page string) []pageHit {
	if ex := ix.exact[page]; len(ex) > 0 {
		out := make([]pageHit, len(ex))
		for i, x := range ex {
			out[i] = pageHit{rec: x.rec, on: matchedURL}
			if x.apply {
				out[i].on = matchedApplyURL
			}
		}
		return out
	}
	pageBase, pageIsSub := joburl.ApplyBase(page)
	if !pageIsSub {
		pageBase = page
	}
	// A sub-page link whose base is the page's base matches either way; a
	// plain link equal to the base matches only when the page is a sub-page
	// (when it is not, that link is the page, an exact match).
	base := ix.sub[pageBase]
	if pageIsSub {
		base = mergeRecs(base, ix.plain[pageBase])
	}
	if len(base) > 0 {
		return hitsOn(base, matchedBase)
	}
	if f, ok := joburl.WorkdayPosting(page); ok {
		return hitsOn(ix.fold[f], matchedPosting)
	}
	return nil
}

func hitsOn(recs []int32, on string) []pageHit {
	if len(recs) == 0 {
		return nil
	}
	out := make([]pageHit, len(recs))
	for i, r := range recs {
		out[i] = pageHit{rec: r, on: on}
	}
	return out
}

// mergeRecs is the sorted union of two sorted, duplicate-free record lists.
func mergeRecs(a, b []int32) []int32 {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	out := make([]int32, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] < b[j]:
			out = append(out, a[i])
			i++
		case a[i] > b[j]:
			out = append(out, b[j])
			j++
		default:
			out = append(out, a[i])
			i, j = i+1, j+1
		}
	}
	out = append(out, a[i:]...)
	return append(out, b[j:]...)
}

// matchPage is the reply to a find of the normalised page over recs (the
// records ix was built from): every claimant counted, a posting that is a
// duplicate of another counted only when nothing else claims the page, and
// more than one claimant no answer, since marking the wrong job is worse than
// not offering. m supplies the matched job's mark (nil: none).
func (ix *linkIndex) matchPage(recs []ledger.Record, torn bool, m map[posting.Key]marks.Entry, page string) jobFindJSON {
	out := jobFindJSON{URL: page, Torn: torn}
	hits := ix.hits(page)
	out.Matches = len(hits)
	var firm, dup []pageHit
	for _, h := range hits {
		if recs[h.rec].Status == posting.Duplicate {
			dup = append(dup, h)
		} else {
			firm = append(firm, h)
		}
	}
	cands := firm
	if len(cands) == 0 {
		cands = dup
	}
	switch {
	case len(cands) == 0:
	case len(cands) > 1:
		out.Ambiguous = true
	default:
		r := recs[cands[0].rec]
		out.Job = newJobRef(jobview.ToJob(r, m[r.Key]), cands[0].on)
	}
	return out
}

// matchPageURL matches the normalised page URL against every record of snap
// through a link index built for this one call (linkIndex.matchPage). A
// resident reader keeps the index between calls (jobsResident.findView).
func matchPageURL(snap ledger.Snapshot, m map[posting.Key]marks.Entry, page string) jobFindJSON {
	return newLinkIndex(snap.Records).matchPage(snap.Records, snap.Torn, m, page)
}

// matchLegacyWorkday resolves a pre-#366 Workday legacy posting key against
// every Workday posting in recs, deduplicating by distinct full posting key
// (joburl.WorkdayPosting). When exactly one distinct full posting key matches,
// out.PostingKey names it; when two or more match, out.Ambiguous is true and
// out.PostingKey is empty.
func matchLegacyWorkday(recs []ledger.Record, torn bool, page string) jobFindJSON {
	out := jobFindJSON{URL: page, Torn: torn}
	want, ok := joburl.WorkdayLegacyMatchKey(page)
	if !ok {
		return out
	}
	fullKeys := map[string]struct{}{}
	for i := range recs {
		p := &recs[i].Posting
		for _, raw := range [2]string{p.URL, p.ApplyURL} {
			if raw == "" {
				continue
			}
			norm, err := joburl.Normalize(raw)
			if err != nil {
				continue
			}
			leg, ok := joburl.WorkdayLegacyMatchKey(norm)
			if !ok || leg != want {
				continue
			}
			if full, ok := joburl.WorkdayPosting(norm); ok {
				fullKeys[full] = struct{}{}
			}
		}
	}
	out.Matches = len(fullKeys)
	switch len(fullKeys) {
	case 0:
	case 1:
		for k := range fullKeys {
			out.PostingKey = k
		}
	default:
		out.Ambiguous = true
	}
	return out
}
