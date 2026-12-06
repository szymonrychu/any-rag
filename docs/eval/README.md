# Search quality eval

`any-rag eval` scores search against labelled queries, in process, per mode and per query type. Cases are JSON lines:

    {"id":"q01","query":"...","type":"nl","gold":[{"path":"docs/concepts.md","start_line":3,"end_line":3}]}

A hit is relevant when it has a gold path and its line range overlaps a gold span, so labels survive re-chunking. Recall@k is the share of gold spans hit in the top k; MRR@10 is 1/rank of the first relevant hit. An empty `gold` is a no-answer query: it is only counted, with how many of them still returned hits.

## Run

    mise run eval                                       # index docs/ + examples/ into a temp SQLite DB, print the table
    mise run eval --compare docs/eval/baseline.json     # per-metric change with paired bootstrap 95% CI
    mise run eval:baseline                              # rewrite docs/eval/baseline.json (only to move the baseline)

`--compare` marks a metric "gain" or "loss" only when the CI of the mean per-query change excludes 0, and prints how many query results the baseline lacked. The task needs the local MiniLM model (`any-rag models pull`, downloaded once) and takes a few minutes, mostly embedding.

Direct use: `any-rag eval -f cases.jsonl --collection C [--mode hybrid --mode vector] [-o json] [--compare old.json]`; `-o json` prints the per-query report that `--compare` reads.

## Fixture

`testdata/eval/docs.jsonl`: 64 queries over the repo's `docs/` and `examples/` markdown (corpus paths are `docs/...` and `examples/...`): 43 natural-language questions, 10 keyword, 5 multi-section, 6 no-answer. Drafted by an LLM from sampled sections, paraphrased, every gold span checked against the file lines (D-1300). A human review pass is still welcome. Gold lines refer to the docs at the time of writing; if a doc is edited, re-check its spans.

Not measured: the zero-lexical-hit rate (it needs the engine to expose the lexical candidate count). Lexical-only recall below shows the same effect.

## Baseline

Baseline at commit a3df1e6 (a3df1e6fa1f0d46346f5ce9d43c45d12dd9d7a52). Local MiniLM embedder, SQLite, 58 answerable queries, `docs/eval/baseline.json` holds the per-query scores.

| mode | type | n | R@5 | R@10 | R@20 | MRR@10 | p50 ms | p95 ms |
|---|---|---|---|---|---|---|---|---|
| hybrid | all | 58 | 0.750 | 0.819 | 0.931 | 0.559 | 60.0 | 172.9 |
| hybrid | keyword | 10 | 1.000 | 1.000 | 1.000 | 0.825 | 40.7 | 45.9 |
| hybrid | multi | 5 | 0.600 | 0.900 | 1.000 | 0.547 | 50.8 | 62.5 |
| hybrid | nl | 43 | 0.709 | 0.767 | 0.907 | 0.498 | 67.4 | 190.8 |
| vector | all | 58 | 0.690 | 0.784 | 0.905 | 0.516 | 55.4 | 141.8 |
| vector | keyword | 10 | 0.650 | 0.800 | 0.850 | 0.574 | 44.6 | 141.8 |
| vector | multi | 5 | 0.600 | 0.900 | 1.000 | 0.547 | 103.4 | 179.2 |
| vector | nl | 43 | 0.709 | 0.767 | 0.907 | 0.498 | 54.0 | 111.5 |
| lexical | all | 58 | 0.172 | 0.172 | 0.172 | 0.144 | 0.7 | 1.2 |
| lexical | keyword | 10 | 1.000 | 1.000 | 1.000 | 0.833 | 1.0 | 1.4 |
| lexical | multi | 5 | 0.000 | 0.000 | 0.000 | 0.000 | 0.7 | 0.8 |
| lexical | nl | 43 | 0.000 | 0.000 | 0.000 | 0.000 | 0.7 | 0.9 |

Hybrid and vector return hits for all 6 no-answer queries; lexical returns none. Lexical finds nothing for natural-language questions: the full-text side matches all terms, so a question never matches a paragraph. Hybrid on nl queries is no better than vector alone.
