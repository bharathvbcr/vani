package srcutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// Starved boards. A board whose host was rate limited when its turn came (it
// got the 429, or the host's memory refused it) is left unchanged and retried
// the next run. If boards are always tried in the same order, the same boards
// on a shared host are the ones refused every run. The run records which
// boards were rate limited, and the next run tries them first, so the host's
// patience is spent on the boards that went without.
//
// The file says nothing about a posting: it only orders the next run.

const (
	starvedVer = 1
	// maxStarvedFile bounds the file read; maxStarvedBoards the boards kept;
	// maxStarvedKey one key's length in bytes.
	maxStarvedFile   = 1 << 20
	maxStarvedBoards = 4096
	maxStarvedKey    = 512
	// maxStarvedAge is how long a record the runs no longer refresh is kept.
	maxStarvedAge = 30 * 24 * time.Hour
)

type starvedDoc struct {
	Version int      `json:"version"`
	At      string   `json:"at"`
	Boards  []string `json:"boards"`
}

// LoadStarved reads the boards the last run left starved from path, in file
// order. It never fails a run: a missing file is none, and one that cannot be
// used (too big, not JSON, another version, older than maxStarvedAge) is none
// too, with a warning that says so. Keys that are empty, over maxStarvedKey, or
// beyond maxStarvedBoards are dropped.
func LoadStarved(path string, at time.Time) ([]string, string) {
	f, err := atomicfile.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("starved boards not read: %v", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxStarvedFile+1))
	if err != nil {
		return nil, fmt.Sprintf("starved boards not read: %v", err)
	}
	if len(raw) > maxStarvedFile {
		return nil, fmt.Sprintf("starved boards ignored: %s is over %d bytes", path, maxStarvedFile)
	}
	var doc starvedDoc
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != starvedVer {
		return nil, fmt.Sprintf("starved boards ignored: %s is not a version %d starved-boards file", path, starvedVer)
	}
	when, err := time.Parse(time.RFC3339, doc.At)
	if err != nil || at.Sub(when) > maxStarvedAge {
		return nil, "" // stale or unstamped: the boards it names have had their turn
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range doc.Boards {
		if k == "" || len(k) > maxStarvedKey || seen[k] || len(out) >= maxStarvedBoards {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out, ""
}

// SaveStarved writes keys (at most maxStarvedBoards, each at most maxStarvedKey
// bytes, each once) to path atomically, stamped at. An empty list is written as
// a file with no boards, so a stale or corrupt file is replaced.
func SaveStarved(path string, keys []string, at time.Time) error {
	doc := starvedDoc{Version: starvedVer, At: at.UTC().Format(time.RFC3339), Boards: []string{}}
	seen := map[string]bool{}
	for _, k := range keys {
		if k == "" || len(k) > maxStarvedKey || seen[k] || len(doc.Boards) >= maxStarvedBoards {
			continue
		}
		seen[k] = true
		doc.Boards = append(doc.Boards, k)
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("starved boards: %w", err)
	}
	if err := atomicfile.Write(path, append(raw, '\n')); err != nil {
		return fmt.Errorf("starved boards: %w", err)
	}
	return nil
}

// RotateStarved moves items whose key appears in starvedKeys to the front of
// the returned slice without mutating items.
//
// Fair rotation rules:
//   - Items belonging to a rate-limit family (familyOf(item) != "") are ordered
//     within their family by their rank in starvedKeys (longest-starved first),
//     so consecutive runs cycle fairly through every board behind a rolling-cap
//     edge rather than repeating the same front-of-watchlist boards.
//   - Independent items (familyOf(item) == "") keep their original relative
//     watchlist order.
//   - Starved items from different families (and independent items) are
//     interleaved round-robin at the front so a large block of starved boards
//     in one throttled family does not starve unrelated families.
//   - Non-starved items follow in their original order.
func RotateStarved[T any](items []T, starvedKeys []string, keyOf func(T) string, familyOf func(T) string) []T {
	if len(items) == 0 || len(starvedKeys) == 0 {
		return items
	}
	rank := make(map[string]int, len(starvedKeys))
	for _, k := range starvedKeys {
		if _, exists := rank[k]; !exists {
			rank[k] = len(rank)
		}
	}
	type rankedItem struct {
		item T
		rank int
		pos  int
	}
	groups := map[string][]rankedItem{}
	var groupOrder []string
	var rest []T
	hasFamilyStarved := false
	for pos, item := range items {
		k := keyOf(item)
		r, ok := rank[k]
		if !ok {
			rest = append(rest, item)
			continue
		}
		fam := ""
		if familyOf != nil {
			fam = familyOf(item)
		}
		if fam != "" {
			hasFamilyStarved = true
		}
		if _, seen := groups[fam]; !seen {
			groupOrder = append(groupOrder, fam)
		}
		groups[fam] = append(groups[fam], rankedItem{item: item, rank: r, pos: pos})
	}
	if len(groupOrder) == 0 {
		return items
	}
	if len(rest) == 0 && !hasFamilyStarved && len(groupOrder) == 1 {
		return items
	}
	for _, fam := range groupOrder {
		if fam == "" {
			// Independent hosts preserve watchlist order.
			continue
		}
		g := groups[fam]
		sort.SliceStable(g, func(i, j int) bool {
			if g[i].rank != g[j].rank {
				return g[i].rank < g[j].rank
			}
			return g[i].pos < g[j].pos
		})
		groups[fam] = g
	}
	out := make([]T, 0, len(items))
	idx := make([]int, len(groupOrder))
	remaining := len(items) - len(rest)
	for remaining > 0 {
		for gi, fam := range groupOrder {
			g := groups[fam]
			if idx[gi] < len(g) {
				out = append(out, g[idx[gi]].item)
				idx[gi]++
				remaining--
			}
		}
	}
	return append(out, rest...)
}
