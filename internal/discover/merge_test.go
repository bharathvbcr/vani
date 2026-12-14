package discover

import (
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestMergeMultiProviderCorroborationAndMirrors(t *testing.T) {
	hits := []ProfileHit{
		{
			Search: "Inference",
			Postings: []Posting{
				{
					Provider:   "freehire",
					Source:     "greenhouse",
					ExternalID: "acme:1",
					URL:        "https://boards.greenhouse.io/acme/jobs/1",
					Title:      "ML Inference Engineer",
					Company:    "Acme",
					Location:   "Remote",
				},
				{
					Provider:   "freehire",
					Source:     "greenhouse",
					ExternalID: "acme:2",
					URL:        "https://boards.greenhouse.io/acme/jobs/2",
					Title:      "LLM Systems Engineer",
					Company:    "Acme",
					Location:   "San Francisco",
				},
				{
					Provider:   "himalayas",
					Source:     "himalayas",
					ExternalID: "h1",
					URL:        "https://jobs.lever.co/acme-mirror/1",
					Title:      "ML Inference Engineer",
					Company:    "Acme Mirror",
					Location:   "Remote",
				},
				{
					Provider:   "himalayas",
					Source:     "himalayas",
					ExternalID: "h2",
					URL:        "https://jobs.lever.co/acme-mirror/2",
					Title:      "LLM Systems Engineer",
					Company:    "Acme Mirror",
					Location:   "San Francisco",
				},
				{
					Provider:   "freehire",
					Source:     "eightfold",
					ExternalID: "ef:1",
					URL:        "https://apply.careers.microsoft.com/careers?domain=microsoft.com&pid=1",
					Title:      "Inference Engineer",
					Company:    "Microsoft",
				},
			},
		},
		{
			Search: "Rust",
			Postings: []Posting{
				{
					Provider:   "himalayas",
					Source:     "himalayas",
					ExternalID: "h3",
					URL:        "https://boards.greenhouse.io/acme/jobs/3",
					Title:      "Rust Inference Engineer",
					Company:    "Acme",
					Location:   "Remote",
				},
				{
					Provider:   "remoteok",
					Source:     "remoteok",
					ExternalID: "r1",
					URL:        "https://remoteok.com/l/1",
					Title:      "Rust Engineer",
					Company:    "Opaque",
				},
			},
		},
	}

	m := Merge(hits, func(search string, p Posting) int {
		if search == "Rust" {
			return 1
		}
		return 0
	})

	if m.Mirrored != 1 {
		t.Fatalf("Mirrored = %d, want 1", m.Mirrored)
	}
	if len(m.Boards) != 2 {
		t.Fatalf("Boards = %+v, want 2 (acme + microsoft)", m.Boards)
	}
	acme := m.Boards[0]
	if acme.Board.ATS != posting.Greenhouse || acme.Board.Token != "acme" {
		t.Fatalf("top board = %+v, want gh/acme", acme.Board)
	}
	if !slices.Equal(acme.Searches, []string{"Inference", "Rust"}) {
		t.Errorf("acme.Searches = %v, want [Inference Rust]", acme.Searches)
	}
	if !slices.Equal(acme.Providers, []string{"freehire", "himalayas"}) {
		t.Errorf("acme.Providers = %v, want [freehire himalayas]", acme.Providers)
	}
	if len(acme.Mirrors) != 1 || acme.Mirrors[0].Board.ATS != posting.Lever || acme.Mirrors[0].Board.Token != "acme-mirror" {
		t.Errorf("acme.Mirrors = %+v, want lv/acme-mirror", acme.Mirrors)
	}

	ef := m.Boards[1]
	if ef.Board.ATS != posting.Eightfold || ef.Board.Token != "microsoft.com" || ef.Board.Search != "Inference" {
		t.Errorf("eightfold board = %+v, want ef/microsoft.com search=Inference", ef.Board)
	}

	if len(m.Unreadable) != 1 || m.Unreadable[0].Provider != "remoteok" || m.Unreadable[0].Count != 1 {
		t.Errorf("Unreadable = %+v, want 1 remoteok unreadable", m.Unreadable)
	}
}
