package dedupeval

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// LoadCorpus reads and validates <dir>/pairs.jsonl. It fails closed on an empty
// corpus, malformed JSON, duplicate IDs, invalid postings, or missing required
// strata.
func LoadCorpus(dir string, requiredStrata []string) ([]PairCase, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("dedupeval: corpus directory is empty")
	}
	path := filepath.Join(dir, "pairs.jsonl")
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: stat corpus %s: %w", path, err)
	}
	if fi.Size() == 0 {
		return nil, fmt.Errorf("dedupeval: corpus %s is empty", path)
	}
	if fi.Size() > MaxCorpusBytes {
		return nil, fmt.Errorf("dedupeval: corpus %s exceeds %d bytes", path, MaxCorpusBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: open corpus %s: %w", path, err)
	}
	defer f.Close()

	var cases []PairCase
	seenIDs := map[string]bool{}
	seenStrata := map[string]bool{}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var tc PairCase
		if err := json.Unmarshal([]byte(line), &tc); err != nil {
			return nil, fmt.Errorf("dedupeval: %s line %d: invalid JSON: %w", path, lineNo, err)
		}
		if err := validateCase(&tc, lineNo); err != nil {
			return nil, fmt.Errorf("dedupeval: %s: %w", path, err)
		}
		if seenIDs[tc.ID] {
			return nil, fmt.Errorf("dedupeval: %s line %d: duplicate case id %q", path, lineNo, tc.ID)
		}
		seenIDs[tc.ID] = true
		seenStrata[tc.Stratum] = true
		cases = append(cases, tc)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("dedupeval: scan %s: %w", path, err)
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("dedupeval: corpus %s contains no labeled pairs", path)
	}
	for _, req := range requiredStrata {
		if !seenStrata[req] {
			return nil, fmt.Errorf("dedupeval: corpus %s missing required stratum %q", path, req)
		}
	}
	return cases, nil
}

func validateCase(tc *PairCase, lineNo int) error {
	if tc.Version != CorpusSchemaVersion {
		return fmt.Errorf("line %d: unsupported version %q (want %q)", lineNo, tc.Version, CorpusSchemaVersion)
	}
	if strings.TrimSpace(tc.ID) == "" {
		return fmt.Errorf("line %d: missing case id", lineNo)
	}
	if strings.TrimSpace(tc.Stratum) == "" {
		return fmt.Errorf("line %d (%s): missing stratum", lineNo, tc.ID)
	}
	if tc.Stage == "" {
		tc.Stage = StageNearDup
	}
	if tc.Stage != StageNearDup && tc.Stage != StageReconcile {
		return fmt.Errorf("line %d (%s): invalid stage %q", lineNo, tc.ID, tc.Stage)
	}
	if err := validatePostingSpec(&tc.A, "a", tc.ID, lineNo); err != nil {
		return err
	}
	if err := validatePostingSpec(&tc.B, "b", tc.ID, lineNo); err != nil {
		return err
	}
	if tc.Expect.Duplicate {
		if tc.Expect.Survivor != "A" && tc.Expect.Survivor != "B" {
			return fmt.Errorf("line %d (%s): positive pair must set expect.survivor to \"A\" or \"B\" (got %q)", lineNo, tc.ID, tc.Expect.Survivor)
		}
	}
	if tc.Expect.CandidateOf != "" && tc.Expect.CandidateOf != "A" && tc.Expect.CandidateOf != "B" {
		return fmt.Errorf("line %d (%s): expect.candidate_of must be \"A\" or \"B\" (got %q)", lineNo, tc.ID, tc.Expect.CandidateOf)
	}
	if tc.Expect.SiblingOf != "" && tc.Expect.SiblingOf != "A" && tc.Expect.SiblingOf != "B" {
		return fmt.Errorf("line %d (%s): expect.sibling_of must be \"A\" or \"B\" (got %q)", lineNo, tc.ID, tc.Expect.SiblingOf)
	}
	return nil
}

func validatePostingSpec(p *PostingSpec, side, caseID string, lineNo int) error {
	if p.ATS == "" {
		return fmt.Errorf("line %d (%s.%s): missing ats", lineNo, caseID, side)
	}
	if strings.TrimSpace(p.Board) == "" {
		return fmt.Errorf("line %d (%s.%s): missing board", lineNo, caseID, side)
	}
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("line %d (%s.%s): missing id", lineNo, caseID, side)
	}
	if strings.TrimSpace(p.Company) == "" {
		return fmt.Errorf("line %d (%s.%s): missing company", lineNo, caseID, side)
	}
	if strings.TrimSpace(p.Title) == "" {
		return fmt.Errorf("line %d (%s.%s): missing title", lineNo, caseID, side)
	}
	if p.Status == "" {
		p.Status = posting.Live
	}
	if !p.Status.Valid() {
		return fmt.Errorf("line %d (%s.%s): invalid status %q", lineNo, caseID, side, p.Status)
	}
	if _, err := buildKey(*p); err != nil {
		return fmt.Errorf("line %d (%s.%s): invalid key: %w", lineNo, caseID, side, err)
	}
	return nil
}

// buildKey constructs a canonical posting.Key using internal/posting's
// constructors for every supported employer ATS and job-board aggregator.
func buildKey(p PostingSpec) (posting.Key, error) {
	switch p.ATS {
	case posting.Greenhouse:
		return posting.GreenhouseKey(p.Board, p.ID)
	case posting.Lever:
		return posting.LeverKey(p.Board, p.ID)
	case posting.Ashby:
		return posting.AshbyKey(p.Board, p.ID)
	case posting.Workday:
		tenant, site, ok := strings.Cut(p.Board, "/")
		if !ok || tenant == "" || site == "" {
			return "", fmt.Errorf("workday board %q must be \"tenant/site\"", p.Board)
		}
		return posting.WorkdayKey(tenant, site, p.ID)
	case posting.Dice:
		return posting.DiceKey(p.Board, p.ID)
	case posting.Himalayas:
		slug := p.CompanySlug
		if slug == "" {
			slug = p.Board
		}
		return posting.HimalayasKey(p.Board, slug, p.ID)
	case posting.RemoteOK:
		return posting.RemoteOKKey(p.Board, p.ID)
	case posting.ZipRecruiter:
		return posting.ZipRecruiterKey(p.Board, p.ID)
	case posting.Adzuna:
		return posting.AdzunaKey(p.Board, p.ID)
	case posting.Page:
		return posting.PageKey(p.Board, p.URL)
	default:
		return "", fmt.Errorf("unsupported ats %q", p.ATS)
	}
}

// LoadReplayVectors reads and validates a checked-in replay vectors JSON file.
func LoadReplayVectors(path string) (*ReplayVectors, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: stat replay vectors %s: %w", path, err)
	}
	if fi.Size() == 0 {
		return nil, fmt.Errorf("dedupeval: replay vectors %s is empty", path)
	}
	if fi.Size() > MaxVectorsBytes {
		return nil, fmt.Errorf("dedupeval: replay vectors %s exceeds %d bytes", path, MaxVectorsBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: read replay vectors %s: %w", path, err)
	}
	var rv ReplayVectors
	if err := json.Unmarshal(raw, &rv); err != nil {
		return nil, fmt.Errorf("dedupeval: decode replay vectors %s: %w", path, err)
	}
	if rv.Version != ReplayVectorsSchemaVersion {
		return nil, fmt.Errorf("dedupeval: unsupported replay vectors version %q (want %q)", rv.Version, ReplayVectorsSchemaVersion)
	}
	if rv.Dim <= 0 || len(rv.Vectors) == 0 {
		return nil, fmt.Errorf("dedupeval: replay vectors %s has invalid dim (%d) or no entries", path, rv.Dim)
	}
	for k, vec := range rv.Vectors {
		if len(vec) != rv.Dim {
			return nil, fmt.Errorf("dedupeval: replay vector %s has length %d (want %d)", k, len(vec), rv.Dim)
		}
		var sq float64
		for _, x := range vec {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return nil, fmt.Errorf("dedupeval: replay vector %s has non-finite value", k)
			}
			sq += float64(x) * float64(x)
		}
		if sq == 0 {
			return nil, fmt.Errorf("dedupeval: replay vector %s has zero norm", k)
		}
	}
	return &rv, nil
}

// LoadBaseline reads a previously emitted Scorecard JSON file for delta comparison.
func LoadBaseline(path string) (*Scorecard, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: stat baseline %s: %w", path, err)
	}
	if fi.Size() > MaxBaselineBytes {
		return nil, fmt.Errorf("dedupeval: baseline %s exceeds %d bytes", path, MaxBaselineBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dedupeval: read baseline %s: %w", path, err)
	}
	var sc Scorecard
	if err := json.Unmarshal(raw, &sc); err != nil {
		return nil, fmt.Errorf("dedupeval: decode baseline %s: %w", path, err)
	}
	if sc.Schema != ScorecardSchemaVersion {
		return nil, fmt.Errorf("dedupeval: unsupported baseline schema %q (want %q)", sc.Schema, ScorecardSchemaVersion)
	}
	return &sc, nil
}
