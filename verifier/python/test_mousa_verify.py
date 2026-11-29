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
