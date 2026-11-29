# Signed checkpoints

A checkpoint commits to a prefix of one store's audit log. Its signature
authenticates that checkpoint to third parties who have pinned the public
key and store ID. Detecting rewrites by an operator with the signing key
requires keeping an earlier checkpoint outside that operator's control
and checking every retained line against the store.

## Command line

```sh
mousa -store store.sqlite checkpoint --append-to checkpoints.jsonl
mousa -store store.sqlite verify --against checkpoints.jsonl
mousa -store store.sqlite checkpoint --trail TRAIL_ID
mousa -store store.sqlite checkpoint --since checkpoints.jsonl
```

Plain `checkpoint` emits the current checkpoint. `--append-to` checks
every retained prefix and the signing key before it adds a line to the file.
`--since` checks every retained prefix and emits a proof from the latest
one to the current head. `verify --against` checks every retained prefix
and runs full verification on the same read-only store snapshot. Its JSON
`anchor` reports the latest verified checkpoint, including its public key,
root hash, store ID and size. Replacing the trusted file changes the anchors
the command enforces.

Initialize signing with `checkpoint --init-key` or by appending to a new
or empty journal. The key lives in `<store>.checkpoint-key` beside the
database, resolving any symlink in the database path. The owner-only
sidecar contains the 16 raw store ID bytes followed by the 32-byte Ed25519
seed. Keep it private and back it up separately to preserve signing
continuity when moving or restoring the store. The private seed stays in
the sidecar. Plain signing and signing against an existing journal require
the existing key. After a loss, restore the sidecar to preserve signing
continuity, or explicitly initialize a new signing identity. Verification
uses the public checkpoint from the trusted file.

Generating a checkpoint hashes the stored log commitments in sequence.
Full store verification additionally checks their backing records and
projections. Generation scans the leaves in one read transaction and
computes the tree in memory. Proof length and verification work grow
logarithmically with tree size.

## Checkpoint v1

A checkpoint is a JSON object with these fields in lexicographic order:

| Field | Encoding |
| --- | --- |
| `public_key` | 32-byte Ed25519 public key in lowercase hexadecimal |
| `root_hash` | 32-byte RFC 6962 tree hash in lowercase hexadecimal |
| `signature` | 64-byte Ed25519 signature in lowercase hexadecimal |
| `store_id` | 16-byte store ID in lowercase hexadecimal |
| `tree_size` | Unsigned decimal JSON integer in [0, 9007199254740991] |

The signed message is the ASCII string `mousa-checkpoint-v1` followed by LF,
then the following JSON object with the indicated values substituted. There
is no whitespace inside the JSON and no terminating LF in the message.

```text
{"public_key":"<public_key>","root_hash":"<root_hash>","store_id":"<store_id>","tree_size":<tree_size>}
```

Verify the signature with plain Ed25519 over these exact bytes. A tree of
size zero must have the SHA-256 hash of the empty byte string. Reject missing,
duplicate or unknown checkpoint fields and noncanonical field encodings.
A standalone checkpoint line uses compact JSON followed by LF. An append
file is a sequence of those lines, with one store ID and key and
nondecreasing sizes. At a repeated size the root must match. Journal readers
require the exact compact checkpoint spelling, including field order.

C2SP tlog-checkpoint uses the signed-note envelope and a separate verifier
key. Supporting that format with the standard library would add signed-note
framing and verifier-key encoding. JSON Lines binds the store ID and raw
key in one appendable object. Merkle hashes and paths use the same tree
construction as certificate transparency. [C2SP tlog-checkpoint](https://c2sp.org/tlog-checkpoint) · [RFC 6962 §2.1](https://www.rfc-editor.org/rfc/rfc6962#section-2.1)

## Merkle proofs

Proof result parsers accept JSON whitespace and any object field order,
including in embedded checkpoints. Reject unknown, missing, and duplicate
fields in each object. Hash paths must be JSON arrays. Reconstruct the
canonical signed message from the embedded checkpoint fields.

Leaf hashes are already stored as SHA-256(0x00 || exact record bytes).
Sequence 1 is leaf index 0. Sort by increasing sequence and require a
gap-free sequence. Hash an interior node as SHA-256(0x01 || left || right).
For a tree of more than one leaf, the left subtree has the largest
power-of-two size strictly less than the tree size.

An inclusion result has `checkpoint` and `inclusion` fields. The latter
contains `leaf_hash`, `leaf_index`, and `path`. Each hash is lowercase
hexadecimal, the index is a zero-based unsigned JSON integer, and the path
is an array of sibling hashes in RFC 6962 audit-path order. An empty path
is `[]`. Verify the checkpoint, require the index to be smaller than its
tree size, and compare the reconstructed root. To prove membership for
supplied record bytes, independently hash them with the leaf prefix and
compare that hash to `leaf_hash`. A trail's leaf index describes its
insertion, while the trail's `as_of` describes the earlier query snapshot.

A consistency result has `checkpoint` (the newer checkpoint),
`consistency` (an array of hashes in RFC 6962 consistency-proof order),
and `previous` (the older checkpoint). Verify both signatures and require
the same store ID and key and an older size no greater than the newer size.
For a size-zero prefix the path is empty. For equal sizes the path is
empty and the roots must match. Otherwise verify the full path against
both roots. Reject extra or missing path elements. Format integers are
bounded by the checkpoint's maximum size. All emitted objects use sorted
keys and contain no floating-point numbers.

The [proof encoding vectors](../internal/checkpoint/testdata/proof-encoding.json)
include formatted and reordered proof objects, unknown and missing fields,
duplicate keys, and a second trailing JSON value.

## Test vectors

The [vectors](../internal/checkpoint/testdata/rfc6962.json) supply synthetic
record bytes and an Ed25519 test seed in hexadecimal. The ordered
`checkpoints` list contains signed v1 objects. The `inclusions` list names
the tree size, leaf index and expected path. The `consistencies` list names
the old and new tree sizes and expected path. Every tree uses the prefix of
`records` of the corresponding size.

## Receipt v1

A receipt is one compact JSON object with a terminating LF. Use this field
order and spelling, with the bracketed text replaced by the actual values.

```text
{"checkpoint":<checkpoint>,"inclusion":<inclusion>,"schema":"mousa.receipt.v1","trail":"<base64>"}
```

The checkpoint uses the compact checkpoint encoding without its LF. The
inclusion object uses compact JSON with sorted fields `leaf_hash`,
`leaf_index`, and `path` as defined above. The `trail` string uses padded
standard RFC 4648 Base64 of the exact stored `mousa.trail.v1` JSON bytes,
with no line breaks. The trail bytes have no terminating LF and may contain
private query metadata. Use the same receipt bytes for transport and
verification. Reject changes to the receipt envelope's canonical encoding,
including unknown, duplicate or missing fields.

Only the checkpoint message is signed. The signature authenticates the
root and size. The inclusion path binds the hash of the exact trail bytes
to that root. A verifier checks these in order:

1. Decode the canonical receipt and its three embedded values. Check the
   schema string, field types and encodings, including the non-null path.
2. With a trusted journal, require the receipt checkpoint to match one of
   its retained lines byte for byte, excluding the line terminator. With a
   trusted key, match the checkpoint public key and any independently pinned
   store ID. Verify the checkpoint signature and check the zero-size root rule.
3. Require `leaf_index < tree_size`. Hash the decoded trail bytes as
   SHA-256(0x00 || trail bytes), compare to `leaf_hash`, and verify the
   complete inclusion path against the root.
4. Decode the trail under its declared schema, require the same store ID
   as the checkpoint and require `trail.as_of <= leaf_index`. The Go
   verifier also recomputes the trail ID and result digest and replays
   the ranking and packing derivable from the trail, using the same
   canonical trail validation as the store. The trail ID hashes the
   canonical trail JSON with the `id` field omitted. The result digest
   hashes the canonical object containing the trail's candidates, packing,
   request, retrieval, schema, sources, and supersession. It omits caller,
   purpose, request ID, and timestamp from the request. Each denied source
   contributes only its outcome and source ID.

The receipt proves membership in the signed prefix and supports checks of
the trail's internal decisions. It does not prove the source heads
(`head.seq`, `head.leaf_sha256`) or the `as_of` snapshot offline. The trail
records those claims, and store verification can inspect the references.
The receipt also does not prove that store content was true, that later
history is honest without a newer checkpoint and evidence of growth, or
anything about a model stage beyond its recorded scores.

### Receipt commands

```sh
mousa -store store.sqlite checkpoint --init-key
mousa -store store.sqlite receipt --trail TRAIL_ID > receipt.json
mousa -store store.sqlite receipt --trail TRAIL_ID --against checkpoints.jsonl > receipt.json
mousa verify --receipt receipt.json --key TRUSTED_ED25519_PUBLIC_KEY --store-id EXPECTED_STORE_ID
mousa verify --receipt receipt.json --against trusted-checkpoints.jsonl
```

Export signs the current checkpoint with the initialized key by default.
With `--against`, it checks every retained prefix against the local log,
then uses the latest checkpoint and requires it to cover the trail. This
form uses the retained public checkpoints and the local log. Export
prints a notice on standard error because the receipt embeds query
text and the caller.

`verify` runs locally. Offline verification with `--key` pins the raw
Ed25519 key in lowercase hexadecimal, and optional `--store-id` pins the
16-byte store ID in lowercase hexadecimal. This mode reports
`"history":"unchecked"`. Verification with `--against` requires an exact
head from the trusted journal and reports `"history":"anchored"`. Supply
a journal whose retained lines you independently trust. To verify a receipt
under a newer head, first retain that checkpoint through the trusted append
workflow. Checking continuity between different heads requires a separate
consistency proof. Receipt verification opens the supplied files directly
and runs without a store or network configuration.

The [receipt vectors](../internal/mousa/testdata/receipt-v1.json) provide
a trusted public key and raw receipt strings with expected outcomes.
