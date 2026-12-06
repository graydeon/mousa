package sqlite

import (
	"context"
	"database/sql"

	"github.com/graydeon/mousa/internal/mousa"
)

type RecheckResult struct {
	ID        mousa.SHA256 `json:"id"`
	AsOf      uint64       `json:"as_of,omitempty"`
	Status    string       `json:"status"`
	Citations []string     `json:"citations,omitempty"`
}

func (store *Store) RecheckNote(ctx context.Context, source mousa.SourceID, id mousa.SHA256) (RecheckResult, error) {
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RecheckResult{}, classify("begin recheck", err)
	}
	defer tx.Rollback()
	result := RecheckResult{ID: id}
	if err := tx.QueryRowContext(ctx, logIndexSQL).Scan(&result.AsOf); err != nil {
		return RecheckResult{}, classify("read recheck index", err)
	}
	decision, err := currentSourceDecision(ctx, tx, source)
	if err != nil {
		return RecheckResult{}, err
	}
	if decision.Outcome != "allow" {
		return RecheckResult{}, readError("recheck note", sql.ErrNoRows)
	}
	var item string
	if err := tx.QueryRowContext(ctx, `SELECT item_id FROM notes WHERE source_id = ? AND id = ?`,
		source[:], id[:]).Scan(&item); err != nil {
		return RecheckResult{}, readError("recheck note", err)
	}
	note, _, err := getNote(ctx, tx, source, item)
	if err != nil {
		return RecheckResult{}, err
	}
	if note.ID != id {
		return RecheckResult{}, integrity("recheck note", "lookup and record disagree")
	}
	result.Citations, err = noteItemCitations(ctx, tx, id)
	if err != nil {
		return RecheckResult{}, err
	}
	result.Status = "unsourced"
	if len(result.Citations) != 0 {
		result.Status = "cited"
	}
	if err := tx.Commit(); err != nil {
		return RecheckResult{}, classify("finish recheck", err)
	}
	return result, nil
}
