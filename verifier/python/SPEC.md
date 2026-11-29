# Independent receipt verifier checks

Scope: verify one signed checkpoint, one inclusion result, one consistency
result, or one receipt without a Mousa store. This verifier proves internal cryptographic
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


## Receipt

A receipt is exactly one compact JSON object followed by LF, in this field
order: `checkpoint`, `inclusion`, `schema`, `trail`. The schema is
`mousa.receipt.v1`. The embedded checkpoint uses its exact compact spelling
without LF. The embedded inclusion object uses compact sorted `leaf_hash`,
`leaf_index` and `path` fields. `trail` is padded standard RFC 4648 Base64 with
no whitespace or line breaks; its canonical re-encoding must be byte-identical.
The whole receipt must spell every one of those values exactly in that order.
Missing, duplicate or unknown envelope or inclusion fields are invalid.

Verification first parses and canonically checks the envelope, then pins the
checkpoint public key, and store ID when a journal supplies it, before using
the checkpoint as trust. Journal verification additionally requires the
receipt checkpoint to be byte-identical to one retained journal checkpoint;
matching only the key and store ID would accept a same-key checkpoint outside
the trusted history. It verifies the checkpoint signature and zero-size root
rule, requires `leaf_index < tree_size`, hashes the decoded trail bytes as
SHA-256(`0x00` || trail bytes), requires equality with `leaf_hash`, and
verifies the complete inclusion path.

The decoded trail must be canonical compact JSON for `mousa.trail.v1`, with
SHA-256 digests encoded in lowercase hexadecimal. Its store ID must equal the
checkpoint store ID and `as_of` must not exceed its leaf index. The verifier
recomputes the trail ID as SHA-256 of the canonical trail object with `id`
omitted. It recomputes `result_sha256` over the canonical object containing
the trail's candidates, packing, request, retrieval, schema, sources and
optional abstention and supersession. Request fields `caller`, `purpose`,
`request_id` and `requested_at_usec` are omitted from that object. A denied
source contributes only `outcome` and `source_id`. A `zero-df-v1` abstention
is replayed from the shared BM25 document frequencies: every branch must have
at least one zero-frequency term, and the distinct zero-frequency terms in
query order must equal `missing`.

Before packing, the verifier replays lexical ranking from the recorded score
evidence. It requires one branch per request text in order, exact proposal
counts after dropped candidates, distinct increasing score branch indexes,
16-digit lowercase finite binary64 score bits, and the fusion string required
by the scoring mode and text count. Shared BM25 statistics and match evidence
are validated and each score is recomputed within the documented tolerance;
legacy scores replay from their recorded bits. Unrejected branch scores are
ranked numerically with segment-ID tie breaks. One-text order uses those
branch ranks; multi-text order uses exact reciprocal-rank sums with missing
branches contributing zero. Rejected candidates and scores have rank zero and
sort last by segment ID. The optional `all-terms-first-v1` tier is replayed
from first-occurrence informative term slots. The recorded candidate order,
candidate ranks and branch ranks must all agree.

For `first-fit-v1` packing the verifier replays candidates in their recorded
order. Rejected candidates stay unpacked without an omission. Recorded
`meta-path-v1` omissions are valid only in a collection. When the request did
not ask for superseded passages, a candidate named by a supersession effect
must be unpacked and marked `superseded`. An exact content duplicate of an
already packed candidate must be unpacked, marked `duplicate`, and point at
the packed candidate with the same content hash. Otherwise a candidate whose
byte range fits the remaining request byte budget must be packed in full,
including an exact fill; one that does not fit must be unpacked and marked
`budget`, and replay continues at the next candidate. Packed candidates charge
their end-exclusive byte range length; unpacked candidates have cost zero. The
packed costs must sum exactly to `packing.used`, and the total must not exceed
the budget.

For `extract-v1` packing the verifier applies the same rejected, metadata-path,
superseded and duplicate precedence, with both full and extract releases
establishing duplicates. It replays the remaining room and per-candidate
allowance `min(floor(budget / 4), room)` in candidate order. A full release
must charge its whole byte range and fit the remaining room. An extract release
is allowed only when the whole range exceeds the allowance; its ranges must be
nonempty, sorted, disjoint and inside the candidate range, carry nonzero digests,
sum exactly to the candidate cost, and not exceed the allowance. A budget
omission is valid only when the whole range exceeds the remaining room; when it
fits, the policy either selects extracts or falls back to a full release. A
full release larger than the allowance but within the room is accepted as either
the whole-item rule or the no-extract fallback because a receipt carries neither
the representation length nor the segment text. All release costs must sum
exactly to `packing.used`, within the budget.

Canonical trail JSON uses sorted object fields, no whitespace, literal UTF-8
for non-control characters including `<`, `>` and `&`, short JSON escapes
where available, lowercase four-digit unicode escapes for other control
characters, and escapes U+2028 and U+2029. Request text, metadata and retrieval
terms cannot contain U+2028 or U+2029 even escaped. The `receipt-go-*.json`
vectors in `testdata/` are receipts exported by the real Go binary and cover
literal HTML characters, a zero-cost budget omission, the abstention
field, shared-BM25 all-terms-first ranking, and extract-v1 whole releases,
extracts, the whole-item rule and no-line fallback. The ranking pair contains
one unmodified accepted receipt and one resealed rejected mutation whose first
two candidates are swapped. The extract tests also mutate one real extract
range and require rejection.

A receipt proves inclusion of the exact trail bytes in the signed prefix. It
does not prove offline that the recorded source heads or `as_of` snapshot were
the store state; those claims need store verification. Key-only verification
checks no history continuity. Journal verification anchors only the exact
retained head; continuity between different heads still needs a consistency
proof.

## Rejection boundary

Malformed JSON, wrong types, noncanonical integers, hexadecimal or Base64,
bad signatures, unknown keys, index or size inversion, truncated proofs, bit
flips, swapped siblings, extra path elements, wrong roots, wrong tree sizes,
replayed checkpoints, noncanonical receipt spelling, trail store or timestamp
inconsistency, digest mismatches, ranking replay mismatches and packing replay
mismatches must all raise
one verification error or produce a nonzero CLI exit. The verifier does not silently repair or ignore any part of a proof.
