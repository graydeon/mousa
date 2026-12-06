package sqlite

import (
	"context"
	"database/sql"

	"github.com/graydeon/mousa/internal/mousa"
)

// indexedSegmentText reads one segment's verified indexed text. The lexical row is the
// released-text source for retrieval, so an active item without its index rows is an
// integrity condition instead of a silent omission.
func indexedSegmentText(ctx context.Context, q queryer, segment mousa.Segment) (string, error) {
	var rowID, scopeID int64
	err := q.QueryRowContext(ctx, `SELECT rowid, scope_id FROM segment_lexical_rows WHERE segment_id = ?`, segment.ID[:]).Scan(&rowID, &scopeID)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", integrity("indexed segment text", "active segment has no lexical row")
		}
		return "", classify("indexed segment text", err)
	}
	if scopeID <= 0 {
		return "", integrity("indexed segment text", "invalid lexical scope ID")
	}
	var text string
	if err := q.QueryRowContext(ctx, `SELECT text FROM `+(lexicalScope{id: scopeID}).table()+` WHERE rowid = ?`, rowID).Scan(&text); err != nil {
		if err == sql.ErrNoRows {
			return "", integrity("indexed segment text", "active segment has no lexical row")
		}
		return "", classify("indexed segment text", err)
	}
	if err := verifyLexicalPayload(segment, []byte(text), segment.ContentSHA256[:]); err != nil {
		return "", err
	}
	return text, nil
}
