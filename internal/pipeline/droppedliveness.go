package pipeline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// DroppedLiveness tracks board-verified absence for posting.Dropped records in
// a sidecar state file beside the ledger, following the PendingReopens pattern
// (pendingreopen.go).
//
// Dropped records are closed, so the ordinary absence pass (ageAbsent) skips
// them and never appends ledger events to them: moving LastEvent on dropped
// records would corrupt the daily "Dropped today" footer count (countsFor) and
// bloat the append-only ledger across tens of thousands of drops. Instead,
// clean full-board reconciliations update this sidecar store under the ledger
// lock; once a dropped record misses MissesToDead consecutive clean full
// listings spanning at least OrdinaryHold, it is marked Gone so
// SurfaceVisibility excludes it from Explore.
const (
	// DroppedLivenessFile is where dropped-liveness state is kept, under the
	// state dir.
	DroppedLivenessFile = "liveness/dropped.json"
	// MaxDroppedLiveness bounds the number of tracked dropped keys in the
	// sidecar file.
	MaxDroppedLiveness = 100_000
	// maxDroppedLivenessBytes bounds the file read and write size.
	maxDroppedLivenessBytes = 32 << 20
	droppedLivenessVersion  = 1
)

// DroppedMiss records a dropped posting's consecutive clean full-board misses.
type DroppedMiss struct {
	Misses      int       `json:"misses"`
	FirstMissed time.Time `json:"first_missed"`
	Gone        bool      `json:"gone,omitempty"`
}

// DroppedLiveness is the sidecar map of absent dropped postings by key.
type DroppedLiveness struct {
	Items   map[posting.Key]DroppedMiss
	changed bool
}

// NewDroppedLiveness returns an empty dropped-liveness store.
func NewDroppedLiveness() *DroppedLiveness {
	return &DroppedLiveness{Items: map[posting.Key]DroppedMiss{}}
}

// Changed reports whether the store was mutated since it was loaded or created.
func (d *DroppedLiveness) Changed() bool {
	return d != nil && d.changed
}

// Len returns how many dropped keys currently have recorded misses.
func (d *DroppedLiveness) Len() int {
	if d == nil {
		return 0
	}
	return len(d.Items)
}

// GoneLen returns how many dropped keys are marked absent-gone.
func (d *DroppedLiveness) GoneLen() int {
	if d == nil {
		return 0
	}
	n := 0
	for _, e := range d.Items {
		if e.Gone {
			n++
		}
	}
	return n
}

// AbsentKeys returns the read-only set of dropped keys confirmed absent-gone
// for VisibilityOptions.DroppedAbsent, or nil when none are absent.
func (d *DroppedLiveness) AbsentKeys() map[posting.Key]bool {
	if d == nil || len(d.Items) == 0 {
		return nil
	}
	var out map[posting.Key]bool
	for k, e := range d.Items {
		if e.Gone {
			if out == nil {
				out = map[posting.Key]bool{}
			}
			out[k] = true
		}
	}
	return out
}

// ClearUnwatched removes entries whose board is no longer on the watchlist.
// Returns how many entries were pruned.
func (d *DroppedLiveness) ClearUnwatched(watched func(posting.Key) bool) int {
	if d == nil || watched == nil {
		return 0
	}
	n := 0
	for k := range d.Items {
		if !watched(k) {
			delete(d.Items, k)
			n++
		}
	}
	if n > 0 {
		d.changed = true
	}
	return n
}

// reconcileBoard updates dropped-liveness state for one board after a clean
// full-board listing (full == true, short == shortNone, !clock.behind).
//
// Keys present in seen have any recorded misses cleared; absent posting.Dropped
// keys on the board increment their miss count and are marked Gone once they
// reach MissesToDead consecutive clean misses and OrdinaryHold since their
// first miss. Non-dropped keys with stale entries are cleaned up.
func (d *DroppedLiveness) reconcileBoard(boardKeys []posting.Key, info map[posting.Key]recInfo, seen map[posting.Key]bool, now time.Time) {
	if d == nil {
		return
	}
	if d.Items == nil {
		d.Items = map[posting.Key]DroppedMiss{}
	}
	nowUTC := now.UTC()
	for _, k := range boardKeys {
		if seen[k] {
			if _, ok := d.Items[k]; ok {
				delete(d.Items, k)
				d.changed = true
			}
			continue
		}
		if info[k].status != posting.Dropped {
			if _, ok := d.Items[k]; ok {
				delete(d.Items, k)
				d.changed = true
			}
			continue
		}
		e, exists := d.Items[k]
		if !exists {
			if len(d.Items) >= MaxDroppedLiveness {
				continue
			}
			d.Items[k] = DroppedMiss{Misses: 1, FirstMissed: nowUTC}
			d.changed = true
			continue
		}
		if e.Gone {
			continue
		}
		if e.FirstMissed.IsZero() || e.FirstMissed.After(nowUTC.Add(MaxStampAhead)) {
			// Unreadable or future-stamped first miss: restart the episode at
			// now so a previously ran-ahead clock cannot stall or accelerate
			// absence marking.
			d.Items[k] = DroppedMiss{Misses: 1, FirstMissed: nowUTC}
			d.changed = true
			continue
		}
		e.Misses++
		if e.Misses >= MissesToDead && !nowUTC.Before(e.FirstMissed.Add(OrdinaryHold)) {
			e.Gone = true
		}
		d.Items[k] = e
		d.changed = true
	}
}

type droppedLivenessFile struct {
	V       int                         `json:"v"`
	Updated time.Time                   `json:"updated"`
	Items   map[posting.Key]DroppedMiss `json:"items"`
}

// LoadDroppedLiveness reads the dropped-liveness store at path. A missing file
// is an empty store. Oversized, malformed, wrong-version, or unreadable files
// return an error so a corrupted store is never taken for empty and overwritten.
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
	d := NewDroppedLiveness()
	for k, e := range df.Items {
		if k.ATS() == "" || e.Misses <= 0 || e.FirstMissed.IsZero() || (e.Gone && e.Misses < MissesToDead) {
			return nil, fmt.Errorf("dropped liveness: %s: entry %q is not readable", path, k)
		}
		d.Items[k] = e
	}
	return d, nil
}

// Save writes the dropped-liveness store to path atomically.
func (d *DroppedLiveness) Save(path string, now time.Time) error {
	if d == nil {
		return fmt.Errorf("dropped liveness: nil store")
	}
	if len(d.Items) > MaxDroppedLiveness {
		return fmt.Errorf("dropped liveness: %d entries, over %d", len(d.Items), MaxDroppedLiveness)
	}
	for k, e := range d.Items {
		if k.ATS() == "" || e.Misses <= 0 || e.FirstMissed.IsZero() || (e.Gone && e.Misses < MissesToDead) {
			return fmt.Errorf("dropped liveness: entry %q is not writable", k)
		}
	}
	b, err := json.MarshalIndent(droppedLivenessFile{
		V:       droppedLivenessVersion,
		Updated: now.UTC(),
		Items:   d.Items,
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
	d.changed = false
	return nil
}
