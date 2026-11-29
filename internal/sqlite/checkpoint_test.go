package sqlite

import (
	"crypto/ed25519"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/graydeon/mousa/internal/checkpoint"
)

// Benchmark the real SQLite leaf scan and Merkle/signing code. Synthetic leaves
// omit backing records because these operations only read the commitments.
func BenchmarkCheckpoint(b *testing.B) {
	for _, size := range []int{100_000, 1_000_000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			ctx := b.Context()
			store, err := Open(ctx, filepath.Join(b.TempDir(), "audit.sqlite"))
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			if _, err := store.db.ExecContext(ctx, `
				WITH RECURSIVE seqs(seq) AS (
					SELECT 1 UNION ALL SELECT seq+1 FROM seqs WHERE seq < ?
				)
				INSERT INTO log(seq, kind, record_id, leaf_hash)
				SELECT seq, 'trail', CAST(printf('%032x', seq) AS BLOB), randomblob(32) FROM seqs
			`, size); err != nil {
				b.Fatal(err)
			}
			_, key, err := ed25519.GenerateKey(nil)
			if err != nil {
				b.Fatal(err)
			}
			for _, operation := range []string{"sign", "inclusion", "consistency"} {
				b.Run(operation, func(b *testing.B) {
					for b.Loop() {
						snapshot, err := store.CheckpointSnapshot(b.Context(), nil, nil)
						if err != nil {
							b.Fatal(err)
						}
						leaves := snapshot.Leaves
						if len(leaves) != size {
							b.Fatalf("read %d leaves, want %d", len(leaves), size)
						}
						current := checkpoint.Sign(key, snapshot.StoreID.String(), uint64(size), leaves.Root())
						switch operation {
						case "inclusion":
							index := uint64(size / 3)
							path, err := leaves.Inclusion(index)
							if err != nil || !checkpoint.VerifyInclusion(leaves[index], index, current.TreeSize, path, current.RootHash) {
								b.Fatalf("invalid inclusion proof: %v", err)
							}
						case "consistency":
							oldSize := uint64(size * 3 / 4)
							oldRoot := leaves[:oldSize].Root()
							path, err := leaves.Consistency(oldSize)
							if err != nil || !checkpoint.VerifyConsistency(oldSize, current.TreeSize, oldRoot, current.RootHash, path) {
								b.Fatalf("invalid consistency proof: %v", err)
							}
						}
					}
				})
			}
		})
	}
}
