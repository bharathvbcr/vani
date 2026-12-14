package freehire

import (
	"context"
	"strings"

	"github.com/bharathvbcr/Vani/internal/discover"
)

// ProviderName is the discover.Provider identifier for freehire.me.
const ProviderName = "freehire"

// ProviderAttribution is the human-readable attribution for freehire.me.
const ProviderAttribution = "freehire.me (https://freehire.me)"

// Provider adapts Client to the discover.Provider interface.
type Provider struct {
	Client Client
}

// NewProvider returns a discover.Provider backed by c.
func NewProvider(c Client) Provider { return Provider{Client: c} }

func (Provider) Name() string        { return ProviderName }
func (Provider) Host() string        { return Host }
func (Provider) Attribution() string { return ProviderAttribution }

// Search runs q through Client.Search and converts the validated jobs into
// discover.ProviderResult candidates and unreadable counts.
func (p Provider) Search(ctx context.Context, q discover.Query) (discover.ProviderResult, error) {
	c := p.Client
	if q.Pages > 0 {
		c.Pages = q.Pages
	}
	fq := Query{
		Search:    q.Search,
		Country:   q.Country,
		WorkMode:  q.WorkMode,
		Seniority: q.Seniority,
	}
	res, err := c.Search(ctx, fq)
	if err != nil {
		return discover.ProviderResult{}, err
	}
	found := Boards(res.Jobs, strings.TrimSpace(q.Search))
	boards := make([]discover.Candidate, 0, len(found.Boards))
	for _, b := range found.Boards {
		boards = append(boards, discover.Candidate{
			Board:     b.Board,
			Postings:  b.Postings,
			Providers: []string{ProviderName},
		})
	}
	unreadable := make([]discover.Unreadable, 0, len(found.Unreadable))
	for _, u := range found.Unreadable {
		unreadable = append(unreadable, discover.Unreadable{
			Provider: ProviderName,
			Source:   u.Source,
			Reason:   u.Reason,
			Count:    u.Count,
		})
	}
	return discover.ProviderResult{
		Meta: discover.ProviderMeta{
			Name:        ProviderName,
			Host:        Host,
			Attribution: ProviderAttribution,
			Total:       res.Total,
			Fetched:     res.Fetched,
			Pages:       res.Pages,
			Skipped:     res.Skipped,
			Repeated:    res.Repeated,
			Capped:      res.Capped,
			Stopped:     res.Stopped,
		},
		Boards:     boards,
		Unreadable: unreadable,
	}, nil
}

// SearchPostings runs q through Client.Search and returns normalized
// discover.Posting records for profile-driven merging.
func (p Provider) SearchPostings(ctx context.Context, q discover.Query) (discover.PostingResult, error) {
	c := p.Client
	if q.Pages > 0 {
		c.Pages = q.Pages
	}
	fq := Query{
		Search:    q.Search,
		Country:   q.Country,
		WorkMode:  q.WorkMode,
		Seniority: q.Seniority,
	}
	res, err := c.Search(ctx, fq)
	if err != nil {
		return discover.PostingResult{}, err
	}
	postings := make([]discover.Posting, 0, len(res.Jobs))
	for _, j := range res.Jobs {
		postings = append(postings, jobToPosting(j))
	}
	return discover.PostingResult{
		Meta: discover.ProviderMeta{
			Name:        ProviderName,
			Host:        Host,
			Attribution: ProviderAttribution,
			Total:       res.Total,
			Fetched:     res.Fetched,
			Pages:       res.Pages,
			Skipped:     res.Skipped,
			Repeated:    res.Repeated,
			Capped:      res.Capped,
			Stopped:     res.Stopped,
		},
		Postings: postings,
	}, nil
}
