import hashlib
import json
from pathlib import Path
import random
import subprocess
import sys
import tempfile
import unittest

from nacl.signing import SigningKey

import mousa_verify as mv


LEAVES = [f"leaf-{i}".encode() for i in range(13)]
ROOTS = {
    0: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    1: "305df59f9590c3c9ac63d2b2743c388e3792449078cebf7fb3dbe6471643b2b7",
    2: "60a53eed0de87a90c8e59427c59c46253c33a76a09502a51801300927b7e6bdc",
    3: "cf763a041c81ceef1578a6083f75c61bef2e0014f2a3e683a97fcfca5be7f19a",
    4: "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
    6: "160cf1a616e8792f9078a9665cb06520d95a33f467d0826f2310219d31383d73",
    7: "0b007fb915eb9b2a146f54b1c86ec53b664f8e455b7660b0b6ee13edc0d921c0",
    8: "ca6b7b3e674ac86c1027b59c87c064fc3bc27b313294c75f83bd05fdd13f0dcf",
    13: "a8ef4844c8e1d5ba49c811cdb86e95791f5d32ca7d9709afda28fdf65e949a53",
}
PATHS_7 = {
    0: [
        "3145c409f259b7c53e32036090ff76751025a2498ba9823ef718cac50b4e616f",
        "bd45ff28796704d88bdac51b1df553fda59837b616d6d1cb2114dbc3b087ff69",
        "8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23",
    ],
    1: [
        "305df59f9590c3c9ac63d2b2743c388e3792449078cebf7fb3dbe6471643b2b7",
        "bd45ff28796704d88bdac51b1df553fda59837b616d6d1cb2114dbc3b087ff69",
        "8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23",
    ],
    2: [
        "f76836325aec5699d8d71f8e42e9d47c5c29b08059ba296384f7ca40ad3a40ae",
        "60a53eed0de87a90c8e59427c59c46253c33a76a09502a51801300927b7e6bdc",
        "8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23",
    ],
    3: [
        "fca89f57c9f8c8eb4047a7ff9d333acf9e0f3384b20b255bceab0f216dcca267",
        "60a53eed0de87a90c8e59427c59c46253c33a76a09502a51801300927b7e6bdc",
        "8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23",
    ],
    4: [
        "8f1593cb92f429d9340b9bbc1f0bb122adf8026c42a4a42142e2168931727236",
        "676f3782f5b3a5fb4370ed49572cedc523f4a66322269c85f2af0509d17b0a4d",
        "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
    ],
    5: [
        "ea9fc1a1b6e191b460d0d6306e3e870c173f39330f13cda1b70cfc72bdc398ba",
        "676f3782f5b3a5fb4370ed49572cedc523f4a66322269c85f2af0509d17b0a4d",
        "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
    ],
    6: [
        "985bb5d36b927800876871da925a7e82abe83a9ddba5882920a007a55ea2b376",
        "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
    ],
}
PATH_13_12 = [
    "fee938f7594012df9b7ce3e3600a09706a2adb92bf7b73b93a8dd92b8be5a280",
    "ca6b7b3e674ac86c1027b59c87c064fc3bc27b313294c75f83bd05fdd13f0dcf",
]
CONSISTENCY = {
    (3, 7): [
        "fca89f57c9f8c8eb4047a7ff9d333acf9e0f3384b20b255bceab0f216dcca267",
        "f76836325aec5699d8d71f8e42e9d47c5c29b08059ba296384f7ca40ad3a40ae",
        "60a53eed0de87a90c8e59427c59c46253c33a76a09502a51801300927b7e6bdc",
        "8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23",
    ],
    (4, 7): ["8eae6bd3b3a07f1f75ee72a531629e6eb31e42e62f760e47de52a53c3641ef23"],
    (6, 7): [
        "985bb5d36b927800876871da925a7e82abe83a9ddba5882920a007a55ea2b376",
        "676f3782f5b3a5fb4370ed49572cedc523f4a66322269c85f2af0509d17b0a4d",
        "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
    ],
    (7, 13): [
        "676f3782f5b3a5fb4370ed49572cedc523f4a66322269c85f2af0509d17b0a4d",
        "060242692909024231d050c5d4434146ba77da322d450286f577c9f951615d53",
        "985bb5d36b927800876871da925a7e82abe83a9ddba5882920a007a55ea2b376",
        "bdd1c5ff55b19cb6b0e7c761bf9a6ccaa27fbbfc07b74f1fabb6e911a0bd2ab3",
        "d0b7438526b80d82cf51c096a8b65a2c19c09e0cff94419d42362be94aec5b64",
    ],
}

SEED = bytes(range(32))
PUBLIC_KEY = "03a107bff3ce10be1d70dd18e74bc09967e4d6309ba50d5f1ddc8664125531b8"
STORE_ID = "000102030405060708090a0b0c0d0e0f"
RECEIPT_VECTOR_SEED = bytes.fromhex("9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60")
CHECKPOINT_JSON = (
    '{"public_key":"03a107bff3ce10be1d70dd18e74bc09967e4d6309ba50d5f1ddc8664125531b8",'
    '"root_hash":"0b007fb915eb9b2a146f54b1c86ec53b664f8e455b7660b0b6ee13edc0d921c0",'
    '"signature":"2709f68f0a5ef2e81df4a04ac3a68a2d6265433470daff239e0749135f2da15887e66aa486c30f28dc6295858709e8fcb8dd7d01d35eb03b696f515d77e85b0c",'
    '"store_id":"000102030405060708090a0b0c0d0e0f","tree_size":7}'
)


def hx(value):
    return bytes.fromhex(value)


def hashes(values):
    return [hx(value) for value in values]


def flipped(value):
    return bytes([value[0] ^ 1]) + value[1:]


def split_size(count):
    power = 1 << (count.bit_length() - 1)
    return power // 2 if power == count else power


def independent_mth(entries):
    if not entries:
        return hashlib.sha256(b"").digest()
    if len(entries) == 1:
        return hashlib.sha256(b"\x00" + entries[0]).digest()
    split = split_size(len(entries))
    return hashlib.sha256(b"\x01" + independent_mth(entries[:split]) + independent_mth(entries[split:])).digest()


def independent_path(entries, index):
    count = len(entries)
    if count == 1:
        return []
    split = split_size(count)
    if index < split:
        return independent_path(entries[:split], index) + [independent_mth(entries[split:])]
    return independent_path(entries[split:], index - split) + [independent_mth(entries[:split])]


def independent_subproof(entries, prefix_size, complete):
    count = len(entries)
    if prefix_size == count:
        return [] if complete else [independent_mth(entries)]
    split = split_size(count)
    if prefix_size <= split:
        return independent_subproof(entries[:split], prefix_size, complete) + [independent_mth(entries[split:])]
    return independent_subproof(entries[split:], prefix_size - split, False) + [independent_mth(entries[:split])]


def independent_consistency(entries, prefix_size):
    if prefix_size == 0 or prefix_size == len(entries):
        return []
    return independent_subproof(entries, prefix_size, True)


def signed_checkpoint(tree_size, root_hex, seed=SEED, store_hex=STORE_ID):
    key = SigningKey(seed)
    body = {
        "public_key": bytes(key.verify_key).hex(),
        "root_hash": root_hex,
        "store_id": store_hex,
        "tree_size": tree_size,
    }
    message = b"mousa-checkpoint-v1\n" + json.dumps(body, separators=(",", ":")).encode("ascii")
    checkpoint = dict(body, signature=key.sign(message).signature.hex())
    return json.dumps({name: checkpoint[name] for name in sorted(checkpoint)}, separators=(",", ":"))


class MerkleTreeTest(unittest.TestCase):
    def test_rfc6962_tree_hash_vectors(self):
        self.assertEqual(mv.leaf_hash(LEAVES[0]).hex(), ROOTS[1])
        for size, expected in ROOTS.items():
            with self.subTest(size=size):
                self.assertEqual(mv.merkle_tree_hash(LEAVES[:size]).hex(), expected)

    def test_rfc6962_inclusion_vectors(self):
        root = hx(ROOTS[7])
        for index, path in PATHS_7.items():
            with self.subTest(index=index):
                mv.verify_inclusion(mv.leaf_hash(LEAVES[index]), index, 7, hashes(path), root)
        mv.verify_inclusion(mv.leaf_hash(LEAVES[12]), 12, 13, hashes(PATH_13_12), hx(ROOTS[13]))

    def test_inclusion_corruptions_reject(self):
        index = 3
        leaf = mv.leaf_hash(LEAVES[index])
        path = hashes(PATHS_7[index])
        root = hx(ROOTS[7])
        cases = {
            "flipped leaf": (flipped(leaf), index, 7, path, root),
            "flipped sibling": (leaf, index, 7, [flipped(path[0]), *path[1:]], root),
            "truncated proof": (leaf, index, 7, path[:-1], root),
            "extra sibling": (leaf, index, 7, [*path, path[0]], root),
            "swapped siblings": (leaf, index, 7, [path[1], path[0], *path[2:]], root),
            "wrong tree size": (leaf, index, 8, path, hx(ROOTS[8])),
            "index outside tree": (leaf, 7, 7, path, root),
            "wrong root": (leaf, index, 7, path, flipped(root)),
        }
        for name, arguments in cases.items():
            with self.subTest(name=name), self.assertRaises(mv.VerificationError):
                mv.verify_inclusion(*arguments)

    def test_rfc6962_consistency_vectors(self):
        for (old_size, new_size), proof in CONSISTENCY.items():
            with self.subTest(old_size=old_size, new_size=new_size):
                mv.verify_consistency(
                    old_size,
                    hx(ROOTS[old_size]),
                    new_size,
                    hx(ROOTS[new_size]),
                    hashes(proof),
                )

    def test_consistency_edges_and_corruptions_reject(self):
        old_root = hx(ROOTS[3])
        new_root = hx(ROOTS[7])
        proof = hashes(CONSISTENCY[(3, 7)])
        mv.verify_consistency(0, hx(ROOTS[0]), 7, new_root, [])
        mv.verify_consistency(7, new_root, 7, new_root, [])
        cases = {
            "flipped proof hash": (3, old_root, 7, new_root, [flipped(proof[0]), *proof[1:]]),
            "truncated proof": (3, old_root, 7, new_root, proof[:-1]),
            "extra hash": (3, old_root, 7, new_root, [*proof, proof[0]]),
            "swapped siblings": (3, old_root, 7, new_root, [proof[1], proof[0], *proof[2:]]),
            "wrong old root": (3, flipped(old_root), 7, new_root, proof),
            "wrong new root": (3, old_root, 7, flipped(new_root), proof),
            "wrong old size": (4, old_root, 7, new_root, proof),
            "newer prefix claim": (7, new_root, 3, old_root, proof),
            "equal size different root": (7, flipped(new_root), 7, new_root, []),
            "empty prefix with proof": (0, hx(ROOTS[0]), 7, new_root, proof),
        }
        for name, arguments in cases.items():
            with self.subTest(name=name), self.assertRaises(mv.VerificationError):
                mv.verify_consistency(*arguments)

    def test_random_trees_every_leaf_proves(self):
        rng = random.Random(6962)
        for size in [1, 2, 3, 7, 8, 13] + [rng.randrange(1, 50) for _ in range(15)]:
            entries = [rng.randbytes(rng.randrange(1, 40)) for _ in range(size)]
            root = independent_mth(entries)
            for index in range(size):
                proof = independent_path(entries, index)
                with self.subTest(size=size, index=index):
                    mv.verify_inclusion(mv.leaf_hash(entries[index]), index, size, proof, root)

    def test_random_consistency_proofs_verify(self):
        rng = random.Random(6963)
        for size in [2, 3, 7, 8, 13] + [rng.randrange(2, 50) for _ in range(10)]:
            entries = [rng.randbytes(rng.randrange(1, 40)) for _ in range(size)]
            root = independent_mth(entries)
            for prefix_size in {0, 1, size // 2, size - 1, size}:
                proof = independent_consistency(entries, prefix_size)
                with self.subTest(size=size, prefix_size=prefix_size):
                    mv.verify_consistency(prefix_size, independent_mth(entries[:prefix_size]), size, root, proof)


class CheckpointJsonTest(unittest.TestCase):
    def test_valid_checkpoint(self):
        checkpoint = mv.verify_checkpoint_json(CHECKPOINT_JSON + "\n")
        self.assertEqual(checkpoint.tree_size, 7)
        self.assertEqual(checkpoint.public_key.hex(), PUBLIC_KEY)
        self.assertEqual(checkpoint.store_id.hex(), STORE_ID)
        self.assertEqual(checkpoint.root_hash.hex(), ROOTS[7])

    def test_checkpoint_rejects_noncanonical_or_invalid_objects(self):
        valid = json.loads(CHECKPOINT_JSON)
        documents = {}
        unknown = dict(valid, unexpected="x")
        documents["unknown field"] = json.dumps({name: unknown[name] for name in sorted(unknown)}, separators=(",", ":"))
        missing = dict(valid)
        del missing["signature"]
        documents["missing signature"] = json.dumps({name: missing[name] for name in sorted(missing)}, separators=(",", ":"))
        duplicate = CHECKPOINT_JSON.replace(
            '"public_key":',
            '"public_key":"' + PUBLIC_KEY + '","public_key":',
            1,
        )
        documents["duplicate field"] = duplicate
        order = ["root_hash", "public_key", "signature", "store_id", "tree_size"]
        documents["fields out of order"] = json.dumps({name: valid[name] for name in order}, separators=(",", ":"))
        upper = dict(valid, public_key=PUBLIC_KEY.upper())
        documents["uppercase hex"] = json.dumps({name: upper[name] for name in sorted(upper)}, separators=(",", ":"))
        floating = dict(valid, tree_size=7.0)
        documents["float size"] = json.dumps({name: floating[name] for name in sorted(floating)}, separators=(",", ":"))
        oversized = dict(valid, tree_size=9007199254740992)
        documents["oversize"] = json.dumps({name: oversized[name] for name in sorted(oversized)}, separators=(",", ":"))
        bad_signature = dict(valid, signature="0" + valid["signature"][1:])
        documents["bad signature"] = json.dumps({name: bad_signature[name] for name in sorted(bad_signature)}, separators=(",", ":"))
        documents["zero tree wrong root"] = signed_checkpoint(0, "00" * 32)
        documents["malformed json"] = "{"
        for name, document in documents.items():
            with self.subTest(name=name), self.assertRaises(mv.VerificationError):
                mv.verify_checkpoint_json(document)

    def test_inclusion_result_json(self):
        document = {
            "checkpoint": json.loads(CHECKPOINT_JSON),
            "inclusion": {
                "leaf_hash": mv.leaf_hash(LEAVES[3]).hex(),
                "leaf_index": 3,
                "path": PATHS_7[3],
            },
        }
        encoded = json.dumps(document, sort_keys=True, separators=(",", ":"))
        result = mv.verify_inclusion_json(encoded, record=LEAVES[3])
        self.assertEqual(result.checkpoint.tree_size, 7)
        with self.assertRaises(mv.VerificationError):
            mv.verify_inclusion_json(encoded, record=LEAVES[4])
        reordered_checkpoint = {name: document["checkpoint"][name] for name in ("tree_size", "signature", "store_id", "root_hash", "public_key")}
        reordered_inclusion = {name: document["inclusion"][name] for name in ("path", "leaf_index", "leaf_hash")}
        reordered = {"inclusion": reordered_inclusion, "checkpoint": reordered_checkpoint}
        mv.verify_inclusion_json(json.dumps(reordered, separators=(",", ":")), record=LEAVES[3])
        corrupted = json.loads(encoded)
        corrupted["inclusion"]["path"] = corrupted["inclusion"]["path"][:-1]
        with self.assertRaises(mv.VerificationError):
            mv.verify_inclusion_json(json.dumps(corrupted, sort_keys=True, separators=(",", ":")))

    def test_consistency_result_json(self):
        previous = json.loads(signed_checkpoint(3, ROOTS[3]))
        newer = json.loads(signed_checkpoint(7, ROOTS[7]))
        document = {
            "checkpoint": newer,
            "consistency": CONSISTENCY[(3, 7)],
            "previous": previous,
        }
        encoded = json.dumps(document, sort_keys=True, separators=(",", ":"))
        result = mv.verify_consistency_json(encoded)
        self.assertEqual(result.checkpoint.tree_size, 7)
        self.assertEqual(result.previous.tree_size, 3)
        replayed = dict(document, checkpoint=previous, previous=newer)
        with self.assertRaises(mv.VerificationError):
            mv.verify_consistency_json(json.dumps(replayed, sort_keys=True, separators=(",", ":")))


class PublishedVectorTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        vector_file = Path(__file__).with_name("testdata") / "rfc6962.json"
        cls.vectors = json.loads(vector_file.read_text())
        cls.records = [bytes.fromhex(record) for record in cls.vectors["records"]]
        cls.checkpoints = {checkpoint["tree_size"]: checkpoint for checkpoint in cls.vectors["checkpoints"]}

    def test_published_checkpoints_verify_and_match_independent_roots(self):
        for checkpoint in self.vectors["checkpoints"]:
            with self.subTest(tree_size=checkpoint["tree_size"]):
                encoded = json.dumps(checkpoint, sort_keys=True, separators=(",", ":"))
                verified = mv.verify_checkpoint_json(encoded)
                size = checkpoint["tree_size"]
                self.assertEqual(verified.root_hash, mv.merkle_tree_hash(self.records[:size]))

    def test_checkpoint_journal_verifies_sequence(self):
        def line(checkpoint):
            return json.dumps(checkpoint, sort_keys=True, separators=(",", ":")) + "\n"

        journal = "".join(line(checkpoint) for checkpoint in self.vectors["checkpoints"])
        verified = mv.verify_checkpoint_journal(journal)
        self.assertEqual([checkpoint.tree_size for checkpoint in verified], [0, 1, 2, 3, 7, 8, 13])
        with self.assertRaises(mv.VerificationError):
            mv.verify_checkpoint_journal(journal.rstrip("\n"))
        with self.assertRaises(mv.VerificationError):
            mv.verify_checkpoint_journal("  " + journal)
        reversed_lines = journal.splitlines(keepends=True)
        reversed_lines[1], reversed_lines[2] = reversed_lines[2], reversed_lines[1]
        with self.assertRaises(mv.VerificationError):
            mv.verify_checkpoint_journal("".join(reversed_lines))

    def test_checkpoint_journal_rejects_key_or_repeated_root_change(self):
        first = json.loads(signed_checkpoint(1, ROOTS[1]))
        repeated = json.loads(signed_checkpoint(1, ROOTS[2]))
        other_key = json.loads(signed_checkpoint(2, ROOTS[2], seed=bytes(range(31, -1, -1))))
        def encode(checkpoint):
            return json.dumps(checkpoint, sort_keys=True, separators=(",", ":")) + "\n"
        with self.assertRaises(mv.VerificationError):
            mv.verify_checkpoint_journal(encode(first) + encode(repeated))
        with self.assertRaises(mv.VerificationError):
            mv.verify_checkpoint_journal(encode(first) + encode(other_key))

    def test_published_inclusion_vectors_verify(self):
        for inclusion in self.vectors["inclusions"]:
            size = inclusion["tree_size"]
            index = inclusion["leaf_index"]
            with self.subTest(tree_size=size, leaf_index=index):
                root = bytes.fromhex(self.checkpoints[size]["root_hash"])
                mv.verify_inclusion(
                    mv.leaf_hash(self.records[index]),
                    index,
                    size,
                    hashes(inclusion["path"]),
                    root,
                )

    def test_published_consistency_vectors_verify(self):
        for consistency in self.vectors["consistencies"]:
            old_size = consistency["old_size"]
            new_size = consistency["new_size"]
            with self.subTest(old_size=old_size, new_size=new_size):
                mv.verify_consistency(
                    old_size,
                    bytes.fromhex(self.checkpoints[old_size]["root_hash"]),
                    new_size,
                    bytes.fromhex(self.checkpoints[new_size]["root_hash"]),
                    hashes(consistency["path"]),
                )


class ProofEncodingVectorTest(unittest.TestCase):
    def test_published_proof_encoding_vectors(self):
        vector_file = Path(__file__).with_name("testdata") / "proof-encoding.json"
        vectors = json.loads(vector_file.read_text())
        for vector in vectors:
            with self.subTest(kind=vector["kind"], name=vector["name"]):
                verify = mv.verify_inclusion_json if vector["kind"] == "inclusion" else mv.verify_consistency_json
                if vector["valid"]:
                    verify(vector["wire"])
                else:
                    with self.assertRaises(mv.VerificationError):
                        verify(vector["wire"])


class FuzzTest(unittest.TestCase):
    def entries(self, rng, size):
        return [rng.randbytes(rng.randrange(1, 48)) for _ in range(size)]

    def test_fuzzed_inclusion_corruptions_reject(self):
        rng = random.Random(69620)
        for round_number in range(120):
            size = rng.randrange(1, 45)
            entries = self.entries(rng, size)
            index = rng.randrange(size)
            root = independent_mth(entries)
            proof = independent_path(entries, index)
            leaf = mv.leaf_hash(entries[index])
            mutations = ["flip-leaf", "extra-hash", "wrong-tree-size"]
            if proof:
                mutations.extend(["flip-proof-bit", "truncate-proof"])
            if len(proof) > 1:
                mutations.append("swap-siblings")
            mutation = rng.choice(mutations)
            test_leaf = leaf
            test_index = index
            test_size = size
            test_path = list(proof)
            test_root = root
            if mutation == "flip-leaf":
                test_leaf = flipped(leaf)
            elif mutation == "extra-hash":
                test_path.append(rng.randbytes(32))
            elif mutation == "wrong-tree-size":
                test_size = size + 1
                test_root = independent_mth(entries + [rng.randbytes(rng.randrange(1, 48))])
            elif mutation == "flip-proof-bit":
                element = rng.randrange(len(test_path))
                test_path[element] = flipped(test_path[element])
            elif mutation == "truncate-proof":
                test_path = test_path[: rng.randrange(len(test_path))]
            elif mutation == "swap-siblings":
                first, second = rng.sample(range(len(test_path)), 2)
                if test_path[first] == test_path[second]:
                    test_path[first] = flipped(test_path[first])
                else:
                    test_path[first], test_path[second] = test_path[second], test_path[first]
            with self.subTest(round=round_number, mutation=mutation, size=size, index=index):
                with self.assertRaises(mv.VerificationError):
                    mv.verify_inclusion(test_leaf, test_index, test_size, test_path, test_root)

    def test_fuzzed_consistency_corruptions_reject(self):
        rng = random.Random(69621)
        for round_number in range(120):
            size = rng.randrange(2, 45)
            entries = self.entries(rng, size)
            old_size = rng.randrange(1, size)
            old_root = independent_mth(entries[:old_size])
            new_root = independent_mth(entries)
            proof = independent_consistency(entries, old_size)
            mutations = ["extra-hash", "wrong-old-root", "wrong-new-root", "replayed-old-checkpoint"]
            if proof:
                mutations.extend(["flip-proof-bit", "truncate-proof"])
            if len(proof) > 1:
                mutations.append("swap-siblings")
            mutation = rng.choice(mutations)
            test_old_size = old_size
            test_old_root = old_root
            test_new_size = size
            test_new_root = new_root
            test_path = list(proof)
            if mutation == "extra-hash":
                test_path.append(rng.randbytes(32))
            elif mutation == "wrong-old-root":
                test_old_root = flipped(old_root)
            elif mutation == "wrong-new-root":
                test_new_root = flipped(new_root)
            elif mutation == "replayed-old-checkpoint":
                test_old_size, test_old_root = size, new_root
                test_new_size, test_new_root = old_size, old_root
            elif mutation == "flip-proof-bit":
                element = rng.randrange(len(test_path))
                test_path[element] = flipped(test_path[element])
            elif mutation == "truncate-proof":
                test_path = test_path[: rng.randrange(len(test_path))]
            elif mutation == "swap-siblings":
                first, second = rng.sample(range(len(test_path)), 2)
                if test_path[first] == test_path[second]:
                    test_path[first] = flipped(test_path[first])
                else:
                    test_path[first], test_path[second] = test_path[second], test_path[first]
            with self.subTest(round=round_number, mutation=mutation, old_size=old_size, new_size=size):
                with self.assertRaises(mv.VerificationError):
                    mv.verify_consistency(test_old_size, test_old_root, test_new_size, test_new_root, test_path)


class ReceiptTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        vector_file = Path(__file__).with_name("testdata") / "receipt-v1.json"
        cls.published = json.loads(vector_file.read_text())
        cls.valid_wire = cls.published["vectors"][0]["wire"]

    @staticmethod
    def valid_trail_bytes():
        envelope = json.loads(ReceiptTest.valid_wire)
        import base64
        return base64.b64decode(envelope["trail"])

    @staticmethod
    def receipt_for_trail(trail_bytes, leaf_index=4, as_store=None):
        leaf = mv.leaf_hash(trail_bytes)
        entries = [f"padding-{index}".encode() for index in range(max(5, leaf_index + 1))]
        entries[leaf_index] = trail_bytes
        root = independent_mth(entries)
        path = independent_path(entries, leaf_index)
        if as_store is None:
            as_store = json.loads(trail_bytes)["store_id"]
        checkpoint = json.loads(signed_checkpoint(len(entries), root.hex(), store_hex=as_store))
        import base64
        receipt = {
            "checkpoint": checkpoint,
            "inclusion": {"leaf_hash": leaf.hex(), "leaf_index": leaf_index, "path": [node.hex() for node in path]},
            "schema": "mousa.receipt.v1",
            "trail": base64.b64encode(trail_bytes).decode("ascii"),
        }
        return json.dumps(receipt, separators=(",", ":"), sort_keys=True) + "\n"

    @staticmethod
    def mutated_trail_object(mutator):
        import base64
        envelope = json.loads(ReceiptTest.valid_wire)
        trail = json.loads(base64.b64decode(envelope["trail"]))
        mutator(trail)
        return trail

    @staticmethod
    def encode_trail(trail):
        return mv._canonical_json_bytes(trail)

    @staticmethod
    def mutated_trail(mutator):
        return ReceiptTest.encode_trail(ReceiptTest.mutated_trail_object(mutator))

    @staticmethod
    def repair_trail_id(trail):
        import copy
        repair = copy.deepcopy(trail)
        repair.pop("id", None)
        trail["id"] = hashlib.sha256(mv._canonical_json_bytes(repair)).hexdigest()

    def test_published_receipt_vectors(self):
        trusted = self.published["public_key"]
        for vector in self.published["vectors"]:
            with self.subTest(name=vector["name"]):
                if vector["valid"]:
                    receipt = mv.verify_receipt_json(vector["wire"], public_key=trusted)
                    self.assertEqual(receipt.trail_id.hex(), "94399246c2ffeec373e95b6d73854b679864b3ed5d3eff333088f53ad4c16430")
                else:
                    with self.assertRaises(mv.VerificationError):
                        mv.verify_receipt_json(vector["wire"], public_key=trusted)

    def test_real_go_receipt_vectors(self):
        import base64
        vector_dir = Path(__file__).with_name("testdata")
        for filename in (
            "receipt-go-html.json",
            "receipt-go-zero-cost-omission.json",
            "receipt-go-abstention.json",
        ):
            with self.subTest(vector=filename):
                vector = json.loads((vector_dir / filename).read_text())
                receipt = mv.verify_receipt_json(vector["wire"], public_key=vector["public_key"])
                raw = base64.b64decode(json.loads(vector["wire"])["trail"]).decode("utf-8")
                if filename == "receipt-go-html.json":
                    self.assertIn("<tag>", receipt.trail["request"]["texts"][0])
                    self.assertIn("<tag>", raw)
                    self.assertNotIn("\\u003c", raw)
                elif filename == "receipt-go-zero-cost-omission.json":
                    self.assertTrue(any(
                        candidate.get("packed") == "none" and candidate.get("cost") == 0 and candidate.get("omitted") == "budget"
                        for candidate in receipt.trail["candidates"]
                    ))
                else:
                    self.assertEqual(receipt.trail.get("abstention"), {"missing": ["zeppelin"], "policy": "zero-df-v1"})

    def test_real_go_ranking_vectors(self):
        vector_dir = Path(__file__).with_name("testdata")
        accepted = json.loads((vector_dir / "receipt-go-ranking-accepted.json").read_text())
        receipt = mv.verify_receipt_json(accepted["wire"], public_key=accepted["public_key"])
        self.assertEqual(receipt.trail["retrieval"]["tier"], "all-terms-first-v1")
        self.assertEqual(len(receipt.trail["candidates"]), 3)
        rejected = json.loads((vector_dir / "receipt-go-ranking-rejected.json").read_text())
        with self.assertRaisesRegex(mv.VerificationError, "candidate order or ranks disagree"):
            mv.verify_receipt_json(rejected["wire"], public_key=rejected["public_key"])

        import base64
        envelope = json.loads(accepted["wire"])
        trail = json.loads(base64.b64decode(envelope["trail"]))
        leaf_index = envelope["inclusion"]["leaf_index"]
        def mutated_wire(mutator):
            import copy
            changed = copy.deepcopy(trail)
            mutator(changed)
            self.repair_trail_digests(changed)
            return self.receipt_for_trail(self.encode_trail(changed), leaf_index=leaf_index, as_store=changed["store_id"])
        def drop_tier(changed):
            del changed["retrieval"]["tier"]
        with self.assertRaisesRegex(mv.VerificationError, "candidate order or ranks disagree"):
            mv.verify_receipt_json(mutated_wire(drop_tier))
        def wrong_frequency(changed):
            changed["candidates"][0]["scores"][0]["bm25"]["frequencies"][1] = 0
        with self.assertRaisesRegex(mv.VerificationError, "shared BM25 evidence"):
            mv.verify_receipt_json(mutated_wire(wrong_frequency))

    def test_real_go_extract_vectors(self):
        import base64
        vector_dir = Path(__file__).with_name("testdata")
        expectations = {
            "receipt-go-extract-whole-release.json": "full",
            "receipt-go-extract-whole-item.json": "full",
            "receipt-go-extract-extract.json": "extract",
            "receipt-go-extract-lineless-fallback.json": "full",
        }
        wires = {}
        for filename, packed in expectations.items():
            with self.subTest(vector=filename):
                vector = json.loads((vector_dir / filename).read_text())
                wires[filename] = vector["wire"]
                receipt = mv.verify_receipt_json(vector["wire"], public_key=vector["public_key"])
                trail = receipt.trail
                self.assertEqual(trail["packing"]["policy"], "extract-v1")
                self.assertEqual(len(trail["candidates"]), 1)
                candidate = trail["candidates"][0]
                self.assertEqual(candidate["packed"], packed)
                size = candidate["range"]["end"] - candidate["range"]["start"]
                share = trail["request"]["budget"]["limit"] // 4
                if packed == "extract":
                    self.assertGreater(size, share)
                    self.assertIn("extracts", candidate)
                    extracted = sum(item["range"]["end"] - item["range"]["start"] for item in candidate["extracts"])
                    self.assertEqual(extracted, candidate["cost"])
                    self.assertLessEqual(candidate["cost"], share)
                    self.assertGreaterEqual(len(candidate["extracts"]), 2)
                else:
                    self.assertNotIn("extracts", candidate)
                    self.assertEqual(candidate["cost"], size)
                if filename in ("receipt-go-extract-whole-item.json", "receipt-go-extract-lineless-fallback.json"):
                    self.assertGreater(size, share)
                    self.assertLessEqual(size, trail["request"]["budget"]["limit"])

        envelope = json.loads(wires["receipt-go-extract-extract.json"])
        trail = json.loads(base64.b64decode(envelope["trail"]))
        trail["candidates"][0]["extracts"][0]["range"]["end"] += 1
        self.repair_trail_digests(trail)
        leaf_index = envelope["inclusion"]["leaf_index"]
        rejected = self.receipt_for_trail(self.encode_trail(trail), leaf_index=leaf_index, as_store=trail["store_id"])
        with self.assertRaisesRegex(mv.VerificationError, "extract candidate cost does not equal"):
            mv.verify_receipt_json(rejected)

    def test_receipt_replays_rrf_fusion(self):
        import base64
        import copy
        import struct
        envelope = json.loads(self.valid_wire)
        trail = json.loads(base64.b64decode(envelope["trail"]))
        original = copy.deepcopy(trail["candidates"][0])
        def bits(value):
            return struct.pack(">d", value).hex()
        def candidate(hexdigit, scores):
            made = copy.deepcopy(original)
            made.update({
                "content_sha256": hexdigit * 64,
                "rank": 0,
                "representation_id": (hexdigit + "0") * 32,
                "scores": scores,
                "segment_id": hexdigit * 64,
            })
            return made
        def score(branch, rank, value):
            return {"branch": branch, "level": "block", "rank": rank, "value_bits": bits(value)}
        first = candidate("1", [score(0, 1, -3.0)])
        second = candidate("2", [score(0, 2, -2.0), score(1, 1, -3.0)])
        third = candidate("3", [score(1, 2, -2.0)])
        second["rank"], first["rank"], third["rank"] = 1, 2, 3
        trail["candidates"] = [second, first, third]
        trail["packing"]["used"] = 3 * original["cost"]
        trail["request"]["texts"] = ["harbor", "pilot"]
        branch = copy.deepcopy(trail["retrieval"]["branches"][0])
        branch["proposed"] = 2
        other = copy.deepcopy(branch)
        other["terms"] = ["pilot"]
        other["text"] = 1
        trail["retrieval"]["branches"] = [branch, other]
        trail["retrieval"]["fusion"] = "rrf-k60-v1"
        self.repair_trail_digests(trail)
        wire = self.receipt_for_trail(self.encode_trail(trail), as_store=trail["store_id"])
        receipt = mv.verify_receipt_json(wire)
        self.assertEqual([item["segment_id"][0] for item in receipt.trail["candidates"]], ["2", "1", "3"])
        trail["candidates"][0], trail["candidates"][1] = trail["candidates"][1], trail["candidates"][0]
        self.repair_trail_digests(trail)
        with self.assertRaisesRegex(mv.VerificationError, "candidate order or ranks disagree"):
            mv.verify_receipt_json(self.receipt_for_trail(self.encode_trail(trail), as_store=trail["store_id"]))

    def test_abstention_replay_rejects_wrong_missing_term(self):
        vector = json.loads((Path(__file__).with_name("testdata") / "receipt-go-abstention.json").read_text())
        envelope = json.loads(vector["wire"])
        import base64
        trail = json.loads(base64.b64decode(envelope["trail"]))
        trail["abstention"]["missing"] = ["fir"]
        self.repair_trail_digests(trail)
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.receipt_for_trail(self.encode_trail(trail)))

    def test_receipt_pin_and_store_binding(self):
        trusted = self.published["public_key"]
        receipt = mv.verify_receipt_json(self.valid_wire, public_key=trusted)
        self.assertEqual(receipt.checkpoint.store_id.hex(), "00112233445566778899aabbccddeeff")
        mv.verify_receipt_json(self.valid_wire, public_key=trusted, store_id=receipt.checkpoint.store_id.hex())
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.valid_wire, public_key="00" + trusted[2:])
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.valid_wire, public_key=trusted, store_id="ff" + receipt.checkpoint.store_id.hex()[2:])

    def test_receipt_canonical_base64(self):
        envelope = json.loads(self.valid_wire)
        import base64
        raw = base64.b64decode(envelope["trail"])
        unpadded = envelope["trail"].rstrip("=")
        bad = dict(envelope, trail=unpadded)
        wire = json.dumps(bad, separators=(",", ":")) + "\n"
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(wire)
        whitespace = dict(envelope, trail=envelope["trail"][:20] + "\n" + envelope["trail"][20:])
        wire = json.dumps(whitespace, separators=(",", ":")) + "\n"
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(wire)
        self.assertEqual(raw, mv.verify_receipt_json(self.valid_wire).trail_bytes)

    def test_receipt_recomputes_trail_id_and_result_digest(self):
        def bad_id(trail):
            trail["id"] = "0" + trail["id"][1:]
        def bad_digest(trail):
            trail["result_sha256"] = "0" + trail["result_sha256"][1:]
        for name, mutator in [("id", bad_id), ("result digest", bad_digest)]:
            with self.subTest(name=name):
                trail = self.mutated_trail_object(mutator)
                if name == "result digest":
                    self.repair_trail_id(trail)
                wire = self.receipt_for_trail(self.encode_trail(trail))
                with self.assertRaises(mv.VerificationError):
                    mv.verify_receipt_json(wire)

    def test_receipt_checks_trail_store_and_as_of(self):
        def wrong_store(trail):
            trail["store_id"] = "ff" + trail["store_id"][2:]
        def future_as_of(trail):
            trail["as_of"] = 5
        for name, mutator in [("store", wrong_store), ("as_of", future_as_of)]:
            with self.subTest(name=name):
                trail = self.mutated_trail_object(mutator)
                self.repair_trail_id(trail)
                wire = self.receipt_for_trail(self.encode_trail(trail), as_store="00112233445566778899aabbccddeeff")
                with self.assertRaises(mv.VerificationError):
                    mv.verify_receipt_json(wire)

    def test_receipt_principal_is_bound_by_trail_id_not_result_digest(self):
        trail = json.loads(self.valid_trail_bytes())
        source = trail["sources"][0]["source_id"]
        principal = {"grant_seq": trail["as_of"], "id": "reader", "sources": {source: ["docs/"]}}
        trail["request"]["caller"] = "reader"
        trail["principal"] = principal
        self.repair_trail_id(trail)
        wire = self.receipt_for_trail(self.encode_trail(trail))
        self.assertEqual(mv.verify_receipt_json(wire).trail["principal"], principal)
        principal["sources"][source] = ["docs/other", "docs/"]
        self.repair_trail_id(trail)
        with self.assertRaisesRegex(mv.VerificationError, "prefix"):
            mv.verify_receipt_json(self.receipt_for_trail(self.encode_trail(trail)))

    def repair_trail_digests(self, trail):
        import copy
        request = copy.deepcopy(trail["request"])
        for key in ("caller", "purpose", "request_id", "requested_at_usec"):
            request.pop(key, None)
        result = {
            "request": request,
            "schema": trail["schema"],
            "sources": copy.deepcopy(trail["sources"]),
        }
        for key in ("abstention", "candidates", "packing", "retrieval", "supersession"):
            if key in trail:
                result[key] = copy.deepcopy(trail[key])
        trail["result_sha256"] = hashlib.sha256(mv._canonical_json_bytes(result)).hexdigest()
        self.repair_trail_id(trail)

    def test_receipt_replays_first_fit_accounting(self):
        def wrong_used(trail):
            trail["packing"]["used"] += 1
        def wrong_cost(trail):
            trail["candidates"][0]["cost"] += 1
        def missing_mark(trail):
            trail["candidates"][0]["packed"] = "none"
        for name, mutator in [("used", wrong_used), ("cost", wrong_cost), ("packed", missing_mark)]:
            with self.subTest(name=name):
                trail = self.mutated_trail_object(mutator)
                self.repair_trail_digests(trail)
                wire = self.receipt_for_trail(self.encode_trail(trail))
                with self.assertRaises(mv.VerificationError):
                    mv.verify_receipt_json(wire)

    def test_receipt_skips_superseded_candidates_before_packing(self):
        import base64
        envelope = json.loads(self.valid_wire)
        trail = json.loads(base64.b64decode(envelope["trail"]))
        trail["candidates"][0]["packed"] = "none"
        trail["candidates"][0]["cost"] = 0
        trail["candidates"][0]["omitted"] = "superseded"
        trail["supersession"] = [{
            "note_id": "40" * 32,
            "segment_id": trail["candidates"][0]["segment_id"],
            "superseded_by": ["50" * 32],
        }]
        trail["packing"]["used"] = 0
        trail["as_of"] = 0
        self.repair_trail_digests(trail)
        raw = json.dumps(trail, sort_keys=True, separators=(",", ":")).encode()
        receipt = mv.verify_receipt_json(self.receipt_for_trail(raw, as_store=trail["store_id"]))
        self.assertEqual(receipt.trail["packing"]["used"], 0)

    def test_first_fit_replays_skip_and_exact_duplicate(self):
        import base64
        import copy
        envelope = json.loads(self.valid_wire)
        trail = json.loads(base64.b64decode(envelope["trail"]))
        original = copy.deepcopy(trail["candidates"][0])
        oversized = copy.deepcopy(original)
        oversized.update({
            "content_sha256": "10" * 32,
            "cost": 0,
            "packed": "none",
            "omitted": "budget",
            "range": {"end": 120, "start": 0},
            "rank": 1,
            "segment_id": "20" * 32,
        })
        original["rank"] = 2
        duplicate = copy.deepcopy(original)
        duplicate.update({
            "cost": 0,
            "packed": "none",
            "omitted": "duplicate",
            "duplicate_of": original["segment_id"],
            "rank": 3,
            "segment_id": "30" * 32,
        })
        import struct
        def bits(value):
            return struct.pack(">d", value).hex()
        oversized["scores"][0].update({"rank": 1, "value_bits": bits(-3.0)})
        original["scores"][0].update({"rank": 2, "value_bits": bits(-2.0)})
        duplicate["scores"][0].update({"rank": 3, "value_bits": bits(-1.0)})
        trail["candidates"] = [oversized, original, duplicate]
        trail["retrieval"]["branches"][0]["proposed"] = 3
        trail["request"]["budget"]["limit"] = 100
        trail["as_of"] = 0
        self.repair_trail_digests(trail)
        raw = json.dumps(trail, sort_keys=True, separators=(",", ":")).encode()
        receipt = mv.verify_receipt_json(self.receipt_for_trail(raw, as_store=trail["store_id"]))
        self.assertEqual(receipt.trail["packing"]["used"], 29)
        wrong = copy.deepcopy(duplicate)
        wrong["packed"] = "full"
        wrong.pop("omitted")
        wrong.pop("duplicate_of")
        trail["candidates"][2] = wrong
        trail["packing"]["used"] = 58
        self.repair_trail_digests(trail)
        raw = json.dumps(trail, sort_keys=True, separators=(",", ":")).encode()
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.receipt_for_trail(raw, as_store=trail["store_id"]))

    def test_receipt_rejects_noncanonical_trail_bytes(self):
        raw = self.valid_trail_bytes().replace(b'{"as_of"', b'{ "as_of"', 1)
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.receipt_for_trail(raw))

    def test_receipt_rejects_unicode_line_breaks_in_request_text(self):
        def add_separator(trail):
            trail["request"]["texts"][0] += "\u2028"
        trail = self.mutated_trail_object(add_separator)
        self.repair_trail_digests(trail)
        with self.assertRaises(mv.VerificationError):
            mv.verify_receipt_json(self.receipt_for_trail(self.encode_trail(trail)))

    def test_canonical_trail_json_string_escaping(self):
        encoded = mv._canonical_json_text({"x": "<>&\u2028\u2029\n\té"})
        self.assertEqual(encoded, '{"x":"<>&\\u2028\\u2029\\n\\té"}')

    def test_receipt_rejects_duplicate_and_unknown_envelope_fields(self):
        compact = self.valid_wire[:-1]
        duplicate = compact.replace('"schema":', '"schema":"mousa.receipt.v1","schema":', 1) + "\n"
        unknown = json.loads(compact)
        unknown["extra"] = True
        unknown_wire = json.dumps(unknown, sort_keys=True, separators=(",", ":")) + "\n"
        for name, wire in [("duplicate", duplicate), ("unknown", unknown_wire)]:
            with self.subTest(name=name), self.assertRaises(mv.VerificationError):
                mv.verify_receipt_json(wire)

    def test_receipt_cli_key_and_against(self):
        program = Path(__file__).with_name("mousa_verify.py")
        with tempfile.TemporaryDirectory() as directory:
            receipt_path = Path(directory) / "receipt.json"
            receipt_path.write_text(self.valid_wire)
            key = self.published["public_key"]
            good = subprocess.run(
                [sys.executable, str(program), "receipt", "--key", key, str(receipt_path)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(good.returncode, 0, good.stderr)
            self.assertEqual(json.loads(good.stdout)["history"], "unchecked")
            store_id = json.loads(self.valid_wire)["checkpoint"]["store_id"]
            pinned_store = subprocess.run(
                [sys.executable, str(program), "receipt", "--key", key, "--store-id", store_id, str(receipt_path)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(pinned_store.returncode, 0, pinned_store.stderr)
            checkpoint = json.dumps(json.loads(self.valid_wire)["checkpoint"], sort_keys=True, separators=(",", ":")) + "\n"
            journal_path = Path(directory) / "checkpoints.jsonl"
            journal_path.write_text(checkpoint)
            against = subprocess.run(
                [sys.executable, str(program), "receipt", "--against", str(journal_path), str(receipt_path)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(against.returncode, 0, against.stderr)
            self.assertEqual(json.loads(against.stdout)["history"], "anchored")
            other_checkpoint = json.loads(signed_checkpoint(
                8,
                "11" * 32,
                seed=RECEIPT_VECTOR_SEED,
                store_hex="00112233445566778899aabbccddeeff",
            ))
            journal_path.write_text(json.dumps(other_checkpoint, sort_keys=True, separators=(",", ":")) + "\n")
            missing_head = subprocess.run(
                [sys.executable, str(program), "receipt", "--against", str(journal_path), str(receipt_path)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertNotEqual(missing_head.returncode, 0)
            journal_path.write_text(checkpoint + json.dumps(other_checkpoint, sort_keys=True, separators=(",", ":")) + "\n")
            retained_head = subprocess.run(
                [sys.executable, str(program), "receipt", "--against", str(journal_path), str(receipt_path)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(retained_head.returncode, 0, retained_head.stderr)


class CliTest(unittest.TestCase):
    def test_checkpoint_pin_flags(self):
        program = Path(__file__).with_name("mousa_verify.py")
        with tempfile.TemporaryDirectory() as directory:
            document = Path(directory) / "checkpoint.json"
            document.write_text(CHECKPOINT_JSON + "\n")
            command = [sys.executable, str(program), "checkpoint", "--store-id", STORE_ID, "--public-key", PUBLIC_KEY, str(document)]
            good = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertEqual(good.returncode, 0, good.stderr)
            wrong_store = "10" + STORE_ID[2:]
            bad = subprocess.run(
                [sys.executable, str(program), "checkpoint", "--store-id", wrong_store, str(document)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertNotEqual(bad.returncode, 0)


if __name__ == "__main__":
    unittest.main()
