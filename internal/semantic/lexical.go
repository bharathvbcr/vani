package semantic

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Pure-Go BM25 + TF-IDF Stage 1 lexical screening scorer.
//
// Runs identically on every OS and CPU architecture with zero third-party
// dependencies, zero native model startup, and zero network or LLM calls.
// Reuses Profile chunks (profile.go), ChunkPosting (text.go), calibration
// anchors (anchors.go), and job title phrase/track/seniority tables
// (jobveto.go).

const (
	// BM25 hyperparameters (Robertson-Walker defaults + query TF saturation).
	bm25K1 = 1.2
	bm25B  = 0.75
	bm25K3 = 1.2

	// Blend weights between normalized BM25 and TF-IDF cosine per chunk pair.
	bm25Weight  = 0.5
	tfidfWeight = 0.5

	// Strict input/token bounds so adversarial inputs stay bounded in time and
	// memory (MaxDescriptionBytes is enforced inside ChunkPosting).
	maxLexTokensPerChunk = 128
	maxLexUniquePerChunk = 96

	// minLexicalTokens is the minimum total lexical content tokens a posting
	// must yield before it can be scored; fewer tokens fail open (Unscoreable).
	minLexicalTokens = 4

	// Bounded target-to-posting track and seniority alignment adjustments.
	trackMatchBoost       = 0.04
	trackMismatchPenalty  = 0.04
	seniorityMatchBoost   = 0.03
	seniorityStarkPenalty = 0.06
)

// lexTechPhrases extends jobPhrases (jobveto.go) with common technical
// multi-word and punctuation-bearing aliases so both forms share lexical terms.
var lexTechPhrases = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`(?i)\bc\+\+`), " cpp "},
	{regexp.MustCompile(`(?i)\bc#`), " csharp "},
	{regexp.MustCompile(`(?i)\bnode\.?js\b`), " nodejs "},
	{regexp.MustCompile(`(?i)\breact\.?js\b`), " react "},
	{regexp.MustCompile(`(?i)\bnext\.?js\b`), " nextjs "},
	{regexp.MustCompile(`(?i)\bvue\.?js\b`), " vue "},
	{regexp.MustCompile(`(?i)\bci\s*/\s*cd\b`), " cicd "},
	{regexp.MustCompile(`(?i)\bsite\s+reliability\b`), " sre "},
	{regexp.MustCompile(`(?i)\bartificial\s+intelligence\b`), " ai "},
	{regexp.MustCompile(`(?i)\bdeep\s+learning\b`), " deeplearning ml "},
	{regexp.MustCompile(`(?i)\bnatural\s+language\s+processing\b`), " nlp "},
	{regexp.MustCompile(`(?i)\bcomputer\s+vision\b`), " computervision "},
	{regexp.MustCompile(`(?i)\bdistributed\s+systems?\b`), " distributedsystems systems "},
	{regexp.MustCompile(`(?i)\blarge\s+language\s+models?\b`), " llm "},
	{regexp.MustCompile(`(?i)\bdata\s+scien(?:ce|tist)\b`), " datascience data "},
	{regexp.MustCompile(`(?i)\bsoftware\s+engineer(?:ing)?\b`), " software engineer "},
	{regexp.MustCompile(`(?i)\bdev\s*ops\b`), " devops "},
	{regexp.MustCompile(`(?i)\bml\s*ops\b`), " mlops ml "},
}

// lexTokenAliases maps common abbreviations to canonical tokens.
var lexTokenAliases = map[string]string{
	"k8s":           "kubernetes",
	"golang":        "go",
	"postgres":      "postgresql",
	"js":            "javascript",
	"ts":            "typescript",
	"py":            "python",
	"tf":            "tensorflow",
	"llms":          "llm",
	"microservices": "microservice",
}

// lexGeneralStopwords filters high-frequency English glue words that carry no
// domain signal in job postings or resume bullets.
var lexGeneralStopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		a an the and or but if nor so yet for of in on at to by from up down out off over under
		into onto with without within about above across after against along among around before
		behind below beneath beside between beyond during except near through throughout toward
		towards upon via is are was were be been being am have has had having do does did doing
		will would shall should can could may might must this that these those it its they them
		their theirs we us our ours you your yours he him his she her hers who whom whose which
		what where when why how all any both each few more most other some such no not only own
		same than too very just also as well per etc role roles job position team teams work
		working company organization strong ability experience skills years year new
	`) {
		m[w] = true
	}
	return m
}()

// LexicalMatch is the deterministic Stage 1 lexical screening result for one
// posting.
type LexicalMatch struct {
	Score          float64    // calibrated score in [0, 1]
	Raw            float64    // uncalibrated aggregate BM25+TF-IDF score
	Evidence       []Evidence // top matching posting chunks and profile labels
	DistinctChunks int        // number of distinct posting chunks aggregated
	Tokens         int        // total content tokens extracted from posting
	Thin           bool       // true when DistinctChunks < minDistinctChunks
	Unscoreable    bool       // true when posting could not be scored (fail open)
	Reason         string     // short machine-readable explanation when Unscoreable
}

type termFreq struct {
	term string
	tf   int
}

type termWeight struct {
	term string
	w    float64
}

// lexChunkDoc is a pre-indexed profile chunk for BM25 and TF-IDF scoring.
type lexChunkDoc struct {
	label string
	tf    map[string]int
	dl    int
	tfidf map[string]float64 // L2-normalized TF-IDF vector
}

// LexicalScorer scores job postings against a Profile using pure-Go BM25 and
// TF-IDF calibrated against offDomainAnchors and onDomainAnchor. Safe for
// concurrent use after NewLexicalScorer returns.
type LexicalScorer struct {
	profileHash   string
	genericTarget bool
	docs          []lexChunkDoc
	idf           map[string]float64
	idfUnknown    float64
	avgDL         float64
	floor         float64
	ceil          float64
	targetTrack   map[string]bool
	targetSenior  map[string]bool
}

// NewLexicalScorer builds a deterministic BM25 + TF-IDF scorer from p and
// calibrates it against offDomainAnchors and onDomainAnchor(p.Target).
// Returns ErrEmpty if p has no chunks or target, or ErrCalibration if the
// floor and ceiling anchors are degenerate.
func NewLexicalScorer(p Profile) (*LexicalScorer, error) {
	if len(p.Chunks) == 0 || strings.TrimSpace(p.Target) == "" {
		return nil, fmt.Errorf("%w: use ProfileFromBank", ErrEmpty)
	}
	chunks := p.Chunks
	if len(chunks) > MaxProfileChunks {
		chunks = chunks[:MaxProfileChunks]
	}

	// Tokenize profile chunks and off-domain anchor chunks to build corpus DF.
	profTokens := make([][]string, len(chunks))
	df := map[string]int{}
	totalDL := 0
	nonEmptyDocs := 0
	for i, c := range chunks {
		toks := lexTokenize(c.Text)
		profTokens[i] = toks
		if len(toks) == 0 {
			continue
		}
		nonEmptyDocs++
		totalDL += len(toks)
		seen := make(map[string]bool, len(toks))
		for _, t := range toks {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	if nonEmptyDocs == 0 {
		return nil, fmt.Errorf("%w: profile chunks yield no lexical tokens", ErrEmpty)
	}

	// Include off-domain anchor chunks as background documents in DF so common
	// domain terms in the profile retain strong IDF while generic terms shared
	// with unrelated occupations are down-weighted.
	anchorChunks := make([][]Chunk, len(offDomainAnchors))
	bgDocs := 0
	for i, a := range offDomainAnchors {
		ac := ChunkPosting(a.title, a.desc)
		anchorChunks[i] = ac
		for _, c := range ac {
			toks := lexTokenize(c.Text)
			if len(toks) == 0 {
				continue
			}
			bgDocs++
			seen := make(map[string]bool, len(toks))
			for _, t := range toks {
				if !seen[t] {
					seen[t] = true
					df[t]++
				}
			}
		}
	}

	nDocs := float64(nonEmptyDocs + bgDocs)
	idf := make(map[string]float64, len(df))
	for t, d := range df {
		idf[t] = math.Log(1.0 + (nDocs-float64(d)+0.5)/(float64(d)+0.5))
	}
	idfUnknown := math.Log(1.0 + (nDocs+0.5)/0.5)
	avgDL := float64(totalDL) / float64(nonEmptyDocs)
	if avgDL < 1 {
		avgDL = 1
	}

	// Build indexed profile documents with TF and L2-normalized TF-IDF vectors.
	docs := make([]lexChunkDoc, 0, len(chunks))
	for i, c := range chunks {
		toks := profTokens[i]
		if len(toks) == 0 {
			continue
		}
		tfMap, tfSorted := termFreqs(toks)
		vec, _ := tfidfVec(tfSorted, idf, idfUnknown)
		docs = append(docs, lexChunkDoc{
			label: c.Label,
			tf:    tfMap,
			dl:    len(toks),
			tfidf: vec,
		})
	}

	// Extract target track and seniority buckets using jobveto.go tables.
	targetPrep := prepareJobTitle(p.Target)
	targetTrack := make(map[string]bool, len(targetPrep.track))
	for k := range targetPrep.track {
		targetTrack[k] = true
	}
	for _, c := range chunks {
		if c.Label != "" && c.Label != skillsLabel {
			pt := prepareJobTitle(c.Label)
			for k := range pt.track {
				targetTrack[k] = true
			}
		}
	}

	s := &LexicalScorer{
		profileHash:   p.Hash(),
		genericTarget: p.GenericTarget,
		docs:          docs,
		idf:           idf,
		idfUnknown:    idfUnknown,
		avgDL:         avgDL,
		targetTrack:   targetTrack,
		targetSenior:  targetPrep.seniority,
	}

	// Calibrate floor on offDomainAnchors (full depth) and ceiling on
	// onDomainAnchor(p.Target) (top-third anchorDepth).
	var floorSum float64
	for _, ac := range anchorChunks {
		raw, _, _, _ := s.rawScoreChunks(ac, topChunks)
		floorSum += raw
	}
	s.floor = floorSum / float64(len(anchorChunks))

	onChunks := onDomainAnchor(p.Target)
	s.ceil, _, _, _ = s.rawScoreChunks(onChunks, anchorDepth(len(onChunks)))

	if math.IsNaN(s.floor) || math.IsInf(s.floor, 0) ||
		math.IsNaN(s.ceil) || math.IsInf(s.ceil, 0) ||
		s.ceil-s.floor < minSpread {
		return nil, fmt.Errorf("%w: lexical floor %.3f, ceiling %.3f", ErrCalibration, s.floor, s.ceil)
	}
	return s, nil
}

// GenericTarget reports whether the scorer was built from a profile with no
// explicit target summary (Profile.GenericTarget).
func (s *LexicalScorer) GenericTarget() bool {
	if s == nil {
		return true
	}
	return s.genericTarget
}

// ProfileHash returns the hash of the Profile this scorer was built from.
func (s *LexicalScorer) ProfileHash() string {
	if s == nil {
		return ""
	}
	return s.profileHash
}

// Calibration returns the calibrated floor and ceiling raw scores.
func (s *LexicalScorer) Calibration() Calibration {
	if s == nil {
		return Calibration{}
	}
	return Calibration{Floor: s.floor, Ceil: s.ceil}
}

// Score computes the calibrated [0, 1] lexical match for a posting.
// Postings with too few lexical tokens return Unscoreable = true so callers
// fail open.
func (s *LexicalScorer) Score(title, description string) LexicalMatch {
	if s == nil {
		return LexicalMatch{Unscoreable: true, Reason: "nil_scorer"}
	}
	chunks := ChunkPosting(title, description)
	if len(chunks) == 0 {
		return LexicalMatch{Unscoreable: true, Reason: "no_chunks"}
	}
	raw, ev, distinct, totalTokens := s.rawScoreChunks(chunks, topChunks)
	if totalTokens < minLexicalTokens || distinct == 0 {
		return LexicalMatch{
			Tokens:      totalTokens,
			Unscoreable: true,
			Reason:      "too_few_tokens",
		}
	}
	adjRaw := s.applyAlignment(title, raw)
	cal := s.calibrateScore(adjRaw, distinct)
	return LexicalMatch{
		Score:          cal,
		Raw:            adjRaw,
		Evidence:       ev,
		DistinctChunks: distinct,
		Tokens:         totalTokens,
		Thin:           distinct < minDistinctChunks,
	}
}

// calibrateScore maps raw over n distinct chunks onto [0, 1], matching
// profileData.score in matcher.go (smooth knee above kneeAt and evidence
// discount below topChunks).
func (s *LexicalScorer) calibrateScore(raw float64, n int) float64 {
	if n <= 0 || math.IsNaN(raw) {
		return 0
	}
	v := (raw - s.floor) / (s.ceil - s.floor)
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v > kneeAt {
		v = kneeAt + (1-kneeAt)*math.Tanh((v-kneeAt)/(1-kneeAt))
	}
	if n < topChunks {
		const k = 2.0
		v *= (float64(n) / (float64(n) + k)) / (float64(topChunks) / (topChunks + k))
	}
	return min(max(v, 0), 1)
}

// rawScoreChunks computes the weighted mean of the top depth distinct posting
// chunk maxima against the indexed profile chunks.
func (s *LexicalScorer) rawScoreChunks(chunks []Chunk, depth int) (float64, []Evidence, int, int) {
	depth = max(depth, 1)
	type qChunk struct {
		idx       int
		tfSorted  []termFreq
		qLen      int
		tfidf     map[string]float64
		vecSorted []termWeight
		best      float64
		label     string
	}
	scored := make([]qChunk, 0, len(chunks))
	totalTokens := 0
	for i, c := range chunks {
		toks := lexTokenize(c.Text)
		if len(toks) == 0 {
			continue
		}
		totalTokens += len(toks)
		_, tfSorted := termFreqs(toks)
		vec, vecSorted := tfidfVec(tfSorted, s.idf, s.idfUnknown)
		q := qChunk{
			idx:       i,
			tfSorted:  tfSorted,
			qLen:      len(toks),
			tfidf:     vec,
			vecSorted: vecSorted,
		}
		bm25Self := s.bm25SelfScore(tfSorted, len(toks))
		for _, d := range s.docs {
			sim := s.chunkSim(tfSorted, vec, bm25Self, d)
			if sim > q.best {
				q.best = sim
				q.label = d.label
			}
		}
		scored = append(scored, q)
	}
	if len(scored) == 0 {
		return 0, nil, 0, totalTokens
	}
	slices.SortStableFunc(scored, func(a, b qChunk) int { return cmp.Compare(b.best, a.best) })

	// Near-duplicate posting chunk deduplication so repeated lines or keyword
	// stuffing cannot fill topChunks.
	var taken []qChunk
	for _, q := range scored {
		if len(taken) == depth {
			break
		}
		dup := false
		for _, t := range taken {
			if sparseDotSorted(q.vecSorted, t.tfidf) >= nearDupCos {
				dup = true
				break
			}
		}
		if !dup {
			taken = append(taken, q)
		}
	}
	var num, den float64
	for _, q := range taken {
		w := chunks[q.idx].Weight
		if w <= 0 {
			w = 1
		}
		num += w * q.best
		den += w
	}
	if den == 0 {
		return 0, nil, 0, totalTokens
	}
	ev := make([]Evidence, 0, min(evidenceN, len(taken)))
	for _, q := range taken[:min(evidenceN, len(taken))] {
		ev = append(ev, Evidence{
			Snippet: truncRunes(chunks[q.idx].Text, snippetRunes),
			Label:   q.label,
			Cosine:  q.best,
		})
	}
	return num / den, ev, len(taken), totalTokens
}

func (s *LexicalScorer) termIDF(t string) float64 {
	if v, ok := s.idf[t]; ok {
		return v
	}
	return s.idfUnknown
}

func (s *LexicalScorer) bm25SelfScore(qTF []termFreq, qLen int) float64 {
	var sum float64
	dlNorm := 1.0 - bm25B + bm25B*(float64(qLen)/s.avgDL)
	for _, tf := range qTF {
		fq := float64(tf.tf)
		qSat := (fq * (bm25K3 + 1.0)) / (fq + bm25K3)
		tfPart := (fq * (bm25K1 + 1.0)) / (fq + bm25K1*dlNorm)
		sum += s.termIDF(tf.term) * tfPart * qSat
	}
	return sum
}

func (s *LexicalScorer) chunkSim(qTF []termFreq, qVec map[string]float64, bm25Self float64, d lexChunkDoc) float64 {
	var bm25 float64
	var cos float64
	dlNorm := 1.0 - bm25B + bm25B*(float64(d.dl)/s.avgDL)
	for _, tf := range qTF {
		df, ok := d.tf[tf.term]
		if !ok {
			continue
		}
		fq := float64(tf.tf)
		fd := float64(df)
		qSat := (fq * (bm25K3 + 1.0)) / (fq + bm25K3)
		tfPart := (fd * (bm25K1 + 1.0)) / (fd + bm25K1*dlNorm)
		bm25 += s.termIDF(tf.term) * tfPart * qSat
		cos += qVec[tf.term] * d.tfidf[tf.term]
	}
	if bm25 == 0 && cos == 0 {
		return 0
	}
	var bm25Norm float64
	if bm25Self > 0 {
		bm25Norm = min(bm25/bm25Self, 1.0)
	}
	return bm25Weight*bm25Norm + tfidfWeight*min(max(cos, 0), 1)
}

// applyAlignment adjusts raw using deterministic track and seniority alignment
// derived from jobveto.go's normalized buckets.
func (s *LexicalScorer) applyAlignment(title string, raw float64) float64 {
	if strings.TrimSpace(title) == "" {
		return raw
	}
	pt := prepareJobTitle(title)
	delta := 0.0
	if len(s.targetTrack) > 0 && len(pt.track) > 0 {
		if mapsIntersect(s.targetTrack, pt.track) {
			if raw > 0 {
				delta += trackMatchBoost
			}
		} else {
			delta -= trackMismatchPenalty
		}
	}
	if len(s.targetSenior) > 0 && len(pt.seniority) > 0 {
		if mapsIntersect(s.targetSenior, pt.seniority) {
			if raw > 0 {
				delta += seniorityMatchBoost
			}
		} else if starkSeniorityContrast(s.targetSenior, pt.seniority) {
			delta -= seniorityStarkPenalty
		}
	}
	return max(raw+delta, 0)
}

func mapsIntersect(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// starkSeniorityContrast reports when the target explicitly asks for
// early-career roles (intern/junior/L3) and the posting title explicitly names
// staff/principal/executive/management seniority (or vice versa).
func starkSeniorityContrast(target, posting map[string]bool) bool {
	tier := func(m map[string]bool) (early, exec bool) {
		for k := range m {
			switch k {
			case "intern", "junior", "level_1", "l3":
				early = true
			case "staff", "principal", "distinguished", "fellow", "manager", "director", "vp", "svp", "evp", "level_4", "level_5", "l6", "l7", "l8":
				exec = true
			}
		}
		return early, exec
	}
	tEarly, tExec := tier(target)
	pEarly, pExec := tier(posting)
	return (tEarly && !tExec && pExec && !pEarly) || (tExec && !tEarly && pEarly && !pExec)
}

// lexTokenize normalizes and tokenizes a bounded chunk of text using
// foldCompat, jobveto.go phrase/track/seniority tables, tech aliases, stopword
// removal, and light stemming (lexveto.go stem).
func lexTokenize(s string) []string {
	s = truncBytes(strings.ToValidUTF8(s, " "), MaxProfileChunkBytes)
	s = foldCompat(s)
	s = strings.Map(func(r rune) rune {
		if r == '’' || r == '\'' {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	for _, p := range lexTechPhrases {
		s = p.re.ReplaceAllString(s, p.to)
	}
	s = jobNonWord.ReplaceAllString(s, " ")
	for _, p := range jobPhrases {
		s = p.re.ReplaceAllString(s, p.to)
	}
	fields := strings.Fields(s)
	out := make([]string, 0, min(len(fields), maxLexTokensPerChunk))
	for _, w := range fields {
		if len(out) >= maxLexTokensPerChunk {
			break
		}
		if alias, ok := lexTokenAliases[w]; ok {
			w = alias
		}
		// Emit canonical track and seniority bucket tokens so alignment is
		// directly represented in BM25/TF-IDF matching.
		if b, ok := jobTrackMap[w]; ok && len(out) < maxLexTokensPerChunk {
			out = append(out, "track:"+b)
		}
		if b, ok := jobSeniorityMap[w]; ok && len(out) < maxLexTokensPerChunk {
			out = append(out, "seniority:"+b)
		}
		if lexGeneralStopwords[w] {
			continue
		}
		if len(w) < 2 && w != "c" && w != "r" {
			continue
		}
		w = stem(w)
		if w == "" || lexGeneralStopwords[w] {
			continue
		}
		if len(out) < maxLexTokensPerChunk {
			out = append(out, w)
		}
	}
	return out
}

func termFreqs(toks []string) (map[string]int, []termFreq) {
	tf := make(map[string]int, min(len(toks), maxLexUniquePerChunk))
	for _, t := range toks {
		if _, ok := tf[t]; !ok && len(tf) >= maxLexUniquePerChunk {
			continue
		}
		tf[t]++
	}
	sorted := make([]termFreq, 0, len(tf))
	for t, f := range tf {
		sorted = append(sorted, termFreq{term: t, tf: f})
	}
	slices.SortFunc(sorted, func(a, b termFreq) int { return cmp.Compare(a.term, b.term) })
	return tf, sorted
}

func tfidfVec(tfSorted []termFreq, idf map[string]float64, idfUnknown float64) (map[string]float64, []termWeight) {
	vec := make(map[string]float64, len(tfSorted))
	weights := make([]termWeight, 0, len(tfSorted))
	var sq float64
	for _, item := range tfSorted {
		wIDF, ok := idf[item.term]
		if !ok {
			wIDF = idfUnknown
		}
		w := (1.0 + math.Log(float64(item.tf))) * wIDF
		weights = append(weights, termWeight{term: item.term, w: w})
		sq += w * w
	}
	norm := math.Sqrt(sq)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, nil
	}
	for i := range weights {
		weights[i].w /= norm
		vec[weights[i].term] = weights[i].w
	}
	return vec, weights
}

func sparseDotSorted(a []termWeight, b map[string]float64) float64 {
	var sum float64
	for _, item := range a {
		if vb, ok := b[item.term]; ok {
			sum += item.w * vb
		}
	}
	return sum
}
