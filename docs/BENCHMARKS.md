# Public benchmark results

This page lists results with a recipe that runs from a public Mousa checkout.
Current Mousa uses `extract-v1` packing by default. The archived LongMemEval-S
and DolphinBench `first-fit-v1` results are not listed here because this
checkout does not contain the recipes that produced them.

## BEIR NFCorpus quickstart

The [public quickstart](QUICKSTART.md) uses the BEIR NFCorpus dataset to
check that Mousa can download and index records, run a query, export a
receipt, and verify that receipt with the Go and independent Python
verifiers. Both verifiers must also reject a receipt with a one-byte
change to the embedded trail.

| Check | Result |
|---|---|
| Corpus records | 3,633 |
| Receipt verification | Both verifiers accepted the original |
| Modified receipt | Both verifiers rejected it |

From the repository root, with the [quickstart requirements](QUICKSTART.md#requirements):

```sh
bash eval/beir/check_quickstart.sh
```

The [quickstart's recorded run](QUICKSTART.md#real-output-excerpts) took
68 seconds end to end on one clean Linux worker. That is a historical run,
not an expected time for the current revision or a performance guarantee.
This check measures integration and verification, not retrieval quality,
answer correctness, or latency under load. It has no plain FTS reference.
