"""Independent Mousa checkpoint and RFC 6962 proof verifier.

Requires PyNaCl for Ed25519. Everything else is Python's standard library.
"""

import argparse
import hashlib
import json
import sys
from dataclasses import dataclass

try:
    from nacl.exceptions import BadSignatureError
    from nacl.signing import VerifyKey
except ImportError as exc:
    raise ImportError("mousa_verify requires PyNaCl for Ed25519 verification") from exc


MAX_TREE_SIZE = 9007199254740991
CHECKPOINT_DOMAIN = b"mousa-checkpoint-v1\n"
EMPTY_ROOT = hashlib.sha256(b"").digest()


class VerificationError(ValueError):
    pass


@dataclass(frozen=True)
class Checkpoint:
    public_key: bytes
    root_hash: bytes
    signature: bytes
    store_id: bytes
    tree_size: int


@dataclass(frozen=True)
class InclusionResult:
    checkpoint: Checkpoint
    leaf_hash: bytes
    leaf_index: int
    path: tuple


@dataclass(frozen=True)
class ConsistencyResult:
    checkpoint: Checkpoint
    previous: Checkpoint
    proof: tuple


class _Object(list):
    pass


def _fail(message):
    raise VerificationError(message)


def _split_size(count):
    power = 1 << (count.bit_length() - 1)
    return power // 2 if power == count else power


def _node_hash(left, right):
    return hashlib.sha256(b"\x01" + left + right).digest()


def leaf_hash(record):
    return hashlib.sha256(b"\x00" + bytes(record)).digest()


def merkle_tree_hash(entries):
    entries = [bytes(entry) for entry in entries]
    if not entries:
        return EMPTY_ROOT
    if len(entries) == 1:
        return leaf_hash(entries[0])
    split = _split_size(len(entries))
    return _node_hash(merkle_tree_hash(entries[:split]), merkle_tree_hash(entries[split:]))


def _integer(value, name, maximum=MAX_TREE_SIZE):
    if type(value) is not int or not 0 <= value <= maximum:
        _fail(f"{name} is not a canonical bounded integer")
    return value


def _hash_bytes(value, name):
    if not isinstance(value, (bytes, bytearray)) or len(value) != 32:
        _fail(f"{name} is not a 32-byte hash")
    return bytes(value)


def _validate_sizes_and_hashes(left_size, left_root, right_size, right_root, proof):
    _integer(left_size, "older tree size")
    _integer(right_size, "newer tree size")
    _hash_bytes(left_root, "older root")
    _hash_bytes(right_root, "newer root")
    return [_hash_bytes(node, "proof hash") for node in proof]


def verify_inclusion(leaf, leaf_index, tree_size, path, root):
    """Verify an RFC 6962 audit path or raise VerificationError."""
    _integer(tree_size, "tree size")
    _integer(leaf_index, "leaf index")
    leaf = _hash_bytes(leaf, "leaf hash")
    root = _hash_bytes(root, "root hash")
    remaining = [_hash_bytes(node, "audit path hash") for node in path]
    if tree_size == 0 or leaf_index >= tree_size:
        _fail("leaf index is outside the tree")

    def pop_sibling():
        if not remaining:
            _fail("audit path is missing a sibling hash")
        return remaining.pop()

    def walk(index, size):
        if size == 1:
            return leaf
        split = _split_size(size)
        sibling = pop_sibling()
        if index < split:
            return _node_hash(walk(index, split), sibling)
        return _node_hash(sibling, walk(index - split, size - split))

    reconstructed = walk(leaf_index, tree_size)
    if remaining:
        _fail("audit path has extra sibling hashes")
    if reconstructed != root:
        _fail("audit path does not reconstruct the checkpoint root")


def verify_consistency(old_size, old_root, new_size, new_root, proof):
    """Verify an RFC 6962 consistency proof or raise VerificationError."""
    proof = _validate_sizes_and_hashes(old_size, old_root, new_size, new_root, proof)
    if old_size > new_size:
        _fail("previous checkpoint is newer than the current checkpoint")
    if old_size == 0:
        if old_root != EMPTY_ROOT:
            _fail("size-zero checkpoint does not commit to the empty root")
        if proof:
            _fail("size-zero consistency proof is not empty")
        return
    if old_size == new_size:
        if proof:
            _fail("equal-size consistency proof is not empty")
        if old_root != new_root:
            _fail("equal-size checkpoints have different roots")
        return

    remaining = list(proof)

    def pop_node():
        if not remaining:
            _fail("consistency proof is missing a hash")
        return remaining.pop()

    def walk(prefix_size, size, complete_prefix):
        if prefix_size == size:
            if complete_prefix:
                return old_root, old_root
            node = pop_node()
            return node, node
        split = _split_size(size)
        if prefix_size <= split:
            right = pop_node()
            old_left, new_left = walk(prefix_size, split, complete_prefix)
            return old_left, _node_hash(new_left, right)
        left = pop_node()
        old_right, new_right = walk(prefix_size - split, size - split, False)
        return _node_hash(left, old_right), _node_hash(left, new_right)

    reconstructed_old, reconstructed_new = walk(old_size, new_size, True)
    if remaining:
        _fail("consistency proof has extra hashes")
    if reconstructed_old != old_root:
        _fail("consistency proof does not reconstruct the previous root")
    if reconstructed_new != new_root:
        _fail("consistency proof does not reconstruct the current root")


def _reject_float(value):
    _fail("JSON floating-point numbers are not canonical")


def _reject_constant(value):
    _fail(f"JSON value {value} is not canonical")


def _decode_document(document):
    if isinstance(document, bytes):
        try:
            document = document.decode("utf-8")
        except UnicodeDecodeError as exc:
            raise VerificationError("document is not UTF-8") from exc
    if not isinstance(document, str):
        _fail("document is not text")
    return document


def _parse_json(document):
    document = _decode_document(document)
    try:
        return json.loads(
            document,
            object_pairs_hook=_Object,
            parse_float=_reject_float,
            parse_constant=_reject_constant,
        )
    except json.JSONDecodeError as exc:
        raise VerificationError(f"malformed JSON: {exc.msg}") from exc


def _object_fields(value, name):
    if not isinstance(value, _Object):
        _fail(f"{name} is not a JSON object")
    result = {}
    for key, item in value:
        if key in result:
            _fail(f"{name} contains duplicate field {key}")
        result[key] = item
    return result


def _exact_object(value, expected, name):
    fields = _object_fields(value, name)
    expected = set(expected)
    actual = set(fields)
    if actual != expected:
        missing = sorted(expected - actual)
        extra = sorted(actual - expected)
        detail = []
        if missing:
            detail.append("missing " + ",".join(missing))
        if extra:
            detail.append("unknown " + ",".join(extra))
        _fail(f"{name} fields are invalid: {'; '.join(detail)}")
    return fields


def _hex_bytes(value, length, name):
    if not isinstance(value, str) or len(value) != length * 2:
        _fail(f"{name} is not {length} bytes in lowercase hexadecimal")
    if any(character not in "0123456789abcdef" for character in value):
        _fail(f"{name} is not lowercase hexadecimal")
    return bytes.fromhex(value)


def _hex_hash(value, name):
    return _hex_bytes(value, 32, name)


def _checkpoint_from_value(value, name="checkpoint"):
    fields = _exact_object(value, {"public_key", "root_hash", "signature", "store_id", "tree_size"}, name)
    checkpoint = Checkpoint(
        public_key=_hex_bytes(fields["public_key"], 32, "public_key"),
        root_hash=_hex_hash(fields["root_hash"], "root_hash"),
        signature=_hex_bytes(fields["signature"], 64, "signature"),
        store_id=_hex_bytes(fields["store_id"], 16, "store_id"),
        tree_size=_integer(fields["tree_size"], "tree_size"),
    )
    if checkpoint.tree_size == 0 and checkpoint.root_hash != EMPTY_ROOT:
        _fail("size-zero checkpoint does not commit to the empty root")
    signed = (
        '{"public_key":"' + checkpoint.public_key.hex() +
        '","root_hash":"' + checkpoint.root_hash.hex() +
        '","store_id":"' + checkpoint.store_id.hex() +
        '","tree_size":' + str(checkpoint.tree_size) + "}"
    ).encode("ascii")
    try:
        VerifyKey(checkpoint.public_key).verify(CHECKPOINT_DOMAIN + signed, checkpoint.signature)
    except BadSignatureError as exc:
        raise VerificationError("checkpoint signature is invalid") from exc
    return checkpoint


def _canonical_checkpoint(checkpoint):
    return json.dumps(
        {
            "public_key": checkpoint.public_key.hex(),
            "root_hash": checkpoint.root_hash.hex(),
            "signature": checkpoint.signature.hex(),
            "store_id": checkpoint.store_id.hex(),
            "tree_size": checkpoint.tree_size,
        },
        sort_keys=True,
        separators=(",", ":"),
    )


def verify_checkpoint_json(document):
    text = _decode_document(document)
    checkpoint = _checkpoint_from_value(_parse_json(text))
    compact = text[:-1] if text.endswith("\n") else text
    if compact != _canonical_checkpoint(checkpoint):
        _fail("standalone checkpoint is not the exact compact spelling")
    return checkpoint


def verify_checkpoint_journal(document):
    text = _decode_document(document)
    if not text.endswith("\n"):
        _fail("checkpoint journal does not end with LF")
    lines = text.split("\n")[:-1]
    if not lines:
        _fail("checkpoint journal is empty")
    checkpoints = [verify_checkpoint_json(line) for line in lines]
    previous = checkpoints[0]
    for current in checkpoints[1:]:
        if current.store_id != previous.store_id or current.public_key != previous.public_key:
            _fail("checkpoint journal changes store ID or signing key")
        if current.tree_size < previous.tree_size:
            _fail("checkpoint journal tree size decreases")
        if current.tree_size == previous.tree_size and current.root_hash != previous.root_hash:
            _fail("repeated checkpoint tree size has a different root")
        previous = current
    return checkpoints


def _hash_array(value, name):
    if not isinstance(value, list) or isinstance(value, _Object):
        _fail(f"{name} is not an array")
    return [_hex_hash(item, f"{name} element") for item in value]


def verify_inclusion_json(document, record=None):
    fields = _exact_object(_parse_json(document), {"checkpoint", "inclusion"}, "inclusion result")
    checkpoint = _checkpoint_from_value(fields["checkpoint"])
    inclusion = _exact_object(fields["inclusion"], {"leaf_hash", "leaf_index", "path"}, "inclusion")
    leaf = _hex_hash(inclusion["leaf_hash"], "leaf_hash")
    index = _integer(inclusion["leaf_index"], "leaf_index")
    path = _hash_array(inclusion["path"], "path")
    if record is not None and leaf_hash(record) != leaf:
        _fail("record bytes do not hash to the proven leaf")
    verify_inclusion(leaf, index, checkpoint.tree_size, path, checkpoint.root_hash)
    return InclusionResult(checkpoint, leaf, index, tuple(path))


def verify_consistency_json(document):
    fields = _exact_object(_parse_json(document), {"checkpoint", "consistency", "previous"}, "consistency result")
    checkpoint = _checkpoint_from_value(fields["checkpoint"])
    previous = _checkpoint_from_value(fields["previous"], "previous checkpoint")
    if checkpoint.store_id != previous.store_id:
        _fail("checkpoints are for different stores")
    if checkpoint.public_key != previous.public_key:
        _fail("checkpoints use different signing keys")
    proof = _hash_array(fields["consistency"], "consistency")
    verify_consistency(
        previous.tree_size,
        previous.root_hash,
        checkpoint.tree_size,
        checkpoint.root_hash,
        proof,
    )
    return ConsistencyResult(checkpoint, previous, tuple(proof))


def _read(path):
    with open(path, "rb") as source:
        return source.read()


def _check_pin(checkpoint, store_id, public_key):
    if store_id is not None and checkpoint.store_id != _hex_bytes(store_id, 16, "--store-id"):
        _fail("checkpoint store ID does not match the pinned store ID")
    if public_key is not None and checkpoint.public_key != _hex_bytes(public_key, 32, "--public-key"):
        _fail("checkpoint public key does not match the pinned public key")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("checkpoint", "inclusion", "consistency"):
        command = commands.add_parser(name)
        command.add_argument("--store-id", help="pinned 16-byte store ID as lowercase hexadecimal")
        command.add_argument("--public-key", help="pinned 32-byte Ed25519 public key as lowercase hexadecimal")
        command.add_argument("document")
        if name == "inclusion":
            command.add_argument("--record")
    args = parser.parse_args(argv)
    document = _read(args.document)
    try:
        if args.command == "checkpoint":
            result = verify_checkpoint_journal(document)[-1]
        elif args.command == "inclusion":
            record = _read(args.record) if args.record else None
            result = verify_inclusion_json(document, record).checkpoint
        else:
            result = verify_consistency_json(document).checkpoint
        _check_pin(result, args.store_id, args.public_key)
    except VerificationError as exc:
        print(f"invalid: {exc}", file=sys.stderr)
        return 1
    print("ok")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
