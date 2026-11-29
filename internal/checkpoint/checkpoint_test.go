package checkpoint

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestRFC6962CheckpointVectors(t *testing.T) {
	var vectors struct {
		Checkpoints   []Checkpoint
		Consistencies []struct {
			NewSize uint64 `json:"new_size"`
			OldSize uint64 `json:"old_size"`
			Path    []Hash
		}
		Inclusions []struct {
			LeafIndex uint64 `json:"leaf_index"`
			Path      []Hash
			TreeSize  uint64 `json:"tree_size"`
		}
		Records []string
		Seed    string
	}
	raw, err := os.ReadFile("testdata/rfc6962.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	decode := func(value string) []byte {
		t.Helper()
		decoded, err := hex.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	key := ed25519.NewKeyFromSeed(decode(vectors.Seed))
	var tree Tree
	for _, record := range vectors.Records {
		tree = append(tree, sha256.Sum256(append([]byte{0}, decode(record)...)))
	}
	roots := make(map[uint64]Hash)
	for _, want := range vectors.Checkpoints {
		root := tree[:want.TreeSize].Root()
		roots[want.TreeSize] = root
		got := Sign(key, want.StoreID, want.TreeSize, root)
		if got != want {
			t.Fatalf("size %d: checkpoint = %+v, want %+v", want.TreeSize, got, want)
		}
		wire, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if parsed, err := Parse(wire); err != nil || parsed != want {
			t.Fatalf("size %d: parse = %+v, %v", want.TreeSize, parsed, err)
		}
		got.Signature = hex.EncodeToString(make([]byte, ed25519.SignatureSize))
		if err := got.Verify(); err == nil {
			t.Fatalf("size %d: accepted forged signature", want.TreeSize)
		}
	}
	if err := tree.VerifyPrefixes(vectors.Checkpoints[0].StoreID, vectors.Checkpoints); err != nil {
		t.Fatalf("valid retained prefixes: %v", err)
	}
	badPrefixes := slices.Clone(vectors.Checkpoints)
	badPrefixes[3].RootHash[0] ^= 1
	if err := tree.VerifyPrefixes(badPrefixes[0].StoreID, badPrefixes); err == nil {
		t.Fatal("accepted a wrong intermediate prefix with a valid final root")
	}
	for _, vector := range vectors.Inclusions {
		path, err := tree[:vector.TreeSize].Inclusion(vector.LeafIndex)
		leaf := tree[vector.LeafIndex]
		root := roots[vector.TreeSize]
		if err != nil || !slices.Equal(path, vector.Path) || !VerifyInclusion(leaf, vector.LeafIndex, vector.TreeSize, path, root) {
			t.Fatalf("inclusion index %d size %d: %v, %v", vector.LeafIndex, vector.TreeSize, path, err)
		}
		leaf[0] ^= 1
		if VerifyInclusion(leaf, vector.LeafIndex, vector.TreeSize, path, root) ||
			VerifyInclusion(tree[vector.LeafIndex], vector.LeafIndex, vector.TreeSize, append(path, Hash{}), root) {
			t.Fatal("accepted corrupted inclusion proof")
		}
	}
	for _, vector := range vectors.Consistencies {
		path, err := tree[:vector.NewSize].Consistency(vector.OldSize)
		oldRoot, newRoot := roots[vector.OldSize], roots[vector.NewSize]
		if err != nil || !slices.Equal(path, vector.Path) || !VerifyConsistency(vector.OldSize, vector.NewSize, oldRoot, newRoot, path) {
			t.Fatalf("consistency %d to %d: %v, %v", vector.OldSize, vector.NewSize, path, err)
		}
		if VerifyConsistency(vector.OldSize, vector.NewSize, oldRoot, newRoot, append(path, Hash{})) {
			t.Fatal("accepted extra consistency proof hash")
		}
		if len(path) != 0 {
			path[0][0] ^= 1
			if VerifyConsistency(vector.OldSize, vector.NewSize, oldRoot, newRoot, path) {
				t.Fatal("accepted corrupted consistency proof")
			}
		}
	}
}
