package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/decide"
)

// maxExplanationRunes bounds the explanation annotation (ledger values are short strings).
const maxExplanationRunes = 1000

// ErrStageMissing means Advance needed a stage the Runner was built without.
var ErrStageMissing = errors.New("pipeline: stage not configured")

// ErrTriageUnavailable means no backend could read the posting at all (budget
// spent, provider down, every call timed out). The posting stays Live and the
// next run asks again; only a real reading can make it Unsure.
var ErrTriageUnavailable = errors.New("pipeline: no decision backend could read the posting")

// noReading is true when every slot of a non-empty answer is an outage reading
// (Unavailable or NotAsked, structural skips included): no backend read the
// posting, so it stays Live and the next run asks again. An answer made only
// of structural skips (an empty router's no_backend, a chain that serves
// nothing) is still no reading: recording it would turn a misconfigured chain
// into a run of Unsure postings instead of tripping the unread breaker, and
// only a real reading may make a posting Unsure. Structural skips matter only
// beside a real reading (partialOutageSlots). A Failed slot is a backend's
// unusable reading, not an outage (see outageReading); an answer with one
// goes to the DropPolicy and becomes Unsure.
func noReading(a decide.Answer) bool {
	if len(a.Slots) == 0 {
		return false
	}
	for _, sr := range a.Slots {
		if !outageReading(sr.Reading) {
			return false
		}
	}
	return true
}

// partialOutageSlots returns the sorted slot names in a that had an outage
// reading (Unavailable or NotAsked) when at least one other slot in a had a
// non-outage reading. It returns nil when every slot was an outage (noReading)
// or when no slot was an outage.
func partialOutageSlots(a decide.Answer) []string {
	if len(a.Slots) == 0 {
		return nil
	}
	var outaged []string
	hasNonOutage := false
	for name, sr := range a.Slots {
		if structuralNotAsked(sr) {
			// No backend is set up to read this slot: settled, not an outage.
			continue
		}
		if outageReading(sr.Reading) {
			outaged = append(outaged, name)
		} else {
			hasNonOutage = true
		}
	}
	if len(outaged) == 0 || !hasNonOutage {
		return nil
	}
	slices.Sort(outaged)
	return outaged
}

// structuralNotAsked reports a NotAsked reading that no retry can change.
// Classification lives in package decide so routing, caching, retriage, and
// outage breakers share a single typed contract.
func structuralNotAsked(sr decide.SlotReading) bool {
	return sr.IsStructuralNotAsked()
}

// Triager asks the decision backends about a posting. Its answer only
// annotates; the DropPolicy decides what happens.
type Triager interface {
	Triage(ctx context.Context, p posting.Posting) (decide.Answer, error)
}

// Explainer writes a short human-readable reason a posting ranked as it did.
type Explainer interface {
	Explain(ctx context.Context, r ledger.Record) (string, error)
}

// Runner advances postings one stage at a time.
type Runner struct {
	Ledger    ledger.Ledger
	Triager   Triager
	Scorer    resume.Scorer
	Explainer Explainer
	Policy    DropPolicy
	Now       func() time.Time
	// SkipScoring and SkipExplain switch a stage off on purpose (DevPrism not
	// set up yet, no LLM configured). The posting still moves forward, with a
	// reason saying the stage was skipped. A nil Scorer or Explainer without
	// the matching Skip flag is a configuration error, never a silent skip.
	SkipScoring bool
	SkipExplain bool
	// Badger, when set, attaches the sponsorship-history badge for the
	// posting's company at triage. Annotation only; no rule reads it.
	Badger Badger
	// Employer, when set, attaches the employer-attribute badge at triage,
	// after the status is decided, so it can never change the status.
	Employer EmployerLookup
	// PreferEmployers are the employer attributes the active track favours.
	// A posting whose confident employer attributes include one has
	// ledger.EmployerRankBoost added to its rank at scoring. Status never changes.
	PreferEmployers []string
	// Funnel holds the spend and fail-open hooks (see triagestep.go).
	Funnel
	// Protect reports postings that deterministic prefilter rules (exclusions
	// and title rules) must never drop (marked by the owner, or every posting
	// when the marks directory is unreadable). Nil protects nothing.
	Protect func(posting.Key) bool
	// ProtectMode resolves why a posting is protected (marked vs fail-open when
	// marks are unreadable). When non-nil, it takes precedence over Protect.
	ProtectMode ProtectionResolver
}

// Badger returns a short sponsorship-history badge for a company.
type Badger interface {
	Badge(company string) string
}

// EmployerInfo is an employer lookup result: the badge text, and the
// attributes of a confident match (empty for a weak or no match).
type EmployerInfo struct {
	Badge      string
	Attributes []string
}

// EmployerLookup looks a company up in the employer-attribute index.
type EmployerLookup interface {
	Employer(company string) EmployerInfo
}

// preferredEmployer reports whether company's confident employer attributes
// include one the active track prefers. It looks the company up again rather
// than storing attributes in the ledger: which employers the owner prefers
// implies work authorization and stays out of it.
func (r *Runner) preferredEmployer(company string) bool {
	if r.Employer == nil || len(r.PreferEmployers) == 0 || company == "" {
		return false
	}
	for _, a := range r.Employer.Employer(company).Attributes {
		if contains(r.PreferEmployers, a) {
			return true
		}
	}
	return false
}

// maxMissing bounds how many uncovered requirements are kept per posting.
const maxMissing = 6

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) emit(ctx context.Context, key posting.Key, st posting.Status, reason string, ann map[string]string) error {
	return r.Ledger.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: r.now(), Key: key,
		Status: st, Annotations: ann, Reason: reason})
}

// Advance moves the record forward through every stage it can complete:
// Live to Triaged, Unsure or Dropped, then Scored, then Explained. A stage
// error returns immediately and leaves the record at the last status that
// was successfully recorded.
func (r *Runner) Advance(ctx context.Context, key posting.Key) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rec, ok := r.Ledger.Get(key)
		if !ok {
			return fmt.Errorf("pipeline: unknown key %q", key)
		}
		switch rec.Status {
		case posting.Live:
			if r.Triager == nil {
				return fmt.Errorf("%w: triager", ErrStageMissing)
			}
			// read: exclusion or title drop, too-short description, inherited
			// reading or the backends (triagestep.go).
			rd, err := r.read(ctx, key, rec)
			if err != nil {
				return err
			}
			st, reason, ann := rd.status, rd.reason, rd.ann
			if st != posting.Dropped {
				maps.Copy(ann, rd.pre)
			}
			// This triage replaces any earlier one whole: a key it did not set
			// (a shadow reading from a run that sampled the shadow, a value the
			// new answer abstained on) is forgotten, so the eval never pairs
			// this run's primary with another run's shadow.
			for k := range rec.Annotations {
				if _, set := ann[k]; !set && (strings.HasPrefix(k, ledger.AnnTriagePrefix) || k == ledger.AnnCategory) {
					// The category is derived from the triage.category reading
					// (triageAnnotations), so an answer with none forgets it too.
					ann[k] = ""
				}
			}
			if r.Badger != nil && rec.Posting.Company != "" {
				if b := r.Badger.Badge(rec.Posting.Company); b != "" {
					ann[ledger.AnnLCA] = b
				}
			}
			if r.Employer != nil && rec.Posting.Company != "" {
				info := r.Employer.Employer(rec.Posting.Company)
				if info.Badge != "" {
					ann[ledger.AnnEmployer] = info.Badge
				}
			}
			if st == posting.Unsure && rd.semanticUnsure {
				ann[ledger.AnnTriageUnsure] = reason
			}
			if st != posting.Dropped {
				if slots := partialOutageSlots(rd.ans); len(slots) > 0 {
					ann[ledger.AnnTriagePartialOutage] = strings.Join(slots, ",")
				}
			}
			switch {
			case rd.ans.Backend == ExcludeBackend:
				ann[AnnExcluded] = reason
			case rec.Annotations[AnnExcluded] != "":
				ann[AnnExcluded] = ""
			}
			if err := r.emit(ctx, key, st, reason, ann); err != nil {
				return err
			}
			if st == posting.Dropped {
				return nil
			}
		case posting.Triaged, posting.Unsure:
			if r.SkipScoring {
				if err := r.emit(ctx, key, posting.Scored, "scoring disabled", nil); err != nil {
					return err
				}
				continue
			}
			if r.Scorer == nil {
				return fmt.Errorf("%w: scorer", ErrStageMissing)
			}
			ann, why, err := r.scoreStage(ctx, rec)
			if err != nil {
				return err
			}
			if err := r.emit(ctx, key, posting.Scored, why, ann); err != nil {
				return err
			}
		case posting.Scored:
			if r.SkipExplain {
				return r.emit(ctx, key, posting.Explained, "explanations disabled", nil)
			}
			if r.Explainer == nil {
				return fmt.Errorf("%w: explainer", ErrStageMissing)
			}
			if handled, err := r.gateNotes(ctx, rec); handled || err != nil {
				return err
			}
			text, err := r.Explainer.Explain(ctx, rec)
			if err != nil {
				if ctx.Err() == nil {
					r.Notes.RecordFailure(err)
				}
				return fmt.Errorf("pipeline: explain %s: %w", key, err)
			}
			if text == "" {
				err := fmt.Errorf("pipeline: explain %s: empty explanation", key)
				r.Notes.RecordFailure(err)
				return err
			}
			r.Notes.RecordSuccess()
			if rs := []rune(text); len(rs) > maxExplanationRunes {
				text = string(rs[:maxExplanationRunes])
			}
			if err := r.emit(ctx, key, posting.Explained, "explained", map[string]string{ledger.AnnExplanation: text, AnnNotesDeferred: "", AnnNotesSkipped: ""}); err != nil {
				return err
			}
			return nil
		default:
			return nil // Explained, or terminal: nothing further to run
		}
	}
}

// scoreAnnotations asks DevPrism about rec's description and returns what a
// score records: the rank (must-have coverage, plus ledger.EmployerRankBoost at a
// preferred employer), the coverage, the matched block count and the uncovered
// must-haves. It is the one owner of those annotations; Advance and Rescore
// both write what it returns.
func (r *Runner) scoreAnnotations(ctx context.Context, rec ledger.Record) (map[string]string, error) {
	if r.Scorer == nil {
		return nil, fmt.Errorf("%w: scorer", ErrStageMissing)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gap, err := r.Scorer.Gap(ctx, rec.Posting.Description, "")
	if err != nil {
		return nil, fmt.Errorf("pipeline: gap %s: %w", rec.Key, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sc, err := r.Scorer.Score(ctx, rec.Posting.Description, "")
	if err != nil {
		return nil, fmt.Errorf("pipeline: score %s: %w", rec.Key, err)
	}
	if gap.NoMustHaves {
		// DevPrism found no must-have to measure, so its 0% is 0 of 0: an
		// unknown, not a zero. Record no rank and no coverage (an empty value
		// forgets a stale one) so the ranker applies its unknown-coverage prior,
		// and count it: the posting is kept with a check that could not run.
		r.FailOpen.Note(CauseCoverageUnknown)
		return map[string]string{
			ledger.AnnRank: "", ledger.AnnCoverage: "", ledger.AnnMissing: "",
			ledger.AnnBlocks:          strconv.Itoa(len(sc.BlockIDs)),
			ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves,
		}, nil
	}
	rank := gap.CoveragePct
	if r.preferredEmployer(rec.Posting.Company) {
		rank += ledger.EmployerRankBoost
	}
	ann := map[string]string{
		ledger.AnnRank:            strconv.FormatFloat(rank, 'f', -1, 64),
		ledger.AnnCoverage:        strconv.FormatFloat(gap.CoveragePct, 'f', -1, 64),
		ledger.AnnBlocks:          strconv.Itoa(len(sc.BlockIDs)),
		ledger.AnnCoverageUnknown: "",
	}
	if m := missingRequirements(gap); m != "" {
		ann[ledger.AnnMissing] = m
	}
	return ann, nil
}

// missingRequirements lists the must-haves DevPrism found missing or weak,
// missing first, capped in count and length. The requirement names come from
// the JD, so they are untrusted text wherever they are shown or prompted.
func missingRequirements(g resume.Gap) string {
	var missing, weak []string
	for _, c := range g.MustHaves {
		name := strings.TrimSpace(c.Requirement)
		if rs := []rune(name); len(rs) > 60 {
			name = string(rs[:60])
		}
		switch {
		case name == "":
		case c.Status == "missing":
			missing = append(missing, name)
		case c.Status == "weak":
			weak = append(weak, name+" (weak)")
		}
	}
	all := append(missing, weak...)
	if len(all) > maxMissing {
		all = all[:maxMissing]
	}
	return strings.Join(all, "; ")
}

// MarkDigested records that keys were included in a digest. Already-digested
// keys are left alone; an unknown key is an error.
func (r *Runner) MarkDigested(ctx context.Context, keys []posting.Key) error {
	return MarkDigested(ctx, r.Ledger, keys, r.now(), "digested")
}

// MarkDigested is the one path that records a digest's roles as Digested (the
// daily run's publishDigest and Runner.MarkDigested). Every key is checked
// before anything is written (an unknown key is an error and writes nothing),
// already-digested keys and repeats are left alone, and the events go out in
// batches of at most ledger.MaxBatchEvents events and appendBatched's byte
// budget: one fsync per batch, not per role.
// A failed batch returns its error at once and leaves the later batches
// unwritten; each batch is all-or-nothing, so what was acknowledged is exactly
// the earlier batches.
func MarkDigested(ctx context.Context, l ledger.Ledger, keys []posting.Key, at time.Time, reason string) error {
	evs := make([]ledger.Event, 0, len(keys))
	seen := make(map[posting.Key]bool, len(keys))
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		rec, ok := l.Get(k)
		if !ok {
			return fmt.Errorf("pipeline: digest unknown key %q", k)
		}
		if rec.Status == posting.Digested {
			continue
		}
		evs = append(evs, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Digested, Reason: reason})
	}
	done, err := appendBatched(ctx, l, evs)
	if err != nil {
		return fmt.Errorf("pipeline: digest marks: %d of %d written before: %w", done, len(evs), err)
	}
	return nil
}

func triageAnnotations(a decide.Answer) map[string]string {
	ann := map[string]string{ledger.AnnTriagePrefix + "backend": a.Backend}
	for name, sr := range a.Slots {
		if sr.Value != "" {
			ann[ledger.AnnTriagePrefix+name] = sr.Value
			if name == "category" {
				ann[ledger.AnnCategory] = sr.Value
			}
		}
		ann[ledger.AnnTriagePrefix+name+ledger.AnnTriageSuffixReading] = string(sr.Reading)
		if b := slotBackend(a, sr); b != "" {
			ann[ledger.AnnTriagePrefix+name+ledger.AnnTriageSuffixBackend] = b
		}
		if sr.IsStructuralNotAsked() {
			ann[ledger.AnnTriagePrefix+name+ledger.AnnTriageSuffixReason] = string(sr.NotAskedReason)
		}
		// Calibration keys are serialized at full float64 precision because
		// DropPolicy reads them back through answerFromAnnotations (for
		// ReadCache hits and policy re-evaluation). Shadow keys are never read
		// by DropPolicy.
		if sr.Jev != nil {
			ann[ledger.AnnTriagePrefix+name+ledger.AnnTriageSuffixP] = strconv.FormatFloat(sr.Jev.Probability, 'g', -1, 64)
		}
		if sr.Lappi != nil {
			ann[ledger.AnnTriagePrefix+name+ledger.AnnTriageSuffixLappiScore] = strconv.FormatFloat(sr.Lappi.Score, 'g', -1, 64)
		}
		// A NotAsked shadow reading (a slot-filtered shadow, or a slot the
		// shadow never ran) is not a shadow reading: record nothing for it.
		if sh, ok := a.Shadow[name]; ok {
			maps.Copy(ann, shadowAnnotations(name, sr.Reading == decide.Answered, sr.Value, sh))
		}
	}
	return ann
}

// shadowAnnotations are the annotations that record sh, a shadow's (or the
// escalation tier's) reading of slot, beside the primary's: the one owner of the
// shadow keys, written by a triage (triageAnnotations) and by an escalation
// backfill (Runner.RecordShadows) alike. A NotAsked reading (a slot-filtered
// shadow, or a slot the shadow never ran) is not a shadow reading: nothing.
func shadowAnnotations(slot string, primaryAnswered bool, primaryValue string, sh decide.SlotReading) map[string]string {
	if sh.Reading == decide.NotAsked {
		return nil
	}
	pre := ledger.AnnTriagePrefix + slot
	ann := map[string]string{pre + ledger.AnnTriageSuffixShadowReading: string(sh.Reading)}
	if b := slotBackend(decide.Answer{}, sh); b != "" {
		ann[pre+ledger.AnnTriageSuffixShadowBackend] = b
	}
	if m := slotModel(sh); m != "" {
		ann[pre+ledger.AnnTriageSuffixShadowModel] = m
	}
	if sh.Reading == decide.Answered {
		ann[pre+ledger.AnnTriageSuffixShadow] = sh.Value
		if primaryAnswered && primaryValue != sh.Value {
			ann[pre+ledger.AnnTriageSuffixDisagree] = "true"
		}
	}
	return ann
}

// slotBackend names the backend whose reading sr is. The router merges slots
// answered by different backends and tags each one "backend=<name>" in
// Detail, so the whole answer's Backend ("d1-ultra+llm") cannot be used to pick a
// calibration. Without a tag (a single backend answered directly) the
// answer's Backend is the slot's.
func slotBackend(a decide.Answer, sr decide.SlotReading) string {
	for _, part := range strings.Split(sr.Detail, ";") {
		if b, ok := strings.CutPrefix(strings.TrimSpace(part), "backend="); ok {
			return b
		}
	}
	return a.Backend
}

// modelTag prefixes the Detail part that names the model a reading came from.
const modelTag = "model="

// TagModel returns detail with a "model=<model>" part appended, the tag
// shadowAnnotations records as triage.<slot>.shadow_model. A tier that knows
// which model it asked (the escalation tier) tags each reading with it. A
// model id that could not be read back whole (empty, or holding ';', '=',
// whitespace or a control character) is not tagged, so no reading ever names a
// wrong model; it then names none.
func TagModel(detail, model string) string {
	if model == "" || strings.ContainsFunc(model, func(r rune) bool {
		return r == ';' || r == '=' || unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return detail
	}
	if detail != "" {
		detail += ";"
	}
	return detail + modelTag + model
}

// slotModel is the model a TagModel tag on sr names, or "".
func slotModel(sr decide.SlotReading) string {
	for _, part := range strings.Split(sr.Detail, ";") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(part), modelTag); ok {
			return m
		}
	}
	return ""
}

// bindText writes the text binding of a reading of p into ann under the given
// description, title and location keys: posting.RawSHA256 of each raw field.
func bindText(ann map[string]string, p posting.Posting, desc, title, location string) {
	ann[desc] = posting.RawSHA256(p.Description)
	ann[title] = posting.RawSHA256(p.Title)
	ann[location] = posting.RawSHA256(p.Location)
}

// DropRule drops a posting whose Slot is answered with one of Values by a
// backend whose calibration clears that backend's threshold. A threshold of
// zero disables dropping on that backend, so an unset field never drops. A
// title reading (EvaluateTitle) is deterministic and has no threshold: the
// rule drops it whenever its slot and value are read from the title.
type DropRule struct {
	Slot              string
	Values            []string
	MinOpenRouterProb float64
	MinLappiScore     float64
}

// ListedLocationCaps describes what a board's listing row may omit about a
// posting's location until its detail endpoint is fetched (mirrors
// config.ListedLocationCaps so pipeline does not import config).
type ListedLocationCaps struct {
	// MissingCountry means the listing row omits country, deferring all
	// location exclusions until detail arrives.
	MissingCountry        bool
	MayHaveExtraLocations bool
	MayBeRemote           bool
}

// DropPolicy is Rule 7: decisions annotate, this engine rule decides.
type DropPolicy struct {
	Rules []DropRule
	// OpenRouter names the backend whose probability MinOpenRouterProb is
	// compared with: the configured OpenRouter decision model
	// (config.Decide.OpenRouterName). Empty means no backend drops on a
	// probability. The name is matched exactly, so another backend speaking
	// the same wire shape (the local shadow) never drops.
	OpenRouter string
	// ReadTitle reads triage slot values from a posting's title alone
	// (config.TitleSignals.Reads); nil reads nothing.
	ReadTitle func(title string) []TitleReading
	// Exclude reports why the owner's exclusions (config.Exclude.Match) drop a
	// posting; nil excludes nothing. It reads the posting's own fields, never
	// a model's reading, so it drops with no threshold.
	Exclude func(p posting.Posting) (why string, ok bool)
	// ExcludeListed is Exclude for a listing row whose location fields may be
	// incomplete according to caps (config.Exclude.MatchListed). When nil,
	// listing-time prefiltering falls back to Exclude.
	ExcludeListed func(p posting.Posting, caps ListedLocationCaps) (why string, ok bool)
	// ExcludeUnreadable reports that a location rule of Exclude could not read
	// the posting's location, so Exclude kept it without having judged it
	// (config.Exclude.LocationUnreadable); nil reports nothing. The exclusion
	// stage counts such a posting as kept unchecked (CauseLocationUnreadable).
	ExcludeUnreadable func(p posting.Posting) bool
	// ExcludeReadsDescriptions reports whether Exclude inspects
	// Posting.Description (config.Exclude.ReadsDescriptions). A nil function
	// conservatively assumes Exclude reads descriptions whenever Exclude is
	// non-nil, keeping direct DropPolicy{Exclude: ...} callers safe.
	ExcludeReadsDescriptions func() bool
}

// TitleBackend is the backend name a title reading is recorded under.
const TitleBackend = "title"

// ExcludeBackend is the triage backend recorded on a posting an exclusion
// dropped before any backend was asked.
const ExcludeBackend = "exclude"

// AnnExcluded is the drop reason on a posting an exclusion dropped, at triage
// or by ApplyExclusions; it is cleared when the posting is reopened.
const AnnExcluded = "exclude.matched"

// Bypass annotations record when a protected posting (user-marked, or every
// posting during a fail-open marks outage) matched a deterministic exclusion
// or title rule and was kept instead of dropped. They start with
// ledger.AnnTriagePrefix so a clean re-triage or reopen forgets them
// automatically, and do not end in .reading or .backend so slot parsers ignore
// them.
const (
	AnnPrefilterBypassed        = ledger.AnnTriagePrefix + "prefilter_bypassed"
	AnnPrefilterBypassedBackend = ledger.AnnTriagePrefix + "prefilter_bypassed_backend"
	AnnPrefilterBypassedReason  = ledger.AnnTriagePrefix + "prefilter_bypassed_reason"
)

// ProtectionMode classifies why (if at all) a posting is protected from
// deterministic prefilter drops (exclusions and title rules).
type ProtectionMode string

const (
	// ProtectionNone means the posting is unprotected and subject to all
	// deterministic prefilter drops.
	ProtectionNone ProtectionMode = ""
	// ProtectionMarked means the user explicitly marked the posting.
	ProtectionMarked ProtectionMode = "marked"
	// ProtectionFailOpen means the marks directory could not be read, so every
	// posting is conservatively protected to avoid dropping a marked role.
	ProtectionFailOpen ProtectionMode = "fail_open"
)

// Protected reports whether m protects a posting from deterministic drops.
func (m ProtectionMode) Protected() bool {
	return m == ProtectionMarked || m == ProtectionFailOpen
}

// ProtectionResolver resolves the protection mode for a posting key.
type ProtectionResolver func(posting.Key) ProtectionMode

// Mode resolves k's protection mode, returning ProtectionNone when r is nil.
func (r ProtectionResolver) Mode(k posting.Key) ProtectionMode {
	if r == nil {
		return ProtectionNone
	}
	return r(k)
}

// Bool adapts r to a legacy boolean protection predicate.
func (r ProtectionResolver) Bool() func(posting.Key) bool {
	if r == nil {
		return nil
	}
	return func(k posting.Key) bool {
		return r(k).Protected()
	}
}

// ProtectFunc adapts a legacy boolean protect predicate into a
// ProtectionResolver. If protect is nil, it returns nil. When protect(k) is
// true it returns mode (defaulting to ProtectionMarked if mode is unprotected).
func ProtectFunc(protect func(posting.Key) bool, mode ProtectionMode) ProtectionResolver {
	if protect == nil {
		return nil
	}
	if !mode.Protected() {
		mode = ProtectionMarked
	}
	return func(k posting.Key) ProtectionMode {
		if protect(k) {
			return mode
		}
		return ProtectionNone
	}
}

// PolicyEvalOutcome is the structured result of evaluating deterministic
// prefilter rules (exclusions and title rules) against a posting under a
// protection mode.
type PolicyEvalOutcome struct {
	// Answer is the deterministic Answer produced when Dropped is true.
	Answer decide.Answer
	// Reason is the drop reason when Dropped is true.
	Reason string
	// Dropped is true when an unprotected posting matched an exclusion or
	// title rule. Always false when Protection.Protected() is true.
	Dropped bool
	// Protection is the protection mode that applied to this evaluation.
	Protection ProtectionMode
	// Bypassed is true when Protection.Protected() prevented a deterministic
	// drop that otherwise would have occurred.
	Bypassed bool
	// BypassedBackend is the backend that matched (ExcludeBackend or
	// TitleBackend) when Bypassed is true.
	BypassedBackend string
	// BypassedReason is the rule reason that matched when Bypassed is true.
	BypassedReason string
}

// excludeReadsDescriptions reports whether p's exclusions need
// Posting.Description. When Exclude is nil, nothing is excluded so descriptions
// are not read; when Exclude is set and ExcludeReadsDescriptions is nil, it
// conservatively returns true.
func (p DropPolicy) excludeReadsDescriptions() bool {
	if p.Exclude == nil {
		return false
	}
	return p.ExcludeReadsDescriptions == nil || p.ExcludeReadsDescriptions()
}

// excluded reports the drop reason p's exclusions give post, if any.
func (p DropPolicy) excluded(post posting.Posting) (string, bool) {
	if p.Exclude == nil {
		return "", false
	}
	why, ok := p.Exclude(post)
	if !ok {
		return "", false
	}
	return "excluded: " + why, true
}

// excludedListed reports the drop reason p's listing-time exclusions give post
// under caps, if any.
func (p DropPolicy) excludedListed(post posting.Posting, caps ListedLocationCaps) (string, bool) {
	if p.ExcludeListed != nil {
		why, ok := p.ExcludeListed(post, caps)
		if !ok {
			return "", false
		}
		return "excluded: " + why, true
	}
	return p.excluded(post)
}

// Prefilters reports whether the policy can drop a posting before any
// backend is asked: it has exclusions or reads titles.
func (p DropPolicy) Prefilters() bool {
	return p.Exclude != nil || p.ExcludeListed != nil || p.ReadTitle != nil
}

// EvaluateListed is EvaluatePosting for a listing row whose location fields
// may be partial according to caps: ExcludeListed runs first, then
// EvaluateTitle.
func (p DropPolicy) EvaluateListed(post posting.Posting, caps ListedLocationCaps) (a decide.Answer, reason string, dropped bool) {
	if why, ok := p.excludedListed(post, caps); ok {
		return decide.Answer{Backend: ExcludeBackend}, why, true
	}
	return p.EvaluateTitle(post.Title, post.Description)
}

// EvaluatePosting is what triage applies before asking any backend: an
// exclusion drops first, then EvaluateTitle. dropped false means the backends
// must read the posting, and the answer is to be discarded.
func (p DropPolicy) EvaluatePosting(post posting.Posting) (a decide.Answer, reason string, dropped bool) {
	return p.EvaluatePostingProtected("", post, nil)
}

// EvaluatePostingProtected is EvaluatePosting for an existing ledger record:
// when protect reports key as protected (marked by the owner, or unreadable
// marks failing open), both exclusions and title rules are bypassed and the
// posting is never dropped.
func (p DropPolicy) EvaluatePostingProtected(key posting.Key, post posting.Posting, protect func(posting.Key) bool) (a decide.Answer, reason string, dropped bool) {
	mode := ProtectionNone
	if protect != nil && protect(key) {
		mode = ProtectionMarked
	}
	out := p.EvaluatePostingWithProtection(post, mode)
	return out.Answer, out.Reason, out.Dropped
}

// EvaluatePostingWithProtection evaluates exclusions and title rules against
// post under mode. When mode.Protected() is true, the posting is never dropped;
// if an exclusion or title rule would have dropped it, the returned outcome
// reports Dropped=false, Bypassed=true, and the bypassed backend and reason.
func (p DropPolicy) EvaluatePostingWithProtection(post posting.Posting, mode ProtectionMode) PolicyEvalOutcome {
	return p.evaluatePostingWithProtection(post, post.Description, mode)
}

func (p DropPolicy) evaluatePostingWithProtection(post posting.Posting, titleDesc string, mode ProtectionMode) PolicyEvalOutcome {
	out := PolicyEvalOutcome{Protection: mode}
	if why, ok := p.excluded(post); ok {
		if mode.Protected() {
			out.Bypassed = true
			out.BypassedBackend = ExcludeBackend
			out.BypassedReason = why
			return out
		}
		out.Answer = decide.Answer{Backend: ExcludeBackend}
		out.Reason = why
		out.Dropped = true
		return out
	}
	if a, why, dropped := p.EvaluateTitle(post.Title, titleDesc); dropped {
		if mode.Protected() {
			out.Bypassed = true
			out.BypassedBackend = TitleBackend
			out.BypassedReason = why
			return out
		}
		out.Answer = a
		out.Reason = why
		out.Dropped = true
		return out
	}
	return out
}

// TitleReading is one slot value read from a title, and the phrase matched.
type TitleReading struct {
	Slot, Value, Matched string
}

// EvaluateTitle reads the title and reports whether a rule drops it. A title
// reading is deterministic, so a rule whose slot and value it matches drops
// with no calibration threshold; a ruled slot the title does not read is not
// a reason for Unsure, it is left to the backends. dropped false means the
// backends must read the posting, and the answer is to be discarded.
//
// description is the posting's own text, read only for its year figures: a
// title read as staff_plus requires non-empty description text and abstains
// when stated years ask for fewer than staff-level years (expyears.BelowStaff),
// since some companies title every role "Staff".
func (p DropPolicy) EvaluateTitle(title, description string) (a decide.Answer, reason string, dropped bool) {
	if p.ReadTitle == nil {
		return decide.Answer{}, "", false
	}
	reads := p.ReadTitle(title)
	if slices.ContainsFunc(reads, isStaffReading) {
		if strings.TrimSpace(description) == "" {
			reads = slices.DeleteFunc(slices.Clone(reads), isStaffReading)
		} else if _, below := expyears.BelowStaff(description); below {
			reads = slices.DeleteFunc(slices.Clone(reads), isStaffReading)
		}
	}
	if len(reads) == 0 {
		return decide.Answer{}, "", false
	}
	a = decide.Answer{Backend: TitleBackend, Slots: make(map[string]decide.SlotReading, len(reads))}
	for _, r := range reads {
		a.Slots[r.Slot] = decide.SlotReading{Reading: decide.Answered, Value: r.Value}
	}
	for _, rule := range p.Rules {
		for _, r := range reads {
			if r.Slot == rule.Slot && contains(rule.Values, r.Value) {
				return a, fmt.Sprintf("slot %q = %q: title matched %q", r.Slot, r.Value, r.Matched), true
			}
		}
	}
	return decide.Answer{}, "", false
}

// titleReadsStaff reports whether the policy reads title as staff level, the
// one title verdict that depends on the posting's description.
func (p DropPolicy) titleReadsStaff(title string) bool {
	return p.ReadTitle != nil && slices.ContainsFunc(p.ReadTitle(title), isStaffReading)
}

// isStaffReading is a title reading of seniority as staff_plus.
func isStaffReading(r TitleReading) bool {
	return r.Slot == "seniority" && r.Value == expyears.ValueStaff
}

// answerReadsStaff reports whether a carries an answered seniority reading of
// staff_plus, the one model verdict that depends on the posting's description.
func answerReadsStaff(a decide.Answer) bool {
	sr, ok := a.Slots["seniority"]
	return ok && sr.Reading == decide.Answered && sr.Value == expyears.ValueStaff
}

// effectiveSlotValue applies expyears.BelowStaff to a staff_plus seniority
// reading during rule evaluation without mutating the stored reading (Rule 7).
func effectiveSlotValue(slot, value, description string) string {
	if slot == "seniority" && value == expyears.ValueStaff {
		if level, below := expyears.BelowStaff(description); below {
			return level
		}
	}
	return value
}

// Evaluate maps an answer to Dropped, Unsure or Triaged with a reason that
// names the slot and value. A confident drop wins over an uncertain slot.
func (p DropPolicy) Evaluate(a decide.Answer) (posting.Status, string) {
	st, reason, _ := p.evaluate(a, "")
	return st, reason
}

// EvaluateForDescription is Evaluate with the posting's description available
// to guard staff_plus seniority readings via expyears.BelowStaff. The stored
// answer is never modified (Rule 7): any senior/mid substitution applies only
// while matching p.Rules.
func (p DropPolicy) EvaluateForDescription(a decide.Answer, description string) (posting.Status, string) {
	st, reason, _ := p.evaluate(a, description)
	return st, reason
}

// evaluate is EvaluateForDescription, also reporting whether an Unsure verdict
// came from semantic uncertainty (missing slot, Abstained, Refused, Failed, or
// unknown reading) rather than purely from outage readings (Unavailable,
// NotAsked). Rule 7: a posting with a missing or outaged ruled slot is never
// dropped on that slot.
func (p DropPolicy) evaluate(a decide.Answer, description string) (status posting.Status, reason string, semanticUnsure bool) {
	var semantic, outage []string
	for _, rule := range p.Rules {
		sr, ok := a.Slots[rule.Slot]
		if !ok {
			semantic = append(semantic, fmt.Sprintf("slot %q missing from answer", rule.Slot))
			continue
		}
		if sr.Reading != decide.Answered {
			msg := fmt.Sprintf("slot %q %s", rule.Slot, sr.Reading)
			if outageReading(sr.Reading) {
				outage = append(outage, msg)
			} else {
				semantic = append(semantic, msg)
			}
			continue
		}
		val := effectiveSlotValue(rule.Slot, sr.Value, description)
		if !contains(rule.Values, val) {
			continue
		}
		if why, ok := p.calibrated(slotBackend(a, sr), sr, rule); ok {
			return posting.Dropped, fmt.Sprintf("slot %q = %q: %s", rule.Slot, val, why), false
		}
	}
	if len(semantic) > 0 {
		slices.Sort(semantic)
		return posting.Unsure, semantic[0], true
	}
	if len(outage) > 0 {
		slices.Sort(outage)
		for _, sr := range a.Slots {
			if sr.Reading != decide.Answered && !outageReading(sr.Reading) {
				return posting.Unsure, outage[0], true
			}
		}
		return posting.Unsure, outage[0], false
	}
	return posting.Triaged, "triaged", false
}

// calibrated reports whether the backend's own calibration clears the rule.
// Only the configured OpenRouter model and Lappi can; an LLM answer carries
// none and never drops, and neither does any backend not named here.
func (p DropPolicy) calibrated(backend string, sr decide.SlotReading, rule DropRule) (string, bool) {
	switch {
	case p.OpenRouter != "" && backend == p.OpenRouter:
		if sr.Jev != nil && rule.MinOpenRouterProb > 0 && sr.Jev.Probability >= rule.MinOpenRouterProb {
			return fmt.Sprintf("%s p=%.3f >= %.3f", backend, sr.Jev.Probability, rule.MinOpenRouterProb), true
		}
	case backend == "lappi":
		if sr.Lappi != nil && rule.MinLappiScore > 0 && sr.Lappi.Score >= rule.MinLappiScore {
			return fmt.Sprintf("lappi score=%.3f >= %.3f", sr.Lappi.Score, rule.MinLappiScore), true
		}
	}
	return "", false
}

func contains(vs []string, v string) bool {
	for _, x := range vs {
		if x == v {
			return true
		}
	}
	return false
}
