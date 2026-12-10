package pipeline

import (
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Cross-board posting clusterer. Resolves open job-board postings across job
// boards and employer boards into flat clusters rooted at the highest-ranked
// survivor (nearDupRank: employer first, then earliest FirstSeen, then key):
//
//   - Canonical URL clusters (resolveURLClusters) run before stage-7 shingling,
//     folding job-board copies that share a non-ambiguous canonical posting URL
//     (joburl.CanonicalKey) with a higher-ranked non-conflicting posting without
//     shingling their descriptions.
//   - Content clusters (in decide) allow job-board postings to match both
//     employer postings and higher-ranked job-board postings using related
//     companies, cut titles, non-conflicting places (placeFitOf /
//     boardToBoardPlaceFit), and symmetric text containment, while resolving
//     multi-hop matches directly onto the cluster's flat root survivor.
//   - Chain flattening (flattenDuplicateChains) retargets any existing
//     non-protected Duplicate whose survivor was demoted in this or an earlier
//     run directly to its open flat root survivor, so closing a middle board
//     never strands a live copy behind survivorGone.
//
// Every cluster is bounded by NearDupClusterMaxSize and checked for place and
// company conflicts against the cluster's existing members so transitive chains
// never merge conflicting cities, states, countries, or unrelated employers.

const (
	// DupMethodURL is AnnDupMethod's value for a cross-board duplicate folded
	// by a shared canonical posting URL (joburl.CanonicalKey).
	DupMethodURL = "url"

	// NearDupClusterMaxSize bounds the number of postings that may join one
	// cross-board cluster (and the fan-out of a single canonical URL).
	NearDupClusterMaxSize = 32

	// nearDupMaxChainHops bounds pointer chasing when flattening existing
	// Duplicate chains.
	nearDupMaxChainHops = 16
)

// buildURLIndex indexes recs (already in nearDupRank order) by their canonical
// posting URLs (joburl.CanonicalKey on URL and ApplyURL). Ambiguous URLs
// (claimed by more than one employer posting or more than NearDupClusterMaxSize
// postings) and employer-only URLs are excluded.
func buildURLIndex(recs []*dupRec) (map[string][]int, [][]string) {
	raw := map[string][]int{}
	recURLs := make([][]string, len(recs))
	for i, r := range recs {
		p := r.rec.Posting
		if p.URL == "" && p.ApplyURL == "" {
			continue
		}
		var ks []string
		for _, link := range []string{p.URL, p.ApplyURL} {
			if link == "" {
				continue
			}
			if u, ok := joburl.CanonicalKey(link); ok && (len(ks) == 0 || ks[0] != u) {
				ks = append(ks, u)
				raw[u] = append(raw[u], i)
			}
		}
		if len(ks) > 0 {
			recURLs[i] = ks
		}
	}
	byURL := make(map[string][]int, len(raw))
	for u, ids := range raw {
		if len(ids) < 2 || len(ids) > NearDupClusterMaxSize {
			continue
		}
		emp, board := 0, 0
		for _, id := range ids {
			if recs[id].tier == tierEmployer {
				emp++
			} else {
				board++
			}
		}
		// Preserve urlTwin uniqueness (n == 1) against ambiguous URLs claimed by
		// multiple distinct employer postings, and leave employer-only URLs to
		// reconcile_identity.go.
		if emp > 1 || board == 0 {
			continue
		}
		byURL[u] = ids
	}
	return byURL, recURLs
}

// boardToBoardPlaceFit checks whether two job-board postings have
// non-conflicting places. Unlike board-to-employer placeFitOf (which checks
// board subset of employer), two job boards are symmetric: either board may
// list the narrower city or state while the other lists the multi-city set.
// Conflicting cities, states, or countries still return placeConflict in both
// directions.
func boardToBoardPlaceFit(a, b *placeParse) placeFit {
	if fit := placeFitOf(a, b); fit != placeConflict {
		return fit
	}
	return placeFitOf(b, a)
}

// symmetricContainment is the larger share of one job-board posting's window
// shingles found in the other's whole text, guarded symmetrically in both
// directions by NearDupContainMinWords and NearDupContainMinRatio so a short
// boilerplate excerpt on either board never folds onto a much longer posting.
func symmetricContainment(a, b *dupRec) float64 {
	c := 0.0
	if a.words >= NearDupContainMinWords {
		fb := b.fullText()
		a.fullText() // sets a.fullWords
		if b.fullWords > 0 && float64(a.fullWords) >= NearDupContainMinRatio*float64(b.fullWords) {
			c = shareIn(a.shingle, fb)
		}
	}
	if b.words >= NearDupContainMinWords {
		fa := a.fullText()
		b.fullText() // sets b.fullWords
		if a.fullWords > 0 && float64(b.fullWords) >= NearDupContainMinRatio*float64(a.fullWords) {
			c = max(c, shareIn(b.shingle, fa))
		}
	}
	return c
}

// rootOf returns the flat root survivor index of posting j in the current run.
func (d *nearDup) rootOf(j int) int {
	if d.root == nil {
		return j
	}
	cur := j
	for hops := 0; hops < nearDupMaxChainHops; hops++ {
		next, ok := d.root[cur]
		if !ok || next == cur {
			break
		}
		cur = next
	}
	if cur != j {
		d.root[j] = cur
	}
	return cur
}

// addToCluster records that posting i was demoted into rootIdx's cluster.
func (d *nearDup) addToCluster(rootIdx, i int) {
	if d.root == nil {
		d.root = map[int]int{}
	}
	if d.clusterMembers == nil {
		d.clusterMembers = map[int][]int{}
	}
	d.root[i] = rootIdx
	ms := d.clusterMembers[rootIdx]
	if len(ms) == 0 {
		ms = []int{rootIdx}
	}
	if !slices.Contains(ms, i) {
		ms = append(ms, i)
	}
	d.clusterMembers[rootIdx] = ms
}

// canJoinCluster verifies that job-board posting i may safely join rootIdx's
// cluster without exceeding NearDupClusterMaxSize or violating strict place
// or company conflict checks against the cluster's root and existing members.
func (d *nearDup) canJoinCluster(i, rootIdx int, byURL bool) (placeFit, bool) {
	if i == rootIdx {
		return placeConflict, false
	}
	members := d.clusterMembers[rootIdx]
	if len(members) >= NearDupClusterMaxSize {
		return placeConflict, false
	}
	a, root := d.recs[i], d.recs[rootIdx]
	if a.rec.Key == root.rec.Key {
		return placeConflict, false
	}
	var rootFit placeFit
	if a.loc == root.loc {
		rootFit = placeEqual
	} else if root.tier == tierEmployer {
		rootFit = placeFitOf(a.place(), root.place())
	} else {
		rootFit = boardToBoardPlaceFit(a.place(), root.place())
	}
	if rootFit == placeConflict {
		return placeConflict, false
	}
	// Prevent transitive place drift (e.g. Austin -- United States -- Seattle)
	// by verifying non-conflict against every member already in the cluster.
	for _, m := range members {
		if m == rootIdx || m == i {
			continue
		}
		if a.loc != d.recs[m].loc && boardToBoardPlaceFit(a.place(), d.recs[m].place()) == placeConflict {
			return placeConflict, false
		}
	}
	// Prevent transitive company drift across unrelated employers (e.g.
	// "Acme" -- "Acme Labs" -- "Labs") for content-based joins.
	if !byURL && a.company != root.company && !relatedCompany(a.company, root.company) {
		return placeConflict, false
	}
	return rootFit, true
}

// resolveURLClusters resolves cross-board postings that share a non-ambiguous
// canonical posting URL before pre-warm and stage-7 shingling, electing the
// highest-ranked survivor (nearDupRank) per URL cluster and skipping shingling
// for every resolved copy.
func (d *nearDup) resolveURLClusters(order []int, urlIndex map[string][]int, recURLs [][]string) {
	if len(urlIndex) == 0 || d.expired() {
		return
	}
	for _, i := range order {
		if d.pctx.Err() != nil || d.expired() {
			d.cut = true
			return
		}
		if d.out[i] != nil {
			continue
		}
		a := d.recs[i]
		if a.tier != tierJobBoard || len(recURLs[i]) == 0 {
			continue
		}
		var dup, shown dupMatch
		var haveDup, haveShown bool
		for _, u := range recURLs[i] {
			ids := urlIndex[u]
			if len(ids) < 2 {
				continue
			}
			for _, j := range ids {
				if j >= i {
					break // ids is in nearDupRank order
				}
				rootIdx := d.rootOf(j)
				if rootIdx >= i {
					continue
				}
				fit, ok := d.canJoinCluster(i, rootIdx, true)
				if !ok {
					continue
				}
				m := dupMatch{j: rootIdx, score: 1.0, byURL: true}
				if a.loc != d.recs[rootIdx].loc {
					m.widened = true
					if placeFitWidens(fit) {
						m.widen |= widenPlace
					}
				}
				if !haveDup || m.j < dup.j {
					dup, haveDup = m, true
				}
				if d.recs[rootIdx].rec.Status == posting.Digested && (!haveShown || m.j < shown.j) {
					shown, haveShown = m, true
				}
				break // lowest-ranked (highest-priority) survivor for this URL found
			}
		}
		if !haveDup {
			continue
		}
		digested := a.subj == subjDigestedBoard
		waiting := false
		if digested {
			if !haveShown {
				waiting = true
			} else {
				dup, haveDup = shown, haveShown
			}
		}
		protected := !waiting && (d.opt.Protected != nil && d.opt.Protected(a.rec.Key) ||
			digested && d.opt.WorkedOn != nil && d.opt.WorkedOn(a.rec.Key, d.recs[dup.j].rec.Key))
		if protected || waiting {
			// Let stage-7 decide handle candidate/waiting annotations if needed,
			// or record waiting/kept when no text match would see it.
			o := &nearDupOutcome{}
			if waiting {
				d.rep.DigestedBoardWaiting++
			} else if digested {
				d.rep.DigestedBoardKept++
			}
			want := map[string]string{}
			if a.company == d.recs[dup.j].company {
				want[AnnDupCandidateOf] = string(d.recs[dup.j].rec.Key)
				want[AnnDupScore] = scoreText(dup.score)
				if digested && a.rec.Annotations[AnnDupCandidateOf] == want[AnnDupCandidateOf] {
					want[AnnDupCosine] = a.rec.Annotations[AnnDupCosine]
				}
				d.rep.Candidates++
			}
			ann := map[string]string{}
			for _, k := range []string{AnnDupCandidateOf, AnnDupSiblingOf, AnnDupScore, AnnDupCosine, AnnDupContainment} {
				if a.rec.Annotations[k] != want[k] {
					ann[k] = want[k]
				}
			}
			if len(ann) > 0 {
				o.event = &ledger.Event{V: ledger.SchemaVersion, At: d.now, Key: a.rec.Key, Status: a.rec.Status,
					Annotations: ann, Reason: "near-duplicate annotation"}
			}
			d.out[i] = o
			continue
		}
		o := &nearDupOutcome{
			demoted: true,
			event:   duplicateEvent(d.now, a, d.recs[dup.j], dup),
		}
		d.addToCluster(dup.j, i)
		d.rep.Duplicates++
		if dup.widened {
			d.rep.PlaceWidened++
		}
		if dup.widen&widenPlace != 0 {
			d.rep.PlaceFitWidened++
		}
		if digested {
			d.rep.DigestedBoardDuplicates++
		}
		d.out[i] = o
	}
}

// flattenDuplicateChains retargets any existing non-protected Duplicate record
// whose survivor was demoted (in this run or an earlier one) directly to its
// open flat root survivor, preserving AnnDupMethod, AnnDupWidened,
// AnnDupContainment, AnnDupScore, and DuplicateFromKey annotations.
func flattenDuplicateChains(now time.Time, closedDups []ledger.Record, recs []*dupRec, out []*nearDupOutcome, protected func(posting.Key) bool) []ledger.Event {
	if len(closedDups) == 0 {
		return nil
	}
	parent := make(map[posting.Key]posting.Key, len(closedDups))
	for _, r := range closedDups {
		if of := posting.Key(r.Annotations[DuplicateOfKey]); of != "" {
			parent[r.Key] = of
		}
	}
	openStatus := make(map[posting.Key]posting.Status, len(recs))
	for i, r := range recs {
		if o := out[i]; o != nil && o.demoted && o.event != nil {
			if of := posting.Key(o.event.Annotations[DuplicateOfKey]); of != "" {
				parent[r.rec.Key] = of
			}
			continue
		}
		openStatus[r.rec.Key] = r.rec.Status
	}
	var evs []ledger.Event
	for _, r := range closedDups {
		target := posting.Key(r.Annotations[DuplicateOfKey])
		if target == "" {
			continue
		}
		cur := target
		cycled := false
		for hops := 0; hops < nearDupMaxChainHops; hops++ {
			next, ok := parent[cur]
			if !ok || next == "" || next == cur {
				break
			}
			if next == r.Key {
				cycled = true
				break
			}
			cur = next
		}
		if cycled || cur == target {
			continue
		}
		rootSt, isOpen := openStatus[cur]
		if !isOpen {
			continue
		}
		if protected != nil && protected(r.Key) {
			continue
		}
		if from, ok := rememberedStatus(r); ok && from == posting.Digested && rootSt != posting.Digested {
			continue
		}
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         r.Key,
			Status:      posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(cur)},
			Reason:      "retargeted duplicate of " + string(cur) + " (flattened chain from " + string(target) + ")",
		})
	}
	return evs
}
