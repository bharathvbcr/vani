package freehire

import (
	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// MaxSampleTitles bounds the titles a merged board carries as examples.
const MaxSampleTitles = discover.MaxSampleTitles

// MinMirrorShared is the fewest postings a board must share with another for
// Merge to call it a mirror of that board.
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

// Merged is what several searches found together.
type Merged struct {
	Boards             []MergedBoard
	Unreadable         []Unreadable
	Distinct, Repeated int
	Mirrored           int
}

// Merge turns several searches' results into distinct candidate boards by
// delegating to discover.Merge.
func Merge(hits []Hit, evidence func(search string, j Job) int) Merged {
	dhits := make([]discover.SearchHit, len(hits))
	for i, h := range hits {
		ps := make([]discover.Posting, len(h.Jobs))
		for j, job := range h.Jobs {
			ps[j] = job.toPosting()
		}
		dhits[i] = discover.SearchHit{Search: h.Search, Postings: ps}
	}
	var dev func(search string, p discover.Posting) int
	if evidence != nil {
		dev = func(search string, p discover.Posting) int {
			return evidence(search, Job{
				Source:     p.Source,
				ExternalID: p.ExternalID,
				URL:        p.URL,
				Company:    p.Company,
				Title:      p.Title,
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
	if len(dm.Boards) > 0 {
		out.Boards = make([]MergedBoard, len(dm.Boards))
		for i, mb := range dm.Boards {
			var ms []MirrorBoard
			if len(mb.Mirrors) > 0 {
				ms = make([]MirrorBoard, len(mb.Mirrors))
				for j, x := range mb.Mirrors {
					ms[j] = MirrorBoard{
						Board:    x.Board,
						Postings: x.Postings,
						Shared:   x.Shared,
						Searches: x.Searches,
					}
				}
			}
			out.Boards[i] = MergedBoard{
				Board:    mb.Board,
				Postings: mb.Postings,
				Searches: mb.Searches,
				Titles:   mb.Titles,
				Evidence: mb.Evidence,
				Mirrors:  ms,
			}
		}
	}
	if len(dm.Unreadable) > 0 {
		out.Unreadable = make([]Unreadable, len(dm.Unreadable))
		for i, u := range dm.Unreadable {
			out.Unreadable[i] = Unreadable{
				Source: u.Source,
				Reason: u.Reason,
				Count:  u.Count,
			}
		}
	}
	return out
}

func (j Job) toPosting() discover.Posting {
	return discover.Posting{
		Provider:      ProviderName,
		Source:        j.Source,
		ExternalID:    j.ExternalID,
		URL:           j.URL,
		Company:       j.Company,
		Title:         j.Title,
		Location:      j.Location,
		UseSourceSpec: true,
	}
}
