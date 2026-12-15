package pipeline

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// DedupReplayArchiveVersion is the schema version for sanitized multi-day
// deduplication replay archives.
const DedupReplayArchiveVersion = "dedup-replay.v1"

const (
	// MaxReplayArchiveBytes bounds the size of a replay archive loaded from disk.
	MaxReplayArchiveBytes = 16 << 20
	// MaxReplayDays bounds the number of day steps in one archive.
	MaxReplayDays = 365
	// MaxReplayPostings bounds the number of distinct postings exported.
	MaxReplayPostings = 10000
	// MaxReplayEvents bounds the total number of events in one archive.
	MaxReplayEvents = 50000
)

// replayEpoch is the deterministic base timestamp used when rebasing real
// ledger timestamps during sanitization so real calendar dates are not leaked.
var replayEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// DedupReplayArchive is a sanitized, deterministic multi-day ledger stream
// paired with ground-truth cluster labels for offline deduplication evaluation.
type DedupReplayArchive struct {
	Version     string               `json:"version"`
	Description string               `json:"description,omitempty"`
	Days        []ReplayDay          `json:"days"`
	GroundTruth []ReplayClusterLabel `json:"ground_truth"`
}

// ReplayDay is one chronological batch of ledger events followed by a
// near-duplicate pass at Now.
type ReplayDay struct {
	Day    int           `json:"day"`
	Now    time.Time     `json:"now"`
	Events []ReplayEvent `json:"events"`
}

// ReplayEvent is one sanitized ledger event in a ReplayDay.
type ReplayEvent struct {
	At        time.Time      `json:"at"`
	Key       posting.Key    `json:"key"`
	Status    posting.Status `json:"status"`
	Posting   *ReplayPosting `json:"posting,omitempty"`
	// DuplicateOf is set only for pre-existing wrong-way duplicate seed events
	// used to exercise RepairWrongWayFolds during replay.
	DuplicateOf posting.Key `json:"duplicate_of,omitempty"`
	// Protected, WorkedOn, and CarryOver carry anonymized boolean policy flags
	// equivalent to production NearDupOptions callbacks without leaking marks,
	// notes, labels, resumes, or letters.
	Protected bool `json:"protected,omitempty"`
	WorkedOn  bool `json:"worked_on,omitempty"`
	CarryOver bool `json:"carry_over,omitempty"`
}

// ReplayPosting carries only the non-private posting fields read by
// AnnotateNearDuplicates and RepairWrongWayFolds.
type ReplayPosting struct {
	ATS         posting.ATS `json:"ats"`
	Company     string      `json:"company"`
	Title       string      `json:"title"`
	Location    string      `json:"location,omitempty"`
	Remote      bool        `json:"remote,omitempty"`
	URL         string      `json:"url,omitempty"`
	ApplyURL    string      `json:"apply_url,omitempty"`
	Description string      `json:"description,omitempty"`
	SourceHost  string      `json:"source_host,omitempty"`
	PostedAt    time.Time   `json:"posted_at,omitzero"`
	SeenAt      time.Time   `json:"seen_at,omitzero"`
}

// ReplayClusterLabel is the ground-truth cluster assignment for one anonymized
// posting key.
type ReplayClusterLabel struct {
	Key         posting.Key `json:"key"`
	ClusterID   string      `json:"cluster_id"`
	SurvivorKey posting.Key `json:"survivor_key,omitempty"`
	Category    string      `json:"category"`
	Note        string      `json:"note,omitempty"`
}

// ReplayLabelOverride allows callers of SanitizeLedgerForReplay to attach
// curated ground-truth labels to specific original posting keys.
type ReplayLabelOverride struct {
	ClusterID   string
	SurvivorKey posting.Key
	Category    string
	Note        string
}

// SanitizeReplayOptions configures SanitizeLedgerForReplay.
type SanitizeReplayOptions struct {
	// Salt keys deterministic anonymization hashes (default "vani-dedup-replay-v1").
	Salt string
	// Description is an optional non-PII summary written to the archive header.
	Description string
	// MaxDays limits exported day buckets (0 = MaxReplayDays).
	MaxDays int
	// MaxPostings limits distinct postings exported (0 = MaxReplayPostings).
	MaxPostings int
	// AnonymizeCompanies replaces company names with deterministic synthetic
	// names while preserving staffing-agency suffixes and related-company
	// relationships.
	AnonymizeCompanies bool
	// Protected, WorkedOn, and CarryOver supply boolean policy flags by original
	// posting key without leaking underlying marks, notes, resumes, or letters.
	Protected map[posting.Key]bool
	WorkedOn  map[posting.Key]bool
	CarryOver map[posting.Key]bool
	// Labels supplies optional ground-truth overrides by original posting key.
	Labels map[posting.Key]ReplayLabelOverride
}

var (
	piiEmailRe = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	piiPhoneRe = regexp.MustCompile(`\b(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}\b`)
	piiPathRe  = regexp.MustCompile(`(?:/Users/[^\s,;)]+|/home/[^\s,;)]+|[A-Za-z]:\\Users\\[^\s,;)]+)`)
	piiTokenRe = regexp.MustCompile(`(?i)\b(?:sk-[a-z0-9_\-]{12,}|ghp_[a-z0-9]{20,}|bearer\s+[a-z0-9._\-]{16,})\b`)
	piiURLRe   = regexp.MustCompile(`https?://[^\s)]+`)
)

// sanitizeText strips PII patterns (emails, phones, user home paths, tokens,
// inline URLs) and invalid UTF-8 from free text.
func sanitizeText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	s = piiEmailRe.ReplaceAllString(s, "[redacted-email]")
	s = piiPhoneRe.ReplaceAllString(s, "[redacted-phone]")
	s = piiPathRe.ReplaceAllString(s, "[redacted-path]")
	s = piiTokenRe.ReplaceAllString(s, "[redacted-token]")
	s = piiURLRe.ReplaceAllString(s, "[redacted-url]")
	return s
}

func shortHash(salt, domain, value string, nBytes int) string {
	h := sha256.New()
	h.Write([]byte(salt))
	h.Write([]byte{0})
	h.Write([]byte(domain))
	h.Write([]byte{0})
	h.Write([]byte(value))
	sum := h.Sum(nil)
	if nBytes > len(sum) {
		nBytes = len(sum)
	}
	return hex.EncodeToString(sum[:nBytes])
}

type replaySanitizer struct {
	salt        string
	anonCompany bool
	keyMap      map[posting.Key]posting.Key
	boardMap    map[atsBoard]string
	companyMap  map[string]string // looseCompany -> anonymized company
}

func newReplaySanitizer(salt string, anonCompany bool) *replaySanitizer {
	if salt == "" {
		salt = "vani-dedup-replay-v1"
	}
	return &replaySanitizer{
		salt:        salt,
		anonCompany: anonCompany,
		keyMap:      map[posting.Key]posting.Key{},
		boardMap:    map[atsBoard]string{},
		companyMap:  map[string]string{},
	}
}

func (s *replaySanitizer) anonymizeKey(k posting.Key, sourceHost string) posting.Key {
	if anon, ok := s.keyMap[k]; ok {
		return anon
	}
	raw := string(k)
	parts := strings.Split(raw, ":")
	ats := k.ATS()
	if len(parts) < 2 || ats == "" {
		anon := posting.Key("x:p" + shortHash(s.salt, "key", raw, 6))
		s.keyMap[k] = anon
		return anon
	}
	pid := "p" + shortHash(s.salt, "key", raw, 5)
	var anon posting.Key
	switch ats {
	case posting.Dice, posting.Himalayas, posting.RemoteOK, posting.ZipRecruiter, posting.Adzuna:
		// Multi-employer job boards keep their public board token so tierOfPosting
		// and titleCutRunes behave identically to production.
		tok := strings.ToLower(parts[1])
		if tok == "" {
			tok = string(ats)
		}
		anon = posting.Key(string(ats) + ":" + tok + ":" + pid)
	case posting.Workday, posting.OracleHCM:
		tenant := "t" + shortHash(s.salt, "tenant", string(ats)+":"+parts[1], 3)
		sitePart := "site"
		if len(parts) >= 3 && parts[2] != "" {
			sitePart = "s" + shortHash(s.salt, "site", string(ats)+":"+parts[1]+":"+parts[2], 2)
		}
		if ab, ok := atsBoardFromKey(k); ok {
			s.boardMap[ab] = tenant + "/" + sitePart
		}
		anon = posting.Key(string(ats) + ":" + tenant + ":" + sitePart + ":" + pid)
	case posting.Page:
		// Preserve aggregator scrape suffix so tierOfPosting still classifies
		// scraped aggregator pages as job boards.
		tok := strings.ToLower(parts[1])
		if posting.SourceOfPosting(k, sourceHost).Name != "" {
			if strings.HasSuffix(tok, posting.ScrapeSuffix) {
				anon = posting.Key(string(ats) + ":" + tok + ":" + pid)
			} else {
				anon = posting.Key(string(ats) + ":board" + posting.ScrapeSuffix + ":" + pid)
			}
		} else {
			board := "b" + shortHash(s.salt, "board", string(ats)+":"+tok, 3)
			anon = posting.Key(string(ats) + ":" + board + ":" + pid)
		}
	default:
		board := "b" + shortHash(s.salt, "board", string(ats)+":"+parts[1], 3)
		if ab, ok := atsBoardFromKey(k); ok {
			s.boardMap[ab] = board
		}
		anon = posting.Key(string(ats) + ":" + board + ":" + pid)
	}
	s.keyMap[k] = anon
	return anon
}

func (s *replaySanitizer) anonymizeCompany(company string) string {
	company = strings.TrimSpace(sanitizeText(company))
	if company == "" || !s.anonCompany {
		return company
	}
	lc := looseCompany(company)
	if lc == "" {
		return "Employer-" + shortHash(s.salt, "co", company, 3)
	}
	if mapped, ok := s.companyMap[lc]; ok {
		return mapped
	}
	tag := strings.ToUpper(shortHash(s.salt, "co", lc, 3))
	var out string
	if isStaffingCompany(lc) {
		out = "Agency" + tag + " Staffing"
	} else {
		out = "Employer" + tag
	}
	s.companyMap[lc] = out
	return out
}

func (s *replaySanitizer) anonymizeURL(raw string, anonKey posting.Key) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if ab, ok := atsBoardFromURL(raw); ok {
		tok := s.boardMap[ab]
		if tok == "" {
			if ab.ats == posting.Workday {
				tok = "t" + shortHash(s.salt, "tenant", string(ab.ats)+":"+ab.token, 3) + "/s" + shortHash(s.salt, "site", ab.token, 2)
			} else {
				tok = "b" + shortHash(s.salt, "board", string(ab.ats)+":"+ab.token, 3)
			}
			s.boardMap[ab] = tok
		}
		pid := shortHash(s.salt, "url", string(anonKey), 4)
		switch ab.ats {
		case posting.Greenhouse:
			return "https://boards.greenhouse.io/" + tok + "/jobs/" + pid
		case posting.Lever:
			return "https://jobs.lever.co/" + tok + "/" + pid
		case posting.Ashby:
			return "https://jobs.ashbyhq.com/" + tok + "/" + pid
		case posting.SmartRecruiters:
			return "https://jobs.smartrecruiters.com/" + tok + "/" + pid
		case posting.Workable:
			return "https://apply.workable.com/" + tok + "/j/" + pid
		case posting.Gem:
			return "https://jobs.gem.com/" + tok + "/" + pid
		case posting.Rippling:
			return "https://ats.rippling.com/" + tok + "/jobs/" + pid
		case posting.Jobvite:
			return "https://jobs.jobvite.com/" + tok + "/job/" + pid
		case posting.Workday:
			tenant, site, _ := strings.Cut(tok, "/")
			return "https://" + tenant + ".wd5.myworkdayjobs.com/" + site + "/job/" + pid
		}
	}
	return ""
}

func sanitizeSourceHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return ""
	}
	// Keep known public aggregator hostnames (needed by tierOfPosting); strip
	// private or custom hosts.
	if posting.AggregatorSourceOfHost(host).Name != "" {
		return host
	}
	return ""
}

// SanitizeLedgerForReplay converts raw ledger events into a deterministic,
// anonymized, multi-day DedupReplayArchive with ground-truth cluster labels.
// All personal notes, triage/gap annotations, ApplyForm payloads, and PII
// patterns are stripped.
func SanitizeLedgerForReplay(events []ledger.Event, opts SanitizeReplayOptions) (*DedupReplayArchive, error) {
	if len(events) == 0 {
		return nil, errors.New("dedup replay: no ledger events to export")
	}
	maxDays := opts.MaxDays
	if maxDays <= 0 || maxDays > MaxReplayDays {
		maxDays = MaxReplayDays
	}
	maxPostings := opts.MaxPostings
	if maxPostings <= 0 || maxPostings > MaxReplayPostings {
		maxPostings = MaxReplayPostings
	}

	// Copy and sort chronologically (tie-broken by key and status for determinism).
	sorted := slices.Clone(events)
	slices.SortStableFunc(sorted, func(a, b ledger.Event) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Status, b.Status))
	})

	// Determine earliest valid timestamp for deterministic rebasing.
	var baseDay time.Time
	for _, ev := range sorted {
		if !ev.At.IsZero() {
			u := ev.At.UTC()
			baseDay = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
			break
		}
	}
	if baseDay.IsZero() {
		baseDay = replayEpoch
	}

	// Pre-pass: track sourceHost per key and duplicate_of edges for ground-truth
	// cluster derivation, plus cap distinct postings in chronological arrival order.
	sourceHostByKey := map[posting.Key]string{}
	dupOf := map[posting.Key]posting.Key{}
	dupMethodByKey := map[posting.Key]string{}
	dupWidenedByKey := map[posting.Key]string{}
	allowedKeys := map[posting.Key]bool{}
	var orderedKeys []posting.Key
	for _, ev := range sorted {
		if ev.Key == "" {
			continue
		}
		if !allowedKeys[ev.Key] {
			if len(allowedKeys) >= maxPostings {
				continue
			}
			allowedKeys[ev.Key] = true
			orderedKeys = append(orderedKeys, ev.Key)
		}
		if ev.Posting != nil && ev.Posting.SourceHost != "" {
			sourceHostByKey[ev.Key] = ev.Posting.SourceHost
		}
		if ev.Status == posting.Duplicate && ev.Annotations != nil {
			if target := posting.Key(ev.Annotations[DuplicateOfKey]); target != "" {
				dupOf[ev.Key] = target
			}
			if m := ev.Annotations[AnnDupMethod]; m != "" {
				dupMethodByKey[ev.Key] = m
			}
			if w := ev.Annotations[AnnDupWidened]; w != "" {
				dupWidenedByKey[ev.Key] = w
			}
		}
	}
	if len(orderedKeys) == 0 {
		return nil, errors.New("dedup replay: no valid posting keys found")
	}

	san := newReplaySanitizer(opts.Salt, opts.AnonymizeCompanies)
	// Anonymize all keys first so boardMap is populated before URL rewriting.
	for _, k := range orderedKeys {
		san.anonymizeKey(k, sourceHostByKey[k])
	}

	dayBuckets := map[int][]ReplayEvent{}
	var dayNums []int
	seenKeys := map[posting.Key]bool{}

	for _, ev := range sorted {
		if !allowedKeys[ev.Key] {
			continue
		}
		// Skip terminal Duplicate events from the replay stream so the harness
		// evaluates whether AnnotateNearDuplicates rediscovers the duplicates.
		if ev.Status == posting.Duplicate {
			continue
		}
		evAt := ev.At.UTC()
		if evAt.IsZero() {
			evAt = baseDay
		}
		evDay := time.Date(evAt.Year(), evAt.Month(), evAt.Day(), 0, 0, 0, 0, time.UTC)
		dayIdx := int(evDay.Sub(baseDay)/(24*time.Hour)) + 1
		if dayIdx < 1 {
			dayIdx = 1
		}
		if dayIdx > maxDays {
			continue
		}
		rebasedAt := replayEpoch.Add(evAt.Sub(baseDay))
		if rebasedAt.Before(replayEpoch) {
			rebasedAt = replayEpoch
		}
		anonKey := san.anonymizeKey(ev.Key, sourceHostByKey[ev.Key])
		seenKeys[ev.Key] = true

		re := ReplayEvent{
			At:        rebasedAt,
			Key:       anonKey,
			Status:    ev.Status,
			Protected: opts.Protected[ev.Key],
			WorkedOn:  opts.WorkedOn[ev.Key],
			CarryOver: opts.CarryOver[ev.Key],
		}
		if ev.Posting != nil {
			p := ev.Posting
			rp := &ReplayPosting{
				ATS:         p.ATS,
				Company:     san.anonymizeCompany(p.Company),
				Title:       sanitizeText(p.Title),
				Location:    sanitizeText(p.Location),
				Remote:      p.Remote,
				URL:         san.anonymizeURL(p.URL, anonKey),
				ApplyURL:    san.anonymizeURL(p.ApplyURL, anonKey),
				Description: sanitizeText(p.Description),
				SourceHost:  sanitizeSourceHost(p.SourceHost),
			}
			if !p.PostedAt.IsZero() {
				off := p.PostedAt.UTC().Sub(baseDay)
				if off >= 0 {
					rp.PostedAt = replayEpoch.Add(off)
				}
			}
			if !p.SeenAt.IsZero() {
				off := p.SeenAt.UTC().Sub(baseDay)
				if off >= 0 {
					rp.SeenAt = replayEpoch.Add(off)
				}
			}
			re.Posting = rp
		}
		if _, exists := dayBuckets[dayIdx]; !exists {
			dayNums = append(dayNums, dayIdx)
		}
		dayBuckets[dayIdx] = append(dayBuckets[dayIdx], re)
	}

	if len(dayNums) == 0 {
		return nil, errors.New("dedup replay: no replayable events after filtering")
	}
	slices.Sort(dayNums)

	days := make([]ReplayDay, 0, len(dayNums))
	for _, dn := range dayNums {
		evs := dayBuckets[dn]
		dayNow := replayEpoch.Add(time.Duration(dn-1)*24*time.Hour + 23*time.Hour + 59*time.Minute)
		for _, e := range evs {
			if e.At.After(dayNow) {
				dayNow = e.At.Add(time.Minute)
			}
		}
		days = append(days, ReplayDay{
			Day:    dn,
			Now:    dayNow,
			Events: evs,
		})
	}

	// Build ground-truth cluster labels via root resolution of dupOf edges.
	rootOf := func(k posting.Key) posting.Key {
		cur := k
		for range 32 {
			next, ok := dupOf[cur]
			if !ok || next == "" || next == cur || !seenKeys[next] {
				break
			}
			cur = next
		}
		return cur
	}

	clusterCategory := func(k posting.Key) string {
		if ov, ok := opts.Labels[k]; ok && ov.Category != "" {
			return ov.Category
		}
		w := dupWidenedByKey[k]
		m := dupMethodByKey[k]
		switch {
		case m == DupMethodBoardTextFit || strings.Contains(w, "agency"):
			return "agency_repost"
		case strings.Contains(w, "title"):
			return "cut_title"
		case strings.Contains(w, "company"):
			return "company_widen"
		case strings.Contains(w, "text"):
			return "text_widen"
		case m == DupMethodShingleBoard || strings.Contains(w, "place"):
			return "board_place_fit"
		case opts.Protected[k] || opts.WorkedOn[k] || opts.CarryOver[k]:
			return "lifecycle_policy"
		default:
			return "strict_same_board"
		}
	}

	// Map each root to a deterministic cluster ID and category.
	catPriority := func(cat string) int {
		switch cat {
		case "agency_repost":
			return 6
		case "cut_title":
			return 5
		case "company_widen":
			return 4
		case "text_widen":
			return 3
		case "board_place_fit":
			return 2
		case "lifecycle_policy":
			return 1
		default:
			return 0
		}
	}
	rootCat := map[posting.Key]string{}
	for _, k := range orderedKeys {
		if !seenKeys[k] {
			continue
		}
		r := rootOf(k)
		cat := clusterCategory(k)
		if rootCat[r] == "" || catPriority(cat) > catPriority(rootCat[r]) {
			rootCat[r] = cat
		}
	}

	labels := make([]ReplayClusterLabel, 0, len(seenKeys))
	for _, k := range orderedKeys {
		if !seenKeys[k] {
			continue
		}
		anonKey := san.anonymizeKey(k, sourceHostByKey[k])
		root := rootOf(k)
		anonRoot := san.anonymizeKey(root, sourceHostByKey[root])
		cid := "c-" + shortHash(opts.Salt, "cluster", string(anonRoot), 4)
		cat := rootCat[root]
		var note string
		if ov, ok := opts.Labels[k]; ok {
			if ov.ClusterID != "" {
				cid = ov.ClusterID
			}
			if ov.SurvivorKey != "" {
				anonRoot = san.anonymizeKey(ov.SurvivorKey, sourceHostByKey[ov.SurvivorKey])
			}
			if ov.Category != "" {
				cat = ov.Category
			}
			note = sanitizeText(ov.Note)
		}
		labels = append(labels, ReplayClusterLabel{
			Key:         anonKey,
			ClusterID:   cid,
			SurvivorKey: anonRoot,
			Category:    cat,
			Note:        note,
		})
	}
	slices.SortFunc(labels, func(a, b ReplayClusterLabel) int {
		return cmp.Or(cmp.Compare(a.ClusterID, b.ClusterID), cmp.Compare(a.Key, b.Key))
	})

	return &DedupReplayArchive{
		Version:     DedupReplayArchiveVersion,
		Description: sanitizeText(opts.Description),
		Days:        days,
		GroundTruth: labels,
	}, nil
}

// LoadDedupReplayArchive reads and validates a DedupReplayArchive JSON file.
func LoadDedupReplayArchive(path string) (*DedupReplayArchive, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: stat %s: %w", path, err)
	}
	if fi.Size() > MaxReplayArchiveBytes {
		return nil, fmt.Errorf("dedup replay: archive %s exceeds %d bytes", path, MaxReplayArchiveBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: read %s: %w", path, err)
	}
	var arch DedupReplayArchive
	if err := json.Unmarshal(raw, &arch); err != nil {
		return nil, fmt.Errorf("dedup replay: decode %s: %w", path, err)
	}
	if err := arch.Validate(); err != nil {
		return nil, err
	}
	return &arch, nil
}

// Validate checks structural invariants on a DedupReplayArchive.
func (a *DedupReplayArchive) Validate() error {
	if a == nil {
		return errors.New("dedup replay: nil archive")
	}
	if a.Version != DedupReplayArchiveVersion {
		return fmt.Errorf("dedup replay: unsupported version %q (want %q)", a.Version, DedupReplayArchiveVersion)
	}
	if len(a.Days) == 0 {
		return errors.New("dedup replay: archive has no days")
	}
	if len(a.Days) > MaxReplayDays {
		return fmt.Errorf("dedup replay: too many days (%d > %d)", len(a.Days), MaxReplayDays)
	}
	if len(a.GroundTruth) == 0 {
		return errors.New("dedup replay: archive has no ground truth labels")
	}
	totalEvents := 0
	seenEventKey := map[posting.Key]bool{}
	for i, d := range a.Days {
		if i > 0 && d.Day <= a.Days[i-1].Day {
			return fmt.Errorf("dedup replay: days not strictly increasing at index %d (%d <= %d)", i, d.Day, a.Days[i-1].Day)
		}
		if d.Now.IsZero() {
			return fmt.Errorf("dedup replay: day %d has zero now timestamp", d.Day)
		}
		totalEvents += len(d.Events)
		if totalEvents > MaxReplayEvents {
			return fmt.Errorf("dedup replay: too many events (> %d)", MaxReplayEvents)
		}
		for _, ev := range d.Events {
			if ev.Key == "" {
				return fmt.Errorf("dedup replay: day %d has event with empty key", d.Day)
			}
			if !ev.Status.Valid() {
				return fmt.Errorf("dedup replay: day %d key %s has invalid status %q", d.Day, ev.Key, ev.Status)
			}
			seenEventKey[ev.Key] = true
		}
	}
	seenLabel := map[posting.Key]bool{}
	for _, lbl := range a.GroundTruth {
		if lbl.Key == "" || lbl.ClusterID == "" || lbl.Category == "" {
			return fmt.Errorf("dedup replay: incomplete ground truth label %+v", lbl)
		}
		if seenLabel[lbl.Key] {
			return fmt.Errorf("dedup replay: duplicate ground truth label for %s", lbl.Key)
		}
		if !seenEventKey[lbl.Key] {
			return fmt.Errorf("dedup replay: ground truth key %s never appears in events", lbl.Key)
		}
		seenLabel[lbl.Key] = true
	}
	return nil
}

// DedupPairMismatch records a false merge (FP) or missed merge (FN) for
// diagnostics when inspecting replay failures.
type DedupPairMismatch struct {
	Kind     string      `json:"kind"` // "fp" or "fn"
	KeyA     posting.Key `json:"key_a"`
	KeyB     posting.Key `json:"key_b"`
	Category string      `json:"category"`
}

// DedupReplayResult holds the full metrics, per-day reports, and mismatch
// details from running ReplayDedupArchive.
type DedupReplayResult struct {
	Metrics    DedupEvalMetrics    `json:"metrics"`
	DayReports []NearDupReport     `json:"day_reports"`
	Mismatches []DedupPairMismatch `json:"mismatches,omitempty"`
}

// ReplayDedupArchive ingests archive in chronological day order into a real
// ledger.File and runs RepairWrongWayFolds + AnnotateNearDuplicates each day
// using production-equivalent NearDupOptions callbacks (Protected, WorkedOn,
// CarryOver, SkipRepair: true) with no external API calls.
func ReplayDedupArchive(ctx context.Context, archive *DedupReplayArchive) (*DedupReplayResult, error) {
	if err := archive.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "vani-dedup-replay-*")
	if err != nil {
		return nil, fmt.Errorf("dedup replay: temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	led, err := ledger.Open(tmpDir)
	if err != nil {
		return nil, fmt.Errorf("dedup replay: open ledger: %w", err)
	}
	defer led.Close()

	protectedSet := map[posting.Key]bool{}
	workedOnSet := map[posting.Key]bool{}
	carryOverEligible := map[posting.Key]bool{}
	carriedOver := map[posting.Key]bool{}

	protectFn := func(k posting.Key) bool { return protectedSet[k] }
	workedOnFn := func(copyKey, survivorKey posting.Key) bool {
		if !workedOnSet[copyKey] || carriedOver[copyKey] {
			return false
		}
		// Mirror cmd/vani/neardupworked.go: if the survivor already has work or a
		// mark, folding loses nothing.
		if protectedSet[survivorKey] || workedOnSet[survivorKey] {
			return false
		}
		return true
	}
	carryOverFn := func(copyKey, survivorKey posting.Key) bool {
		if !carryOverEligible[copyKey] {
			return false
		}
		carriedOver[copyKey] = true
		workedOnSet[survivorKey] = true
		return true
	}

	var (
		dayReports   []NearDupReport
		policyCounts DedupPolicyCounts
	)
	for _, day := range archive.Days {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, ev := range day.Events {
			if ev.Protected {
				protectedSet[ev.Key] = true
			}
			if ev.WorkedOn {
				workedOnSet[ev.Key] = true
			}
			if ev.CarryOver {
				carryOverEligible[ev.Key] = true
			}
			le := ledger.Event{
				V:      ledger.SchemaVersion,
				At:     ev.At,
				Key:    ev.Key,
				Status: ev.Status,
			}
			if ev.DuplicateOf != "" {
				le.Annotations = map[string]string{DuplicateOfKey: string(ev.DuplicateOf)}
			}
			if ev.Posting != nil {
				p := posting.Posting{
					Key:         ev.Key,
					ATS:         ev.Posting.ATS,
					Company:     ev.Posting.Company,
					Title:       ev.Posting.Title,
					Location:    ev.Posting.Location,
					Remote:      ev.Posting.Remote,
					URL:         ev.Posting.URL,
					ApplyURL:    ev.Posting.ApplyURL,
					Description: ev.Posting.Description,
					SourceHost:  ev.Posting.SourceHost,
					PostedAt:    ev.Posting.PostedAt,
					SeenAt:      ev.Posting.SeenAt,
				}
				if p.SeenAt.IsZero() {
					p.SeenAt = ev.At
				}
				le.SeenAt = p.SeenAt
				le.Posting = &p
			}
			if err := led.Append(ctx, le); err != nil {
				return nil, fmt.Errorf("dedup replay: day %d append %s: %w", day.Day, ev.Key, err)
			}
		}

		// Mirror production cmd/vani/runwire.go: RepairWrongWayFolds followed by
		// AnnotateNearDuplicates with SkipRepair: true.
		repairedN, err := RepairWrongWayFolds(ctx, led, day.Now, protectFn, workedOnFn)
		if err != nil {
			return nil, fmt.Errorf("dedup replay: day %d repair: %w", day.Day, err)
		}
		rep, err := AnnotateNearDuplicates(ctx, led, day.Now, NearDupOptions{
			Protected:  protectFn,
			WorkedOn:   workedOnFn,
			CarryOver:  carryOverFn,
			SkipRepair: true,
			Deadline:   30 * time.Second,
		})
		if err != nil {
			return nil, fmt.Errorf("dedup replay: day %d annotate: %w", day.Day, err)
		}
		rep.WrongWayRepaired += repairedN
		dayReports = append(dayReports, rep)

		policyCounts.WrongWayRepaired += rep.WrongWayRepaired
		policyCounts.DigestedBoardDuplicates += rep.DigestedBoardDuplicates
		policyCounts.DigestedBoardCarriedOver += rep.DigestedBoardCarriedOver
		policyCounts.DigestedBoardKept += rep.DigestedBoardKept
		policyCounts.DigestedBoardWaiting += rep.DigestedBoardWaiting
		policyCounts.ExactRoleRescued += rep.ExactRoleRescued
		policyCounts.ExcerptFolds += rep.ExcerptFolds
	}

	// Build predicted cluster roots and collect gate/method counts from final ledger.
	allRecs := led.All()
	recByKey := make(map[posting.Key]ledger.Record, len(allRecs))
	for _, r := range allRecs {
		recByKey[r.Key] = r
	}
	dupMethods := map[string]int{}
	widenedGates := map[string]int{}
	for _, r := range allRecs {
		if r.Status != posting.Duplicate {
			continue
		}
		if m := r.Annotations[AnnDupMethod]; m != "" {
			dupMethods[m]++
		}
		if w := r.Annotations[AnnDupWidened]; w != "" {
			for _, gate := range strings.Split(w, ",") {
				gate = strings.TrimSpace(gate)
				if gate != "" {
					widenedGates[gate]++
				}
			}
		}
	}

	predRoot := func(k posting.Key) posting.Key {
		cur := k
		for range 32 {
			r, ok := recByKey[cur]
			if !ok || r.Status != posting.Duplicate {
				break
			}
			next := posting.Key(r.Annotations[DuplicateOfKey])
			if next == "" || next == cur {
				break
			}
			cur = next
		}
		return cur
	}

	labels := archive.GroundTruth
	predClusters := make(map[posting.Key]posting.Key, len(labels))
	catCounts := map[string]*DedupCategoryMetrics{}
	var overall DedupCategoryMetrics
	var mismatches []DedupPairMismatch

	ensureCat := func(name string) *DedupCategoryMetrics {
		m, ok := catCounts[name]
		if !ok {
			m = &DedupCategoryMetrics{}
			catCounts[name] = m
		}
		return m
	}

	// Count survivor accuracy for labeled postings specifying an expected survivor.
	survivorChecked, survivorCorrect := 0, 0
	for _, lbl := range labels {
		ensureCat(lbl.Category)
		root := predRoot(lbl.Key)
		predClusters[lbl.Key] = root
		if lbl.SurvivorKey != "" {
			survivorChecked++
			if root == lbl.SurvivorKey {
				survivorCorrect++
			}
		}
	}

	// Pairwise cluster evaluation across all unordered pairs of labeled postings.
	for i := 0; i < len(labels); i++ {
		for j := i + 1; j < len(labels); j++ {
			li, lj := labels[i], labels[j]
			trueSame := li.ClusterID == lj.ClusterID
			predSame := predClusters[li.Key] == predClusters[lj.Key]

			overall.Pairs++
			switch {
			case trueSame && predSame:
				overall.TP++
			case !trueSame && predSame:
				overall.FP++
				mismatches = append(mismatches, DedupPairMismatch{
					Kind: "fp", KeyA: li.Key, KeyB: lj.Key, Category: li.Category,
				})
			case trueSame && !predSame:
				overall.FN++
				mismatches = append(mismatches, DedupPairMismatch{
					Kind: "fn", KeyA: li.Key, KeyB: lj.Key, Category: li.Category,
				})
			default:
				overall.TN++
			}

			if li.Category == lj.Category {
				cm := ensureCat(li.Category)
				cm.Pairs++
				switch {
				case trueSame && predSame:
					cm.TP++
				case !trueSame && predSame:
					cm.FP++
				case trueSame && !predSame:
					cm.FN++
				default:
					cm.TN++
				}
			} else if predSame {
				// Cross-category false merges penalize both involved categories so they
				// can never hide in per-category scores.
				for _, cat := range []string{li.Category, lj.Category} {
					cm := ensureCat(cat)
					cm.Pairs++
					cm.FP++
				}
			}
		}
	}

	overall.finalize()
	categories := make(map[string]DedupCategoryMetrics, len(catCounts))
	for name, cm := range catCounts {
		cm.finalize()
		categories[name] = *cm
	}

	survivorAcc := 1.0
	if survivorChecked > 0 {
		survivorAcc = roundMetric(float64(survivorCorrect) / float64(survivorChecked))
	}

	metrics := DedupEvalMetrics{
		Schema:           DedupEvalMetricsSchema,
		ArchiveVersion:   archive.Version,
		Days:             len(archive.Days),
		Postings:         len(labels),
		Overall:          overall,
		Categories:       categories,
		SurvivorAccuracy: survivorAcc,
		DupMethods:       dupMethods,
		WidenedGates:     widenedGates,
		PolicyCounts:     policyCounts,
	}

	return &DedupReplayResult{
		Metrics:    metrics,
		DayReports: dayReports,
		Mismatches: mismatches,
	}, nil
}
