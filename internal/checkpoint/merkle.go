package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
)

type Hash [sha256.Size]byte

func (h Hash) String() string { return hex.EncodeToString(h[:]) }

func (h Hash) MarshalText() ([]byte, error) { return hex.AppendEncode(nil, h[:]), nil }

func (h *Hash) UnmarshalText(text []byte) error {
	if len(text) != 2*len(h) {
		return errors.New("invalid SHA-256 hash length")
	}
	if _, err := hex.Decode(h[:], text); err != nil || string(text) != h.String() {
		return errors.New("invalid lowercase SHA-256 hash")
	}
	return nil
}

func parent(left, right Hash) Hash {
	var input [1 + 2*sha256.Size]byte
	input[0] = 1
	copy(input[1:], left[:])
	copy(input[1+sha256.Size:], right[:])
	return sha256.Sum256(input[:])
}

// split returns the largest power of two strictly below size, for size > 1.
func split(size uint64) uint64 { return 1 << (bits.Len64(size-1) - 1) }

// Tree holds ordered RFC 6962 leaf hashes. Roots and paths are computed from
// these leaves without persisting interior nodes.
type Tree []Hash

func (tree Tree) Root() Hash {
	switch len(tree) {
	case 0:
		return sha256.Sum256(nil)
	case 1:
		return tree[0]
	default:
		k := split(uint64(len(tree)))
		return parent(tree[:k].Root(), tree[k:].Root())
	}
}

// VerifyPrefixes compares every retained checkpoint in one pass through the
// ordered tree. The frontier holds one perfect subtree for each set size bit.
func (tree Tree) VerifyPrefixes(storeID string, retained []Checkpoint) error {
	var frontier [bits.UintSize]Hash
	var size uint64
	for _, anchor := range retained {
		if anchor.StoreID != storeID {
			return errors.New("checkpoint belongs to a different store")
		}
		if anchor.TreeSize < size || anchor.TreeSize > uint64(len(tree)) {
			return fmt.Errorf("checkpoint root at size %d is outside the available log", anchor.TreeSize)
		}
		for ; size < anchor.TreeSize; size++ {
			h := tree[size]
			level := bits.TrailingZeros64(^size)
			for i := range level {
				h = parent(frontier[i], h)
			}
			frontier[level] = h
		}
		root := sha256.Sum256(nil)
		if size != 0 {
			root = frontier[bits.TrailingZeros64(size)]
			for peaks := size & (size - 1); peaks != 0; peaks &= peaks - 1 {
				root = parent(frontier[bits.TrailingZeros64(peaks)], root)
			}
		}
		if root != anchor.RootHash {
			return fmt.Errorf("checkpoint root at size %d does not match the store's log prefix", size)
		}
	}
	return nil
}

type InclusionProof struct {
	LeafHash  Hash   `json:"leaf_hash"`
	LeafIndex uint64 `json:"leaf_index"`
	Path      []Hash `json:"path"`
}

func (tree Tree) ProveInclusion(index uint64) (InclusionProof, error) {
	path, err := tree.Inclusion(index)
	if err != nil {
		return InclusionProof{}, err
	}
	return InclusionProof{LeafHash: tree[index], LeafIndex: index, Path: path}, nil
}

func (tree Tree) Inclusion(index uint64) ([]Hash, error) {
	if index >= uint64(len(tree)) {
		return nil, errors.New("leaf index outside tree")
	}
	return tree.inclusion(index, []Hash{}), nil
}

func (tree Tree) inclusion(index uint64, path []Hash) []Hash {
	if len(tree) == 1 {
		return path
	}
	k := split(uint64(len(tree)))
	if index < k {
		return append(tree[:k].inclusion(index, path), tree[k:].Root())
	}
	return append(tree[k:].inclusion(index-k, path), tree[:k].Root())
}

// VerifyInclusion checks the exact RFC 6962 audit path of a zero-based leaf.
func VerifyInclusion(leaf Hash, index, size uint64, path []Hash, root Hash) bool {
	if index >= size || size > MaxTreeSize {
		return false
	}
	got, ok := inclusionRoot(leaf, index, size, path)
	return ok && got == root
}

func inclusionRoot(leaf Hash, index, size uint64, path []Hash) (Hash, bool) {
	if size == 1 {
		return leaf, len(path) == 0
	}
	if len(path) == 0 {
		return Hash{}, false
	}
	sibling := path[len(path)-1]
	path = path[:len(path)-1]
	k := split(size)
	if index < k {
		left, ok := inclusionRoot(leaf, index, k, path)
		return parent(left, sibling), ok
	}
	right, ok := inclusionRoot(leaf, index-k, size-k, path)
	return parent(sibling, right), ok
}

func (tree Tree) Consistency(oldSize uint64) ([]Hash, error) {
	if oldSize > uint64(len(tree)) {
		return nil, errors.New("previous tree size exceeds current tree size")
	}
	if oldSize == 0 {
		return []Hash{}, nil
	}
	return tree.consistency(oldSize, true, []Hash{}), nil
}

func (tree Tree) consistency(oldSize uint64, complete bool, path []Hash) []Hash {
	if oldSize == uint64(len(tree)) {
		if complete {
			return path
		}
		return append(path, tree.Root())
	}
	k := split(uint64(len(tree)))
	if oldSize <= k {
		return append(tree[:k].consistency(oldSize, complete, path), tree[k:].Root())
	}
	return append(tree[k:].consistency(oldSize-k, false, path), tree[:k].Root())
}

// VerifyConsistency reconstructs both roots using the RFC 6962 consistency
// path. Each bit describes the position of a subtree relative to its sibling.
func VerifyConsistency(oldSize, newSize uint64, oldRoot, newRoot Hash, path []Hash) bool {
	switch {
	case oldSize > newSize || newSize > MaxTreeSize:
		return false
	case oldSize == newSize:
		return len(path) == 0 && oldRoot == newRoot && (oldSize != 0 || oldRoot == sha256.Sum256(nil))
	case oldSize == 0:
		return len(path) == 0 && oldRoot == sha256.Sum256(nil)
	}

	oldNode, newNode := oldSize-1, newSize-1
	for oldNode&1 != 0 {
		oldNode >>= 1
		newNode >>= 1
	}
	oldHash, newHash := oldRoot, oldRoot
	if oldNode != 0 {
		if len(path) == 0 {
			return false
		}
		oldHash, newHash = path[0], path[0]
		path = path[1:]
	}
	for _, sibling := range path {
		if newNode == 0 {
			return false
		}
		if oldNode&1 != 0 || oldNode == newNode {
			oldHash = parent(sibling, oldHash)
			newHash = parent(sibling, newHash)
			for oldNode != 0 && oldNode&1 == 0 {
				oldNode >>= 1
				newNode >>= 1
			}
		} else {
			newHash = parent(newHash, sibling)
		}
		oldNode >>= 1
		newNode >>= 1
	}
	return newNode == 0 && oldHash == oldRoot && newHash == newRoot
}
