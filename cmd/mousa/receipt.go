package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func receiptCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("receipt")
	trail := flags.String("trail", "", "export the receipt for this trail ID")
	against := flags.String("against", "", "use the last checkpoint in this journal")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 || *trail == "" {
		return usageError{"receipt requires --trail ID and accepts --against FILE"}
	}
	id, err := mousa.ParseSourceTrailID(*trail)
	if err != nil {
		return usageError{err.Error()}
	}
	var retained []checkpoint.Checkpoint
	if *against != "" {
		retained, err = loadCheckpoints(*against)
		if err != nil {
			return err
		}
	}
	storePath, err = canonicalCheckpointStorePath(storePath)
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	receipt, err := makeReceipt(ctx, store, storePath+".checkpoint-key", id, retained)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(receipt); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "mousa: receipt contains query text and caller")
	return nil
}

func makeReceipt(ctx context.Context, store *sqlite.Store, keyPath string, id mousa.SourceTrailID, retained []checkpoint.Checkpoint) (mousa.Receipt, error) {
	var anchor *checkpoint.Checkpoint
	if len(retained) != 0 {
		anchor = &retained[len(retained)-1]
	}
	snapshot, err := store.CheckpointSnapshot(ctx, &id, anchor)
	if err != nil {
		return mousa.Receipt{}, err
	}
	tree, storeID := snapshot.Leaves, snapshot.StoreID.String()
	var head checkpoint.Checkpoint
	if anchor != nil {
		if err := tree.VerifyPrefixes(storeID, retained); err != nil {
			return mousa.Receipt{}, err
		}
		head = *anchor
	} else {
		key, err := checkpoint.StoreKey(keyPath, snapshot.StoreID, false)
		if errors.Is(err, os.ErrNotExist) {
			return mousa.Receipt{}, errors.New("checkpoint key is missing: restore the sidecar or initialize signing with checkpoint --init-key")
		}
		if err != nil {
			return mousa.Receipt{}, fmt.Errorf("open checkpoint key: %w", err)
		}
		head = checkpoint.Sign(key, storeID, uint64(len(tree)), tree.Root())
	}
	proof, err := tree.ProveInclusion(snapshot.TrailIndex)
	if err != nil {
		return mousa.Receipt{}, err
	}
	return mousa.Receipt{Checkpoint: head, Inclusion: proof, Schema: mousa.ReceiptSchema, Trail: snapshot.TrailBytes}, nil
}

func verifyReceiptFile(path, trustedKey, trustedStore, journal string) error {
	var retained []checkpoint.Checkpoint
	history := "unchecked"
	if journal != "" {
		var err error
		retained, err = loadCheckpoints(journal)
		if err != nil {
			return err
		}
		anchor := retained[len(retained)-1]
		trustedKey, trustedStore = anchor.PublicKey, anchor.StoreID
	} else {
		public, err := hex.DecodeString(trustedKey)
		if err != nil || len(public) != ed25519.PublicKeySize || hex.EncodeToString(public) != trustedKey {
			return usageError{"--key must be a 32-byte Ed25519 public key in lowercase hex"}
		}
		if trustedStore != "" {
			id, err := hex.DecodeString(trustedStore)
			if err != nil || len(id) != len(mousa.StoreID{}) || hex.EncodeToString(id) != trustedStore {
				return usageError{"--store-id must be a 16-byte store ID in lowercase hex"}
			}
		}
	}
	wire, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	receipt, err := mousa.ParseReceipt(wire)
	if err != nil {
		return err
	}
	if journal != "" {
		// Both representations are canonical. Equal typed checkpoints have
		// identical wire bytes, including the signature.
		if !slices.Contains(retained, receipt.Checkpoint) {
			return errors.New("receipt checkpoint is not retained in the trusted journal")
		}
		history = "anchored"
	}
	trail, err := receipt.Verify(trustedKey, trustedStore)
	if err != nil {
		return err
	}
	return emit(struct {
		History  string              `json:"history"`
		Scope    string              `json:"scope"`
		StoreID  string              `json:"store_id"`
		TrailID  mousa.SourceTrailID `json:"trail_id"`
		TreeSize uint64              `json:"tree_size"`
	}{history, "receipt", trail.StoreID, trail.ID, receipt.Checkpoint.TreeSize})
}
