"""Independent Mousa checkpoint and RFC 6962 proof verifier.

Requires PyNaCl for Ed25519. Everything else is Python's standard library.
"""

import argparse
import base64
import binascii
import copy
import hashlib
import json
import math
import re
import struct
import sys
from dataclasses import dataclass
from fractions import Fraction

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


@dataclass(frozen=True)
class Receipt:
    checkpoint: Checkpoint
    leaf_hash: bytes
    leaf_index: int
    path: tuple
    trail_bytes: bytes
    trail: dict
    trail_id: bytes
    result_sha256: bytes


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


def _plain_json(value, name="value"):
    if isinstance(value, _Object):
        return {key: _plain_json(item, f"{name}.{key}") for key, item in _object_fields(value, name).items()}
    if isinstance(value, list):
        return [_plain_json(item, name) for item in value]
    return value


def _canonical_json_string(value):
    if not isinstance(value, str):
        _fail("JSON object key or string value has the wrong type")
    pieces = ['"']
    for character in value:
        codepoint = ord(character)
        if character == '"':
            pieces.append('\\"')
        elif character == "\\":
            pieces.append("\\\\")
        elif character == "\b":
            pieces.append("\\b")
        elif character == "\f":
            pieces.append("\\f")
        elif character == "\n":
            pieces.append("\\n")
        elif character == "\r":
            pieces.append("\\r")
        elif character == "\t":
            pieces.append("\\t")
        elif codepoint < 0x20 or codepoint in (0x2028, 0x2029):
            pieces.append(f"\\u{codepoint:04x}")
        elif 0xD800 <= codepoint <= 0xDFFF:
            _fail("JSON string contains an unpaired surrogate")
        else:
            pieces.append(character)
    pieces.append('"')
    return "".join(pieces)


def _canonical_json_text(value):
    if value is None:
        return "null"
    if value is True:
        return "true"
    if value is False:
        return "false"
    if type(value) is int:
        return str(value)
    if isinstance(value, str):
        return _canonical_json_string(value)
    if isinstance(value, list):
        return "[" + ",".join(_canonical_json_text(item) for item in value) + "]"
    if isinstance(value, dict):
        if not all(isinstance(key, str) for key in value):
            _fail("JSON object has a non-string key")
        return "{" + ",".join(
            _canonical_json_string(key) + ":" + _canonical_json_text(value[key])
            for key in sorted(value)
        ) + "}"
    _fail("JSON value is not canonical")


def _canonical_json_bytes(value):
    return _canonical_json_text(value).encode("utf-8")


def _canonical_inclusion(leaf, index, path):
    return json.dumps(
        {"leaf_hash": leaf.hex(), "leaf_index": index, "path": [node.hex() for node in path]},
        sort_keys=True,
        separators=(",", ":"),
    )


def _trusted_bytes(value, length, name):
    if isinstance(value, str):
        return _hex_bytes(value, length, name)
    if isinstance(value, (bytes, bytearray)) and len(value) == length:
        return bytes(value)
    _fail(f"{name} is not {length} bytes")


def _decode_trail_bytes(encoded):
    if not isinstance(encoded, str):
        _fail("receipt trail is not a string")
    try:
        encoded.encode("ascii")
    except UnicodeEncodeError as exc:
        raise VerificationError("receipt trail Base64 is not ASCII") from exc
    try:
        decoded = base64.b64decode(encoded, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise VerificationError("receipt trail is not padded standard Base64") from exc
    if base64.b64encode(decoded).decode("ascii") != encoded:
        _fail("receipt trail Base64 is not canonical padded encoding")
    return decoded


def _reject_unicode_line_breaks(value, name):
    if isinstance(value, str) and ("\u2028" in value or "\u2029" in value):
        _fail(f"{name} contains a Unicode line or paragraph separator")
    if isinstance(value, list):
        for item in value:
            _reject_unicode_line_breaks(item, name)
    if isinstance(value, dict):
        for item in value.values():
            _reject_unicode_line_breaks(item, name)


def _validate_abstention(trail):
    if "abstention" not in trail:
        return
    abstention = trail["abstention"]
    if not isinstance(abstention, dict) or set(abstention) != {"missing", "policy"}:
        _fail("trail abstention fields are invalid")
    if abstention["policy"] != "zero-df-v1":
        _fail("trail abstention policy is not zero-df-v1")
    missing = abstention["missing"]
    if (not isinstance(missing, list) or not missing
            or any(not isinstance(term, str) or not term for term in missing)):
        _fail("trail abstention missing terms are invalid")
    if sum(source.get("outcome") == "allow" for source in trail["sources"]) < 2:
        _fail("trail abstention requires at least two allowed sources")
    request = trail["request"]
    texts = request.get("texts")
    retrieval = trail.get("retrieval")
    if not isinstance(texts, list) or not isinstance(retrieval, dict):
        _fail("trail abstention requires request texts and retrieval")
    branches = retrieval.get("branches")
    if not isinstance(branches, list) or len(branches) != len(texts):
        _fail("trail abstention requires one retrieval branch per request text")
    replayed = []
    seen = set()
    for index, branch in enumerate(branches):
        if not isinstance(branch, dict) or type(branch.get("text")) is not int or branch.get("text") != index:
            _fail("trail retrieval branches are not in request text order")
        terms = branch.get("terms")
        shared = branch.get("shared_bm25")
        if not isinstance(terms, list) or not isinstance(shared, dict):
            _fail("trail abstention requires shared BM25 branch statistics")
        frequencies = shared.get("frequencies")
        if not isinstance(frequencies, list) or len(frequencies) != len(terms):
            _fail("shared BM25 frequencies do not align with branch terms")
        found = False
        for term, frequency in zip(terms, frequencies):
            if not isinstance(term, str) or not term or type(frequency) is not int or frequency < 0:
                _fail("shared BM25 term or frequency is invalid")
            if frequency == 0:
                found = True
                if term not in seen:
                    seen.add(term)
                    replayed.append(term)
        if not found:
            _fail("trail abstention requires a zero-frequency term in every branch")
    if replayed != missing:
        _fail("trail abstention missing terms do not replay from shared BM25 frequencies")


def _validate_trail_schema(trail):
    allowed = {
        "abstention", "as_of", "candidates", "id", "packing", "principal", "request", "result_sha256",
        "retrieval", "schema", "sources", "store_id", "supersession",
    }
    required = {"as_of", "id", "request", "result_sha256", "schema", "sources", "store_id"}
    actual = set(trail)
    missing = sorted(required - actual)
    unknown = sorted(actual - allowed)
    if missing or unknown:
        detail = []
        if missing:
            detail.append("missing " + ",".join(missing))
        if unknown:
            detail.append("unknown " + ",".join(unknown))
        _fail(f"trail fields are invalid: {'; '.join(detail)}")
    if trail["schema"] != "mousa.trail.v1":
        _fail("trail schema is not mousa.trail.v1")
    _integer(trail["as_of"], "trail as_of")
    trail_id = _hex_hash(trail["id"], "trail id")
    result_sha256 = _hex_hash(trail["result_sha256"], "trail result_sha256")
    store_id = _hex_bytes(trail["store_id"], 16, "trail store_id")
    if not isinstance(trail["request"], dict):
        _fail("trail request is not an object")
    _reject_unicode_line_breaks(trail["request"], "trail request")
    retrieval = trail.get("retrieval")
    if isinstance(retrieval, dict):
        for branch in retrieval.get("branches", []):
            if isinstance(branch, dict):
                _reject_unicode_line_breaks(branch.get("terms"), "trail retrieval term")
    if not isinstance(trail["sources"], list):
        _fail("trail sources is not an array")
    for source in trail["sources"]:
        if not isinstance(source, dict):
            _fail("trail source is not an object")
        if not isinstance(source.get("outcome"), str):
            _fail("trail source outcome is not a string")
        _hex_hash(source.get("source_id"), "trail source_id")
        reasons = source.get("reasons")
        if isinstance(reasons, list) and "not_granted" in reasons:
            scope = trail["request"].get("scope")
            if (not isinstance(scope, dict) or scope.get("kind") != "collection"
                or source["outcome"] != "deny" or reasons != ["not_granted"]
                or set(source) != {"outcome", "reasons", "source_id"}):
                _fail("invalid not_granted source decision")
    if "candidates" in trail and not isinstance(trail["candidates"], list):
        _fail("trail candidates is not an array")
    if "principal" in trail:
        _validate_trail_principal(trail)
    _validate_abstention(trail)
    return trail_id, result_sha256, store_id


def _validate_trail_principal(trail):
    principal = trail["principal"]
    if not isinstance(principal, dict) or set(principal) != {"grant_seq", "id", "sources"}:
        _fail("invalid trail principal fields")
    identity = principal["id"]
    if (not isinstance(identity, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,63}", identity)
            or identity != trail["request"].get("caller")):
        _fail("invalid trail principal identity")
    _integer(principal["grant_seq"], "trail principal grant_seq", trail["as_of"])
    sources = principal["sources"]
    scope = trail["request"].get("scope")
    if not isinstance(sources, dict) or not isinstance(scope, dict) or not isinstance(scope.get("sources"), list):
        _fail("invalid trail principal sources or scope")
    for source, coverage in sources.items():
        if not any(_hex_hash(source, "principal source_id")) or source not in scope["sources"]:
            _fail("principal source is invalid or out of scope")
        if coverage == "full":
            continue
        if not isinstance(coverage, list) or not coverage:
            _fail("principal source grant must be full or a nonempty prefix list")
        base = r"[a-z0-9_][a-z0-9._-]*"
        for i, prefix in enumerate(coverage):
            if (not isinstance(prefix, str) or len(prefix.removesuffix("/")) > 256
                    or not re.fullmatch(rf"{base}(/{base})*/?", prefix)
                    or i and coverage[i - 1] >= prefix):
                _fail("principal grant prefixes must be valid, sorted and unique")


def _result_digest_object(trail):
    result = {}
    for key in ("abstention", "candidates", "packing", "retrieval", "schema", "supersession"):
        if key in trail:
            result[key] = copy.deepcopy(trail[key])
    request = copy.deepcopy(trail["request"])
    for key in ("caller", "purpose", "request_id", "requested_at_usec"):
        request.pop(key, None)
    result["request"] = request
    sources = []
    not_granted = 0
    for source in trail["sources"]:
        if not isinstance(source, dict):
            _fail("trail source is not an object")
        if source.get("reasons") == ["not_granted"]:
            not_granted += 1
        elif source.get("outcome") == "deny":
            sources.append({"outcome": source.get("outcome"), "source_id": source.get("source_id")})
        else:
            sources.append(copy.deepcopy(source))
    result["sources"] = sources
    if not_granted:
        result["not_granted"] = not_granted
        request["scope"]["sources"] = [source["source_id"] for source in sources]
    return result


def _verify_trail_digests(trail, trail_bytes):
    trail_id, result_sha256, store_id = _validate_trail_schema(trail)
    without_id = dict(trail)
    del without_id["id"]
    if hashlib.sha256(_canonical_json_bytes(without_id)).digest() != trail_id:
        _fail("trail ID does not match the canonical trail without id")
    if hashlib.sha256(_canonical_json_bytes(_result_digest_object(trail))).digest() != result_sha256:
        _fail("trail result digest does not match its canonical result object")
    if _canonical_json_bytes(trail) != trail_bytes:
        _fail("trail bytes are not canonical compact JSON")
    return trail_id, result_sha256, store_id


def _integer_array(value, name):
    if not isinstance(value, list):
        _fail(f"{name} is not an array")
    return [_integer(item, f"{name} element") for item in value]


def _score_value(value, name="candidate score value_bits"):
    if (not isinstance(value, str) or len(value) != 16
            or any(character not in "0123456789abcdef" for character in value)):
        _fail(f"{name} is not exactly 16 lowercase hexadecimal digits")
    number = struct.unpack(">d", bytes.fromhex(value))[0]
    if not math.isfinite(number):
        _fail(f"{name} is not a finite binary64 value")
    return number


def _shared_bm25_idf(stats):
    if not isinstance(stats, dict) or set(stats) != {"documents", "frequencies", "tokens"}:
        _fail("shared BM25 statistics fields are invalid")
    documents = _integer(stats["documents"], "shared BM25 documents")
    tokens = _integer(stats["tokens"], "shared BM25 tokens")
    frequencies = _integer_array(stats["frequencies"], "shared BM25 frequencies")
    if documents == 0 and tokens != 0:
        _fail("zero shared BM25 documents require zero tokens")
    weights = []
    for frequency in frequencies:
        if frequency > documents or (tokens == 0 and frequency != 0):
            _fail("shared BM25 document frequency is inconsistent with statistics")
        weight = math.log((documents - frequency + 0.5) / (frequency + 0.5))
        weights.append(weight if weight > 0 else 1e-6)
    return documents, tokens, frequencies, weights


def _shared_bm25_score(stats, weights, match):
    documents, tokens, frequencies, _ = stats
    if not isinstance(match, dict) or set(match) != {"frequencies", "length"}:
        _fail("shared BM25 match fields are invalid")
    length = _integer(match["length"], "shared BM25 match length")
    observed = _integer_array(match["frequencies"], "shared BM25 match frequencies")
    if length == 0 or length > tokens or len(observed) != len(frequencies):
        _fail("shared BM25 match length or frequencies are invalid")
    matched = False
    for index, frequency in enumerate(observed):
        if frequency > length or (frequency != 0 and frequencies[index] == 0):
            _fail("shared BM25 match frequency is inconsistent with statistics")
        matched = matched or frequency != 0
    if not matched:
        _fail("shared BM25 match has no nonzero term frequency")
    average = tokens / documents
    norm = 1.2 * (0.25 + (0.75 * length) / average)
    score = 0.0
    for index, frequency in enumerate(observed):
        tf = float(frequency)
        score += weights[index] * ((tf * 2.2) / (tf + norm))
    return -score


def _all_terms_slots(branch):
    stop = set("a an and are as at be but by for if in into is it no not of on or such that the their then there these they this to was will with".split())
    slots = []
    seen = set()
    for index, term in enumerate(branch["terms"]):
        if term not in stop and term not in seen:
            seen.add(term)
            slots.append(index)
    return slots if len(slots) >= 2 else None


def _validate_ranking_branch(branch, index, shared, request_limit):
    required = {"dropped_not_allowed", "dropped_unknown", "kind", "proposed", "scoring", "term_policy", "terms", "text"}
    optional = required | {"shared_bm25"}
    if not isinstance(branch, dict) or not required <= set(branch) or set(branch) - optional:
        _fail("retrieval branch fields are invalid")
    if branch["kind"] != "lexical" or type(branch["text"]) is not int or branch["text"] != index:
        _fail("retrieval branches are not lexical branches in request text order")
    if branch["term_policy"] not in ("original", "dedup"):
        _fail("retrieval branch term policy is invalid")
    if branch["scoring"] not in ("fts5-bm25", "fts5-bm25-ancestry-shard-v1", "bm25-shared-v1"):
        _fail("retrieval branch scoring is invalid")
    if (branch["scoring"] == "bm25-shared-v1") != shared:
        _fail("retrieval branches mix shared and legacy BM25")
    has_stats = "shared_bm25" in branch
    if (branch["scoring"] == "bm25-shared-v1") != has_stats:
        _fail("shared BM25 statistics presence disagrees with branch scoring")
    if not isinstance(branch["terms"], list) or any(not isinstance(term, str) or not term for term in branch["terms"]):
        _fail("retrieval branch terms are invalid")
    proposed = _integer(branch["proposed"], "retrieval branch proposed")
    dropped_unknown = _integer(branch["dropped_unknown"], "retrieval branch dropped_unknown")
    dropped_not_allowed = _integer(branch["dropped_not_allowed"], "retrieval branch dropped_not_allowed")
    if proposed > request_limit or dropped_unknown > proposed or dropped_not_allowed > proposed - dropped_unknown:
        _fail("retrieval branch proposal or drop counts are inconsistent")
    stats = None
    if has_stats:
        stats = _shared_bm25_idf(branch["shared_bm25"])
        if len(stats[2]) != len(branch["terms"]):
            _fail("shared BM25 frequencies do not align with branch terms")
    return proposed - dropped_unknown - dropped_not_allowed, stats


def _verify_ranking(trail):
    retrieval = trail.get("retrieval")
    if retrieval is None:
        return
    if not isinstance(retrieval, dict) or "branches" not in retrieval or set(retrieval) - {"branches", "fusion", "tier"}:
        _fail("trail retrieval fields are invalid")
    request = trail["request"]
    texts = request.get("texts")
    if not isinstance(texts, list) or not 1 <= len(texts) <= 4:
        _fail("trail request texts are invalid")
    branches = retrieval["branches"]
    if not isinstance(branches, list) or len(branches) != len(texts):
        _fail("retrieval does not have one branch per request text")
    shared = bool(branches) and isinstance(branches[0], dict) and branches[0].get("scoring") == "bm25-shared-v1"
    request_limit = _integer(request.get("limit"), "request candidate limit")
    if not 1 <= request_limit <= 200:
        _fail("request candidate limit is outside the trail schema")
    expected_scores = []
    branch_stats = []
    for index, branch in enumerate(branches):
        count, stats = _validate_ranking_branch(branch, index, shared, request_limit)
        expected_scores.append(count)
        branch_stats.append(stats)
    if shared and sum(source.get("outcome") == "allow" for source in trail["sources"]) < 2:
        _fail("shared BM25 requires at least two allowed sources")
    if shared:
        expected_fusion = "bm25-shared-v1" if len(branches) == 1 else "bm25-shared-rrf-k60-v1"
    else:
        expected_fusion = None if len(branches) == 1 else "rrf-k60-v1"
    if expected_fusion is None:
        if "fusion" in retrieval:
            _fail("single legacy branch must omit retrieval fusion")
    elif retrieval.get("fusion") != expected_fusion:
        _fail("retrieval fusion does not match branch scoring and text count")

    candidates = trail.get("candidates", [])
    if not isinstance(candidates, list):
        _fail("trail candidates is not an array")
    candidate_infos = []
    seen_segments = set()
    actual_scores = [0] * len(branches)
    candidate_required = {"content_sha256", "cost", "packed", "range", "rank", "representation_id", "scores", "segment_id", "source_ids"}
    candidate_optional = candidate_required | {"duplicate_of", "extracts", "omitted", "rejected"}
    for candidate_index, candidate in enumerate(candidates):
        if not isinstance(candidate, dict) or not candidate_required <= set(candidate) or set(candidate) - candidate_optional:
            _fail("trail candidate fields are invalid")
        segment = _hex_hash(candidate.get("segment_id"), "candidate segment_id")
        if segment in seen_segments:
            _fail("candidate segment IDs are not unique")
        seen_segments.add(segment)
        rank = _integer(candidate.get("rank"), "candidate rank")
        rejected = candidate.get("rejected") is not None
        scores = candidate.get("scores")
        if not isinstance(scores, list) or not scores:
            _fail("candidate has no scores")
        score_infos = []
        previous_branch = -1
        for score_index, score in enumerate(scores):
            required = {"branch", "level", "rank", "value_bits"}
            optional = required | {"bm25"}
            if not isinstance(score, dict) or not required <= set(score) or set(score) - optional:
                _fail("candidate score fields are invalid")
            branch_index = _integer(score["branch"], "candidate score branch")
            if branch_index >= len(branches) or branch_index <= previous_branch:
                _fail("candidate score branches are not distinct increasing indexes")
            previous_branch = branch_index
            if score["level"] != "block":
                _fail("candidate score level is not block")
            score_rank = _integer(score["rank"], "candidate score rank")
            value = _score_value(score["value_bits"])
            match = score.get("bm25")
            if shared:
                if match is None:
                    _fail("shared BM25 score has no match evidence")
                computed = _shared_bm25_score(branch_stats[branch_index], branch_stats[branch_index][3], match)
                tolerance = 1e-9 * max(1.0, abs(value))
                if abs(computed - value) > tolerance:
                    _fail("candidate score disagrees with shared BM25 evidence")
            elif match is not None:
                _fail("legacy score cannot carry shared BM25 evidence")
            actual_scores[branch_index] += 1
            score_infos.append({"branch": branch_index, "rank": score_rank, "value": value, "match": match, "raw": score})
        if rejected:
            if rank != 0 or any(score["rank"] != 0 for score in score_infos):
                _fail("rejected candidate or score rank is not zero")
        candidate_infos.append({
            "index": candidate_index, "segment": segment, "rank": rank, "rejected": rejected,
            "scores": score_infos, "raw": candidate,
        })
    if actual_scores != expected_scores:
        _fail("candidate scores disagree with retrieval proposal counts")

    expected_score_ranks = {}
    for branch_index in range(len(branches)):
        entries = []
        for candidate in candidate_infos:
            if candidate["rejected"]:
                continue
            for score_index, score in enumerate(candidate["scores"]):
                if score["branch"] == branch_index:
                    entries.append((score["value"], candidate["segment"], candidate["index"], score_index))
        entries.sort(key=lambda entry: (entry[0], entry[1]))
        for rank, entry in enumerate(entries, 1):
            expected_score_ranks[(entry[2], entry[3])] = rank

    unrejected = [candidate for candidate in candidate_infos if not candidate["rejected"]]
    rejected = sorted((candidate for candidate in candidate_infos if candidate["rejected"]), key=lambda candidate: candidate["segment"])
    if len(branches) == 1:
        def order_key(candidate):
            return (expected_score_ranks[(candidate["index"], 0)], candidate["segment"])
        ordered = sorted(unrejected, key=order_key)
    else:
        fused = {}
        for candidate in unrejected:
            total = Fraction(0, 1)
            for score_index, score in enumerate(candidate["scores"]):
                rank = expected_score_ranks[(candidate["index"], score_index)]
                total += Fraction(1, 60 + rank)
            fused[candidate["index"]] = total
        ordered = sorted(unrejected, key=lambda candidate: (-fused[candidate["index"]], candidate["segment"]))
    ordered.extend(rejected)

    tier = retrieval.get("tier")
    if tier is not None:
        if tier != "all-terms-first-v1" or len(branches) != 1 or not shared:
            _fail("retrieval tier is not a valid all-terms-first policy")
        slots = _all_terms_slots(branches[0])
        if slots is None:
            _fail("retrieval tier requires at least two informative term slots")
        full = []
        rest = []
        tail = []
        for candidate in ordered:
            if candidate["rejected"]:
                tail.append(candidate)
                continue
            match = candidate["scores"][0]["match"]
            frequencies = match["frequencies"]
            (full if all(frequencies[slot] != 0 for slot in slots) else rest).append(candidate)
        ordered = full + rest + tail
    elif "tier" in retrieval:
        _fail("retrieval tier is empty")

    expected_candidate_rank = {}
    position = 1
    for candidate in ordered:
        if candidate["rejected"]:
            expected_candidate_rank[candidate["index"]] = 0
        else:
            expected_candidate_rank[candidate["index"]] = position
            position += 1
    if len(ordered) != len(candidate_infos):
        _fail("ranking replay did not account for every candidate")
    for position, candidate in enumerate(ordered):
        recorded = candidate_infos[position]
        if recorded["index"] != candidate["index"] or recorded["rank"] != expected_candidate_rank[candidate["index"]]:
            _fail("candidate order or ranks disagree with ranking replay")
    for candidate in candidate_infos:
        for score_index, score in enumerate(candidate["scores"]):
            if candidate["rejected"]:
                continue
            if score["rank"] != expected_score_ranks[(candidate["index"], score_index)]:
                _fail("candidate branch ranks disagree with ranking replay")


def _candidate_cost(candidate, policy):
    if not isinstance(candidate, dict):
        _fail("trail candidate is not an object")
    cost = _integer(candidate.get("cost"), "candidate cost")
    rank = _integer(candidate.get("rank"), "candidate rank")
    packed = candidate.get("packed")
    valid_states = ("full", "none") if policy == "first-fit-v1" else ("full", "none", "extract")
    if packed not in valid_states:
        _fail("candidate packed state is not valid for its packing policy")
    if packed != "extract" and "extracts" in candidate:
        _fail("candidate extracts are present without an extract release")
    rejected = candidate.get("rejected")
    if rejected is not None:
        if (not isinstance(rejected, list) or len(rejected) != 1
                or rejected[0] not in ("content_mismatch", "source_withdrawn", "source_state_missing")):
            _fail("candidate rejected reason is invalid")
    content = _hex_hash(candidate.get("content_sha256"), "candidate content_sha256")
    segment = _hex_hash(candidate.get("segment_id"), "candidate segment_id")
    byte_range = candidate.get("range")
    if not isinstance(byte_range, dict):
        _fail("candidate range is not an object")
    start = _integer(byte_range.get("start"), "candidate range start")
    end = _integer(byte_range.get("end"), "candidate range end")
    if end <= start:
        _fail("candidate range end does not follow its start")
    length = end - start
    if packed == "full" and cost != length:
        _fail("packed candidate cost does not equal its byte range length")
    if packed == "none" and cost != 0:
        _fail("unpacked candidate cost is not zero")
    return {"cost": cost, "length": length, "rank": rank, "packed": packed,
            "content": content.hex(), "segment": segment.hex(), "start": start,
            "end": end, "raw": candidate}


def _extract_total(candidate):
    raw = candidate["raw"]
    extracts = raw.get("extracts")
    if not isinstance(extracts, list) or not extracts:
        _fail("extract release does not carry a nonempty extracts array")
    total = 0
    previous_end = candidate["start"]
    for extract in extracts:
        if not isinstance(extract, dict) or set(extract) != {"range", "sha256"}:
            _fail("extract fields are invalid")
        digest = _hex_hash(extract["sha256"], "extract sha256")
        if not any(digest):
            _fail("extract sha256 is zero")
        byte_range = extract["range"]
        if not isinstance(byte_range, dict) or set(byte_range) != {"start", "end"}:
            _fail("extract range fields are invalid")
        start = _integer(byte_range["start"], "extract range start")
        end = _integer(byte_range["end"], "extract range end")
        if end <= start:
            _fail("extract range end does not follow its start")
        if start < candidate["start"] or end > candidate["end"]:
            _fail("extract range is outside its candidate range")
        if start < previous_end:
            _fail("extract ranges are not sorted and disjoint")
        previous_end = end
        total += end - start
    return total


def _verify_packing(trail):
    packing = trail.get("packing")
    if packing is None:
        return
    if not isinstance(packing, dict):
        _fail("trail packing is not an object")
    if set(packing) != {"policy", "used"}:
        _fail("trail packing fields are invalid")
    policy = packing["policy"]
    if policy not in ("first-fit-v1", "extract-v1"):
        _fail("unsupported trail packing policy")
    used = _integer(packing["used"], "packing used")
    request = trail["request"]
    budget = request.get("budget")
    if not isinstance(budget, dict):
        _fail("trail request budget is not an object")
    if budget.get("unit") != "bytes":
        _fail("trail request budget unit is not bytes")
    limit = _integer(budget.get("limit"), "request byte budget")
    candidates = [_candidate_cost(candidate, policy) for candidate in trail.get("candidates", [])]
    if len({candidate["segment"] for candidate in candidates}) != len(candidates):
        _fail("candidate segment IDs are not unique")
    positive_ranks = []
    for candidate in candidates:
        rejected = candidate["raw"].get("rejected") is not None
        if rejected and candidate["rank"] != 0:
            _fail("rejected candidate rank is not zero")
        if not rejected:
            if candidate["rank"] == 0:
                _fail("unrejected candidate rank is zero")
            positive_ranks.append(candidate["rank"])
    if len(set(positive_ranks)) != len(positive_ranks):
        _fail("unrejected candidate ranks are not unique")

    superseded = set()
    for effect in trail.get("supersession", []):
        if not isinstance(effect, dict):
            _fail("supersession effect is not an object")
        superseded.add(_hex_hash(effect.get("segment_id"), "supersession segment_id").hex())
    include_superseded = request.get("include_superseded") is True
    scope = request.get("scope")
    collection = isinstance(scope, dict) and scope.get("kind") == "collection"

    remaining = limit
    accounted = 0
    released_by_content = {}
    for candidate in candidates:
        raw = candidate["raw"]
        omitted = raw.get("omitted")
        duplicate_of = raw.get("duplicate_of")
        if omitted is not None and omitted not in ("superseded", "duplicate", "budget", "meta-path-v1"):
            _fail("candidate omission reason is not part of the packing policy")
        if duplicate_of is not None:
            duplicate_of = _hex_hash(duplicate_of, "candidate duplicate_of").hex()
        if raw.get("rejected") is not None:
            if candidate["packed"] != "none" or omitted is not None or duplicate_of is not None:
                _fail("rejected candidate is not excluded before packing")
            continue
        if omitted == "meta-path-v1":
            if not collection:
                _fail("meta-path omission outside a collection")
            if candidate["packed"] != "none" or duplicate_of is not None:
                _fail("meta-path candidate is not excluded from packing")
            continue
        is_superseded = candidate["segment"] in superseded
        if is_superseded and not include_superseded:
            if candidate["packed"] != "none" or omitted != "superseded" or duplicate_of is not None:
                _fail("superseded candidate is not excluded from packing")
            continue
        if omitted == "superseded":
            _fail("candidate is marked superseded without a supersession effect")
        prior_segment = released_by_content.get(candidate["content"])
        if prior_segment is not None:
            if candidate["packed"] != "none" or omitted != "duplicate":
                _fail("exact-content duplicate is not omitted from packing")
            if duplicate_of != prior_segment:
                _fail("duplicate_of does not name the released exact-content candidate")
            continue
        if omitted == "duplicate" or duplicate_of is not None:
            _fail("duplicate omission does not follow a released exact-content candidate")

        if policy == "first-fit-v1":
            if candidate["length"] > remaining:
                if candidate["packed"] != "none" or omitted != "budget":
                    _fail("first-fit candidate that does not fit is not omitted for budget")
                continue
            if candidate["packed"] != "full" or omitted is not None:
                _fail("first-fit candidate that fits is not packed in full")
        else:
            room = remaining
            allowance = min(limit // 4, room)
            if candidate["packed"] == "full":
                if omitted is not None:
                    _fail("full extract-v1 candidate carries an omission")
                if candidate["length"] > room:
                    _fail("full extract-v1 candidate exceeds the remaining budget")
            elif candidate["packed"] == "extract":
                if omitted is not None:
                    _fail("extract candidate carries an omission")
                if candidate["length"] <= allowance:
                    _fail("extract candidate fits its allowance and must be full")
                extracted = _extract_total(candidate)
                if extracted != candidate["cost"]:
                    _fail("extract candidate cost does not equal its extract byte total")
                if extracted > allowance:
                    _fail("extract candidate exceeds its per-candidate allowance")
            else:
                if omitted != "budget":
                    _fail("unreleased extract-v1 candidate is not omitted for budget")
                if candidate["length"] <= allowance or candidate["length"] <= room:
                    _fail("extract-v1 candidate that can release is omitted for budget")
                continue
        if candidate["cost"] > remaining:
            _fail("packed candidate exceeds the remaining budget")
        remaining -= candidate["cost"]
        accounted += candidate["cost"]
        released_by_content[candidate["content"]] = candidate["segment"]
    if accounted != used:
        _fail("packing used bytes do not replay from candidates")
    if used > limit:
        _fail("packing used bytes exceed the request budget")


def verify_receipt_json(document, public_key=None, store_id=None):
    text = _decode_document(document)
    parsed = _parse_json(text)
    fields = _exact_object(parsed, {"checkpoint", "inclusion", "schema", "trail"}, "receipt")
    if fields["schema"] != "mousa.receipt.v1":
        _fail("receipt schema is not mousa.receipt.v1")
    checkpoint = _checkpoint_from_value(fields["checkpoint"])
    inclusion = _exact_object(fields["inclusion"], {"leaf_hash", "leaf_index", "path"}, "receipt inclusion")
    leaf = _hex_hash(inclusion["leaf_hash"], "leaf_hash")
    index = _integer(inclusion["leaf_index"], "leaf_index")
    path = _hash_array(inclusion["path"], "path")
    encoded_trail = fields["trail"]
    if not isinstance(encoded_trail, str):
        _fail("receipt trail is not a string")
    canonical = (
        '{"checkpoint":' + _canonical_checkpoint(checkpoint) +
        ',"inclusion":' + _canonical_inclusion(leaf, index, path) +
        ',"schema":"mousa.receipt.v1","trail":' + _canonical_json_string(encoded_trail) + "}\n"
    )
    if text != canonical:
        _fail("receipt is not the exact compact canonical spelling")
    if public_key is not None and checkpoint.public_key != _trusted_bytes(public_key, 32, "public_key"):
        _fail("checkpoint public key does not match the trusted key")
    if store_id is not None and checkpoint.store_id != _trusted_bytes(store_id, 16, "store_id"):
        _fail("checkpoint store ID does not match the trusted store ID")
    trail_bytes = _decode_trail_bytes(encoded_trail)
    if leaf_hash(trail_bytes) != leaf:
        _fail("trail bytes do not hash to the receipt leaf")
    verify_inclusion(leaf, index, checkpoint.tree_size, path, checkpoint.root_hash)
    trail = _plain_json(_parse_json(trail_bytes), "trail")
    if not isinstance(trail, dict):
        _fail("trail is not a JSON object")
    trail_id, result_sha256, trail_store_id = _verify_trail_digests(trail, trail_bytes)
    if trail_store_id != checkpoint.store_id:
        _fail("trail store ID does not match the checkpoint store ID")
    if trail["as_of"] > index:
        _fail("trail as_of is after its leaf index")
    _verify_ranking(trail)
    _verify_packing(trail)
    return Receipt(checkpoint, leaf, index, tuple(path), trail_bytes, trail, trail_id, result_sha256)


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
    receipt_command = commands.add_parser("receipt")
    receipt_pin = receipt_command.add_mutually_exclusive_group(required=True)
    receipt_pin.add_argument("--key", help="trusted 32-byte Ed25519 public key as lowercase hexadecimal")
    receipt_pin.add_argument("--against", help="trusted checkpoint journal")
    receipt_command.add_argument("--store-id", help="trusted 16-byte store ID as lowercase hexadecimal")
    receipt_command.add_argument("document")
    args = parser.parse_args(argv)
    if args.command == "receipt" and args.against and args.store_id is not None:
        parser.error("--store-id is only valid with --key")
    document = _read(args.document)
    try:
        if args.command == "receipt":
            history = "unchecked"
            if args.against:
                anchors = verify_checkpoint_journal(_read(args.against))
                anchor = anchors[-1]
                receipt = verify_receipt_json(document, public_key=anchor.public_key, store_id=anchor.store_id)
                if receipt.checkpoint not in anchors:
                    _fail("receipt checkpoint is not retained in the trusted journal")
                history = "anchored"
            else:
                receipt = verify_receipt_json(document, public_key=args.key, store_id=args.store_id)
            print(json.dumps({
                "history": history,
                "scope": "receipt",
                "store_id": receipt.trail["store_id"],
                "trail_id": receipt.trail["id"],
                "tree_size": receipt.checkpoint.tree_size,
            }, indent=2))
            return 0
        else:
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
