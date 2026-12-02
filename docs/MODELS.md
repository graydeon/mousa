# Tested models

Mousa is lexical-only today. Bring-your-own models for the roles `generate`, `decide`, `embed` and `rerank` are planned, not shipped in the current release. Every result on this page was measured in offline replay or an offline model probe, not through a shipped model stage. As of 2026-11-30, no measured model has passed the keep rule. When model stages ship, a stage is enabled for a collection only after it beats lexical on that collection's eval.

## How to read this page

- Only recorded measurements are listed, including configurations that lost. Missing values say `not measured`.
- `D` means DolphinBench full-evidence hits. Triplets are the 1k, 4k and 16k budgets. `D held-out` is the 400-case held-out part of the 600-case public proxy. Deltas are against the lexical control in the same run. Positive is better.
- `C3` is a private 52-question answer eval. The recall set is a private 60-query labeled eval. Only aggregate counts and shares are published for them.
- Latency is added model-stage latency or model-call latency, not total service latency, unless the row says otherwise. Several older runs measured p99 instead of p95; this page does not convert those values.
- Size is the measured weight-file size for the tested artifact. It is not memory use.
- Hardware and thread counts differ between runs. Do not compare latency across rows without checking those columns.
- One hosted model has a measured run: a write-time check through an OpenAI-compatible proxy, at about 0.000022 USD per pair (m1b-hosted-arm). When model configuration ships, any server that speaks the standard shapes can be configured, untested.

## Evals and the lexical baseline

The current lexical control is commit `31038db`. Its measured baseline is:

| Eval | Scope | Lexical result |
|---|---|---|
| DolphinBench proxy, public | 600 cases, full-evidence hits at 1k / 4k / 16k | 279 / 396 / 473 |
| DolphinBench held-out portion | 400 cases, full-evidence hits at 1k / 4k / 16k | 192 / 265 / 301 |
| C3, private | 52 answer-checked questions at 1k / 4k / 16k | 23 / 36 / 42 answered |
| C3 held-out portion, private | 24 questions at 1k / 4k / 16k | 9 / 15 / 19 answered |
| Recall labeled set, private | 60 queries at 4 KiB / 16 KiB | 51 / 60 hits at both budgets; relevant byte share 29.72% / 13.77% |

The public BEIR check uses SciFact, NFCorpus and ArguAna where a run reports them. Those runs predate `31038db` and use their own recorded lexical controls, so their rows report deltas or control comparisons directly.

## `generate`: query variants

| Model and arm | Provider / runtime | Size | Hardware | Result against lexical | Latency p50 / p95 | Kept | Date | Run |
|---|---|---:|---|---|---|---|---|---|
| Qwen2.5-0.5B-Instruct Q5_K_M, V1 | Local llama.cpp 9231, GGUF | not measured | AMD Ryzen 7 2700X, eight CPU threads, no GPU | D all -48 / -39 / -4; D held-out -30 / -23 / +7; C3 all -7 / -9 / 0; recall share lower; 29 of 730 calls failed parsing | 1,411.5 / 2,155.6 ms per call | no | 2026-11-30 | task45-query-variants |
| Qwen2.5-0.5B-Instruct Q5_K_M, V3 | Local llama.cpp 9231, GGUF | not measured | AMD Ryzen 7 2700X, eight CPU threads, no GPU | D all -27 / -23 / -8; D held-out -20 / -18 / +1; C3 all -3 / +1 / +2; recall share lower | 1,411.5 / 2,155.6 ms per call | no | 2026-11-30 | task45-query-variants |
| Gemma 3 4B IT Q5_K_M, V1 | Local llama.cpp 9231, GGUF | not measured | AMD Ryzen 7 2700X, eight CPU threads, no GPU | D all -29 / -10 / +7; D held-out -26 / -10 / +10; C3 all -6 / -7 / +1; recall share lower | 25,068.5 / 36,074.9 ms per call | no | 2026-11-30 | task45-query-variants |
| Gemma 3 4B IT Q5_K_M, V3 | Local llama.cpp 9231, GGUF | not measured | AMD Ryzen 7 2700X, eight CPU threads, no GPU | D all -4 / +3 / +15; D held-out -9 / -2 / +13; C3 all -2 / -4 / +3; recall share lower | 25,068.5 / 36,074.9 ms per call | no | 2026-11-30 | task45-query-variants |
| Gemma 3 4B IT Q5_K_M, V3 with 4x original weight | Local llama.cpp 9231, GGUF | not measured | AMD Ryzen 7 2700X, eight CPU threads, no GPU | D all +10 / +14 / +16; D held-out +1 / +4 / +11; C3 all 0 / -2 / +1; C3 held-out -2 / -2 / +1; recall share lower | 25,068.5 / 36,074.9 ms per call | no | 2026-11-30 | task45-query-variants |

Gemma's pooled call latency mixes serial private calls with public DolphinBench calls run four at a time. Its serial private calls were still slow: C3 was 6,361.9 / 7,553.6 ms p50 / p95 and recall was 5,171.9 / 6,058.8 ms. Qwen's calls were serial. The closest arm was Gemma V3 with 4x weight on the original query. It gained held-out DolphinBench hits at 1k and 4k, but lost a held-out persona and C3 cells, lowered recall share, and exceeded the 1.5 s CPU latency limit.

## `decide`: write-time checks and decision endpoints

| Model | Provider / runtime | Size | Hardware | Result against lexical | Latency p50 / p95 | Kept | Date | Run |
|---|---|---:|---|---|---|---|---|---|
| cross-encoder/nli-deberta-v3-xsmall, contradiction and mutual entailment | Local onnxruntime 1.32.0, ONNX fp32 | 284 MB | Xeon L5640, eight CPU threads, no GPU | Write-time check, 1,760 labelled pairs from 171 notes, 2-fold held-out: supersession P 0.13 R 0.06 (no-model word overlap P 0.24 R 0.39, AUC 0.50 vs 0.76); duplicates P 0.86 R 0.36 (no-model 1.00 / 1.00) | 608 / 1,350 ms per pair, both directions | no | 2026-12-01 | m1-write-time-checks |
| Qwen2.5-1.5B-Instruct Q4_K_M, yes/no stale-note prompt | Local llama.cpp 9231, GGUF | 1.1 GB | Xeon L5640, eight CPU threads, no GPU | Same set: supersession P 0.17 R 0.05, AUC 0.54 vs no-model 0.76; supersedes vs compatible AUC 0.52 | 30,799 / 69,357 ms per pair | no | 2026-12-01 | m1-write-time-checks |
| openai/gpt-oss-120b, yes/no stale-note prompt, plain answer | Hosted, OpenAI-compatible proxy routing across providers; reasoning effort low | 120B (hosted) | Hosted | Same set: supersession held-out P 0.30 (Wilson low 0.24) R 0.65, 0.69 false flags per write; no-model word overlap P 0.24 R 0.39. AUC 0.75 on the 152 of 715 pairs that returned logprobs (no-model 0.76) | 1,278 / 2,577 ms per pair | no | 2026-12-01 | m1b-hosted-arm |

A no-model exact-restatement check (same word set as one of the top three lexical matches) caught all 33 duplicates in the m1 held-out set with no false flags. It is not built.

## `embed`: vector retrieval and hybrid retrieval

| Model and arm | Provider / runtime | Size | Hardware | Result against lexical | Latency p50 / p95 | Kept | Date | Run |
|---|---|---:|---|---|---|---|---|---|
| BAAI/bge-small-en-v1.5, vector-only V | Local llama.cpp 9231, F16 GGUF | 67,582,752 B | RX 580 Vulkan indexing, CPU query scoring, four reserved CPU threads | D all -56 / -82 / -43; D held-out -46 / -57 / -31; C3 all +1 / -5 / -5 | 40.4 ms / not measured | no | 2026-11-26 | task32-model-replay |
| BAAI/bge-small-en-v1.5, hybrid H | Local llama.cpp 9231, F16 GGUF | 67,582,752 B | RX 580 Vulkan indexing, CPU query scoring, four reserved CPU threads | D all +10 / -4 / +10; D held-out 0 / -7 / +7; C3 all 0 / +1 / -1 | 40.6 ms / not measured | no | 2026-11-26 | task32-model-replay |
| nomic-ai/nomic-embed-text-v1.5-GGUF Q8_0, vector-only V2 | Local CPU-only llama.cpp 9231, GGUF | 146,146,432 B | AMD Ryzen 7 2700X, eight CPU threads for held-out latency, no GPU | D all -33 / -33 / -12; D held-out -31 / -28 / -11; C3 all +1 / -4 / -4 | 133.6 ms / not measured | no | 2026-11-26 | task33-model-replay-2 |
| nomic-ai/nomic-embed-text-v1.5-GGUF Q8_0, protected hybrid H2 | Local CPU-only llama.cpp 9231, GGUF | 146,146,432 B | AMD Ryzen 7 2700X, eight CPU threads for held-out latency, no GPU | D all +6 / +24 / +19; D held-out +4 / +14 / +12; C3 all -1 / 0 / +2; C3 held-out -1 / 0 / +1 | 133.8 ms / not measured | no | 2026-11-26 | task33-model-replay-2 |
| Qwen3-Embedding-0.6B Q8_0, CPU check | Local CPU-only llama.cpp 9231, GGUF | 639,150,592 B | CPU, thread count not stated | Quality not measured. A 32-segment public probe took 90.7 s; a private 32-segment batch hit its 180 s timeout | not measured | no | 2026-11-26 | task33-model-replay-2 |

The BGE latency is the added warm query latency on 200 public DolphinBench tuning cases. The Nomic latency is the added warm held-out latency at eight threads. Nomic H2 cleared the DolphinBench gate, then failed the C3 no-regression gate at 1k. Nomic indexing cost for public DolphinBench segments was 3,067.6 s for 5,011 segments at two threads, then 1,335.8 s for 3,478 segments and 1,360.9 s for 5,128 segments at eight threads. BGE indexing of 13,617 public segments took 4m 24s on the RX 580 setup.

## `rerank`

| Model and arm | Provider / runtime | Size | Hardware | Result against lexical | Latency p50 / p95 | Kept | Date | Run |
|---|---|---:|---|---|---|---|---|---|
| cross-encoder/ms-marco-TinyBERT-L2-v2, R30 | Local PyTorch 2.13.0 and Transformers 5.14.1 | 17,552,980 B | CPU, exact model not stated | D all -25 / -11 / 0; D held-out -25 / -14 / 0; C3 all +5 / -3 / -1 | 137.1 ms / not measured | no | 2026-11-26 | task32-model-replay |
| cross-encoder/ms-marco-TinyBERT-L2-v2, R100 | Local PyTorch 2.13.0 and Transformers 5.14.1 | 17,552,980 B | CPU, exact model not stated | D all -67 / -55 / -8; D held-out -49 / -53 / -8; C3 all +5 / -3 / -3 | 427.8 ms / not measured | no | 2026-11-26 | task32-model-replay |
| TinyBERT over BGE hybrid, HR30 | Local PyTorch plus llama.cpp | 17,552,980 B reranker | CPU, exact model not stated | D all -35 / -12 / +10; D held-out -29 / -16 / +7; C3 all +5 / -1 / -2 | 174.7 ms / not measured | no | 2026-11-26 | task32-model-replay |
| TinyBERT over BGE hybrid, HR100 | Local PyTorch plus llama.cpp | 17,552,980 B reranker | CPU, exact model not stated | D all -63 / -47 / +3; D held-out -49 / -45 / 0; C3 all +5 / -3 / -3 | 442.8 ms / not measured | no | 2026-11-26 | task32-model-replay |
| cross-encoder/ms-marco-TinyBERT-L2-v2, top 200 | Local ONNX export; runtime not stated | 17,552,980 B | AMD Ryzen 7 2700X, 2-CPU allocation, one-thread measurement | BEIR nDCG@10 delta -0.0041 SciFact, +0.0237 NFCorpus, -0.1354 ArguAna; macro -0.0386. D all -74 / -78 / -29 | 3,906 ms / not measured for 200 passages | no | not measured | c2-rerank-probe |
| cross-encoder/ms-marco-MiniLM-L6-v2, pilot | Runtime not stated; ONNX export in c2 | 90,870,598 B | CPU, exact model not stated | Incomplete pilot only. On the first 20 public tuning cases, K30 hits were 9 / 14 / 15 versus lexical 8 / 14 / 15; K100 hits were 8 / 12 / 15. No held-out quality result | p50 1,815 ms at K30 and 5,425 ms at K100 / p95 not measured | no | 2026-11-26 | task32-model-replay |
| Qwen3-Reranker-0.6B | Not run | 1,191,588,280 B | not measured | Quality not measured; no scoring run completed | not measured | no | 2026-11-26 | task33-model-replay-2 |
| bge-reranker-v2-m3 | Not run | 2,271,071,852 B | not measured | Quality not measured; no scoring run completed | not measured | no | 2026-11-26 | task33-model-replay-2 |

The task32 latency is the added warm query latency on public DolphinBench cases; those runs recorded p99 rather than p95. In c2, TinyBERT's one-thread p50 for 200 passages was 3,906 ms and p99 was 3,942 ms. MiniLM had scored 100 of 300 SciFact queries in about two hours when c2 stopped it, so it has no complete c2 quality row. `mxbai-rerank-xsmall-v1` was not scored and has no row. Qwen3-Reranker-0.6B and bge-reranker-v2-m3 were pinned for task33, but the rerank arm was ineligible there: 134 DolphinBench cases lacked required evidence in the candidate sets, so the arm's 16k ceiling was 466 of 600, below the run's plain FTS reference of 470. No reranker scoring job ran.

## Index-time expansion tests

These models do not fit the four planned query roles. They were tested as write-time index enrichment, not as write-time contradiction or supersession checks.

| Model and arm | Provider / runtime | Size | Hardware | Result against lexical | Latency p50 / p95 | Kept | Date | Run |
|---|---|---:|---|---|---|---|---|---|
| opensearch-project/opensearch-neural-sparse-encoding-doc-v2-mini | Local torch 2.7.1+cpu and Transformers 4.53.3 | 90,990,328 B | Desktop CPU, four threads | Best nDCG@10 delta +0.0062 SciFact and +0.0044 NFCorpus, below the +0.02 gate on both. Recall@200 rose slightly. ArguAna and DolphinBench quality not measured | not measured | no | not measured | c3-doc-expansion |
| doc2query/msmarco-t5-small-v1 plus TinyBERT filter | Local torch 2.7.1+cpu and Transformers 4.53.3 | 307,934,749 B generator plus 17,552,980 B filter | Desktop CPU, four threads | Best nDCG@10 delta -0.0005 SciFact and -0.0008 NFCorpus. SciFact recall did not move; NFCorpus recall fell. ArguAna and DolphinBench quality not measured | not measured | no | not measured | c3-doc-expansion |

Sparse generation took 428.3 s for 5,183 SciFact documents and 289.0 s for 3,633 NFCorpus documents. It expanded FTS bytes to about 1.22x and 1.20x of control. Filtered Doc2Query generation took 982.6 s for 3,633 NFCorpus documents; its SciFact wall-clock timer included a long suspension and is not a throughput measurement. Doc2Query expanded FTS bytes to about 1.03x of control. Sparse worst measured SQLite lookup p95 was 23.01 ms versus 22.17 ms control on SciFact and 7.64 ms versus 7.24 ms control on NFCorpus. Doc2Query worst measured lookup p95 was 22.39 ms versus 22.17 ms control on SciFact and 8.04 ms versus 7.24 ms control on NFCorpus.

## Keep rule

Mousa is lexical-only today. When model stages ship, a model stage is enabled for a collection only when it beats lexical on that collection's eval. Otherwise it is listed as tested and not kept.

Every result on this page was measured in offline replay or an offline model probe, not through a shipped model stage. No listed model has passed that rule. The correct default is lexical retrieval with no model stage.

## Not yet tested

- Write-time duplicate and supersession checks were measured on 2026-12-01 (m1-write-time-checks); no model passed. Jev is untested.
- One hosted model has a measured run, as a write-time check (m1b-hosted-arm); no hosted retrieval, rerank or generation run.
- No bundled release model has a measured run.
