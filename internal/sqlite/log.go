package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// appendLog appends one leaf in the same transaction as its record.
func appendLog(ctx context.Context, conn *sql.Conn, kind string, recordID, sourceID, record []byte) error {
	return (Activity{}).appendLog(ctx, conn, kind, recordID, sourceID, record)
}

func (activity Activity) appendLog(ctx context.Context, conn *sql.Conn, kind string, recordID, sourceID, record []byte) error {
	leaf := mousa.LogLeafHash(record)
	var at int64
	if activity != (Activity{}) {
		at = time.Now().UnixMicro()
	}
	result, err := conn.ExecContext(ctx, `INSERT INTO log(seq, kind, record_id, source_id, leaf_hash, change_agent, change_at_usec, change_why)
		VALUES ((`+logIndexSQL+`) + 1, ?, ?, ?, ?, ?, ?, ?)`, kind, recordID, sourceID, leaf[:], activity.Agent, at, activity.Why)
	if err != nil {
		if sqliteConstraint(err) {
			return integrity("append log", "record already has a log leaf")
		}
		return classify("append log", err)
	}
	return oneRow(result)
}

// logRecordSQL selects each leaf with the stored bytes and source of the record it names.
const logRecordSQL = logRecordColumns + logRecordFrom

const logRecordColumns = `SELECT l.seq, l.kind, l.record_id, l.source_id, l.leaf_hash,
  coalesce(i.record_json, w.record_json, n.record_json, p.record_json),
  coalesce(i.source_id, w.source_id, n.source_id, p.source_id)`

const logRecordFrom = `
FROM log l
LEFT JOIN item_changes i ON l.kind = 'item_change' AND i.id = l.record_id
LEFT JOIN source_withdrawals w ON l.kind = 'source_withdrawal' AND w.id = l.record_id
LEFT JOIN notes n ON l.kind = 'note' AND n.id = l.record_id
LEFT JOIN path_moves p ON l.kind = 'path_move' AND p.id = l.record_id`

func checkLeaf(kind string, sourceID, leaf, record, recordSource []byte) error {
	if record == nil {
		return fmt.Errorf("%s leaf names a missing record", kind)
	}
	if !bytes.Equal(sourceID, recordSource) {
		return fmt.Errorf("%s leaf source disagrees with its record", kind)
	}
	want := mousa.LogLeafHash(record)
	if !bytes.Equal(leaf, want[:]) {
		return fmt.Errorf("%s leaf hash disagrees with its record", kind)
	}
	return nil
}

// verifyLog checks the retained write leaves, their canonical records and coverage.
func verifyLog(ctx context.Context, db *sql.DB, histories pathHistories) (map[string]int64, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, startupError("begin log verification", err)
	}
	defer tx.Rollback()
	var migrationTail int64
	if err := tx.QueryRowContext(ctx, `SELECT seq FROM log_migration_tail WHERE singleton = 1`).Scan(&migrationTail); err != nil {
		return nil, lexicalStructuralError("verify log migration tail", readError("read migration tail", err))
	}
	rows, err := tx.QueryContext(ctx, logRecordSQL+` ORDER BY l.seq`)
	if err != nil {
		return nil, startupError("scan log", err)
	}
	defer rows.Close()
	counts := make(map[string]int64)
	itemHeads := make(map[localItemKey]localItemHead)
	last := migrationTail
	for rows.Next() {
		var seq int64
		var kind string
		var recordID, sourceID, leaf, record, recordSource []byte
		if err := rows.Scan(&seq, &kind, &recordID, &sourceID, &leaf, &record, &recordSource); err != nil {
			return nil, startupError("scan log", err)
		}
		// Removed pre-migration leaves may leave gaps. New writes must be consecutive.
		if seq > migrationTail {
			if seq-last != 1 {
				return nil, integrity("verify log", fmt.Sprintf("sequence has a gap: found %d, want %d", seq, last+1))
			}
			last = seq
		}
		if err := checkLeaf(kind, sourceID, leaf, record, recordSource); err != nil {
			return nil, integrity("verify log", fmt.Sprintf("seq %d: %v", seq, err))
		}
		switch kind {
		case mousa.LogKindItemChange:
			change, err := readItemChange(uint64(seq), recordID, sourceID, record)
			if err != nil {
				return nil, err
			}
			if err := applyVerifiedItemChange(itemHeads, change); err != nil {
				return nil, err
			}
			if err := histories.applyItemChange(change); err != nil {
				return nil, err
			}
		case mousa.LogKindPathMove:
			move, err := decodePathMoveLeaf(uint64(seq), kind, recordID, sourceID, leaf, record, recordSource)
			if err != nil {
				return nil, integrity("verify log", fmt.Sprintf("seq %d: %v", seq, err))
			}
			if err := histories.applyPathMove(move); err != nil {
				return nil, integrity("verify log", fmt.Sprintf("seq %d: %v", seq, err))
			}
		case mousa.LogKindSourceWithdrawal:
			if len(recordID) != len(mousa.WithdrawalID{}) {
				return nil, integrity("verify log", "invalid withdrawal ID")
			}
			if _, err := getSourceWithdrawal(ctx, tx, mousa.WithdrawalID(recordID)); err != nil {
				return nil, err
			}
		}
		counts[kind]++
	}
	if err := rows.Err(); err != nil {
		return nil, startupError("scan log", err)
	}
	if err := rows.Close(); err != nil {
		return nil, startupError("scan log", err)
	}
	expected, err := verificationCounts(ctx, tx, logCountsSQL)
	if err != nil {
		return nil, err
	}
	for kind, total := range expected {
		if total != counts[kind] {
			return nil, integrity("verify log", fmt.Sprintf("%d %s records but %d log leaves", total, kind, counts[kind]))
		}
	}
	if err := verifyNoteRows(ctx, tx); err != nil {
		return nil, err
	}
	if err := verifyItemChangeHeads(ctx, tx, itemHeads); err != nil {
		return nil, err
	}
	if err := verifyPathHeads(ctx, tx, histories); err != nil {
		return nil, err
	}
	return expected, classify("finish log verification", tx.Commit())
}

func newStoreID() ([]byte, error) {
	id := make([]byte, len(mousa.StoreID{}))
	_, err := rand.Read(id)
	return id, err
}

func getStoreID(ctx context.Context, q queryRower) (mousa.StoreID, error) {
	var count int
	var raw []byte
	if err := q.QueryRowContext(ctx, `SELECT count(*), max(id) FROM store_identity`).Scan(&count, &raw); err != nil {
		return mousa.StoreID{}, classify("read store ID", err)
	}
	var id mousa.StoreID
	if count != 1 || len(raw) != len(id) {
		return mousa.StoreID{}, integrity("read store ID", "store must have exactly one 16-byte ID")
	}
	copy(id[:], raw)
	return id, nil
}
