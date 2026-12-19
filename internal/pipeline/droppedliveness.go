package pipeline

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A dropped posting is closed in the ledger (closed(posting.Dropped) is true),
// so ageAbsent never writes miss events on it: writing events would move
// LastEvent (which cmd/vani countsFor uses for daily drop counts), break
// KeepsStoredBody, and distort open-posting mass-absence denominators.
//
// DroppedLiveness tracks board absence for posting.Dropped records in a
// bounded sidecar JSON file beside the ledger, following the PendingReopens
// pattern (pendingreopen.go). Clean full listings increment a dropped
// posting's miss count; once omitted across MissesToDead listings spanning
// OrdinaryHold (without an unwitnessed gap over ClockWindow), the key is
// marked Absent and excluded from explore:dropped via VisibilityOptions.
// Any full listing that re-sights the key clears it immediately.

const (
	// DroppedLivenessFile is where the sidecar index is kept, under the state dir.
	DroppedLivenessFile = "liveness/dropped.json"
	// MaxDroppedLiveness bounds the number of tracked dropped keys.
	MaxDroppedLiveness = 40_000
	// maxDroppedLivenessBytes bounds the sidecar file read and write size.
	maxDroppedLivenessBytes = 16 << 20
	droppedLivenessVersion  = 1
)

// DroppedMiss records a dropped posting's consecutive absence from clean full
// board listings.
type DroppedMiss struct {
	FirstMissed time.Time `json:"first_missed"`
	LastMissed  time.Time `json:"last_missed"`
	Misses      int       `json:"misses"`
	Absent      bool      `json:"absent,omitempty"`
}

// DroppedLiveness is the bounded sidecar index of dropped postings omitted
// from their board's clean full listings, keyed by posting.Key.
type DroppedLiveness struct {
	Items   map[posting.Key]DroppedMiss
	changed bool
}

// NewDroppedLiveness returns an empty sidecar index.
func NewDroppedLiveness() *DroppedLiveness {
	return &DroppedLiveness{Items: map[posting.Key]DroppedMiss{}}
}

// Len reports how many dropped postings are currently tracked.
func (s *DroppedLiveness) Len() int {
	if s == nil {
		return 0
	}
	return len(s.Items)
}

// AbsentLen reports how many tracked dropped postings have exceeded their hold
// window and are marked absent.
func (s *DroppedLiveness) AbsentLen() int {
	if s == nil {
		return 0
	}
	n := 0
	for _, e := range s.Items {
		if e.Absent {
			n++
		}
	}
	return n
}

// Changed reports whether the index changed since it was loaded and needs saving.
func (s *DroppedLiveness) Changed() bool {
	return s != nil && s.changed
}

// AbsentSet returns the set of dropped posting keys marked absent, or nil when
// none are absent.
func (s *DroppedLiveness) AbsentSet() map[posting.Key]bool {
	if s == nil || len(s.Items) == 0 {
		return nil
	}
	var out map[posting.Key]bool
	for k, e := range s.Items {
		if e.Absent {
			if out == nil {
				out = map[posting.Key]bool{}
			}
			out[k] = true
		}
	}
	return out
}

// Sighted clears k from the absence index when a full listing shows it again.
func (s *DroppedLiveness) Sighted(k posting.Key) {
	if s == nil || len(s.Items) == 0 {
		return
	}
	if _, ok := s.Items[k]; ok {
		delete(s.Items, k)
		s.changed = true
	}
}

// ClearUnwatched removes tracked entries for boards that are no longer on the
// watchlist and returns how many were cleared.
func (s *DroppedLiveness) ClearUnwatched(watched func(posting.Key) bool) int {
	if s == nil || watched == nil {
		return 0
	}
	n := 0
	for k := range s.Items {
		if !watched(k) {
			delete(s.Items, k)
			n++
		}
	}
	if n > 0 {
		s.changed = true
	}
	return n
}

func (s *DroppedLiveness) pruneToCap() {
	if s == nil || len(s.Items) <= MaxDroppedLiveness {
		return
	}
	type entry struct {
		key   posting.Key
		first time.Time
		last  time.Time
	}
	all := make([]entry, 0, len(s.Items))
	for k, e := range s.Items {
		all = append(all, entry{key: k, first: e.FirstMissed, last: e.LastMissed})
	}
	slices.SortFunc(all, func(a, b entry) int {
		if c := a.last.Compare(b.last); c != 0 {
			return c
		}
		if c := a.first.Compare(b.first); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	drop := len(all) - MaxDroppedLiveness
	for i := 0; i < drop; i++ {
		delete(s.Items, all[i].key)
	}
	s.changed = true
}

// update reconciles dropped-role absence for one board after a full listing.
// Entries under prefix whose ledger record is no longer posting.Dropped are
// always pruned. New misses are recorded only on clean full listings
// (!frozen && !skipAbsence).
func (s *DroppedLiveness) update(l ledger.Ledger, prefix string, dropped []posting.Key, seen map[posting.Key]bool, now time.Time, frozen, skipAbsence bool) {
	if s == nil || prefix == "" {
		return
	}
	if s.Items == nil {
		s.Items = map[posting.Key]DroppedMiss{}
	}
	for k := range s.Items {
		if !strings.HasPrefix(string(k), prefix) {
			continue
		}
		if r, ok := l.Get(k); !ok || r.Status != posting.Dropped {
			delete(s.Items, k)
			s.changed = true
		}
	}
	if frozen || skipAbsence {
		return
	}
	nowUTC := now.UTC()
	aheadCut := nowUTC.Add(MaxStampAhead)
	for _, k := range dropped {
		if seen[k] {
			if _, ok := s.Items[k]; ok {
				delete(s.Items, k)
				s.changed = true
			}
			continue
		}
		r, ok := l.Get(k)
		if !ok || r.Status != posting.Dropped {
			continue
		}
		e, exists := s.Items[k]
		if exists && e.Absent {
			continue
		}
		preFirstSeen := !r.FirstSeen.IsZero() && !r.FirstSeen.After(aheadCut) && e.FirstMissed.Before(r.FirstSeen.Add(-MaxStampAhead))
		if !exists || e.FirstMissed.IsZero() || e.LastMissed.IsZero() || e.LastMissed.After(nowUTC) || e.FirstMissed.After(aheadCut) || preFirstSeen {
			s.Items[k] = DroppedMiss{
				FirstMissed: nowUTC,
				LastMissed:  nowUTC,
				Misses:      1,
			}
			s.changed = true
			continue
		}
		gap := nowUTC.Sub(e.LastMissed)
		e.Misses++
		e.LastMissed = nowUTC
		if e.Misses >= MissesToDead && !nowUTC.Before(e.FirstMissed.Add(OrdinaryHold)) && gap <= ClockWindow {
			e.Absent = true
		}
		s.Items[k] = e
		s.changed = true
	}
	s.pruneToCap()
}

type droppedLivenessFile struct {
	V       int                         `json:"v"`
	Updated time.Time                   `json:"updated"`
	Items   map[posting.Key]DroppedMiss `json:"items"`
}

// LoadDroppedLiveness reads the dropped-liveness sidecar at path. A missing
// file returns an empty index. An oversized, malformed, wrong-version, or
// invalid file returns an error so callers can fail safe without overwriting it.
func LoadDroppedLiveness(path string) (*DroppedLiveness, error) {
	f, err := atomicfile.OpenRead(path)
	if errors.Is(err, fs.ErrNotExist) {
		return NewDroppedLiveness(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("dropped liveness: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDroppedLivenessBytes+1))
	if err != nil {
		return nil, fmt.Errorf("dropped liveness: read: %w", err)
	}
	if len(raw) > maxDroppedLivenessBytes {
		return nil, fmt.Errorf("dropped liveness: %s is over %d bytes", path, maxDroppedLivenessBytes)
	}
	var df droppedLivenessFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&df); err != nil {
		return nil, fmt.Errorf("dropped liveness: %s: %w", path, err)
	}
	if df.V != droppedLivenessVersion {
		return nil, fmt.Errorf("dropped liveness: %s: version %d, want %d", path, df.V, droppedLivenessVersion)
	}
	if len(df.Items) > MaxDroppedLiveness {
		return nil, fmt.Errorf("dropped liveness: %s holds %d entries, over %d", path, len(df.Items), MaxDroppedLiveness)
	}
	s := NewDroppedLiveness()
	for k, e := range df.Items {
		if k.ATS() == "" || e.FirstMissed.IsZero() || e.LastMissed.IsZero() || e.Misses <= 0 {
			return nil, fmt.Errorf("dropped liveness: %s: entry %q is not readable", path, k)
		}
		s.Items[k] = e
	}
	return s, nil
}

// Save writes the dropped-liveness sidecar to path atomically.
func (s *DroppedLiveness) Save(path string, now time.Time) error {
	if s == nil {
		return nil
	}
	s.pruneToCap()
	items := s.Items
	if items == nil {
		items = map[posting.Key]DroppedMiss{}
	}
	for k, e := range items {
		if k.ATS() == "" || e.FirstMissed.IsZero() || e.LastMissed.IsZero() || e.Misses <= 0 {
			return fmt.Errorf("dropped liveness: entry %q is not writable", k)
		}
	}
	b, err := json.MarshalIndent(droppedLivenessFile{
		V:       droppedLivenessVersion,
		Updated: now.UTC(),
		Items:   items,
	}, "", " ")
	if err != nil {
		return fmt.Errorf("dropped liveness: encode: %w", err)
	}
	if len(b) > maxDroppedLivenessBytes {
		return fmt.Errorf("dropped liveness: encodes to %d bytes, over %d", len(b), maxDroppedLivenessBytes)
	}
	if err := atomicfile.Write(path, b); err != nil {
		return fmt.Errorf("dropped liveness: %w", err)
	}
	s.changed = false
	return nil
}
