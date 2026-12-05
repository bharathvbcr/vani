package fielddecide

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

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// This file is the recall@k comparison between word-overlap retrieval (retrieve.go)
// and the embedding re-rank, over synthetic-persona field-input rows
// (Lappi-decision qd-prep synth_form.rs, family form.field_input). The rows are
// synthetic: no owner text is read. recallRows and recallField are plain code so
// the offline test below can check them with the fake embedder; the real-model
// run is recall_real_test.go.

// synthRow is the part of a pool row (qd-prep example_json) this reads.
type synthRow struct {
	Family     string   `json:"family_id"`
	Context    string   `json:"context"`
	Options    []string `json:"options"`
	GoldOption *string  `json:"gold_option"`
	GoldNoul   bool     `json:"gold_noul"`
}

// fieldRow is a field-input row read back into what Input is given: the field
// label, the saved-answer bank and the key of the answer that is the gold.
type fieldRow struct {
	label   string
	bank    []autofill.Answer
	goldKey string
}

// readFieldRows parses the pool's form.field_input rows. pick counts rows whose
// gold is a saved answer; noul counts rows with no saved answer for the field
// (not scored); skipped counts rows that did not parse into a bank holding the
// gold, which is none for a well-formed pool.
func readFieldRows(data []byte) (rows []fieldRow, noul, skipped int, err error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var r synthRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, 0, 0, fmt.Errorf("row: %w", err)
		}
		if r.Family != "form.field_input" {
			continue
		}
		if r.GoldNoul || r.GoldOption == nil {
			noul++
			continue
		}
		head, rest, ok := strings.Cut(r.Context, "\n\n")
		label, hasLabel := strings.CutPrefix(head, "Form field: ")
		if !ok || !hasLabel {
			skipped++
			continue
		}
		var row fieldRow
		row.label = label
		for _, line := range strings.Split(rest, "\n") {
			var k, v string
			switch {
			case strings.HasPrefix(line, "- "):
				k, v, ok = strings.Cut(strings.TrimPrefix(line, "- "), ": ")
			case strings.Contains(line, " = "):
				k, v, ok = strings.Cut(line, " = ")
			default:
				continue
			}
			if !ok {
				continue
			}
			row.bank = append(row.bank, autofill.Answer{Key: k, Value: []string{v}})
			if v == *r.GoldOption {
				row.goldKey = k
			}
		}
		if row.goldKey == "" {
			skipped++
			continue
		}
		rows = append(rows, row)
	}
	return rows, noul, skipped, sc.Err()
}

// recallKs are the cut-offs reported.
var recallKs = []int{1, 4, 16}

// recall is hits at each k and the rows scored.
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

func rankOfKey(cs []Candidate, key string) int {
	return slices.IndexFunc(cs, func(c Candidate) bool { return c.Key == key })
}

// fieldRecall is the outcome of one comparison.
type fieldRecall struct {
	Rows             int    `json:"rows"`
	NoulRows         int    `json:"noul_rows"`
	Skipped          int    `json:"skipped_rows"`
	GuardedRows      int    `json:"rows_whose_gold_the_personal_guard_removes"`
	DistinctLabels   int    `json:"distinct_labels"`
	DistinctPairs    int    `json:"distinct_label_gold_key_pairs"`
	BankMin, BankMax int    `json:"-"`
	Lexical          recall `json:"lexical_retrieve"`
	LexicalNoFloor   recall `json:"lexical_order_over_the_whole_pool"`
	Embedding        recall `json:"embedding_rerank"`
	// EmbeddingCosine and EmbeddingBarred split Embedding by whether the gold
	// answer's wording may be embedded: a barred gold (organisation, date or
	// identity wording) is listed by word overlap only and never by cosine. A
	// personal gold never reaches either arm (GuardedRows).
	EmbeddingCosine recall `json:"embedding_rerank_gold_rows_ranked_by_cosine"`
	EmbeddingBarred recall `json:"embedding_rerank_gold_rows_barred_from_the_embedder"`
	EmbedFallbacks  int    `json:"embedding_fell_back_rows"`
	// EmbedUnranked counts rows the re-rank does not rank by design: a field
	// label that names a barred word, or fewer than two allowed values. They are
	// scored on the word-overlap list and are not embedder failures.
	EmbedUnranked int `json:"embedding_not_ranked_rows"`
}

// compareFields scores both retrievals on rows that the answer guard keeps.
// Lexical is retrieve (word overlap at minScore or more, the shipped path);
// LexicalNoFloor orders the whole allowed pool by word overlap with no floor, so
// the embedding is also compared on ranking alone; Embedding is retrieveRanked.
func compareFields(ctx context.Context, rr *Rerank, rows []fieldRow, noul, skipped int) fieldRecall {
	out := fieldRecall{NoulRows: noul, Skipped: skipped, Lexical: newRecall(), LexicalNoFloor: newRecall(), Embedding: newRecall(), EmbeddingCosine: newRecall(), EmbeddingBarred: newRecall()}
	labels, pairs := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		pool := answerPool(r.label, r.bank)
		if !slices.ContainsFunc(pool, func(e poolEntry) bool { return e.c.Key == r.goldKey }) {
			out.GuardedRows++
			continue
		}
		out.Rows++
		labels[r.label] = true
		pairs[r.label+"\x00"+r.goldKey] = true
		out.Lexical.add(rankOfKey(retrieve(r.label, r.bank), r.goldKey))
		all := slices.Clone(pool)
		orderLex(all)
		out.LexicalNoFloor.add(rankOfKey(firstDistinct(all), r.goldKey))
		got, tok := retrieveRanked(ctx, rr, r.label, r.bank)
		switch tok {
		case RankEmbedding:
		case "":
			out.EmbedUnranked++
		default:
			out.EmbedFallbacks++
		}
		rank := rankOfKey(got, r.goldKey)
		out.Embedding.add(rank)
		if i := slices.IndexFunc(pool, func(e poolEntry) bool { return e.c.Key == r.goldKey }); pool[i].embed {
			out.EmbeddingCosine.add(rank)
		} else {
			out.EmbeddingBarred.add(rank)
		}
	}
	out.DistinctLabels, out.DistinctPairs = len(labels), len(pairs)
	return out
}

const inlineRows = `{"family_id":"form.field_input","context":"Form field: What is your highest degree?\n\nSaved answers:\n- Favourite colour: teal\n- Highest education: Completed a master's degree\n- Notice period: Two weeks\n- Years abroad: three\n","options":["Completed a master's degree","Doctorate"],"gold_option":"Completed a master's degree","gold_noul":false}
{"family_id":"form.field_input","context":"Form field: Education level\n\nAnswer bank\nNotice period = Two weeks\nHighest education = Doctorate\nFavourite colour = teal\nYears abroad = three\n","options":["Doctorate","Two weeks"],"gold_option":"Doctorate","gold_noul":false}
{"family_id":"form.field_input","context":"Form field: Education level\n\nSaved answers:\n- Notice period: Two weeks\n- Favourite colour: teal\n- Years abroad: three\n- Pet: cat\n","options":["Two weeks","Doctorate"],"gold_option":null,"gold_noul":true}
{"family_id":"career.skill_pick","context":"x","options":["Go","Rust"],"gold_option":"Go","gold_noul":false}
`

func TestRecallHarnessReadsRowsAndScoresBothArms(t *testing.T) {
	rows, noul, skipped, err := readFieldRows([]byte(inlineRows))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || noul != 1 || skipped != 0 {
		t.Fatalf("rows %d noul %d skipped %d", len(rows), noul, skipped)
	}
	if rows[0].label != "What is your highest degree?" || rows[0].goldKey != "Highest education" || len(rows[0].bank) != 4 {
		t.Fatalf("row 0 = %+v", rows[0])
	}
	if rows[1].goldKey != "Highest education" || len(rows[1].bank) != 4 {
		t.Fatalf("row 1 (the other layout) = %+v", rows[1])
	}
	e := semantic.NewFakeEmbedder(256, [][]string{{"education", "degree"}})
	rr := NewRerank(true, semantic.NewRanker(e, "", semantic.KindQuery, semantic.KindDocument))
	got := compareFields(context.Background(), rr, rows, noul, skipped)
	if got.Rows != 2 || got.Embedding.Hits[1] != 2 {
		t.Fatalf("embedding arm: %+v", got)
	}
	// "Education level" shares one of three words with "Highest education" and
	// clears the floor; "What is your highest degree?" shares one of six and does
	// not.
	if got.Lexical.Hits[16] != 1 || got.LexicalNoFloor.Hits[16] != 2 {
		t.Fatalf("lexical arms: %+v", got)
	}
	if got.DistinctLabels != 2 || got.EmbedFallbacks != 0 {
		t.Fatalf("%+v", got)
	}
	// A ranker that cannot run is counted, not scored as a hit.
	bad := compareFields(context.Background(), NewRerank(true, semantic.NewRanker(nil, "", semantic.KindQuery, semantic.KindDocument)), rows, noul, skipped)
	if bad.EmbedFallbacks != 2 || bad.Embedding.Hits[16] != bad.Lexical.Hits[16] {
		t.Fatalf("fallback rows: %+v", bad)
	}
	if _, _, _, err := readFieldRows([]byte("{not json")); err == nil {
		t.Fatal("a malformed row was accepted")
	}
}

// A row the re-rank does not rank by design (a barred field label, or fewer
// than two values) is not an embedder that failed: it is counted apart, so a
// real run's fallback count still means the embedder broke. A row whose gold
// answer is personal data never reaches either arm: it is counted as guarded.
func TestRecallCountsUnrankedRowsApartFromFallbacks(t *testing.T) {
	rows := []fieldRow{{
		label:   "Current employer",
		goldKey: "current employer",
		bank: []autofill.Answer{
			{Key: "current employer", Value: []string{"Example Works"}},
			{Key: "favourite colour", Value: []string{"teal"}},
			{Key: "notice period", Value: []string{"two weeks"}},
		},
	}, {
		label:   "Email address",
		goldKey: "contact email",
		bank: []autofill.Answer{
			{Key: "contact email", Value: []string{"someone@example.test"}},
			{Key: "favourite colour", Value: []string{"teal"}},
		},
	}}
	e := semantic.NewFakeEmbedder(256, nil)
	rr := NewRerank(true, semantic.NewRanker(e, "", semantic.KindQuery, semantic.KindDocument))
	got := compareFields(context.Background(), rr, rows, 0, 0)
	if got.Rows != 1 || got.GuardedRows != 1 || got.EmbedFallbacks != 0 || got.EmbedUnranked != 1 {
		t.Fatalf("a barred label counted as an embedder fallback: %+v", got)
	}
}

// measured reports why a comparison is not a measurement, or nil: no row was
// scored, a row could not be read (none can in a well-formed pool), or a row
// fell back to word overlap. A check that could not run must not look like one
// that passed.
func (r fieldRecall) measured() error {
	switch {
	case r.Rows == 0:
		return errors.New("no row was scored: the file is empty, holds another family, or every row was left out")
	case r.Skipped != 0:
		return fmt.Errorf("%d rows could not be read", r.Skipped)
	case r.EmbedFallbacks != 0:
		return fmt.Errorf("%d rows fell back to word overlap, so the embedding arm is not a measurement", r.EmbedFallbacks)
	case r.EmbedUnranked == r.Rows:
		return errors.New("the embedder ranked no row (every label barred or every pool too small), so the embedding arm is not a measurement")
	}
	return nil
}

// A run that scored no row, or read a row it could not parse, is not a
// measurement: a check that could not run must not look like one that passed.
func TestAnEmptyOrPartlyReadRecallRunIsNotAMeasurement(t *testing.T) {
	e := semantic.NewFakeEmbedder(256, [][]string{{"education", "degree"}})
	rr := NewRerank(true, semantic.NewRanker(e, "", semantic.KindQuery, semantic.KindDocument))
	for name, data := range map[string]string{
		"empty file":     "",
		"another family": `{"family_id":"career.skill_pick","context":"x","options":["Go","Rust"],"gold_option":"Go","gold_noul":false}` + "\n",
		"an unread row":  `{"family_id":"form.field_input","context":"no label","options":["a","b"],"gold_option":"a","gold_noul":false}` + "\n" + inlineRows,
	} {
		rows, noul, skipped, err := readFieldRows([]byte(data))
		if err != nil {
			t.Fatal(name, err)
		}
		if err := compareFields(context.Background(), rr, rows, noul, skipped).measured(); err == nil {
			t.Errorf("%s: read as a measurement", name)
		}
	}
	rows, noul, skipped, err := readFieldRows([]byte(inlineRows))
	if err != nil {
		t.Fatal(err)
	}
	if err := compareFields(context.Background(), rr, rows, noul, skipped).measured(); err != nil {
		t.Errorf("the inline rows are a measurement: %v", err)
	}
}

// A run in which the embedder ranked no row (every label barred, or every pool
// too small) measured the word-overlap list only, so it is not a measurement
// of the embedding arm.
func TestARecallRunWithNothingRankedIsNotAMeasurement(t *testing.T) {
	rows := []fieldRow{{
		label:   "Current employer",
		goldKey: "current employer",
		bank: []autofill.Answer{
			{Key: "current employer", Value: []string{"Example Works"}},
			{Key: "favourite colour", Value: []string{"teal"}},
		},
	}}
	rr := NewRerank(true, semantic.NewRanker(semantic.NewFakeEmbedder(256, nil), "", semantic.KindQuery, semantic.KindDocument))
	got := compareFields(context.Background(), rr, rows, 0, 0)
	if got.Rows != 1 || got.EmbedUnranked != 1 {
		t.Fatalf("setup: %+v", got)
	}
	if err := got.measured(); err == nil {
		t.Fatal("a run the embedder ranked nothing in read as a measurement")
	}
}
