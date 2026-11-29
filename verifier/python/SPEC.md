# Independent receipt verifier checks

Scope: verify one signed checkpoint, one inclusion result, or one consistency
result without a Mousa store. This verifier proves internal cryptographic
consistency only. The caller must separately pin the expected store ID and
Ed25519 public key; a valid self-contained signature from an unknown key is not
trust. An operator holding the key can sign forks, so retain old checkpoints.

Dependency policy: Python standard library plus PyNaCl for Ed25519. Python's
standard library has no Ed25519 verifier. PyNaCl is the single non-standard
dependency because it exposes the small libsodium verify operation directly and
does not require a second certificate or serialization framework.

## Canonical values

All hashes are 32-byte lowercase hexadecimal strings. Store IDs are 16-byte
lowercase hexadecimal strings. Ed25519 public keys are 32-byte and signatures
64-byte lowercase hexadecimal strings. Sizes and indexes are JSON integers from
0 through 9007199254740991; booleans, floats, negative values and larger values
are invalid. JSON objects contain exactly their specified fields, with no
missing, duplicate or unknown fields. Emitted objects use lexicographically
sorted fields. Proof result parsers accept any object field order, including
embedded checkpoints, because JSON object order is not cryptographic input.
A standalone checkpoint or checkpoint journal line is stricter: it must use the
exact compact spelling, including field order, followed by LF. JSON floats and
non-standard constants are rejected everywhere.

## Checkpoint

A checkpoint has exactly `public_key`, `root_hash`, `signature`, `store_id` and
`tree_size`. The signed bytes are ASCII `mousa-checkpoint-v1`, one LF, then this
compact JSON object with no terminating LF:

```text
{"public_key":"<public_key>","root_hash":"<root_hash>","store_id":"<store_id>","tree_size":<tree_size>}
```

Verify plain Ed25519 over those exact bytes. For tree size zero, the root must
be SHA-256 of the empty byte string. A checkpoint append file additionally has
one store ID and public key, nondecreasing sizes, and equal roots whenever a
size repeats.

## Merkle tree

Leaf input is the exact record bytes. A leaf hash is SHA-256(`0x00` || record).
An interior node is SHA-256(`0x01` || left || right). The empty tree root is
SHA-256 of the empty byte string. For more than one leaf, the left subtree size
is the largest power of two strictly smaller than the tree size.

## Inclusion

An inclusion result has exactly `checkpoint` and `inclusion`; the latter has
exactly `leaf_hash`, `leaf_index` and `path`. Verify the checkpoint signature
first. Require the leaf index to be smaller than the checkpoint tree size.
Reconstruct the root by following the unique RFC 6962 tree shape for that tree
size and consuming each audit-path sibling in RFC order. Missing, extra or
reordered siblings are invalid even if another path happens to produce the same
hash. Compare the result with the checkpoint root. When record bytes are
supplied, independently compute their leaf hash and require it to equal
`leaf_hash`; otherwise the proof only demonstrates membership of an opaque leaf
hash.

## Consistency

A consistency result has exactly `checkpoint` (newer), `consistency` and
`previous` (older). Verify both checkpoint signatures. Require identical store
IDs and public keys and `previous.tree_size <= checkpoint.tree_size`. A zero-size
prefix has an empty proof. Equal sizes have an empty proof and identical roots.
Otherwise recursively invert the unique RFC 6962 consistency-proof shape,
consuming the proof exactly: at each node the proof must provide the sibling or
subtree commitment required to reconstruct both the old prefix root and the new
root. Missing, extra or reordered elements are invalid. Accept only if both
roots reconstruct exactly. Reversing the two checkpoints, including replaying
an old checkpoint as the newer one, is invalid.

## Rejection boundary

Malformed JSON, wrong types, noncanonical integers or hexadecimal, bad
signatures, unknown keys, index or size inversion, truncated proofs, bit flips,
swapped siblings, extra path elements, wrong roots, wrong tree sizes and
replayed checkpoints must all raise one verification error or produce a nonzero
CLI exit. The verifier does not silently repair or ignore any part of a proof.
