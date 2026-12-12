package srcutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

const (
	// maxCooldownFile bounds the cooldown file read. A file over it is treated
	// as corrupt: a real one is a few hundred bytes (maxThrottleHosts entries).
	maxCooldownFile = 64 << 10
	// maxCooldownAge is how long a cooldown the runs no longer refresh is kept.
	// A host that is never asked again (its board removed) must not stay on
	// file for good.
	maxCooldownAge = 30 * 24 * time.Hour
	// maxHostName bounds a host name on file (a DNS name is at most 253 bytes).
	maxHostName = 253
	cooldownVer = 2
)

type cooldownDoc struct {
	Version  int                        `json:"version"`
	Hosts    map[string]json.RawMessage `json:"hosts"`
	Families map[string]json.RawMessage `json:"families"`
}

// cooldownRec is one host on file. Until (the host's stated reopening time,
// HostCooldown.Until) is optional and omitted when there is none, so a file
// stays readable by a reader that knows only runs and last, and a file
// without it reads as before.
type cooldownRec struct {
	Runs  int    `json:"runs"`
	Last  string `json:"last"`
	Until string `json:"until,omitempty"`
}

// familyRec is one rate-limit family on file in cooldown.json v2: its
// circuit-breaker cooldown (runs, last, until) and its learned AIMD pace in
// milliseconds (pace_ms).
type familyRec struct {
	Runs   int    `json:"runs,omitempty"`
	Last   string `json:"last"`
	Until  string `json:"until,omitempty"`
	PaceMS int64  `json:"pace_ms,omitempty"`
}

// LoadEdgeState reads the host cooldowns and family states the last run left
// in path, transparently migrating a version 1 cooldown file into version 2's
// separate hosts and families maps. migrated is true when a version 1 file was
// loaded so the caller can persist the upgraded version 2 format. It never
// fails a run: a missing file is empty state, and an unusable file yields empty
// state with a warning.
func LoadEdgeState(path string, at time.Time) (EdgeState, bool, string) {
	out := EdgeState{
		Hosts:    map[string]HostCooldown{},
		Families: map[string]FamilyState{},
	}
	f, err := atomicfile.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, false, ""
	}
	if err != nil {
		return out, false, fmt.Sprintf("host cooldowns not read: %v", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCooldownFile+1))
	if err != nil {
		return out, false, fmt.Sprintf("host cooldowns not read: %v", err)
	}
	if len(raw) > maxCooldownFile {
		return out, false, fmt.Sprintf("host cooldowns ignored: %s is over %d bytes", path, maxCooldownFile)
	}
	var doc cooldownDoc
	if err := json.Unmarshal(raw, &doc); err != nil || (doc.Version != 1 && doc.Version != cooldownVer) {
		return out, false, fmt.Sprintf("host cooldowns ignored: %s is not a version 1 or %d cooldown file", path, cooldownVer)
	}
	migrated := doc.Version == 1
	dropped, badUntil := 0, 0
	for h, rm := range doc.Hosts {
		var r cooldownRec
		if json.Unmarshal(rm, &r) != nil || r.Runs < 1 || !validHost(h) {
			dropped++
			continue
		}
		last, perr := time.Parse(time.RFC3339, r.Last)
		if perr != nil {
			dropped++
			continue
		}
		var until time.Time
		if r.Until != "" {
			u, uerr := time.Parse(time.RFC3339, r.Until)
			if uerr != nil {
				badUntil++
			} else {
				until = boundStated(u, last, at) // against the stamp on file, before any rewrite below
			}
		}
		if last.After(at) {
			// The clock was set back: how long ago the 429 was cannot be told, so
			// the host's backoff window is read as just over and it is probed.
			last = at.Add(-probeGap(min(r.Runs, MaxCooldownRuns)))
		}
		if at.Sub(last) > maxCooldownAge {
			dropped++
			continue
		}
		hc := HostCooldown{Runs: min(r.Runs, MaxCooldownRuns), Last: last.UTC(), Until: until}
		if fam := RateFamily(h); fam != "" {
			// Migrate family-member host entries into the families section so
			// multi-tenant storms do not occupy independent host slots.
			migrated = true
			cur := out.Families[fam]
			merged := mergeHostCooldown(HostCooldown{Runs: cur.Runs, Last: cur.Last, Until: cur.Until}, hc)
			cur.Runs, cur.Last, cur.Until = merged.Runs, merged.Last, merged.Until
			out.Families[fam] = cur
			continue
		}
		out.Hosts[h] = hc
	}
	if doc.Version == cooldownVer {
		for fam, rm := range doc.Families {
			var r familyRec
			if json.Unmarshal(rm, &r) != nil || !isKnownFamily(fam) || r.Runs < 0 || r.PaceMS < 0 || (r.Runs == 0 && r.PaceMS == 0) {
				dropped++
				continue
			}
			last, perr := time.Parse(time.RFC3339, r.Last)
			if perr != nil {
				dropped++
				continue
			}
			var until time.Time
			if r.Until != "" {
				u, uerr := time.Parse(time.RFC3339, r.Until)
				if uerr != nil {
					badUntil++
				} else {
					until = boundStated(u, last, at)
				}
			}
			runs := min(r.Runs, MaxCooldownRuns)
			if last.After(at) {
				if runs >= 1 {
					last = at.Add(-probeGap(runs))
				} else {
					last = at
				}
			}
			if at.Sub(last) > maxCooldownAge {
				dropped++
				continue
			}
			var pace time.Duration
			if r.PaceMS > 0 {
				pace = min(max(time.Duration(r.PaceMS)*time.Millisecond, FamilyPaceEvery), maxFamilyPaceEvery)
			}
			cur := out.Families[fam]
			merged := mergeHostCooldown(HostCooldown{Runs: cur.Runs, Last: cur.Last, Until: cur.Until}, HostCooldown{Runs: runs, Last: last.UTC(), Until: until})
			cur.Runs, cur.Last, cur.Until = merged.Runs, merged.Last, merged.Until
			if pace > cur.Pace {
				cur.Pace = pace
			}
			out.Families[fam] = cur
		}
	}
	dropped += pruneCooldowns(out.Hosts)
	var warn []string
	if dropped > 0 {
		warn = append(warn, fmt.Sprintf("host cooldowns: %d unusable or surplus entries dropped from %s", dropped, path))
	}
	if badUntil > 0 {
		warn = append(warn, fmt.Sprintf("host cooldowns: %d unreadable until times ignored in %s", badUntil, path))
	}
	return out, migrated, strings.Join(warn, "; ")
}

// LoadCooldowns reads the host cooldowns the last run left in path (version 1
// or version 2). It delegates to LoadEdgeState and returns the independent
// host cooldowns and any warning.
func LoadCooldowns(path string, at time.Time) (map[string]HostCooldown, string) {
	state, _, warn := LoadEdgeState(path, at)
	return state.Hosts, warn
}

// validHost accepts what url.URL.Hostname returns for a request host,
// lower-cased: letters, digits, '.', '-', '_' and ':' (an IPv6 literal).
func validHost(h string) bool {
	if h == "" || len(h) > maxHostName || h != strings.ToLower(h) {
		return false
	}
	for _, r := range h {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' || r == ':') {
			return false
		}
	}
	return true
}

// pruneCooldowns keeps the maxThrottleHosts most recent entries of m and
// returns how many it removed. Ties go to the host name, so the choice is the
// same on every run.
func pruneCooldowns(m map[string]HostCooldown) int {
	if len(m) <= maxThrottleHosts {
		return 0
	}
	hosts := make([]string, 0, len(m))
	for h := range m {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		a, b := m[hosts[i]], m[hosts[j]]
		if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		return hosts[i] < hosts[j]
	})
	for _, h := range hosts[maxThrottleHosts:] {
		delete(m, h)
	}
	return len(hosts) - maxThrottleHosts
}

// SaveEdgeState writes state to path atomically in version 2 format with
// separate hosts and families sections. It writes at most the maxThrottleHosts
// most recent independent hosts and none older than maxCooldownAge. An empty
// state is written as a valid version 2 file with empty hosts and families
// objects so a corrupt file is replaced.
func SaveEdgeState(path string, state EdgeState, at time.Time) error {
	keepHosts := make(map[string]HostCooldown, len(state.Hosts))
	for h, c := range state.Hosts {
		if validHost(h) && RateFamily(h) == "" && c.Runs >= 1 && at.Sub(c.Last) <= maxCooldownAge {
			keepHosts[h] = HostCooldown{Runs: min(c.Runs, MaxCooldownRuns), Last: c.Last, Until: boundStated(c.Until, c.Last, at)}
		}
	}
	pruneCooldowns(keepHosts)
	doc := cooldownDoc{
		Version:  cooldownVer,
		Hosts:    make(map[string]json.RawMessage, len(keepHosts)),
		Families: make(map[string]json.RawMessage, len(state.Families)),
	}
	for h, c := range keepHosts {
		rec := cooldownRec{Runs: c.Runs, Last: c.Last.UTC().Format(time.RFC3339)}
		if !c.Until.IsZero() {
			rec.Until = c.Until.UTC().Format(time.RFC3339)
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("host cooldowns: %w", err)
		}
		doc.Hosts[h] = b
	}
	for fam, fs := range state.Families {
		if !isKnownFamily(fam) {
			continue
		}
		runs := min(max(fs.Runs, 0), MaxCooldownRuns)
		var pace time.Duration
		if fs.Pace > FamilyPaceEvery {
			pace = min(fs.Pace, maxFamilyPaceEvery)
		}
		if runs == 0 && pace == 0 {
			continue
		}
		last := fs.Last
		if last.IsZero() {
			last = at
		}
		if at.Sub(last) > maxCooldownAge {
			continue
		}
		rec := familyRec{
			Runs: runs,
			Last: last.UTC().Format(time.RFC3339),
		}
		if u := boundStated(fs.Until, last, at); !u.IsZero() {
			rec.Until = u.UTC().Format(time.RFC3339)
		}
		if pace > 0 {
			rec.PaceMS = int64(pace / time.Millisecond)
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("host cooldowns: %w", err)
		}
		doc.Families[fam] = b
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("host cooldowns: %w", err)
	}
	if err := atomicfile.Write(path, append(raw, '\n')); err != nil {
		return fmt.Errorf("host cooldowns: %w", err)
	}
	return nil
}

// SaveCooldowns writes m to path atomically in version 2 format. It delegates
// to SaveEdgeState with an empty families section.
func SaveCooldowns(path string, m map[string]HostCooldown, at time.Time) error {
	return SaveEdgeState(path, EdgeState{Hosts: m}, at)
}
