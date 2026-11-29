package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func checkpointCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("checkpoint")
	appendTo := flags.String("append-to", "", "append the checkpoint to a JSON Lines file")
	since := flags.String("since", "", "produce a consistency proof from the last checkpoint in a file")
	trail := flags.String("trail", "", "produce an inclusion proof for a trail ID")
	initKey := flags.Bool("init-key", false, "explicitly initialize a signing key")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 || (*appendTo != "" && (*since != "" || *trail != "")) || (*since != "" && *trail != "") ||
		(*initKey && (*appendTo != "" || *since != "" || *trail != "")) {
		return usageError{"checkpoint accepts one of --append-to FILE, --since FILE, --trail ID, or --init-key"}
	}
	var trailID *mousa.SourceTrailID
	if *trail != "" {
		id, err := mousa.ParseSourceTrailID(*trail)
		if err != nil {
			return usageError{err.Error()}
		}
		trailID = &id
	}
	storePath, err := filepath.EvalSymlinks(storePath)
	if err != nil {
		return err
	}
	storePath, err = filepath.Abs(storePath)
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()

	var journal *os.File
	var retained []checkpoint.Checkpoint
	switch {
	case *appendTo != "":
		journal, err = openCheckpointAppend(*appendTo, storePath)
		if err != nil {
			return err
		}
		defer journal.Close()
		retained, err = readCheckpointJournal(journal)
	case *since != "":
		retained, err = loadCheckpoints(*since)
	}
	if err != nil {
		return err
	}

	snapshot, err := store.CheckpointSnapshot(ctx, trailID)
	if err != nil {
		return err
	}
	tree, storeID := snapshot.Leaves, snapshot.StoreID.String()
	if err := tree.VerifyPrefixes(storeID, retained); err != nil {
		return err
	}
	var previous checkpoint.Checkpoint
	if len(retained) != 0 {
		previous = retained[len(retained)-1]
	}
	createKey := *initKey || (journal != nil && len(retained) == 0)
	key, err := checkpoint.StoreKey(storePath+".checkpoint-key", snapshot.StoreID, createKey)
	if errors.Is(err, os.ErrNotExist) && !createKey {
		return errors.New("checkpoint key is missing: restore the sidecar or use checkpoint --init-key to start a new signing identity")
	}
	if err != nil {
		return fmt.Errorf("open checkpoint key: %w", err)
	}
	current := checkpoint.Sign(key, storeID, uint64(len(tree)), tree.Root())
	if len(retained) != 0 && current.PublicKey != previous.PublicKey {
		return errors.New("previous checkpoint was signed with a different store key")
	}
	switch {
	case trailID != nil:
		index := snapshot.TrailIndex
		path, err := tree.Inclusion(index)
		if err != nil {
			return err
		}
		return emit(struct {
			Checkpoint checkpoint.Checkpoint `json:"checkpoint"`
			Inclusion  inclusionProof        `json:"inclusion"`
		}{current, inclusionProof{tree[index], index, path}})
	case *since != "":
		path, err := tree.Consistency(previous.TreeSize)
		if err != nil {
			return err
		}
		return emit(struct {
			Checkpoint  checkpoint.Checkpoint `json:"checkpoint"`
			Consistency []checkpoint.Hash     `json:"consistency"`
			Previous    checkpoint.Checkpoint `json:"previous"`
		}{current, path, previous})
	default:
		if journal != nil {
			if err := appendCheckpoint(journal, current); err != nil {
				return err
			}
		}
		return json.NewEncoder(os.Stdout).Encode(current)
	}
}

type inclusionProof struct {
	LeafHash  checkpoint.Hash   `json:"leaf_hash"`
	LeafIndex uint64            `json:"leaf_index"`
	Path      []checkpoint.Hash `json:"path"`
}

func loadCheckpoints(path string) ([]checkpoint.Checkpoint, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("checkpoint journal must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	retained, err := readCheckpointJournal(file)
	if err == nil && len(retained) == 0 {
		err = errors.New("checkpoint journal is empty")
	}
	return retained, err
}

func readCheckpointJournal(file *os.File) ([]checkpoint.Checkpoint, error) {
	var retained []checkpoint.Checkpoint
	var last checkpoint.Checkpoint
	reader := bufio.NewReaderSize(file, 512)
	for lineNumber := 1; ; lineNumber++ {
		line, err := reader.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			return retained, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read checkpoint journal line %d: %w", lineNumber, err)
		}
		current, err := checkpoint.Parse(line[:len(line)-1])
		if err != nil {
			return nil, fmt.Errorf("checkpoint journal line %d: %w", lineNumber, err)
		}
		if last.StoreID != "" && (last.StoreID != current.StoreID || last.PublicKey != current.PublicKey ||
			last.TreeSize > current.TreeSize || (last.TreeSize == current.TreeSize && last.RootHash != current.RootHash)) {
			return nil, fmt.Errorf("checkpoint journal line %d: inconsistent store, signer, size or root", lineNumber)
		}
		retained = append(retained, current)
		last = current
	}
}

func openCheckpointAppend(path, storePath string) (*os.File, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(filepath.Join(dir, filepath.Base(path)))
	if err != nil {
		return nil, err
	}
	switch path {
	case storePath, storePath + "-wal", storePath + "-shm", storePath + "-journal", storePath + ".checkpoint-key":
		return nil, errors.New("checkpoint journal cannot be the database, a SQLite sidecar, or its signing key")
	}
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("checkpoint journal must be a regular file")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockCheckpointJournal(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func appendCheckpoint(file *os.File, current checkpoint.Checkpoint) error {
	before, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(file).Encode(current); err != nil {
		return errors.Join(err, file.Truncate(before))
	}
	return file.Sync()
}
