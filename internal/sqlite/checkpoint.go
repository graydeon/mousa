package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"math"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
)

type CheckpointSnapshot struct {
	StoreID    mousa.StoreID
	Leaves     checkpoint.Tree
	TrailIndex uint64
	TrailBytes []byte
}

// CheckpointSnapshot reads the store ID, ordered leaves, and optional trail
// from one SQLite snapshot. A supplied checkpoint bounds the leaf scan to its
// prefix. The leaf scan trusts only the log commitments.
func (store *Store) CheckpointSnapshot(ctx context.Context, trailID *mousa.SourceTrailID, at *checkpoint.Checkpoint) (CheckpointSnapshot, error) {
	// A checkpoint covers every answer released so far.
	if err := store.foldPending(ctx); err != nil {
		return CheckpointSnapshot{}, err
	}
	if trailID == nil {
		return store.checkpointSnapshot(ctx, nil, at)
	}
	return stagedRead(ctx, store, queryTrailKind, trailID[:], func() (CheckpointSnapshot, error) {
		return store.checkpointSnapshot(ctx, trailID, at)
	})
}

func (store *Store) checkpointSnapshot(ctx context.Context, trailID *mousa.SourceTrailID, at *checkpoint.Checkpoint) (CheckpointSnapshot, error) {
	var snapshot CheckpointSnapshot
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshot, classify("begin checkpoint", err)
	}
	defer tx.Rollback()
	snapshot.StoreID, err = getStoreID(ctx, tx)
	if err != nil {
		return snapshot, err
	}
	through := uint64(math.MaxInt64)
	if at != nil {
		if at.StoreID != snapshot.StoreID.String() {
			return snapshot, integrity("read checkpoint snapshot", "checkpoint belongs to a different store")
		}
		through = at.TreeSize
	}
	if trailID != nil {
		row, err := readTrailRow(ctx, tx, *trailID)
		if err != nil {
			return snapshot, err
		}
		trail, err := mousa.DecodeTrail(row.data)
		if err != nil {
			return snapshot, wrap(CodeIntegrity, "decode checkpoint trail", err)
		}
		if err := row.verify(ctx, tx, *trailID, trail); err != nil {
			return snapshot, err
		}
		snapshot.TrailIndex = uint64(row.seq.Int64) - 1
		if snapshot.TrailIndex >= through {
			return snapshot, integrity("read checkpoint snapshot", "trail leaf is outside the checkpoint tree")
		}
		snapshot.TrailBytes = row.data
	}
	snapshot.Leaves, err = readCheckpointLeaves(ctx, tx, through)
	if err != nil {
		return snapshot, err
	}
	return snapshot, classify("finish checkpoint", tx.Commit())
}

func readCheckpointLeaves(ctx context.Context, q queryer, through uint64) (checkpoint.Tree, error) {
	rows, err := q.QueryContext(ctx, `SELECT seq, leaf_hash FROM log WHERE seq <= ? ORDER BY seq`, through)
	if err != nil {
		return nil, classify("read checkpoint leaves", err)
	}
	defer rows.Close()
	var leaves checkpoint.Tree
	for rows.Next() {
		var seq int64
		var hash sql.RawBytes
		if err := rows.Scan(&seq, &hash); err != nil {
			return nil, classify("scan checkpoint leaf", err)
		}
		if seq != int64(len(leaves))+1 || seq > checkpoint.MaxTreeSize || len(hash) != len(checkpoint.Hash{}) {
			return nil, integrity("scan checkpoint leaf", fmt.Sprintf("invalid log sequence or hash at seq %d", seq))
		}
		leaves = append(leaves, checkpoint.Hash(hash))
	}
	return leaves, classify("read checkpoint leaves", rows.Err())
}

func verifyCheckpoints(ctx context.Context, q queryer, retained []checkpoint.Checkpoint) error {
	id, err := getStoreID(ctx, q)
	if err != nil {
		return err
	}
	leaves, err := readCheckpointLeaves(ctx, q, retained[len(retained)-1].TreeSize)
	if err != nil {
		return err
	}
	if err := leaves.VerifyPrefixes(id.String(), retained); err != nil {
		return wrap(CodeIntegrity, "verify checkpoints", err)
	}
	return nil
}
