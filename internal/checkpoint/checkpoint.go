package checkpoint

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const MaxTreeSize = 1<<53 - 1

type Checkpoint struct {
	PublicKey string `json:"public_key"`
	RootHash  Hash   `json:"root_hash"`
	Signature string `json:"signature"`
	StoreID   string `json:"store_id"`
	TreeSize  uint64 `json:"tree_size"`
}

func (c Checkpoint) message() []byte {
	// These strings are fixed-length lowercase hexadecimal at the boundary.
	return fmt.Appendf(nil, "mousa-checkpoint-v1\n"+`{"public_key":"%s","root_hash":"%s","store_id":"%s","tree_size":%d}`,
		c.PublicKey, c.RootHash, c.StoreID, c.TreeSize)
}

func Sign(key ed25519.PrivateKey, storeID string, size uint64, root Hash) Checkpoint {
	c := Checkpoint{
		PublicKey: hex.EncodeToString(key[ed25519.SeedSize:]),
		RootHash:  root, StoreID: storeID, TreeSize: size,
	}
	c.Signature = hex.EncodeToString(ed25519.Sign(key, c.message()))
	return c
}

// Parse accepts exactly the canonical bytes of one checkpoint, without LF.
func Parse(line []byte) (Checkpoint, error) {
	var c Checkpoint
	if err := json.Unmarshal(line, &c); err != nil {
		return Checkpoint{}, fmt.Errorf("decode checkpoint: %w", err)
	}
	canonical, err := json.Marshal(c)
	if err != nil || !bytes.Equal(line, canonical) {
		return Checkpoint{}, errors.New("checkpoint JSON is not canonical")
	}
	return c, c.Verify()
}

func (c Checkpoint) Verify() error {
	public, publicOK := decodeHex(c.PublicKey, ed25519.PublicKeySize)
	signature, sigOK := decodeHex(c.Signature, ed25519.SignatureSize)
	_, storeOK := decodeHex(c.StoreID, 16)
	if !publicOK || !sigOK || !storeOK || c.TreeSize > MaxTreeSize {
		return errors.New("invalid checkpoint fields")
	}
	if c.TreeSize == 0 && c.RootHash != sha256.Sum256(nil) {
		return errors.New("invalid empty checkpoint root")
	}
	if !ed25519.Verify(public, c.message(), signature) {
		return errors.New("invalid checkpoint signature")
	}
	return nil
}

func decodeHex(value string, size int) ([]byte, bool) {
	if len(value) != 2*size {
		return nil, false
	}
	decoded, err := hex.DecodeString(value)
	return decoded, err == nil && hex.EncodeToString(decoded) == value
}
