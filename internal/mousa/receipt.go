package mousa

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/graydeon/mousa/internal/checkpoint"
)

const ReceiptSchema = "mousa.receipt.v1"

type Receipt struct {
	Checkpoint checkpoint.Checkpoint     `json:"checkpoint"`
	Inclusion  checkpoint.InclusionProof `json:"inclusion"`
	Schema     string                    `json:"schema"`
	Trail      []byte                    `json:"trail"`
}

func ParseReceipt(wire []byte) (Receipt, error) {
	var receipt Receipt
	if err := decodeJSONContract(wire, &receipt); err != nil {
		return Receipt{}, fmt.Errorf("decode receipt: %w", err)
	}
	if receipt.Schema != ReceiptSchema || receipt.Inclusion.Path == nil || len(receipt.Trail) == 0 {
		return Receipt{}, errors.New("invalid receipt schema, inclusion path or trail bytes")
	}
	encoded, err := encodeJSONContract(receipt, "receipt")
	if err != nil {
		return Receipt{}, err
	}
	if !bytes.Equal(wire, encoded) {
		return Receipt{}, errors.New("receipt bytes are not canonical")
	}
	return receipt, nil
}

// Verify authenticates the inclusion and replays the checks that depend only
// on the trail. The caller supplies a trusted key and optional store pin.
func (receipt Receipt) Verify(trustedKey, trustedStoreID string) (Trail, error) {
	head, inclusion := receipt.Checkpoint, receipt.Inclusion
	if head.PublicKey != trustedKey {
		return Trail{}, errors.New("receipt checkpoint does not match the trusted public key")
	}
	if trustedStoreID != "" && head.StoreID != trustedStoreID {
		return Trail{}, errors.New("receipt checkpoint does not match the trusted store ID")
	}
	if err := head.Verify(); err != nil {
		return Trail{}, fmt.Errorf("verify receipt checkpoint: %w", err)
	}
	if inclusion.LeafIndex >= head.TreeSize {
		return Trail{}, errors.New("receipt leaf is outside the checkpoint tree")
	}
	if LogLeafHash(receipt.Trail) != inclusion.LeafHash {
		return Trail{}, errors.New("receipt trail bytes do not match the leaf hash")
	}
	if !checkpoint.VerifyInclusion(inclusion.LeafHash, inclusion.LeafIndex, head.TreeSize, inclusion.Path, head.RootHash) {
		return Trail{}, errors.New("receipt inclusion proof does not match the checkpoint root")
	}
	trail, err := DecodeTrail(receipt.Trail)
	if err != nil {
		return Trail{}, fmt.Errorf("verify receipt trail: %w", err)
	}
	if trail.StoreID != head.StoreID || trail.AsOf > inclusion.LeafIndex {
		return Trail{}, errors.New("receipt trail store ID or snapshot disagrees with the log leaf")
	}
	return trail, nil
}
