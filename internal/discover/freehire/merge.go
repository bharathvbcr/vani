package freehire

import (
	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// MaxSampleTitles bounds the titles a merged board carries as examples.
const MaxSampleTitles = discover.MaxSampleTitles

// MinMirrorShared is the fewest postings a board must share with another for
// Merge to call it a mirror of that board. One shared title and place is too
// little to say two boards are one employer's; JPMorgan's Oracle sites and
// Stone's two Greenhouse boards (live, 2026-11-11) shared three each.
const MinMirrorShared = discover.MinMirrorShared

// Hit is one search's results: the search text and the results it found that
// the caller kept.
type Hit struct {
	Search string
	Jobs   []Job
}

// MergedBoard is a board found by one or more searches.
type MergedBoard struct {
	Board    sources.Board
	Postings int
	Searches []string
	Titles   []string
	Evidence int
	Mirrors  []MirrorBoard
}

// MirrorBoard is a board Merge folded into another because every posting on
// it is on the other too.
type MirrorBoard struct {
	Board    sources.Board
	Postings int
	Shared   int
	Searches []string
}

// Merged is what several searches found together. Every distinct result lands
// in exactly one board, one mirror or one Unreadable group, so the board and
// mirror postings and the unreadable counts add up to Distinct.
type Merged struct {
	Boards     []MergedBoard
	Unreadable []Unreadable
	Distinct   int
	Repeated   int
	Mirrored   int
}

// Merge turns several searches' results into distinct candidate boards by
// delegating to the provider-agnostic discover.Merge.
func Merge(hits []Hit, evidence func(search string, j Job) int) Merged {
	dhits := make([]discover.ProfileHit, 0, len(hits))
	for _, h := range hits {
		ps := make([]discover.Posting, 0, len(h.Jobs))
		for _, j := range h.Jobs {
			ps = append(ps, jobToPosting(j))
		}
		dhits = append(dhits, discover.ProfileHit{Search: h.Search, Postings: ps})
	}
	var dev func(search string, p discover.Posting) int
	if evidence != nil {
		dev = func(search string, p discover.Posting) int {
			return evidence(search, Job{
				Source:     p.Source,
				ExternalID: p.ExternalID,
				URL:        p.URL,
				Title:      p.Title,
				Company:    p.Company,
				Location:   p.Location,
			})
		}
	}
	dm := discover.Merge(dhits, dev)
	out := Merged{
		Distinct: dm.Distinct,
		Repeated: dm.Repeated,
		Mirrored: dm.Mirrored,
	}
	for _, b := range dm.Boards {
		var mirrors []MirrorBoard
		for _, mr := range b.Mirrors {
			mirrors = append(mirrors, MirrorBoard{
				Board:    mr.Board,
				Postings: mr.Postings,
				Shared:   mr.Shared,
				Searches: mr.Searches,
			})
		}
		out.Boards = append(out.Boards, MergedBoard{
			Board:    b.Board,
			Postings: b.Postings,
			Searches: b.Searches,
			Titles:   b.Titles,
			Evidence: b.Evidence,
			Mirrors:  mirrors,
		})
	}
	for _, u := range dm.Unreadable {
		out.Unreadable = append(out.Unreadable, Unreadable{
			Source: u.Source,
			Reason: u.Reason,
			Count:  u.Count,
		})
	}
	return out
}

func jobToPosting(j Job) discover.Posting {
	return discover.Posting{
		Provider:   ProviderName,
		Source:     j.Source,
		ExternalID: j.ExternalID,
		URL:        j.URL,
		Title:      j.Title,
		Company:    j.Company,
		Location:   j.Location,
	}
}
