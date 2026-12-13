package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/resolve"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	urlUpgradesFile        = "url-upgrades.json"
	maxUpgradeQueueBytes   = 1 << 20
	maxUpgradeQueueEntries = 100
	maxUpgradeAttempts     = 3
	upgradeEntryTTL        = 7 * 24 * time.Hour
	upgradeRetryBackoff    = time.Hour
	maxUpgradesPerPass     = 5
	upgradePassTimeout     = 45 * time.Second
	upgradeLockWait        = 5 * time.Second
	upgradeLockRetry       = 10 * time.Millisecond
)

type urlUpgradeEntry struct {
	URL              string      `json:"url"`
	Company          string      `json:"company,omitempty"`
	ProvisionalToken string      `json:"provisional_token,omitempty"`
	ConsentHost      string      `json:"consent_host"`
	ExpectedATS      posting.ATS `json:"expected_ats,omitempty"`
	QueuedAt         time.Time   `json:"queued_at"`
	Attempts         int         `json:"attempts"`
	LastAttemptAt    time.Time   `json:"last_attempt_at,omitempty"`
	LastError        string      `json:"last_error,omitempty"`
}

type urlUpgradeQueue struct {
	Version int               `json:"version"`
	Entries []urlUpgradeEntry `json:"entries"`
}

type upgradePassReport struct {
	Processed    int
	Promoted     int
	Deduplicated int
	Deferred     int
	Expired      int
}

func isWorkableShortlink(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Port() != "" {
		return false
	}
	if strings.ToLower(u.Hostname()) != "apply.workable.com" {
		return false
	}
	segs := pathSegments(u.Path)
	return len(segs) >= 2 && segs[0] == "j" && segs[1] != ""
}

func urlUpgradesPath(stateDir string) string {
	return filepath.Join(stateDir, urlUpgradesFile)
}

func lockUpgradeQueue(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("url upgrade queue: mkdir: %w", err)
	}
	lockPath := path + ".lock"
	f, err := atomicfile.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("url upgrade queue: open lock: %w", err)
	}
	deadline := time.Now().Add(upgradeLockWait)
	for {
		err := filelock.TryLock(f, true)
		if err == nil {
			return func() { _ = filelock.Unlock(f); _ = f.Close() }, nil
		}
		if !errors.Is(err, filelock.ErrWouldBlock) {
			_ = f.Close()
			return nil, fmt.Errorf("url upgrade queue: lock: %w", err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, errors.New("url upgrade queue: lock busy")
		}
		time.Sleep(upgradeLockRetry)
	}
}

func readUpgradeQueueUnlocked(path string) (urlUpgradeQueue, error) {
	data, err := readBoundedFile(path, maxUpgradeQueueBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return urlUpgradeQueue{Version: 1}, nil
		}
		return urlUpgradeQueue{}, err
	}
	var q urlUpgradeQueue
	if err := json.Unmarshal(data, &q); err != nil {
		return urlUpgradeQueue{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if q.Version == 0 {
		q.Version = 1
	}
	return q, nil
}

func writeUpgradeQueueUnlocked(path string, q urlUpgradeQueue) error {
	if len(q.Entries) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	q.Version = 1
	data, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicfile.Write(path, data)
}

func upgradeEntryExpired(e urlUpgradeEntry, at time.Time) bool {
	if e.Attempts >= maxUpgradeAttempts {
		return true
	}
	if !e.QueuedAt.IsZero() && at.Sub(e.QueuedAt) >= upgradeEntryTTL {
		return true
	}
	return false
}

func upgradeEntryDue(e urlUpgradeEntry, at time.Time) bool {
	if upgradeEntryExpired(e, at) {
		return false
	}
	if !e.LastAttemptAt.IsZero() && at.Sub(e.LastAttemptAt) < upgradeRetryBackoff {
		return false
	}
	return true
}

func enqueueURLUpgrade(stateDir string, entry urlUpgradeEntry, at time.Time) error {
	entry.URL = strings.TrimSpace(entry.URL)
	entry.ConsentHost = strings.ToLower(strings.TrimSpace(entry.ConsentHost))
	if entry.URL == "" || entry.ConsentHost == "" {
		return errors.New("url upgrade queue: missing URL or consent host")
	}
	if entry.QueuedAt.IsZero() {
		entry.QueuedAt = at.UTC()
	}
	path := urlUpgradesPath(stateDir)
	unlock, err := lockUpgradeQueue(path)
	if err != nil {
		return err
	}
	defer unlock()

	q, err := readUpgradeQueueUnlocked(path)
	if err != nil {
		// Corrupted queue file: start fresh rather than blocking saves forever.
		q = urlUpgradeQueue{Version: 1}
	}

	kept := make([]urlUpgradeEntry, 0, len(q.Entries)+1)
	updated := false
	for _, cur := range q.Entries {
		if upgradeEntryExpired(cur, at) {
			continue
		}
		if cur.URL == entry.URL {
			if entry.Company != "" {
				cur.Company = entry.Company
			}
			if entry.ProvisionalToken != "" {
				cur.ProvisionalToken = entry.ProvisionalToken
			}
			if entry.ExpectedATS != "" {
				cur.ExpectedATS = entry.ExpectedATS
			}
			cur.ConsentHost = entry.ConsentHost
			kept = append(kept, cur)
			updated = true
			continue
		}
		kept = append(kept, cur)
	}
	if !updated {
		kept = append(kept, entry)
	}
	if len(kept) > maxUpgradeQueueEntries {
		kept = kept[len(kept)-maxUpgradeQueueEntries:]
	}
	q.Entries = kept
	return writeUpgradeQueueUnlocked(path, q)
}

// promotionHostsApproved verifies that promoting b will never silently add an
// unapproved third-party host to allowed_hosts outside the user's save-search
// consent scope. It strips any unapproved Icon or Domain host and rejects
// boards whose required fetch host is neither already allowed, the user's
// consentHost, nor a canonical vendor ATS host.
func promotionHostsApproved(allowedHosts []string, consentHost string, b sources.Board) (sources.Board, bool) {
	consentHost = strings.ToLower(strings.TrimSpace(consentHost))
	if !sources.SupportsSavedSearch(b.ATS) {
		return sources.Board{}, false
	}
	// Never silently add an unapproved third-party icon or logo domain host.
	if b.Icon != "" {
		ih := iconHost(b)
		if ih != "" && !egress.AllowsHost(allowedHosts, ih) && !strings.EqualFold(ih, consentHost) {
			b.Icon = ""
		}
	}
	if b.Domain != "" && !egress.AllowsHost(allowedHosts, b.Domain) && !strings.EqualFold(b.Domain, consentHost) {
		b.Domain = ""
	}
	hosts := config.BoardHosts(b)
	if len(hosts) == 0 {
		return sources.Board{}, false
	}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if egress.AllowsHost(allowedHosts, h) || strings.EqualFold(h, consentHost) {
			continue
		}
		if !isCanonicalVendorATSHost(b.ATS, h) {
			return sources.Board{}, false
		}
	}
	return b, true
}

func isCanonicalVendorATSHost(ats posting.ATS, host string) bool {
	spec, ok := sources.LookupSpec(ats)
	if !ok || !spec.SavedSearch {
		return false
	}
	switch ats {
	case posting.Workday:
		if _, ok := sources.WorkdayTenantHost(host); ok {
			return true
		}
		return sources.WorkdaySiteHost(host)
	case posting.OracleHCM:
		// Only standard Oracle Cloud hosts; custom vanity hosts require explicit consent.
		return strings.HasSuffix(host, ".oraclecloud.com")
	default:
		// All other SavedSearch ATSs use fixed vendor hosts or registered tenant suffixes.
		return true
	}
}

// processURLUpgrades resolves queued vanity URLs and Workable /j/ shortlinks in
// the background using the shared robots cache, HostThrottle, and
// redirect-checking egress client, promoting unambiguous native ATS boards via
// atomic updateConfig.
func (e *env) processURLUpgrades(ctx context.Context) upgradePassReport {
	var rep upgradePassReport
	path := urlUpgradesPath(e.stateDir)
	if _, err := os.Stat(path); err != nil {
		return rep
	}

	at := now().UTC()
	cfg, err := e.loadConfig()
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: url upgrades: load config: %v\n", err)
		return rep
	}
	if len(cfg.AllowedHosts) == 0 {
		return rep
	}

	// Snapshot due entries under lock without holding the lock across network I/O.
	unlock, err := lockUpgradeQueue(path)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: url upgrades: %v\n", err)
		return rep
	}
	q, err := readUpgradeQueueUnlocked(path)
	if err != nil {
		unlock()
		fmt.Fprintf(e.stderr, "vani: url upgrades: read queue: %v\n", err)
		return rep
	}
	var due []urlUpgradeEntry
	for _, entry := range q.Entries {
		if upgradeEntryExpired(entry, at) {
			rep.Expired++
			continue
		}
		if upgradeEntryDue(entry, at) && len(due) < maxUpgradesPerPass {
			due = append(due, entry)
		}
	}
	if len(due) == 0 && rep.Expired == 0 {
		unlock()
		return rep
	}
	// Prune already-expired entries immediately if nothing is due.
	if len(due) == 0 {
		kept := make([]urlUpgradeEntry, 0, len(q.Entries))
		for _, entry := range q.Entries {
			if !upgradeEntryExpired(entry, at) {
				kept = append(kept, entry)
			}
		}
		q.Entries = kept
		_ = writeUpgradeQueueUnlocked(path, q)
		unlock()
		return rep
	}
	unlock()

	doer, err := newResolveDoer(cfg.AllowedHosts)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: url upgrades: egress: %v\n", err)
		return rep
	}
	cooldownFile := filepath.Join(e.stateDir, "cooldown.json")
	warnf := func(f string, a ...any) { fmt.Fprintf(e.stderr, "vani: "+f+"\n", a...) }
	throttle, saveThrottle := openHostThrottle(cooldownFile, warnf)
	defer saveThrottle()

	passCtx, cancel := context.WithTimeout(ctx, upgradePassTimeout)
	defer cancel()
	passCtx = srcutil.WithHostThrottle(srcutil.WithRunRetryBudget(passCtx, srcutil.RunRetryBudget), throttle)
	passCtx = robots.WithCache(passCtx, robots.NewRobotsCache(robots.DefaultMaxCacheHosts, robots.DefaultMaxCacheBytes))

	type outcome struct {
		remove   bool
		attempts int
		lastErr  string
	}
	outcomes := make(map[string]outcome, len(due))

	for _, entry := range due {
		if passCtx.Err() != nil {
			break
		}
		rep.Processed++
		res, rerr := resolve.Resolve(passCtx, doer, entry.URL, resolve.Options{Active: true})
		if rerr != nil {
			if passCtx.Err() != nil && ctx.Err() != nil {
				break
			}
			attempts := entry.Attempts + 1
			outcomes[entry.URL] = outcome{
				remove:   attempts >= maxUpgradeAttempts,
				attempts: attempts,
				lastErr:  oneLine(rerr.Error(), 200),
			}
			if attempts >= maxUpgradeAttempts {
				rep.Expired++
			} else {
				rep.Deferred++
			}
			continue
		}

		// Filter to unambiguous saved-search-capable native ATS candidates.
		var eligible []sources.Board
		for _, c := range res.Boards {
			b := c.Board
			if !sources.SupportsSavedSearch(b.ATS) {
				continue
			}
			if entry.ExpectedATS != "" && b.ATS != entry.ExpectedATS {
				continue
			}
			if !slices.ContainsFunc(eligible, func(x sources.Board) bool { return sameBoard(x, b) }) {
				eligible = append(eligible, b)
			}
		}

		if len(eligible) > 1 {
			// Ambiguous: multiple native boards found; do not guess.
			outcomes[entry.URL] = outcome{remove: true}
			rep.Expired++
			continue
		}
		if len(eligible) == 0 {
			attempts := entry.Attempts + 1
			outcomes[entry.URL] = outcome{
				remove:   attempts >= maxUpgradeAttempts,
				attempts: attempts,
				lastErr:  "no saved-search-capable native board found",
			}
			if attempts >= maxUpgradeAttempts {
				rep.Expired++
			} else {
				rep.Deferred++
			}
			continue
		}

		cand := eligible[0]
		if strings.TrimSpace(cand.Company) == "" || strings.EqualFold(cand.Company, cand.Token) {
			if entry.Company != "" {
				cand.Company = entry.Company
			}
		}
		approved, ok := promotionHostsApproved(cfg.AllowedHosts, entry.ConsentHost, cand)
		if !ok {
			outcomes[entry.URL] = outcome{remove: true}
			rep.Expired++
			fmt.Fprintf(e.stderr, "vani: url upgrade for %s skipped: host outside save-search consent scope\n", entry.URL)
			continue
		}

		promoted, deduped, uerr := e.promoteBoard(approved, entry)
		if uerr != nil {
			attempts := entry.Attempts + 1
			outcomes[entry.URL] = outcome{
				remove:   attempts >= maxUpgradeAttempts,
				attempts: attempts,
				lastErr:  oneLine(uerr.Error(), 200),
			}
			if attempts >= maxUpgradeAttempts {
				rep.Expired++
			} else {
				rep.Deferred++
			}
			continue
		}
		if promoted {
			rep.Promoted++
		}
		if deduped {
			rep.Deduplicated++
		}
		outcomes[entry.URL] = outcome{remove: true}
	}

	// Re-lock and merge outcomes back into the queue so entries enqueued
	// concurrently while we ran resolution are preserved.
	unlock, err = lockUpgradeQueue(path)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: url upgrades: save lock: %v\n", err)
		return rep
	}
	defer unlock()
	latest, err := readUpgradeQueueUnlocked(path)
	if err != nil {
		return rep
	}
	kept := make([]urlUpgradeEntry, 0, len(latest.Entries))
	for _, entry := range latest.Entries {
		if out, ok := outcomes[entry.URL]; ok {
			if out.remove {
				continue
			}
			entry.Attempts = out.attempts
			entry.LastAttemptAt = at
			entry.LastError = out.lastErr
		}
		if upgradeEntryExpired(entry, at) {
			continue
		}
		kept = append(kept, entry)
	}
	latest.Entries = kept
	if err := writeUpgradeQueueUnlocked(path, latest); err != nil {
		fmt.Fprintf(e.stderr, "vani: url upgrades: write queue: %v\n", err)
	}
	return rep
}

func (e *env) promoteBoard(cand sources.Board, entry urlUpgradeEntry) (promoted bool, deduped bool, err error) {
	err = e.updateConfig(func(c *config.Config) error {
		// Re-check approval against the latest config's allowed_hosts under lock.
		approved, ok := promotionHostsApproved(c.AllowedHosts, entry.ConsentHost, cand)
		if !ok {
			return errors.New("host outside save-search consent scope")
		}
		// Remove provisional pg board if it is still present and matches entry.
		if entry.ProvisionalToken != "" {
			filtered := c.Watchlist[:0]
			for _, x := range c.Watchlist {
				if x.ATS == posting.Page && strings.EqualFold(x.Token, entry.ProvisionalToken) && x.URL == entry.URL {
					continue
				}
				filtered = append(filtered, x)
			}
			c.Watchlist = filtered
		}
		if slices.ContainsFunc(c.Watchlist, func(x sources.Board) bool { return sameBoard(x, approved) }) {
			deduped = true
			return nil
		}
		if aerr := addBoard(c, approved, true); aerr != nil {
			if errors.As(aerr, new(boardExistsError)) {
				deduped = true
				return nil
			}
			return aerr
		}
		promoted = true
		return nil
	})
	return promoted, deduped, err
}
