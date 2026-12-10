package jobinsight

import (
	"cmp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// The one tie-break for every list Vani orders by Score: the digest, the
// `vani jobs` default and priority sorts, and the digest's Top open. A list
// led by priority breaks ties on relevance, then on the key; a list led by
// relevance breaks ties on priority, then on the key. Rank (DevPrism coverage)
// is not a tie-break: coverage is already a part of both numbers. Each
// function returns a negative number when a goes first.

// ComparePriority orders by Score (priority) desc, Relevance desc, key asc.
func ComparePriority(a, b Result, ka, kb string) int {
	if c := desc(a.Score, b.Score); c != 0 {
		return c
	}
	if c := desc(a.Relevance, b.Relevance); c != 0 {
		return c
	}
	return strings.Compare(ka, kb)
}

// CompareRelevance orders by Relevance desc, Score (priority) desc, key asc.
func CompareRelevance(a, b Result, ka, kb string) int {
	if c := desc(a.Relevance, b.Relevance); c != 0 {
		return c
	}
	if c := desc(a.Score, b.Score); c != 0 {
		return c
	}
	return strings.Compare(ka, kb)
}

// desc compares x and y larger-first. A NaN counts as equal to everything, so
// it falls through to the next key instead of making the order inconsistent.
func desc(x, y float64) int {
	if x != x || y != y {
		return 0
	}
	return cmp.Compare(y, x)
}

// DiverseRow is one row of a diversified list: the input index it stands for
// and the input indexes of the postings collapsed into it (same canonical
// company, language-preserving normalised title, and normalised location with
// remote mode), in input order.
type DiverseRow struct {
	Index   int
	Similar []int
}

// Diversification bounds for the lists a person reads from the top.
const (
	DiversityWindow     = 50
	DiversityPerCompany = 3
)

// Diversify shapes an already-ordered list of n postings for reading. Exact
// canonical-company + normalised-title + normalised-location/remote duplicates
// collapse into the first one, which carries the others as Similar. Then at
// most perCompany rows of one canonical company stay in the first window rows:
// the surplus is moved to just below the window, in order, never dropped. A
// perCompany or window below 1 means the defaults. It is pure: company, title,
// loc and remote read the postings by input index.
func Diversify(n int, company, title, loc func(i int) string, remote func(i int) bool, perCompany, window int) []DiverseRow {
	if n <= 0 {
		return nil
	}
	if perCompany < 1 {
		perCompany = DiversityPerCompany
	}
	if window < 1 {
		window = DiversityWindow
	}
	type dupKey struct{ company, title, location string }
	rows := make([]DiverseRow, 0, n)
	at := make(map[dupKey]int, n)
	for i := 0; i < n; i++ {
		var rawLoc string
		if loc != nil {
			rawLoc = loc(i)
		}
		var isRemote bool
		if remote != nil {
			isRemote = remote(i)
		}
		k := dupKey{companyKey(company(i)), normTitle(title(i)), normLocation(rawLoc, isRemote)}
		if j, ok := at[k]; ok {
			rows[j].Similar = append(rows[j].Similar, i)
			continue
		}
		at[k] = len(rows)
		rows = append(rows, DiverseRow{Index: i})
	}
	out := make([]DiverseRow, 0, len(rows))
	var deferred []DiverseRow
	perCo := map[string]int{}
	next := 0
	for ; next < len(rows) && len(out) < window; next++ {
		c := companyKey(company(rows[next].Index))
		if perCo[c] >= perCompany {
			deferred = append(deferred, rows[next])
			continue
		}
		perCo[c]++
		out = append(out, rows[next])
	}
	out = append(out, deferred...)
	return append(out, rows[next:]...)
}

// normTitle reuses posting.NormTitle (which preserves language tokens such as
// C++, C#, F#, and .NET) on at most maxNormTitle runes of s.
func normTitle(s string) string {
	const maxNormTitle = 200
	n := 0
	for i := range s {
		if n == maxNormTitle {
			s = s[:i]
			break
		}
		n++
	}
	return posting.NormTitle(s)
}

// normLocation folds a posting's location and remote mode into a comparable
// key so postings in different places or remote modes never collapse.
func normLocation(raw string, remote bool) string {
	loc := location.Parse(raw, remote)
	var out string
	if len(loc.Places) > 0 {
		ks := make([]string, 0, len(loc.Places))
		for _, pl := range loc.Places {
			ks = append(ks, location.NormArea(pl.Area)+"|"+pl.State+"|"+location.NormArea(pl.Region))
		}
		slices.Sort(ks)
		out = strings.Join(slices.Compact(ks), ";")
	} else if loc.Remote && loc.RemoteScope != "" {
		out = "scope:" + location.NormArea(loc.RemoteScope)
	} else {
		normRaw := location.NormArea(raw)
		if loc.Remote && (normRaw == "" || normRaw == "remote") {
			return "remote:"
		}
		out = "text:" + normRaw
	}
	if loc.Remote {
		if loc.RemoteScope != "" && len(loc.Places) > 0 {
			return "remote:" + location.NormArea(loc.RemoteScope) + ":" + out
		}
		return "remote:" + out
	}
	return out
}
