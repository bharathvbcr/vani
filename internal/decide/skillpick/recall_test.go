package skillpick

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// The recall@k comparison between the word-overlap shortlist and the embedding
// re-rank on synthetic skills-picker rows (Lappi-decision qd-prep
// synth_form.rs, family career.skill_pick). A row's own list is 3 to 16 skills,
// which Shortlist keeps whole, so the rows are scored against the whole skill
// catalog the rows draw from: the union of every row's options, the pool a
// picker with more than MaxOptions eligible skills must cut. The rows are
// synthetic; no owner text is read.

type synthRow struct {
	Family     string   `json:"family_id"`
	Context    string   `json:"context"`
	Options    []string `json:"options"`
	GoldOption *string  `json:"gold_option"`
	GoldNoul   bool     `json:"gold_noul"`
}

// skillRow is one pick row: the requirement text and the skill it names.
type skillRow struct {
	requirement string
	gold        string
}

// readSkillRows returns the pick rows, the catalog (every option of every
// career.skill_pick row, in first-seen order) and the noul row count.
func readSkillRows(data []byte) (rows []skillRow, catalog []string, noul, skipped int, err error) {
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var r synthRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, nil, 0, 0, fmt.Errorf("row: %w", err)
		}
		if r.Family != "career.skill_pick" {
			continue
		}
		for _, o := range r.Options {
			if !seen[o] {
				seen[o] = true
				catalog = append(catalog, o)
			}
		}
		if r.GoldNoul || r.GoldOption == nil {
			noul++
			continue
		}
		_, req, ok := strings.Cut(r.Context, "\n\n")
		if !ok {
			skipped++
			continue
		}
		rows = append(rows, skillRow{requirement: strings.Join(strings.Fields(req), " "), gold: *r.GoldOption})
	}
	return rows, catalog, noul, skipped, sc.Err()
}

var recallKs = []int{1, 4, 16}

type recall struct {
	Rows int         `json:"rows"`
	Hits map[int]int `json:"hits"`
}

func newRecall() recall { return recall{Hits: map[int]int{}} }

func (r *recall) add(rank int) {
	r.Rows++
	for _, k := range recallKs {
		if rank >= 0 && rank < k {
			r.Hits[k]++
		}
	}
}

func (r recall) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "rows=%d", r.Rows)
	for _, k := range recallKs {
		fmt.Fprintf(&b, " r@%d=%.4f (%d)", k, float64(r.Hits[k])/float64(max(r.Rows, 1)), r.Hits[k])
	}
	return b.String()
}

type skillRecall struct {
	Rows             int    `json:"rows"`
	NoulRows         int    `json:"noul_rows"`
	Skipped          int    `json:"skipped_rows"`
	CatalogSize      int    `json:"catalog_size"`
	DistinctRequests int    `json:"distinct_requirement_texts"`
	Lexical          recall `json:"lexical_shortlist_order"`
	Embedding        recall `json:"embedding_rerank_order"`
	// GoldZeroOverlap counts rows whose gold skill shares no word with the
	// requirement: the lexical order puts those among the other zero-overlap
	// skills in catalog first-seen order, so its r@4 and r@16 on them are order
	// luck. LexicalOnOverlap and EmbeddingOnOverlap score the rows with an overlap.
	GoldZeroOverlap    int    `json:"gold_rows_with_zero_word_overlap"`
	LexicalOnOverlap   recall `json:"lexical_rows_with_some_overlap"`
	EmbeddingOnOverlap recall `json:"embedding_rows_with_some_overlap"`
	EmbedFallbacks     int    `json:"embedding_fell_back_rows"`
}

// compareSkills ranks the whole catalog for each pick row with both orders and
// reads where the gold skill lands. Lexical is the order Shortlist cuts from.
func compareSkills(ctx context.Context, rr *fielddecide.Rerank, rows []skillRow, catalog []string, noul, skipped int) skillRecall {
	out := skillRecall{NoulRows: noul, Skipped: skipped, CatalogSize: len(catalog), Lexical: newRecall(), Embedding: newRecall(), LexicalOnOverlap: newRecall(), EmbeddingOnOverlap: newRecall()}
	reqs := map[string]bool{}
	for _, r := range rows {
		out.Rows++
		reqs[r.requirement] = true
		lex := wordOverlap(r.requirement, catalog)
		lexRank := slices.Index(order(catalog, lex, nil), r.gold)
		out.Lexical.add(lexRank)
		overlap := lex[slices.Index(catalog, r.gold)] > 0
		if overlap {
			out.LexicalOnOverlap.add(lexRank)
		} else {
			out.GoldZeroOverlap++
		}
		cos, tok := rr.Scores(ctx, r.requirement, catalog)
		embRank := lexRank
		if tok != "" {
			out.EmbedFallbacks++
		} else {
			embRank = slices.Index(order(catalog, lex, cos), r.gold)
		}
		out.Embedding.add(embRank)
		if overlap {
			out.EmbeddingOnOverlap.add(embRank)
		}
	}
	out.DistinctRequests = len(reqs)
	return out
}

const inlineRows = `{"family_id":"career.skill_pick","context":"Which skills?\n\nWe like teams.\nExperience running k8s clusters.","options":["Go","Kubernetes","Rust"],"gold_option":"Kubernetes","gold_noul":false}
{"family_id":"career.skill_pick","context":"Which skills?\n\nNice to have: Rust.\nWe like teams.","options":["Python","Rust","Docker"],"gold_option":"Rust","gold_noul":false}
{"family_id":"career.skill_pick","context":"Which skills?\n\nNice to have: Haskell.","options":["Python","Go"],"gold_option":null,"gold_noul":true}
{"family_id":"form.field_input","context":"x","options":["a","b"],"gold_option":"a","gold_noul":false}
`

func TestRecallHarnessReadsRowsAndScoresBothArms(t *testing.T) {
	rows, catalog, noul, skipped, err := readSkillRows([]byte(inlineRows))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || noul != 1 || skipped != 0 || len(catalog) != 5 {
		t.Fatalf("rows %d noul %d skipped %d catalog %d", len(rows), noul, skipped, len(catalog))
	}
	e := semantic.NewFakeEmbedder(256, [][]string{{"kubernetes", "k8s"}})
	rr := fielddecide.NewRerank(true, semantic.NewRanker(e, "", semantic.KindQuery, semantic.KindDocument))
	got := compareSkills(context.Background(), rr, rows, catalog, noul, skipped)
	if got.Rows != 2 || got.Embedding.Hits[1] != 2 {
		t.Fatalf("embedding arm: %+v", got)
	}
	// Word overlap finds "Rust" named outright but not "Kubernetes" for "k8s".
	if got.Lexical.Hits[1] != 1 || got.EmbedFallbacks != 0 || got.CatalogSize != 5 {
		t.Fatalf("lexical arm: %+v", got)
	}
	bad := compareSkills(context.Background(), fielddecide.NewRerank(true, semantic.NewRanker(nil, "", semantic.KindQuery, semantic.KindDocument)), rows, catalog, noul, skipped)
	if bad.EmbedFallbacks != 2 || bad.Embedding.Hits[1] != bad.Lexical.Hits[1] {
		t.Fatalf("fallback rows: %+v", bad)
	}
}

// measured reports why a comparison is not a measurement, or nil: no row was
// scored, a row could not be read (none can in a well-formed pool), or a row
// fell back to word overlap. A check that could not run must not look like one
// that passed.
func (r skillRecall) measured() error {
	switch {
	case r.Rows == 0:
		return errors.New("no row was scored: the file is empty, holds another family, or every row was left out")
	case r.Skipped != 0:
		return fmt.Errorf("%d rows could not be read", r.Skipped)
	case r.EmbedFallbacks != 0:
		return fmt.Errorf("%d rows fell back to word overlap, so the embedding arm is not a measurement", r.EmbedFallbacks)
	}
	return nil
}

// A run that scored no row, or read a row it could not parse, is not a
// measurement: a check that could not run must not look like one that passed.
func TestAnEmptyOrPartlyReadRecallRunIsNotAMeasurement(t *testing.T) {
	e := semantic.NewFakeEmbedder(256, [][]string{{"kubernetes", "k8s"}})
	rr := fielddecide.NewRerank(true, semantic.NewRanker(e, "", semantic.KindQuery, semantic.KindDocument))
	for name, data := range map[string]string{
		"empty file":     "",
		"another family": `{"family_id":"form.field_input","context":"x","options":["a","b"],"gold_option":"a","gold_noul":false}` + "\n",
		"an unread row":  `{"family_id":"career.skill_pick","context":"no blank line","options":["Go","Rust"],"gold_option":"Go","gold_noul":false}` + "\n" + inlineRows,
	} {
		rows, catalog, noul, skipped, err := readSkillRows([]byte(data))
		if err != nil {
			t.Fatal(name, err)
		}
		if err := compareSkills(context.Background(), rr, rows, catalog, noul, skipped).measured(); err == nil {
			t.Errorf("%s: read as a measurement", name)
		}
	}
	rows, catalog, noul, skipped, err := readSkillRows([]byte(inlineRows))
	if err != nil {
		t.Fatal(err)
	}
	if err := compareSkills(context.Background(), rr, rows, catalog, noul, skipped).measured(); err != nil {
		t.Errorf("the inline rows are a measurement: %v", err)
	}
}
