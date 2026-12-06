package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"reflect"

	"github.com/graydeon/mousa/internal/mousa"
)

// WithdrawSource appends one source-withdrawal event and marks collection withdrawn.
func (store *Store) WithdrawSource(ctx context.Context, withdrawal mousa.SourceWithdrawal) error {
	if err := store.requireWritable("withdraw source"); err != nil {
		return err
	}
	data, err := mousa.EncodeSourceWithdrawal(withdrawal)
	if err != nil {
		return wrap(CodeInvalidRecord, "withdraw source", err)
	}
	if err := checkRecordSize(data); err != nil {
		return err
	}
	return store.writeImmediate(ctx, "withdraw source", func(conn *sql.Conn) error {
		if err := requireParent(ctx, conn, "sources", withdrawal.SourceID[:]); err != nil {
			return err
		}
		var existing []byte
		err := conn.QueryRowContext(ctx, `SELECT record_json FROM source_withdrawals WHERE id = ?`, withdrawal.ID[:]).Scan(&existing)
		if err == nil {
			if !bytes.Equal(existing, data) {
				return wrap(CodeConflict, "withdraw source", errors.New("withdrawal ID conflicts"))
			}
			stored, err := getSourceWithdrawal(ctx, conn, withdrawal.ID)
			if err != nil || !reflect.DeepEqual(stored, withdrawal) {
				return integrity("withdraw source", "withdrawal read-back disagrees")
			}
			state, err := sourceLifecycle(ctx, conn, withdrawal.SourceID)
			if err != nil {
				return integrity("withdraw source", "source state is missing or damaged")
			}
			if state.CollectionState != mousa.CollectionWithdrawn || state.CurrentWithdrawalID == nil || *state.CurrentWithdrawalID != withdrawal.ID {
				return wrap(CodeConflict, "withdraw source", errors.New("historical withdrawal is not current"))
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return classify("withdraw source", err)
		}
		state, stateErr := sourceLifecycle(ctx, conn, withdrawal.SourceID)
		if stateErr != nil && !IsCode(stateErr, CodeNotFound) {
			return stateErr
		}
		if IsCode(stateErr, CodeNotFound) {
			state = SourceLifecycle{CollectionState: mousa.CollectionActive}
		}
		if state.CollectionState == mousa.CollectionWithdrawn {
			return wrap(CodeConflict, "withdraw source", errors.New("source is already withdrawn"))
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_withdrawals(id, source_id, occurred_at_usec, record_json) VALUES(?, ?, ?, ?)`, withdrawal.ID[:], withdrawal.SourceID[:], withdrawal.OccurredAtUsec, data); err != nil {
			return classify("withdraw source", err)
		}
		if err := store.activity.appendLog(ctx, conn, mousa.LogKindSourceWithdrawal, withdrawal.ID[:], withdrawal.SourceID[:], data); err != nil {
			return err
		}
		state.CollectionState = mousa.CollectionWithdrawn
		state.CurrentWithdrawalID = &withdrawal.ID
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state, current_withdrawal_id) VALUES(?, 'withdrawn', ?) ON CONFLICT(source_id) DO UPDATE SET collection_state = excluded.collection_state, current_withdrawal_id = excluded.current_withdrawal_id`, withdrawal.SourceID[:], withdrawal.ID[:]); err != nil {
			return classify("withdraw source", err)
		}
		stored, err := getSourceWithdrawal(ctx, conn, withdrawal.ID)
		if err != nil || !reflect.DeepEqual(stored, withdrawal) {
			return integrity("withdraw source", "withdrawal read-back disagrees")
		}
		storedState, err := sourceLifecycle(ctx, conn, withdrawal.SourceID)
		if err != nil || !reflect.DeepEqual(storedState, state) {
			return integrity("withdraw source", "state read-back disagrees")
		}
		return nil
	})
}

func getSourceWithdrawal(ctx context.Context, q queryRower, id mousa.WithdrawalID) (mousa.SourceWithdrawal, error) {
	var sourceID []byte
	var occurred int64
	var data []byte
	if err := q.QueryRowContext(ctx, `SELECT source_id, occurred_at_usec, record_json FROM source_withdrawals WHERE id = ?`, id[:]).Scan(&sourceID, &occurred, &data); err != nil {
		return mousa.SourceWithdrawal{}, readError("get source withdrawal", err)
	}
	withdrawal, err := decodeCanonical(data, mousa.DecodeSourceWithdrawal, mousa.EncodeSourceWithdrawal)
	if err != nil {
		return mousa.SourceWithdrawal{}, wrap(CodeIntegrity, "get source withdrawal", err)
	}
	if withdrawal.ID != id || !bytes.Equal(sourceID, withdrawal.SourceID[:]) || occurred != withdrawal.OccurredAtUsec {
		return mousa.SourceWithdrawal{}, integrity("get source withdrawal", "relational projection disagrees")
	}
	return withdrawal, nil
}
