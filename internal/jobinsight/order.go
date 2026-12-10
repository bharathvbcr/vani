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
// and the input indexes of the postings collapsed into it (same company and
// normalised title), in input order.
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
// company + normalised-title + normalised-location/remote duplicates collapse
// into the first one, which carries the others as Similar. Then at most
// perCompany rows of one company stay in the first window rows: the surplus is
// moved to just below the window, in order, never dropped. A perCompany or
// window below 1 means the defaults. It is pure: company, title and loc read
// the postings by input index (a nil loc treats every posting as unlocated).
func Diversify(n int, company, title func(i int) string, loc func(i int) (string, bool), perCompany, window int) []DiverseRow {
	if n <= 0 {
		return nil
	}
	if perCompany < 1 {
		perCompany = DiversityPerCompany
	}
	if window < 1 {
		window = DiversityWindow
	}
	type dupKey struct{ company, title, loc string }
	rows := make([]DiverseRow, 0, n)
	at := make(map[dupKey]int, n)
	for i := 0; i < n; i++ {
		var lk string
		if loc != nil {
			raw, remote := loc(i)
			lk = normLocation(raw, remote)
		}
		k := dupKey{companyKey(company(i)), normTitle(title(i)), lk}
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

// normTitle normalises a title with posting.NormTitle (preserving "++", "#" and
// ".NET") over at most maxNormTitle runes: a longer title is told apart by its
// start.
func normTitle(s string) string {
	const maxNormTitle = 200
	if len(s) > maxNormTitle {
		n := 0
		for i := range s {
			if n == maxNormTitle {
				s = s[:i]
				break
			}
			n++
		}
	}
	return posting.NormTitle(s)
}

// normLocation folds a posting's location and remote scope into a canonical key
// for duplicate grouping. Distinct places, remote flags, and remote scopes stay
// distinct while equivalent spellings collapse.
func normLocation(raw string, boardRemote bool) string {
	loc := location.Parse(raw, boardRemote)
	var out string
	if len(loc.Places) > 0 {
		ks := make([]string, 0, len(loc.Places))
		for _, pl := range loc.Places {
			ks = append(ks, location.NormArea(pl.Area)+"|"+pl.State+"|"+location.NormArea(pl.Region))
		}
		slices.Sort(ks)
		out = strings.Join(slices.Compact(ks), ";")
	} else if !loc.Remote {
		out = "text:" + location.NormArea(raw)
	}
	if loc.Remote {
		out = "remote:" + normRemoteScope(loc.RemoteScope) + "|" + out
	}
	return out
}

func normRemoteScope(scope string) string {
	if scope == "" {
		return ""
	}
	parts := strings.Split(scope, ",")
	ks := make([]string, 0, len(parts))
	for _, p := range parts {
		if k := location.NormArea(p); k != "" {
			ks = append(ks, k)
		}
	}
	slices.Sort(ks)
	return strings.Join(slices.Compact(ks), ",")
}
