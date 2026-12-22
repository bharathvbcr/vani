package pipeline

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// Annotations of the reading cache. They sit under the triage prefix so a
// changed description (staleAnnotations) and a retriage forget them with the
// reading they describe.
const (
	// AnnTriageModel is the model id a reading was made under. A reading is
	// inherited only from one made under the same id; a ledger record from
	// before this key existed has none and is never inherited from.
	AnnTriageModel = ledger.AnnTriagePrefix + "model"
	// AnnTriageInheritedFrom is the key of the posting whose reading this
	// posting copied instead of asking a backend.
	AnnTriageInheritedFrom = ledger.AnnTriageInheritedFrom
	// AnnTriageSkipped is why the paid triage call was skipped (the posting
	// was kept, unread).
	AnnTriageSkipped = ledger.AnnTriagePrefix + "skipped"
)

// escalateBackend is the shadow_backend name written by the escalation tier
// (jobinsight.ShadowEscalate). Only non-outage shadows from this backend are
// eligible for filtered ReadCache inheritance; evaluation shadows (lappi,
// shadow_every, drop_candidates) are never copied.
const escalateBackend = "escalate"

// escalateCachePolicy controls which cached "escalate" shadows ReadCache.lookup
// copies into an inherited Answer, independent of the primary ModelID.
type escalateCachePolicy struct {
	Enabled bool
	BelowP  float64
	Model   string
}

// normText lower-cases s and collapses whitespace, so cosmetic differences in
// a title or location do not defeat the cache.
func normText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// Work-mode signal buckets used by ReadCache keys.
const (
	readModeRemote      = "remote"
	readModeHybrid      = "hybrid"
	readModeOnsite      = "onsite"
	readModeUnspecified = "unspecified"
)

// workModeSignal extracts a deterministic work-mode cue bucket (remote, hybrid,
// onsite, or unspecified) from a posting's untrusted Location header so
// multi-city reposts with the same work-mode cue share a ReadCache entry while
// distinct work-mode headers stay separated.
func workModeSignal(raw string) string {
	if len(raw) > 0 {
		// Bound untrusted location text before tokenizing.
		n := 0
		for i := range raw {
			if n == location.MaxInputRunes {
				raw = raw[:i]
				break
			}
			n++
		}
	}
	ws := strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(ws) == 0 {
		return readModeUnspecified
	}
	isNeg := func(idx int) bool {
		if idx <= 0 {
			return false
		}
		switch ws[idx-1] {
		case "non", "no", "not":
			return true
		}
		return false
	}
	var hasHybrid, hasRemote, hasOnsite bool
	for i, w := range ws {
		switch w {
		case "hybrid":
			if !isNeg(i) {
				hasHybrid = true
			}
		case "remote", "distributed", "telecommute", "telework", "wfh":
			if isNeg(i) {
				hasOnsite = true
			} else {
				hasRemote = true
			}
		case "home":
			if i >= 2 && ws[i-1] == "from" && ws[i-2] == "work" {
				if isNeg(i - 2) {
					hasOnsite = true
				} else {
					hasRemote = true
				}
			}
		case "onsite":
			if !isNeg(i) {
				hasOnsite = true
			}
		case "site":
			if i >= 1 && ws[i-1] == "on" && !isNeg(i-1) {
				hasOnsite = true
			}
		case "office":
			if i >= 1 && ws[i-1] == "in" && !isNeg(i-1) {
				hasOnsite = true
			}
		case "person":
			if i >= 1 && ws[i-1] == "in" && !isNeg(i-1) {
				hasOnsite = true
			}
		case "based":
			if i >= 1 && ws[i-1] == "office" && !isNeg(i-1) {
				hasOnsite = true
			}
		case "premise", "premises":
			if i >= 1 && ws[i-1] == "on" && !isNeg(i-1) {
				hasOnsite = true
			}
		}
	}
	switch {
	case hasHybrid || (hasRemote && hasOnsite):
		return readModeHybrid
	case hasRemote:
		return readModeRemote
	case hasOnsite:
		return readModeOnsite
	default:
		return readModeUnspecified
	}
}

// readKeyFromHash builds a triage reading cache key from a precomputed
// description hash, title, location work-mode cue, and model id.
func readKeyFromHash(descHash, title, location, modelID string) string {
	return strings.Join([]string{descHash, normText(title), workModeSignal(location), modelID}, "\x1f")
}

// readKey identifies what a triage reading depends on: the description (by the
// posting package's own hash, the owner of "same description"), the title, the
// location's work-mode signal bucket, and the model id.
func readKey(p posting.Posting, modelID string) string {
	return readKeyFromHash(p.DescriptionHash(), p.Title, p.Location, modelID)
}

type readEntry struct {
	done chan struct{}
	ok   bool
	ans  decide.Answer
	from posting.Key
}

// ReadCache lets a posting reuse the triage reading of one that matches it on
// (description hash, title, location, model id). A reading is asked once per
// key even when identical postings advance concurrently: the first asks, the
// others wait for it. Seeded lazily from the ledger, so a reading made in an
// earlier run is reused too.
type ReadCache struct {
	seedOnce sync.Once
	mu       sync.Mutex
	entries  map[string]*readEntry
}

// NewReadCache returns an empty cache.
func NewReadCache() *ReadCache { return &ReadCache{entries: map[string]*readEntry{}} }

// boundTextMoved reports whether any bound triage text hash on rec disagrees
// with rec's in-memory posting fields. Title and Location are always checked;
// Description is checked only when the body is resident (!rec.BodyEvicted) so
// ReadCache.seed never hydrates evicted bodies from disk solely to check
// AnnTriageDescSHA256. Absent bindings (legacy records or copied readings) are
// not treated as drift.
func boundTextMoved(rec ledger.Record) bool {
	a := rec.Annotations
	if h := a[ledger.AnnTriageTitleSHA256]; h != "" && h != posting.RawSHA256(rec.Posting.Title) {
		return true
	}
	if h := a[ledger.AnnTriageLocationSHA256]; h != "" && h != posting.RawSHA256(rec.Posting.Location) {
		return true
	}
	if !rec.BodyEvicted {
		if h := a[ledger.AnnTriageDescSHA256]; h != "" && h != posting.RawSHA256(rec.Posting.Description) {
			return true
		}
	}
	return false
}

// inheritable reports whether rec holds a real backend reading made under
// modelID that may be copied: not a title read, not an outage, not skipped,
// not unsure, not escalation-capped, and its bound triage text hashes (when
// present) still match the record's current fields.
func inheritable(rec ledger.Record, modelID string) bool {
	a := rec.Annotations
	switch rec.Status {
	case posting.Triaged, posting.Scored, posting.Explained, posting.Digested, posting.Dropped:
	default:
		return false
	}
	backend := a[ledger.AnnTriagePrefix+"backend"]
	return a[AnnTriageModel] == modelID && backend != "" && backend != TitleBackend &&
		a[AnnTriageSkipped] == "" && a[ledger.AnnTriageUnsure] == "" &&
		a[ledger.AnnTriagePartialOutage] == "" && a[ledger.AnnTriageCacheSkip] == "" &&
		a[ledger.AnnTriageEscalationCapped] == "" &&
		!Unread(rec) && !PartialOutage(rec) && !boundTextMoved(rec) && !HasFailedSlot(rec)
}

// answerFromAnnotations rebuilds the primary answer a record's triage
// annotations describe, with the calibration fields DropPolicy reads, plus any
// non-outage "escalate" shadow readings (filtered per-lookup against the active
// escalateCachePolicy). Non-escalation evaluation shadows are never copied.
func answerFromAnnotations(a map[string]string) decide.Answer {
	ans := decide.Answer{Backend: a[ledger.AnnTriagePrefix+"backend"], Slots: map[string]decide.SlotReading{}}
	for k, v := range a {
		slot, ok := strings.CutPrefix(k, ledger.AnnTriagePrefix)
		if !ok {
			continue
		}
		slot, ok = strings.CutSuffix(slot, ledger.AnnTriageSuffixReading)
		if !ok || slot == "" || strings.Contains(slot, ".") {
			continue
		}
		pre := ledger.AnnTriagePrefix + slot
		sr := decide.SlotReading{Reading: decide.Reading(v), Value: a[pre]}
		var detailParts []string
		if sr.Reading == decide.NotAsked {
			if reason := strings.TrimSpace(a[pre+ledger.AnnTriageSuffixReason]); decide.IsStructuralNotAskedReason(reason) {
				sr.NotAskedReason = decide.NotAskedReason(reason)
				detailParts = append(detailParts, reason)
			}
		}
		if b := a[pre+ledger.AnnTriageSuffixBackend]; b != "" {
			detailParts = append(detailParts, "backend="+b)
		}
		sr.Detail = strings.Join(detailParts, ";")
		if p, err := strconv.ParseFloat(a[pre+ledger.AnnTriageSuffixP], 64); err == nil {
			sr.Jev = &decide.JevCalib{Probability: p}
		}
		if s, err := strconv.ParseFloat(a[pre+ledger.AnnTriageSuffixLappiScore], 64); err == nil {
			sr.Lappi = &decide.LappiCalib{Score: s}
		}
		ans.Slots[slot] = sr
		if strings.TrimSpace(a[pre+ledger.AnnTriageSuffixShadowBackend]) == escalateBackend {
			shReading := decide.Reading(strings.TrimSpace(a[pre+ledger.AnnTriageSuffixShadowReading]))
			if shReading != "" && !outageReading(shReading) {
				sh := decide.SlotReading{
					Reading: shReading,
					Value:   a[pre+ledger.AnnTriageSuffixShadow],
					Detail:  "backend=" + escalateBackend,
				}
				if m := strings.TrimSpace(a[pre+ledger.AnnTriageSuffixShadowModel]); m != "" {
					sh.Detail = TagModel(sh.Detail, m)
				}
				if ans.Shadow == nil {
					ans.Shadow = map[string]decide.SlotReading{}
				}
				ans.Shadow[slot] = sh
			}
		}
	}
	return ans
}

// escalateShadowsOnly returns a fresh map containing only non-outage "escalate"
// shadow readings from shadow, or nil when none qualify.
func escalateShadowsOnly(shadow map[string]decide.SlotReading) map[string]decide.SlotReading {
	var out map[string]decide.SlotReading
	for slot, sh := range shadow {
		if slotBackend(decide.Answer{}, sh) != escalateBackend || outageReading(sh.Reading) {
			continue
		}
		if out == nil {
			out = make(map[string]decide.SlotReading)
		}
		out[slot] = sh
	}
	return out
}

// filterEscalateShadows returns a fresh Shadow map containing only non-outage
// "escalate" shadows from ans that match esc.Model and whose primary slot is a
// calibrated answer with probability strictly below esc.BelowP. Returns nil
// when escalation is disabled or no shadow qualifies.
func filterEscalateShadows(ans decide.Answer, esc escalateCachePolicy) map[string]decide.SlotReading {
	if !esc.Enabled || len(ans.Shadow) == 0 {
		return nil
	}
	wantModel := strings.TrimSpace(esc.Model)
	var out map[string]decide.SlotReading
	for slot, sh := range ans.Shadow {
		if slotBackend(decide.Answer{}, sh) != escalateBackend || outageReading(sh.Reading) {
			continue
		}
		if strings.TrimSpace(slotModel(sh)) != wantModel {
			continue
		}
		sr, ok := ans.Slots[slot]
		if !ok || sr.Reading != decide.Answered || sr.Jev == nil || !(sr.Jev.Probability < esc.BelowP) {
			continue
		}
		if out == nil {
			out = make(map[string]decide.SlotReading)
		}
		out[slot] = sh
	}
	return out
}

// recordTextMoved reports whether rec's stored fields differ from the
// triage.*_sha256 bindings recorded when it was triaged. When rec.BodyEvicted
// is true, only Title and Location are checked so seeding does not hydrate
// evicted descriptions from disk.
func recordTextMoved(rec ledger.Record) bool {
	if !rec.BodyEvicted {
		return textMoved(rec.Posting, rec.Annotations)
	}
	for k, v := range map[string]string{
		ledger.AnnTriageTitleSHA256:    rec.Posting.Title,
		ledger.AnnTriageLocationSHA256: rec.Posting.Location,
	} {
		if h := rec.Annotations[k]; h != "" && h != posting.RawSHA256(v) {
			return true
		}
	}
	return false
}

// seed loads earlier readings from the ledger once; the first record in
// ledger order wins a key. Ledger scanning and any fallback disk hydration run
// outside c.mu so concurrent workers are not blocked on disk I/O.
func (c *ReadCache) seed(l ledger.Ledger, modelID string) {
	c.seedOnce.Do(func() {
		staged := make(map[string]*readEntry)
		for _, rec := range l.All() {
			if !inheritable(rec, modelID) {
				continue
			}
			var descHash string
			if rec.BodyEvicted {
				descHash = rec.Annotations[DescHashKey]
				if descHash == "" {
					// No stored description hash: read the evicted description
					// back from disk. A body that cannot be read back would key
					// the reading under the hash of empty text, so a posting
					// with no text would inherit it: skip it.
					rec = ledger.Full(l, rec)
					if rec.BodyEvicted || boundTextMoved(rec) {
						continue
					}
					descHash = rec.Posting.DescriptionHash()
				}
			} else {
				descHash = rec.Posting.DescriptionHash()
			}
			if recordTextMoved(rec) {
				continue
			}
			k := readKeyFromHash(descHash, rec.Posting.Title, rec.Posting.Location, modelID)
			if _, dup := staged[k]; dup {
				continue
			}
			done := make(chan struct{})
			close(done)
			staged[k] = &readEntry{done: done, ok: true, ans: answerFromAnnotations(rec.Annotations), from: rec.Key}
		}
		if len(staged) == 0 {
			return
		}
		c.mu.Lock()
		if c.entries == nil {
			c.entries = make(map[string]*readEntry, len(staged))
		}
		for k, e := range staged {
			if _, dup := c.entries[k]; !dup {
				c.entries[k] = e
			}
		}
		c.mu.Unlock()
	})
}

// lookup returns the cached reading for key, or leader true when the caller
// must ask a backend and then report back with finish. A waiter whose leader
// failed becomes the next leader. hit false and leader false means the only
// reading held is the caller's own: ask without registering.
func (c *ReadCache) lookup(ctx context.Context, l ledger.Ledger, self posting.Key, key, modelID string, esc escalateCachePolicy) (ans decide.Answer, from posting.Key, hit, leader bool, err error) {
	c.seed(l, modelID)
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]*readEntry{}
		}
		e, ok := c.entries[key]
		if !ok {
			c.entries[key] = &readEntry{done: make(chan struct{})}
			c.mu.Unlock()
			return decide.Answer{}, "", false, true, nil
		}
		c.mu.Unlock()
		select {
		case <-e.done:
		case <-ctx.Done():
			return decide.Answer{}, "", false, false, ctx.Err()
		}
		if e.ok {
			if e.from == self {
				return decide.Answer{}, "", false, false, nil
			}
			got := e.ans
			got.Shadow = filterEscalateShadows(e.ans, esc)
			return got, e.from, true, false, nil
		}
	}
}

// finish records the leader's outcome for key and releases its waiters. A
// failed leader (ok false) removes the entry so a waiter asks next.
func (c *ReadCache) finish(key string, self posting.Key, ans decide.Answer, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil {
		return
	}
	select {
	case <-e.done:
		return // already finished (a seeded entry)
	default:
	}
	if ok {
		ans.Shadow = escalateShadowsOnly(ans.Shadow)
		e.ok, e.ans, e.from = true, ans, self
	} else {
		delete(c.entries, key)
	}
	close(e.done)
}
