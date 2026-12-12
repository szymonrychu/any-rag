# Search quality eval

`any-rag eval` scores search against labelled queries, in process, per method set and per query type. Cases are JSON lines:

    {"id":"q01","query":"...","type":"nl","gold":[{"path":"docs/concepts.md","start_line":3,"end_line":3}]}

A hit is relevant when it has a gold path and its line range overlaps a gold span, so labels survive re-chunking. Recall@k is the share of gold spans hit in the top k; MRR@10 is 1/rank of the first relevant hit. An empty `gold` is a no-answer query: it is only counted, with how many of them still returned hits.

## Run

    mise run eval                                       # index docs/ + examples/ into a temp SQLite DB, print the table
    mise run eval --compare docs/eval/baseline.json     # per-metric change with paired bootstrap 95% CI
    mise run eval:baseline                              # rewrite docs/eval/baseline.json (only to move the baseline)

`--compare` marks a metric "gain" or "loss" only when the CI of the mean per-query change excludes 0, and prints how many query results the baseline lacked. The task needs the local MiniLM model (`any-rag models pull`, downloaded once) and takes a few minutes, mostly embedding.

Direct use: `any-rag eval -f cases.jsonl --collection C [--methods vector+lexical --methods vector] [-o json] [--compare old.json]`; `-o json` prints the per-query report that `--compare` reads.

## Fixture

`testdata/eval/docs.jsonl`: 64 queries over the repo's `docs/` and `examples/` markdown (corpus paths are `docs/...` and `examples/...`): 43 natural-language questions, 10 keyword, 5 multi-section, 6 no-answer. Drafted by an LLM from sampled sections, paraphrased, every gold span checked against the file lines (D-1300). A human review pass is still welcome. Gold lines refer to the docs at the time of writing; if a doc is edited, re-check its spans.

Not measured: the zero-lexical-hit rate (it needs the engine to expose the lexical candidate count). Lexical-only recall below shows the same effect.

## Baseline

Baseline at commit a3df1e6 (a3df1e6fa1f0d46346f5ce9d43c45d12dd9d7a52). Local MiniLM embedder, SQLite, 58 answerable queries, `docs/eval/baseline.json` holds the per-query scores.

| methods | type | n | R@5 | R@10 | R@20 | MRR@10 | p50 ms | p95 ms |
|---|---|---|---|---|---|---|---|---|
| vector+lexical | all | 58 | 0.750 | 0.819 | 0.931 | 0.559 | 60.0 | 172.9 |
| vector+lexical | keyword | 10 | 1.000 | 1.000 | 1.000 | 0.825 | 40.7 | 45.9 |
| vector+lexical | multi | 5 | 0.600 | 0.900 | 1.000 | 0.547 | 50.8 | 62.5 |
| vector+lexical | nl | 43 | 0.709 | 0.767 | 0.907 | 0.498 | 67.4 | 190.8 |
| vector | all | 58 | 0.690 | 0.784 | 0.905 | 0.516 | 55.4 | 141.8 |
| vector | keyword | 10 | 0.650 | 0.800 | 0.850 | 0.574 | 44.6 | 141.8 |
| vector | multi | 5 | 0.600 | 0.900 | 1.000 | 0.547 | 103.4 | 179.2 |
| vector | nl | 43 | 0.709 | 0.767 | 0.907 | 0.498 | 54.0 | 111.5 |
| lexical | all | 58 | 0.172 | 0.172 | 0.172 | 0.144 | 0.7 | 1.2 |
| lexical | keyword | 10 | 1.000 | 1.000 | 1.000 | 0.833 | 1.0 | 1.4 |
| lexical | multi | 5 | 0.000 | 0.000 | 0.000 | 0.000 | 0.7 | 0.8 |
| lexical | nl | 43 | 0.000 | 0.000 | 0.000 | 0.000 | 0.7 | 0.9 |

Vector+lexical and vector return hits for all 6 no-answer queries; lexical returns none. Lexical finds nothing for natural-language questions: the full-text side matches all terms, so a question never matches a paragraph. Vector+lexical on nl queries is no better than vector alone.

## After S-254 (v0.3.0)

Same fixture, embedder and 58 answerable queries as the baseline; `docs/eval/after.json` holds the per-query scores.

### vector+lexical

| type | n | R@5 | R@10 | R@20 | MRR@10 | p50 ms | p95 ms |
|---|---|---|---|---|---|---|---|
| all | 58 | 0.784 | 0.862 | 0.905 | 0.613 | 94.6 | 115.3 |
| keyword | 10 | 0.800 | 1.000 | 1.000 | 0.710 | 82.9 | 91.2 |
| multi | 5 | 0.800 | 0.900 | 0.900 | 0.600 | 99.0 | 113.5 |
| nl | 43 | 0.779 | 0.826 | 0.884 | 0.592 | 97.1 | 116.9 |

### lexical

| type | n | R@5 | R@10 | R@20 | MRR@10 | p50 ms | p95 ms |
|---|---|---|---|---|---|---|---|
| all | 58 | 0.629 | 0.741 | 0.828 | 0.551 | 5.7 | 9.3 |
| keyword | 10 | 1.000 | 1.000 | 1.000 | 0.875 | 2.2 | 3.1 |
| multi | 5 | 0.500 | 0.500 | 0.700 | 0.467 | 5.8 | 8.5 |
| nl | 43 | 0.558 | 0.709 | 0.802 | 0.485 | 6.2 | 10.1 |

### vector

| type | n | R@5 | R@10 | R@20 | MRR@10 | p50 ms | p95 ms |
|---|---|---|---|---|---|---|---|
| all | 58 | 0.741 | 0.819 | 0.922 | 0.510 | 89.9 | 108.4 |
| keyword | 10 | 0.700 | 0.900 | 0.900 | 0.574 | 77.8 | 81.1 |
| multi | 5 | 0.700 | 0.900 | 1.000 | 0.547 | 102.4 | 110.5 |
| nl | 43 | 0.756 | 0.791 | 0.919 | 0.491 | 92.7 | 108.4 |

### Compare vs baseline (a3df1e6), paired bootstrap 95% CI

```
compare vector+lexical (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.034 [-0.078, +0.155] n=58 no significant change
  R@10    +0.043 [-0.060, +0.147] n=58 no significant change
  R@20    -0.026 [-0.112, +0.060] n=58 no significant change
  MRR@10  +0.054 [-0.041, +0.147] n=58 no significant change
compare lexical (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.457 [+0.336, +0.586] n=58 gain
  R@10    +0.569 [+0.440, +0.690] n=58 gain
  R@20    +0.655 [+0.534, +0.767] n=58 gain
  MRR@10  +0.407 [+0.297, +0.523] n=58 gain
compare vector (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.052 [+0.009, +0.112] n=58 gain
  R@10    +0.034 [-0.026, +0.103] n=58 no significant change
  R@20    +0.017 [-0.034, +0.069] n=58 no significant change
  MRR@10  -0.005 [-0.030, +0.016] n=58 no significant change
```

Lexical gains are significant (R@10 +0.569 [+0.440,+0.690]). Vector+lexical changes are not significant on 58 queries (R@10 +0.043 [-0.060,+0.147], MRR@10 +0.054 [-0.041,+0.147]). Vector R@5 +0.052 is significant.

### Tuning notes

- A per-document cap of 3 hid later sections of the same document (multi R@10 0.6 vs 0.9 at cap 10), so the default is 10.
- A lexical RRF weight of 0.5 did not help.
- The optional reranker cross-encoder/ms-marco-MiniLM-L-6-v2 showed no gain (vector+lexical R@5 -0.121 [-0.250,+0.000], about 2.7 s/query on CPU) and was not merged (#53).

## Short chunk merging (Unreleased)

Consecutive chunks of one heading section merge up to 64 estimated tokens (cap 256). Same fixture and embedder; both sides re-run on 2026-12-12 against main at 7c46ade (the docs changed since the a3df1e6 baseline, so absolute numbers are lower than the S-254 tables above). On `docs/` + `examples/` the corpus goes from 549 to 368 chunks; mean span grows from 2.46 to 4.21 lines per chunk.

| methods | R@5 | R@10 | R@20 | MRR@10 |
|---|---|---|---|---|
| vector+lexical, before | 0.629 | 0.733 | 0.793 | 0.470 |
| vector+lexical, after | 0.681 | 0.802 | 0.836 | 0.545 |
| vector, before | 0.569 | 0.672 | 0.776 | 0.377 |
| vector, after | 0.603 | 0.672 | 0.767 | 0.422 |
| lexical, before | 0.534 | 0.603 | 0.707 | 0.424 |
| lexical, after | 0.586 | 0.690 | 0.759 | 0.473 |

```
compare vector+lexical (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.052 [+0.009, +0.112] n=58 gain
  R@10    +0.069 [+0.000, +0.147] n=58 no significant change
  R@20    +0.043 [+0.009, +0.095] n=58 gain
  MRR@10  +0.075 [+0.010, +0.145] n=58 gain
compare vector (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.034 [-0.043, +0.112] n=58 no significant change
  R@10    +0.000 [-0.069, +0.060] n=58 no significant change
  R@20    -0.009 [-0.069, +0.052] n=58 no significant change
  MRR@10  +0.045 [-0.010, +0.102] n=58 no significant change
compare lexical (change vs baseline, paired bootstrap 95% CI)
  R@5     +0.052 [-0.034, +0.138] n=58 no significant change
  R@10    +0.086 [+0.017, +0.172] n=58 gain
  R@20    +0.052 [+0.009, +0.112] n=58 gain
  MRR@10  +0.049 [-0.004, +0.104] n=58 no significant change
```

Caveat: a hit counts when its line range overlaps a gold span, and merged chunks cover about 1.7 times as many lines, so part of the gain is easier overlap rather than better ranking. Vector alone shows no significant change; the gains are on the fused and lexical lists, where longer texts give the full-text side more terms to match.
