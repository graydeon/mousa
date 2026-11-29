# Independent Python verifier

`mousa_verify.py` verifies Mousa checkpoints, RFC 6962 inclusion and
consistency proofs, checkpoint journals, and store-free receipts. It does not
need a Mousa store or the Go implementation. Python's standard library has no
Ed25519 verifier, so the only dependency is PyNaCl.

## Setup and tests

```sh
cd verifier/python
python3 -m pip install -r requirements.txt
python3 -m unittest test_mousa_verify.py
```

## Command line

Verify one receipt with a trusted public key, optionally pinning the store ID:

```sh
python3 mousa_verify.py receipt --key TRUSTED_ED25519_PUBLIC_KEY receipt.json
python3 mousa_verify.py receipt --key TRUSTED_ED25519_PUBLIC_KEY --store-id EXPECTED_STORE_ID receipt.json
```

Verify one receipt against a trusted checkpoint journal:

```sh
python3 mousa_verify.py receipt --against trusted-checkpoints.jsonl receipt.json
```

A successful receipt command prints JSON with `history`, `scope`, `store_id`,
`trail_id`, and `tree_size`. Key-only mode reports `"history": "unchecked"`;
journal mode reports `"history": "anchored"`. A verification failure prints
`invalid: ...` on standard error and exits nonzero.

Other proof forms:

```sh
python3 mousa_verify.py checkpoint [--store-id ID] [--public-key KEY] checkpoint.json
python3 mousa_verify.py inclusion [--store-id ID] [--public-key KEY] [--record FILE] inclusion.json
python3 mousa_verify.py consistency [--store-id ID] [--public-key KEY] consistency.json
```

## What it checks

- Ed25519 checkpoint signatures over the exact canonical signed bytes.
- Store ID and public-key pins supplied by the caller.
- Checkpoint journal continuity of store ID, key, tree sizes, and repeated roots.
- RFC 6962 leaf hashing, inclusion paths, and consistency proofs exactly,
  including missing, extra, reordered, or inconsistent proof elements.
- Receipt envelope spelling, schema, canonical Base64, leaf hash, inclusion,
  trail store binding, and `as_of <= leaf_index`.
- Canonical trail JSON, required digests, trail ID, and result digest.
- Optional `zero-df-v1` abstention decisions from shared-BM25 zero document
  frequencies.
- Candidate ranking replay: score bit spelling, branch score ranks, shared-BM25
  score recomputation, reciprocal-rank fusion for multiple texts, rejected
  candidate placement, the `all-terms-first-v1` tier, candidate order, candidate
  ranks, and branch ranks.
- `first-fit-v1` packing replay, including rejected, metadata-path, superseded,
  duplicate, and budget omissions; exact budget fills; zero cost for unpacked
  candidates; exact range-length cost for packed candidates; and `packing.used`.
- `extract-v1` packing consistency replay, including the same release-precedence
  rules, per-candidate allowances, extract range ordering and containment,
  nonzero extract digests, exact extract-cost totals, full-release room checks,
  budget omissions, duplicate release establishment, and `packing.used`.
- In journal mode, byte-equality of the receipt checkpoint with one retained
  trusted checkpoint.

## What it does not check

- It does not decide whether a public key or store ID is the right one to trust.
- It does not check history continuity in key-only receipt mode.
- It does not prove that different journal checkpoints are consistent with one
  another unless a separate consistency proof is verified.
- It does not prove that recorded source heads or the `as_of` snapshot were the
  real store state.
- It does not read or compare candidate content with the corpus.
- It does not re-derive `extract-v1` line picks, the whole-item representation
  length, the no-extract fallback cause, or extract digests against segment
  bytes; receipts do not carry segment text, so those checks are consistency
  and accounting checks only.
- It does not fully validate the nested trail schema: fields it does not
  replay are bound by the result digest but not checked one by one.
- It does not recompute lexical indexing, term extraction, source access, or
  candidate proposal from the store.
- It does not check historical collection path decisions behind
  `meta-path-v1` omissions.
- It does not prove source withdrawal, access-event, or supersession facts
  against store history.
- It does not verify that the receipt is the latest trail or the latest
  checkpoint.
