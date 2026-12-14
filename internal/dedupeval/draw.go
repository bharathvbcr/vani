package dedupeval

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

const (
	// maxCrossCompanyPerRole caps postings examined per normalized role when
	// building cross-company near-miss pairs, keeping draw bounded on large
	// ledgers.
	maxCrossCompanyPerRole = 40
	// maxCrossCompanyPairsPerRole caps candidate pairs generated per role.
	maxCrossCompanyPairsPerRole = 30
)

// DrawOptions configures Draw.
type DrawOptions struct {
	N    int       // maximum number of pairs to draw (1..MaxBatch)
	Seed int64     // deterministic RNG seed
	Now  time.Time // timestamp for drawn_at (defaults to time.Now().UTC())
}

// DrawResult summarizes a stratified draw.
type DrawResult struct {
	Drawn        []DrawnPair    `json:"drawn"`
	ByStratum    map[string]int `json:"by_stratum"`
	PoolByStratum map[string]int `json:"pool_by_stratum"`
	SkippedLabeled int          `json:"skipped_labeled"`
	Seed         int64          `json:"seed"`
}

type rawPair struct {
	stratum string
	method  string
	recA    ledger.Record
	recB    ledger.Record
	keyLo   posting.Key
	keyHi   posting.Key
}

// Draw samples up to opts.N stratified posting pairs from a read-only ledger
// snapshot, writes sanitized posting snapshots exclusively under store.TextDir(),
// and writes the drawn queue to textDir/drawn.jsonl. Existing labeled pairs in
// store.LabelDir() are skipped.
func Draw(recs []ledger.Record, store *Store, opts DrawOptions) (DrawResult, error) {
	if store == nil {
		return DrawResult{}, fmt.Errorf("dedupeval: store is required")
	}
	if opts.N < 1 || opts.N > MaxBatch {
		return DrawResult{}, fmt.Errorf("dedupeval: draw count %d must be within 1..%d", opts.N, MaxBatch)
	}
	if err := CheckOutsideGitRepo(store.TextDir()); err != nil {
		return DrawResult{}, err
	}
	_, existingLabels, err := store.LoadLabels()
	if err != nil {
		return DrawResult{}, fmt.Errorf("dedupeval: existing labels unreadable: %w", err)
	}
	now := opts.Now
	if now.IsZero() {
		now = store.now().UTC()
	}

	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}

	seenKeys := map[string]bool{}
	pools := make(map[string][]rawPair, len(AllStrata))

	addPair := func(stratum, method string, a, b ledger.Record) {
		if a.Key == "" || b.Key == "" || a.Key == b.Key {
			return
		}
		if strings.TrimSpace(a.Posting.Description) == "" || strings.TrimSpace(b.Posting.Description) == "" {
			return
		}
		lo, hi := a, b
		if hi.Key < lo.Key {
			lo, hi = hi, lo
		}
		pairKey := string(lo.Key) + "\x00" + string(hi.Key)
		if seenKeys[pairKey] {
			return
		}
		seenKeys[pairKey] = true
		pools[stratum] = append(pools[stratum], rawPair{
			stratum: stratum,
			method:  method,
			recA:    lo,
			recB:    hi,
			keyLo:   lo.Key,
			keyHi:   hi.Key,
		})
	}

	// Sort records by key first so pool construction is independent of input order.
	sortedRecs := slices.Clone(recs)
	slices.SortFunc(sortedRecs, func(a, b ledger.Record) int {
		return cmp.Compare(a.Key, b.Key)
	})

	// 1. Folded duplicates across every AnnDupMethod value, plus unmerged
	// AnnDupCandidateOf and AnnDupSiblingOf pairs.
	for _, r := range sortedRecs {
		if r.Status == posting.Duplicate {
			targetKey := posting.Key(r.Annotations[pipeline.DuplicateOfKey])
			if target, ok := byKey[targetKey]; ok {
				method := r.Annotations[pipeline.AnnDupMethod]
				if stratum := dupMethodStratum(method); stratum != "" {
					addPair(stratum, method, r, target)
				}
			}
			continue
		}
		if candKey := posting.Key(r.Annotations[pipeline.AnnDupCandidateOf]); candKey != "" {
			if target, ok := byKey[candKey]; ok {
				addPair(StratumCandidate, "candidate", r, target)
			}
		}
		if sibKey := posting.Key(r.Annotations[pipeline.AnnDupSiblingOf]); sibKey != "" {
			if target, ok := byKey[sibKey]; ok {
				addPair(StratumSibling, "sibling", r, target)
			}
		}
	}

	// 2. Same-role cross-company near misses (exercises agency/template risks).
	roleGroups := map[string][]ledger.Record{}
	for _, r := range sortedRecs {
		if r.Status == posting.Duplicate || r.Status == posting.Dead {
			continue
		}
		role := normalizeRole(r.Posting.Title)
		comp := normalizeCompany(r.Posting.Company)
		if role == "" || comp == "" {
			continue
		}
		if len(textsim.Words(r.Posting.Description, textsim.DefaultMaxBytes)) < pipeline.NearDupMinWords {
			continue
		}
		if len(roleGroups[role]) < maxCrossCompanyPerRole {
			roleGroups[role] = append(roleGroups[role], r)
		}
	}
	roles := make([]string, 0, len(roleGroups))
	for role := range roleGroups {
		roles = append(roles, role)
	}
	slices.Sort(roles)
	for _, role := range roles {
		grp := roleGroups[role]
		added := 0
		for i := 0; i < len(grp) && added < maxCrossCompanyPairsPerRole; i++ {
			compI := normalizeCompany(grp[i].Posting.Company)
			for j := i + 1; j < len(grp) && added < maxCrossCompanyPairsPerRole; j++ {
				compJ := normalizeCompany(grp[j].Posting.Company)
				if compI == compJ {
					continue
				}
				before := len(pools[StratumNearMissCrossComp])
				addPair(StratumNearMissCrossComp, "cross-company-role", grp[i], grp[j])
				if len(pools[StratumNearMissCrossComp]) > before {
					added++
				}
			}
		}
	}

	// Canonical sort within each stratum and shuffle deterministically with seed.
	rng := rand.New(rand.NewSource(opts.Seed))
	poolCounts := make(map[string]int, len(AllStrata))
	for _, st := range AllStrata {
		p := pools[st]
		slices.SortFunc(p, func(a, b rawPair) int {
			if c := cmp.Compare(a.keyLo, b.keyLo); c != 0 {
				return c
			}
			return cmp.Compare(a.keyHi, b.keyHi)
		})
		poolCounts[st] = len(p)
		rng.Shuffle(len(p), func(i, j int) { p[i], p[j] = p[j], p[i] })
		pools[st] = p
	}

	// Round-robin stratified selection across non-empty strata up to opts.N.
	cursors := make(map[string]int, len(AllStrata))
	byStratum := make(map[string]int, len(AllStrata))
	var drawn []DrawnPair
	skippedLabeled := 0
	seenPairIDs := map[string]bool{}

	for len(drawn) < opts.N {
		progressed := false
		for _, st := range AllStrata {
			if len(drawn) >= opts.N {
				break
			}
			pool := pools[st]
			for cursors[st] < len(pool) {
				cand := pool[cursors[st]]
				cursors[st]++
				snapA := SnapshotFromPosting(cand.recA.Posting)
				snapB := SnapshotFromPosting(cand.recB.Posting)
				hashA, err := hashSnapshot(snapA)
				if err != nil {
					return DrawResult{}, err
				}
				hashB, err := hashSnapshot(snapB)
				if err != nil {
					return DrawResult{}, err
				}
				if hashA == hashB {
					continue
				}
				pairID := PairIDFor(hashA, hashB)
				if _, already := existingLabels[pairID]; already {
					skippedLabeled++
					continue
				}
				if seenPairIDs[pairID] {
					continue
				}
				seenPairIDs[pairID] = true

				// Persist sanitized snapshots locally under textDir.
				hA, err := store.PutSnapshot(snapA)
				if err != nil {
					return DrawResult{}, err
				}
				hB, err := store.PutSnapshot(snapB)
				if err != nil {
					return DrawResult{}, err
				}
				hLo, hHi := CanonicalHashOrder(hA, hB)
				drawn = append(drawn, DrawnPair{
					V:       SchemaVersion,
					PairID:  pairID,
					HashA:   hLo,
					HashB:   hHi,
					Stratum: st,
					Method:  cand.method,
					Seed:    opts.Seed,
					DrawnAt: now.UTC(),
				})
				byStratum[st]++
				progressed = true
				break
			}
		}
		if !progressed {
			break
		}
	}

	if err := store.WriteDrawn(drawn); err != nil {
		return DrawResult{}, err
	}

	return DrawResult{
		Drawn:          drawn,
		ByStratum:      byStratum,
		PoolByStratum:  poolCounts,
		SkippedLabeled: skippedLabeled,
		Seed:           opts.Seed,
	}, nil
}

func dupMethodStratum(method string) string {
	switch method {
	case pipeline.DupMethodShingle:
		return StratumDupShingle
	case pipeline.DupMethodShingleBoard:
		return StratumDupShingleBoard
	case pipeline.DupMethodBoardFit:
		return StratumDupBoardFit
	case pipeline.DupMethodBoardTextFit:
		return StratumDupBoardTextFit
	default:
		return ""
	}
}

func hashSnapshot(snap PostingSnapshot) (string, error) {
	if snap.V == 0 {
		snap.V = SchemaVersion
	}
	// Reuse PutSnapshot's exact canonical JSON encoding via Store-independent marshal.
	raw, err := marshalSnapshot(snap)
	if err != nil {
		return "", err
	}
	return sha256Hex(raw), nil
}

func normalizeRole(title string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		} else {
			space = true
		}
	}
	return b.String()
}

func normalizeCompany(company string) string {
	return normalizeRole(company)
}
