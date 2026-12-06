package sqlite

import (
	"context"

	"github.com/graydeon/mousa/internal/mousa"
)

// ItemState is one note or document item as it stands now.
type ItemState struct {
	SourceID   mousa.SourceID
	Source     string // external source ID
	ItemID     string
	NoteID     string // empty for a document item
	Path       string
	Active     bool
	Superseded bool
	Withdrawn  bool // the whole source is withdrawn from retrieval
}

// ItemStates lists every note and document item, live or not, in source and
// item order.
func (store *Store) ItemStates(ctx context.Context) ([]ItemState, error) {
	rows, err := store.reader().QueryContext(ctx, `SELECT li.source_id,
			json_extract(CAST(s.record_json AS TEXT), '$.external_source_id'),
			li.item_id, COALESCE(lower(hex(n.id)), ''), li.path, li.active,
			EXISTS(SELECT 1 FROM note_supersessions ns WHERE ns.target_id = n.id),
			EXISTS(SELECT 1 FROM source_withdrawals w WHERE w.source_id = li.source_id)
		FROM local_items li JOIN sources s ON s.id = li.source_id
		LEFT JOIN notes n ON n.source_id = li.source_id AND n.item_id = li.item_id
		ORDER BY li.source_id, li.item_id`)
	if err != nil {
		return nil, classify("read item states", err)
	}
	defer rows.Close()
	states := []ItemState{}
	for rows.Next() {
		var state ItemState
		var source []byte
		if err := rows.Scan(&source, &state.Source, &state.ItemID, &state.NoteID, &state.Path, &state.Active, &state.Superseded, &state.Withdrawn); err != nil {
			return nil, classify("scan item state", err)
		}
		if len(source) != len(state.SourceID) {
			return nil, integrity("read item states", "invalid source ID")
		}
		state.SourceID = mousa.SourceID(source)
		states = append(states, state)
	}
	return states, classify("read item states", rows.Err())
}
