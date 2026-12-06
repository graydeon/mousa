package sqlite

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

// A withdrawal that cannot write its leaf commits nothing: the leaf insert runs
// in the same transaction as the record.
func TestLogLeafIsAtomicWithItsRecord(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "withdrawal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := testSource(t)
	if err := store.PutSource(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state) VALUES(?, 'active')`, source.ID[:]); err != nil {
		t.Fatal(err)
	}
	withdrawalID, err := mousa.NewWithdrawalID(source.ID, "atomic-withdrawal")
	if err != nil {
		t.Fatal(err)
	}
	rawExec(t, store.path, fmt.Sprintf(`INSERT INTO log(seq, kind, record_id, source_id, leaf_hash) VALUES(1, '%s', X'%s', X'%s', zeroblob(32))`, mousa.LogKindSourceWithdrawal, hex.EncodeToString(withdrawalID[:]), hex.EncodeToString(source.ID[:])))
	withdrawal := mousa.SourceWithdrawal{Schema: mousa.SourceWithdrawalSchema, ID: withdrawalID, SourceID: source.ID, ExternalWithdrawalID: "atomic-withdrawal", AdapterID: "test.adapter", AdapterVersion: "1", OccurredAtUsec: 9}
	if err := store.WithdrawSource(ctx, withdrawal); !IsCode(err, CodeIntegrity) {
		t.Fatalf("WithdrawSource = %v, want integrity", err)
	}
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM source_withdrawals`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("withdrawal committed without its leaf: %d", rows)
	}
	state, err := store.SourceLifecycle(ctx, source.ID)
	if err != nil || state.CollectionState != mousa.CollectionActive || state.CurrentWithdrawalID != nil {
		t.Fatalf("source lifecycle = %+v, %v, want active", state, err)
	}
}

// The sequence is the ordering of record: a gap, a jump or a missing leaf is refused at
// open.
func TestLogSequenceGapRefused(t *testing.T) {
	ctx := context.Background()
	for name, damage := range map[string]string{
		"middle leaf deleted":  `DELETE FROM log WHERE seq = 2`,
		"last leaf renumbered": `UPDATE log SET seq = seq + 5 WHERE seq = (SELECT max(seq) FROM log)`,
		"last leaf deleted":    `DELETE FROM log WHERE seq = (SELECT max(seq) FROM log)`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gap.sqlite")
			store, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"gap-first", "gap-middle", "gap-last"} {
				source := testSourceNamed(t, name)
				if err := store.PutSource(ctx, source); err != nil {
					t.Fatal(err)
				}
				withdrawVerifiedSource(t, store, source.ID, name, 2)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			rawExec(t, path, damage)
			if err := verifyPath(ctx, path); !IsCode(err, CodeIntegrity) {
				t.Fatalf("verify = %v, want integrity", err)
			}
		})
	}
}
