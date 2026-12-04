package sqlite

import (
	"context"
	"errors"

	"github.com/graydeon/mousa/internal/mousa"
)

func requireSourceWritable(ctx context.Context, q queryRower, source mousa.SourceID) error {
	state, err := sourceLifecycle(ctx, q, source)
	if err != nil && !IsCode(err, CodeNotFound) {
		return err
	}
	if state.CollectionState == mousa.CollectionWithdrawn {
		return wrap(CodeAccessDenied, "write source", errors.New("source is withdrawn"))
	}
	return nil
}

// SourceLifecycle is the current source state and, when withdrawn, its record ID.
type SourceLifecycle struct {
	CollectionState     mousa.CollectionState
	CurrentWithdrawalID *mousa.WithdrawalID
}

// SourceLifecycle reads the current lifecycle without reading ingestion history.
func (store *Store) SourceLifecycle(ctx context.Context, source mousa.SourceID) (SourceLifecycle, error) {
	if store.writeConn != nil {
		return sourceLifecycle(ctx, store.writeConn, source)
	}
	return sourceLifecycle(ctx, store.db, source)
}

func sourceLifecycle(ctx context.Context, q queryRower, source mousa.SourceID) (SourceLifecycle, error) {
	var state SourceLifecycle
	var withdrawal []byte
	if err := q.QueryRowContext(ctx, `SELECT collection_state, current_withdrawal_id FROM source_ingest_state WHERE source_id = ?`, source[:]).Scan(&state.CollectionState, &withdrawal); err != nil {
		return SourceLifecycle{}, readError("get source lifecycle", err)
	}
	if state.CollectionState == mousa.CollectionActive && withdrawal == nil {
		return state, nil
	}
	if state.CollectionState != mousa.CollectionWithdrawn || len(withdrawal) != len(mousa.WithdrawalID{}) {
		return SourceLifecycle{}, integrity("get source lifecycle", "invalid withdrawal projection")
	}
	id := mousa.WithdrawalID(withdrawal)
	record, err := getSourceWithdrawal(ctx, q, id)
	if err != nil {
		return SourceLifecycle{}, lexicalStructuralError("get source lifecycle", err)
	}
	if record.SourceID != source {
		return SourceLifecycle{}, integrity("get source lifecycle", "withdrawal belongs to another source")
	}
	state.CurrentWithdrawalID = &id
	return state, nil
}
