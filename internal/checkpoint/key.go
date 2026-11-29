package checkpoint

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// StoreKey opens a store-bound seed or installs a new one without replacing a
// concurrent creator's key. The path's directory belongs to the store owner.
func StoreKey(path string, storeID [16]byte, create bool) (ed25519.PrivateKey, error) {
	key, err := readKey(path, storeID)
	if !create || !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	if err := createKey(path, storeID); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return readKey(path, storeID)
}

func readKey(path string, storeID [16]byte) (ed25519.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("checkpoint key must be a regular file with owner-only permissions")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, current) || current.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("checkpoint key changed while opening")
	}
	var encoded [16 + ed25519.SeedSize + 1]byte
	n, err := io.ReadFull(file, encoded[:])
	if n != len(encoded)-1 || !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, errors.New("invalid checkpoint key size")
	}
	if !bytes.Equal(encoded[:16], storeID[:]) {
		return nil, errors.New("checkpoint key belongs to a different store")
	}
	return ed25519.NewKeyFromSeed(encoded[16:n]), nil
}

func createKey(path string, storeID [16]byte) error {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".mousa-checkpoint-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(append(storeID[:], key.Seed()...))
	if err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := errors.Join(parent.Sync(), parent.Close()); err != nil {
		return fmt.Errorf("sync checkpoint key directory: %w", err)
	}
	return nil
}
