package jobview

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestKeptStatusMatchesPostingBrowsable(t *testing.T) {
	statuses := []posting.Status{
		posting.Discovered,
		posting.Live,
		posting.Triaged,
		posting.Unsure,
		posting.Scored,
		posting.Explained,
		posting.Digested,
		posting.Dead,
		posting.Duplicate,
		posting.Dropped,
		"",
		"unknown",
	}
	for _, st := range statuses {
		if got, want := KeptStatus(st), st.Browsable(); got != want {
			t.Errorf("KeptStatus(%q) = %v, want posting.Status.Browsable() = %v", st, got, want)
		}
	}
}
