# Signed checkpoints

A checkpoint commits to a prefix of one store's audit log. Retain a trusted
checkpoint outside the store operator's control and pin its public key and
store ID. A valid signature from an untrusted key does not establish trust.
An operator who holds the signing key can sign forks. A retained checkpoint
lets a verifier reject a fork that rewrites its prefix.

## Command line

```sh
mousa -store store.sqlite checkpoint --append-to checkpoints.jsonl
mousa -store store.sqlite verify --against checkpoints.jsonl
mousa -store store.sqlite checkpoint --trail TRAIL_ID
mousa -store store.sqlite checkpoint --since checkpoints.jsonl
```

Plain `checkpoint` emits the current checkpoint. `--append-to` also adds it
to a file and refuses to append if the last checkpoint disagrees with the
store's prefix or signing key. `--since` emits a proof from that last
checkpoint to the current one. `verify --against` reads the last checkpoint
as the trusted anchor, checks its prefix on a read-only store snapshot, and
runs the existing full verification on that same snapshot. Retain the
checkpoint you want to enforce. Replacing the trusted file with another
signed history changes the trust anchor.

The first signing operation creates `<store>.checkpoint-key` beside the
database, resolving any symlink in the database path. The owner-only
sidecar contains the 16 raw store ID bytes followed by the 32-byte Ed25519
seed. Keep it private and back it up separately to preserve signing
continuity when moving or restoring the store. The private seed stays in
the sidecar. A missing key blocks append or proof generation from an
existing journal. Plain signing can start a new signing
identity after key loss. Verification against a retained checkpoint requires
only the public key in the trusted checkpoint file.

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

## Test vectors

The [vectors](../internal/checkpoint/testdata/rfc6962.json) supply synthetic
record bytes and an Ed25519 test seed in hexadecimal. The ordered
`checkpoints` list contains signed v1 objects. The `inclusions` list names
the tree size, leaf index and expected path. The `consistencies` list names
the old and new tree sizes and expected path. Every tree uses the prefix of
`records` of the corresponding size.
