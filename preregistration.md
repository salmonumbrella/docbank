<details>
<summary>Fixed preregistration for slices 3–5</summary>

### Preregistered gate for slices 3–5 (2026-10-30, v1)

The exact evaluation code is pinned to [this branch head](https://github.com/kenn-io/docbank/tree/95b705931077e22479272baeeae6ecebe8ad93e4). Its profile uses 800-rune lexical segments, 1,536-rune chunks with 128-rune overlap, 256-dimensional embeddings, hybrid K=20, and 1,536-byte passage windows.

The offline token estimate uses `cl100k_base` from `github.com/tiktoken-go/tokenizer` v0.10.0.

Preregister this contract in the slice-2 PR before the first full evaluation.
Offline tests are preparation, not evaluation.
A failed, incomplete or inconclusive gate ships slice 2 with its honest result
and stops slices 3–5. Do not relax a threshold or change a sample after seeing
quality results. A later experiment needs a new preregistration.

**Dataset and labels.** Use MLDR English test at revision
`d67138e705d963e346253a80e59676ddb418810a`. The author card declares MIT and
identifies Wikipedia as the English source. Keep downloaded/converted text
outside Git in a private `/tmp` directory; publish aggregate evidence
and a reproducible recipe only. Preserve dataset attribution and disclose that
article-level attribution/revisions are absent. Verify compressed SHA-256:
corpus `3fe3c8473eccf8a35deda63981ac838f6a866319d3568e7472ba1a873c9e0341`,
test `e3d79c5cb2c5c635aa9b7908e636cdbc99bb76db5ebe65cbff96acd4a10204c0`;
qrels Git blob `e5c564552e638d4f27ce7cd6c825d3b401aa00dc`.

Take the 100 test queries with the lowest SHA-256 of UTF-8 seed
`docbank-mldr-en-test-20261030`, NUL, and query ID (ties by ID). Freeze IDs before
scoring. The document pool is all English-test positive documents plus the
2,000 corpus documents with lowest SHA-256 of that same seed, NUL, and docid,
excluding positives. This reduced, relevance-enriched pool stays within the
existing 4,096-version semantic scope; it is not the full MLDR benchmark.
Never inject a positive into a query's candidate list. Binary relevance comes
from positive qrels; absence of a judgment is treated as nonrelevant and its
incompleteness is disclosed. Queries retrieving no positive stay in all metrics.

MLDR calls its whole judged articles `positive_passages`; it does not expose
the question-generating paragraph or offsets. It cannot identify an answer
outside today's excerpt. Replace that unavailable subset with the explicitly
named **long-positive visibility proxy**: a query with at least one judged
positive of at least 8,192 UTF-8 bytes whose full text is not contained in its
actual current excerpt (an absent positive has an empty excerpt). Require at
least 30 such queries. Separately report retrieved-positive coverage, late
selected segments outside the current excerpt's source segment, and unknown
coordinates. The proxy measures abbreviated long documents, not relevant-span
location. Critical-span misses remain unavailable, never zero by inference.

**Experiment.** Generate real rendition segments and chunk embeddings with
existing document machinery. Use real `voyage-4-large` 256-dimensional query
and chunk embeddings. Run actual hybrid retrieval at K=20; freeze candidate
identities/order and capture production's exact current provider excerpts.
Compare no rerank, current excerpt, P1 and P3, with 1,536-byte UTF-8 windows and
maximum aggregation. The experimental selector preserves production lexical
AND-of-prefix matching, eligible sorted chunk neighbors, source spans, within-
source overlap deduplication and lexical/chunk rank interleaving. Unknown or
stale evidence cannot justify a passage. Disclose the 4,096-row selection cap,
fallback and excluded matches. A generic head-window splitter cannot pass.
Lexical and semantic retrieval diagnostics cannot replace the hybrid gate.

Use Voyage `rerank-2.5`, all scores, `truncation:false`, and no automatic
quality-based retries.
Three repetitions per query rotate current/P1/P3 order to balance warm-up and
provider drift. Average repetitions within each query, then use 10,000 paired
query bootstrap resamples, seed `20261030`, percentile 95% intervals.
Report Hit@1 and P3 minus P1 as diagnostics. Missing provider scores, failures,
timeouts, selection truncation or fewer than 30 proxy queries make the gate
incomplete/inconclusive, never a pass; keep query failures visible with their
baseline order rather than dropping them.

**Fixed pass thresholds.** P1 and P3 must each meet every applicable bound:

1. On the proxy subset, the lower 95% confidence bound for mean nDCG@10
   improvement over the current-excerpt arm is strictly greater than zero.
2. On all 100 queries, the nDCG@10 difference's lower bound is at least
   -0.01 and upper bound is at least zero (one-point noninferiority plus no
   significant regression). On the existing short corpus and deterministic
   synthetic long corpus, mean nDCG@10 drops by no more than 0.01.
3. At K=20, p95 passage-selection-plus-provider time is at most five seconds
   and at most 1.5 times the current arm. Each arm has a fresh five-second
   stage deadline covering its selection and call. Retrieval/embedding
   preparation is reported separately. No degraded result counts as a pass.
4. Mean actual provider input text bytes per query and mean local tokenizer
   estimate per query are each at most four times the current arm, separately
   for P1 and P3. Preserve this original cost ceiling even when larger windows
   make it difficult to meet. Report p95/worst ratios and serialized JSON bytes
   too. Count the query per sent passage for local token estimates, matching
   Voyage's input accounting; count logical query/text bytes explicitly.

Use a pinned offline `cl100k_base` tokenizer as a reproducible local estimate,
not a claim to reproduce Voyage's tokenizer. Report provider `total_tokens`
separately when returned. Fix list prices as of 2026-10-30: rerank-2.5
$0.05/million input tokens and voyage-4-large $0.12/million input tokens
(https://docs.voyageai.com/docs/pricing). Ignore free allowances in estimates.
Stop at $25 estimated total provider cost or two hours of provider/preparation
execution; preserve partial evidence and call the gate incomplete. The clock
starts with full-run preparation, not design, installation or review.

If both arms pass, slices 3 and 4 may proceed. Slice 5 additionally requires a
comparison with the eventual shipped selector and preservation of every
existing valid profile; otherwise default P=1 stays. No personal corpus run is
authorized or required by this gate.

</details>