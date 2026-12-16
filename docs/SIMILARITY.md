# Similar wordings and near-duplicate postings (embeddings)

One embedder serves both: `internal/semantic` (Tessl EmbeddingGemma 2, in-process on Metal, behind
`-tags tessl`; no sidecar). Both ask it for `KindSimilarity` (the snapshot's STS prompt) and share
one vector cache, `<state dir>/semantic/semantic-vectors.json` (key: model id + kind + sha256 of the
text; versioned, 10,000 entries and `semantic.MaxCacheBytes` (256 MiB) at most, oldest evicted,
written atomically).

An embedding only **annotates** (Rule 7). Nothing here merges an answer or drops a posting.

## `vani answers similar --json` (the Mac app's merge sheet, and Fill)

stdin `{"texts":[...], "min_cos"?: number, "split"?: int, "private"?: bool}`, stdout
`{"available":bool, "reason"?, "model"?, "pairs":[{"a","b","cos","tier"}], "split"?, "private"?, "truncated"?, "note"?}`.
`a` and `b` index `texts` (`a < b`); the reply never repeats a wording. Without `private`, send
question keys and labels only, never answer values: the texts are embedded and cached on disk.

- `split` (1 to len-1, else malformed) compares only across it: the first `split` texts against
  the rest (`semantic.SimilarCross`), so every pair has `a < split <= b`, and pairs within a side
  neither cost time nor count against the pair bound. The reply echoes it.
- `private:true` neither reads nor writes the vector cache, for a request that carries a saved
  value (Fill's option check). The reply echoes it, and the Mac app refuses a private reply that
  does not.

- `available:false` always carries a reason and is never "no pairs": a vani built without
  `-tags tessl`, no `semantic.snapshot` (the config also needs `kb.bank`), a model that will not
  load or answers badly, a bound exceeded, or the run out of time (`--timeout`, default 12 s,
  under the app's 15 s). A run that times out keeps its finished batches cached, so the retry is fast.
- Bounds: 4,000 texts; a text over 512 bytes is cut there at a rune boundary (`truncated` counts
  them); 100,000 pairs (raise `min_cos` past that); stdin 8 MiB. Malformed input is
  `{"error":...}` with exit 1.
- A missing `min_cos` is `PossibleCos`.

### Tiers

| tier | rule | measured on the 106-pair fixture |
|---|---|---|
| `likely` | cos >= `LikelyCos` (0.95) and no lexical veto | 15 of 52 same-question pairs, 0 false merges |
| `possible` | cos >= `PossibleCos` (0.88), or `likely` vetoed | 50 of 52 same-question pairs; 30 of 54 different-question pairs also flagged (62% precision) |

`possible` is a list for a person to review, never a merge. `likely` means "no counter-example in
the fixture yet", not a proof: the veto's words were read off the same fixture, so nothing was held
out (`internal/semantic/similar.go` has the numbers and the reasoning).

**Lexical veto** (`semantic.LexicalVeto`, `TierPair`): short labels sit on a high cosine floor and
one-word differences score above many true rewordings ("First name" ~ "Last name" 0.9646). A pair is
held at `possible` when, over the content tokens the extension builds (`extension/src/normalize.ts`
`tokens()`: stopwords including url/link/profile/number, phrase folding, light stemmer):

1. either label has no content token; or
2. one label has a contrast word the other lacks: first/last, current/previous/former,
   now/future, home/work, primary/secondary, legal/preferred, residence/citizenship; or
3. the token sets have the same size and differ by exactly one token on each side.

Two wordings that normalize to the same text are never vetoed. The veto only lowers a tier.
Without it `LikelyCos` would have to be 0.97 (9 of 52). Cost of the veto: 16 true pairs
(Given name ~ First name, Phone number ~ Telephone number, ...) are held at `possible`.

`extension/test/vectors/tokens.json` is generated from the TypeScript and replayed by both
`bun test extension/test/tokens.test.ts` and `go test ./internal/semantic` (TestTokensMatchTheExtensionVectors),
so the Go port cannot drift. After changing `tokens()` or `normalizeLabel`, regenerate with
`UPDATE_VECTORS=1 bun test extension/test/tokens.test.ts`. The Go port approximates JavaScript's NFKC
for full-width forms, no-break/ideographic spaces, f-ligatures and superscript digits only; that gap
can only move a pair between `likely` and `possible`.

### Recalibrating

`extension/test/vectors/label-pairs.json` holds the labelled pairs. With the snapshot present,

```bash
VANI_EMBED_REQUIRE=1 go -C /Users/bharath/Code/apps/Vani test -tags tessl ./internal/semantic -run TestRealLabelCalibration -v
```

prints the precision/recall curve, the zero-false-merge cutoff with and without the veto, and the
holdout split. The test skips visibly without the snapshot (it looks in `VANI_TESSL_SNAPSHOT`, then
`~/.cache/huggingface/hub/models--google--embeddinggemma-2/snapshots/*`) and fails under
`VANI_EMBED_REQUIRE=1`. It fails if any pair at `likely` is a false merge or the recorded maxima drift.

## Near-duplicate postings: the cosine tiebreaker

`pipeline.NearDupOptions.Similarity` is `func(ctx, titleA, descA, titleB, descB string) (cos float64, ok bool, err error)`.
The stage calls it only for candidate pairs (shingle overlap >= `NearDupCandidate`) and records the
reading as `dup.cosine`; no status depends on it. `descA` and `descB` are
`pipeline.NearDupDescription(rec)` (`srcutil.SourceTextFor(recordATS(rec), rec.Posting.Description)`),
the same canonical description normalization used by vector warming (`dupWarmDocs`), which strips
adapter-synthesized footers such as Dice's trailing `Skills` line without mutating stored postings.

`semantic.NewSimilarity(emb, cache)` ignores the title arguments and embeds the first 1 KB of each
description. `semantic.NewTitledSimilarity(emb, cache)` embeds `title + "\n" + first 1 KB` per
`semantic.DupText`, using the titles passed directly by the stage — matching
`semantic.NewCachedDupVectorLookup` with no intermediate `TitleIndex`. Both are
`NearDupOptions.Similarity`-shaped.

### How the daily run wires it

`runOnce` (`cmd/vani/wire.go`) runs the stage through `annotateNearDups`. That function takes both
`Similarity` (`semantic.NewTitledSimilarity(emb, cache)`) and `CachedVector`
(`semantic.NewCachedDupVectorLookup(emb, cache)`) from `nearDupSemantic` (`cmd/vani/semanticwire.go`).
The function then calls `finish`, which saves the vector cache once and closes the model, whatever
the stage returned.

The cosine runs only when `semantic.snapshot` and `kb.bank` are both set (`SemanticOn`) and the
binary is built with `-tags tessl` (see [`RUNTIME.md#semantic-matching`](RUNTIME.md#semantic-matching)). Otherwise the option is
nil. The stage then runs on shingles alone: `SimilarityConfigured:false` appears in the
`near-duplicates:` warning line, and no `dup.cosine` is written. A model that fails to load within
`nearDupLoadTimeout` (2 min) gets a `near-duplicate cosine off, shingles only` warning and nil as
well, and the run carries on. An unreadable vector cache is rebuilt; if the rebuild also fails,
the cosine runs uncached. `cmd/vani/neardupsim_test.go` covers each of these cases.

What to expect: the model loads once per run (1-2.5 s, outside the stage's 2 s deadline). The
cosine has a budget of its own inside the stage: `NearDupSimilarityShare` (half) of the deadline,
1 s, counted over all its readings together, and each call's ctx carries what is left. A cold
cache spends that budget. The candidates it did not reach get no `dup.cosine`, and the stage counts
them in `SimilaritySkipped` with `SimilarityBudgetSpent:true`. A reading the budget cuts off
mid-way is skipped too, not an error. The shingle pass always finishes: every Duplicate,
`dup.sibling_of` and `dup.candidate_of` is the one a run without the cosine writes, and the stage
is not `Partial` on the cosine's account. The next run finds the finished vectors cached and
reads further. `NearDupSimilarityBreaker` (3) errors in a row stop the readings for the rest of
the stage (`SimilarityBreakerOpen:true`); a reading resets the count, and a pair with no data
(a blank description) neither trips nor resets it. A skipped pair forgets the `dup.cosine` an
earlier run wrote, so a reading not taken this run never shows as one that was. A digested
job-board posting uses a two-tier similarity budget: untriaged open postings keep exclusive
priority over the primary 1 s budget, and digested job-board postings consume remaining budget
(or a dedicated budget) after open postings finish. When a digested job-board posting matches no
lexical candidate under `titleMatches` or `relatedMatches`, a cache-only lookup over
`semantic-vectors.json` (`vani semantic warm --dup-vectors` pre-populates it outside the 2 s
stage deadline) searches same-country employer postings (`boardPlaceFit != placeConflict`) and
records `dup.candidate_of`, `dup.cosine`, and any job-posting lexical contrast veto (`dup.veto`:
`seniority`, `season`, `track`) without ever changing `Status` from `Digested` to `Duplicate`
(Rule 7). When the digested budget is exhausted, a digested posting keeps a `dup.cosine` it
already has while its candidate is the same, and forgets it when the candidate changes.

`Partial` still means the stage's own deadline cut it, as before: the postings it did not reach
keep what they had. `PartialInSimilarity:true` says the cut came during a cosine reading; this
happens only when the similarity ignores its ctx, or when the shingle pass had already used more
than half the deadline. `semantic`'s adapter honours ctx: an embed that outlives it is abandoned,
and its late answer is dropped. When the embedder is unavailable the stage is exactly the shingle
stage it was: the unavailability is a warning line, never a cosine of 0 and never a failed run.
Descriptions are never logged.
