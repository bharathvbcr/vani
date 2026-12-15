package discover

import (
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestMergeMultiProviderCorroborationAndAttribution(t *testing.T) {
	hits := []SearchHit{
		{
			Search: "Inference",
			Postings: []Posting{
				{
					Provider:      "freehire",
					Source:        "greenhouse",
					ExternalID:    "acme:1",
					URL:           "https://boards.greenhouse.io/acme/jobs/1",
					Company:       "Acme",
					Title:         "Inference Engineer",
					Location:      "Remote, US",
					UseSourceSpec: true,
				},
				{
					Provider:   "himalayas",
					Source:     "himalayas",
					ExternalID: "h1",
					URL:        "https://www.amazon.jobs/en/jobs/1001/inference-engineer",
					Company:    "Amazon",
					Title:      "Inference Engineer",
					Location:   "United States",
					ExcludeATS: posting.Himalayas,
				},
				{
					Provider:   "remoteok",
					Source:     "remoteok",
					ExternalID: "r1",
					URL:        "https://remoteok.com/l/1",
					Company:    "Opaque",
					Title:      "Inference Engineer",
					ExcludeATS: posting.RemoteOK,
				},
			},
		},
		{
			Search: "Rust",
			Postings: []Posting{
				{
					Provider:   "himalayas",
					Source:     "himalayas",
					ExternalID: "h2",
					URL:        "https://boards.greenhouse.io/acme/jobs/2",
					Company:    "Acme",
					Title:      "Rust Inference Engineer",
					Location:   "Remote, US",
					ExcludeATS: posting.Himalayas,
				},
				{
					Provider:   "remoteok",
					Source:     "remoteok",
					ExternalID: "r2",
					URL:        "https://www.amazon.jobs/en/jobs/1002/rust-ml-engineer",
					Company:    "Amazon",
					Title:      "Rust ML Engineer",
					ExcludeATS: posting.RemoteOK,
				},
			},
		},
	}

	m := Merge(hits, func(search string, p Posting) int {
		if strings.Contains(p.Title, "Rust") {
			return 1
		}
		return 0
	})

	if m.Distinct != 5 || m.Repeated != 0 {
		t.Fatalf("distinct=%d repeated=%d, want 5, 0", m.Distinct, m.Repeated)
	}
	if len(m.Boards) != 2 {
		t.Fatalf("boards = %+v, want 2", m.Boards)
	}

	var acme, amz MergedBoard
	for _, b := range m.Boards {
		switch b.Board.ATS {
		case posting.Greenhouse:
			acme = b
		case posting.Amazon:
			amz = b
		}
	}
	if acme.Board.Token != "acme" || acme.Postings != 2 || !slices.Equal(acme.Searches, []string{"Inference", "Rust"}) ||
		!slices.Equal(acme.Providers, []string{"freehire", "himalayas"}) {
		t.Errorf("acme = %+v", acme)
	}
	if amz.Board.Token != "amazon" || amz.Postings != 2 || !slices.Equal(amz.Board.Searches, []string{"Inference", "Rust"}) ||
		!slices.Equal(amz.Providers, []string{"himalayas", "remoteok"}) {
		t.Errorf("amazon = %+v", amz)
	}
	if len(m.Unreadable) != 1 || m.Unreadable[0].Provider != "remoteok" || m.Unreadable[0].Count != 1 {
		t.Errorf("unreadable = %+v", m.Unreadable)
	}
}

func TestMergeFoldsMirrorsAcrossProvidersAndMergesProviders(t *testing.T) {
	hits := []SearchHit{
		{
			Search: "Inference",
			Postings: []Posting{
				{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:1", URL: "https://boards.greenhouse.io/stone/jobs/1", Company: "Stone", Title: "LLM Inference Engineer", Location: "Remote", UseSourceSpec: true},
				{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:2", URL: "https://boards.greenhouse.io/stone/jobs/2", Company: "Stone", Title: "Inference Platform Engineer", Location: "Remote", UseSourceSpec: true},
				{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:3", URL: "https://boards.greenhouse.io/stone/jobs/3", Company: "Stone", Title: "Inference SRE", Location: "Remote", UseSourceSpec: true},
				{Provider: "himalayas", Source: "himalayas", ExternalID: "j1", URL: "https://boards.greenhouse.io/jornada/jobs/71", Company: "Jornada", Title: "LLM Inference Engineer", Location: "Remote"},
				{Provider: "himalayas", Source: "himalayas", ExternalID: "j2", URL: "https://boards.greenhouse.io/jornada/jobs/72", Company: "Jornada", Title: "Inference Platform Engineer", Location: "Remote"},
			},
		},
	}

	m := Merge(hits, nil)
	if m.Mirrored != 1 || len(m.Boards) != 1 {
		t.Fatalf("mirrored=%d boards=%+v", m.Mirrored, m.Boards)
	}
	keeper := m.Boards[0]
	if keeper.Board.Token != "stone" || !slices.Equal(keeper.Providers, []string{"freehire", "himalayas"}) {
		t.Errorf("keeper = %+v, want stone with [freehire himalayas]", keeper)
	}
	if len(keeper.Mirrors) != 1 || keeper.Mirrors[0].Board.Token != "jornada" || !slices.Equal(keeper.Mirrors[0].Providers, []string{"himalayas"}) {
		t.Errorf("mirrors = %+v", keeper.Mirrors)
	}
}

// A board with a posting that has no title cannot be shown to list only what
// the other board lists, so it is not folded as a mirror; a fully titled
// subset still is.
func TestMergeDoesNotFoldABoardWithAnUntitledPosting(t *testing.T) {
	stone := []Posting{
		{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:1", URL: "https://boards.greenhouse.io/stone/jobs/1", Company: "Stone", Title: "LLM Inference Engineer", Location: "Remote", UseSourceSpec: true},
		{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:2", URL: "https://boards.greenhouse.io/stone/jobs/2", Company: "Stone", Title: "Inference Platform Engineer", Location: "Remote", UseSourceSpec: true},
		{Provider: "freehire", Source: "greenhouse", ExternalID: "stone:3", URL: "https://boards.greenhouse.io/stone/jobs/3", Company: "Stone", Title: "Inference SRE", Location: "Remote", UseSourceSpec: true},
	}
	other := []Posting{
		{Provider: "remoteok", Source: "remoteok", ExternalID: "o1", URL: "https://boards.greenhouse.io/other/jobs/71", Company: "Other", Title: "LLM Inference Engineer", Location: "Remote"},
		{Provider: "remoteok", Source: "remoteok", ExternalID: "o2", URL: "https://boards.greenhouse.io/other/jobs/72", Company: "Other", Title: "Inference Platform Engineer", Location: "Remote"},
	}
	untitled := Posting{Provider: "remoteok", Source: "remoteok", ExternalID: "o3", URL: "https://boards.greenhouse.io/other/jobs/73", Company: "Other", Title: "", Location: "Remote"}

	m := Merge([]SearchHit{{Search: "Inference", Postings: append(append(slices.Clone(stone), other...), untitled)}}, nil)
	if m.Mirrored != 0 || len(m.Boards) != 2 {
		t.Fatalf("with an untitled posting: mirrored=%d boards=%+v, want both boards kept", m.Mirrored, m.Boards)
	}

	m = Merge([]SearchHit{{Search: "Inference", Postings: append(slices.Clone(stone), other...)}}, nil)
	if m.Mirrored != 1 || len(m.Boards) != 1 {
		t.Fatalf("fully titled subset: mirrored=%d boards=%+v, want one fold", m.Mirrored, m.Boards)
	}
}
