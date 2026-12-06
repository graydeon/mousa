package sqlite

import (
	"bytes"
	"context"
	"fmt"

	"github.com/graydeon/mousa/internal/mousa"
)

// currentAccessEvent reads every access-event leaf of the source in log order, checks each
// leaf against its event, that event times strictly increase, and that the source has exactly
// one event row per leaf. It returns the last event. An edited, reordered or unpaired event or
// leaf is refused on every read, not only at open.
func currentAccessEvent(ctx context.Context, q queryer, sourceID mousa.SourceID) (*mousa.AccessEvent, error) {
	type accessLeaf struct{ recordID, hash []byte }
	rows, err := q.QueryContext(ctx, `SELECT record_id, leaf_hash FROM log WHERE source_id = ? AND kind = 'access_event' ORDER BY seq`, sourceID[:])
	if err != nil {
		return nil, classify("get source access", err)
	}
	var leaves []accessLeaf
	for rows.Next() {
		var leaf accessLeaf
		if err := rows.Scan(&leaf.recordID, &leaf.hash); err != nil {
			rows.Close()
			return nil, classify("get source access", err)
		}
		leaves = append(leaves, leaf)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, classify("get source access", err)
	}
	if err := rows.Close(); err != nil {
		return nil, classify("get source access", err)
	}
	var events int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM access_events WHERE source_id = ?`, sourceID[:]).Scan(&events); err != nil {
		return nil, classify("get source access", err)
	}
	if events != len(leaves) {
		return nil, integrity("get source access", fmt.Sprintf("%d access events but %d leaves", events, len(leaves)))
	}
	var latest *mousa.AccessEvent
	for _, leaf := range leaves {
		if len(leaf.recordID) != len(mousa.AccessEventID{}) {
			return nil, integrity("get source access", "invalid access event ID")
		}
		event, data, err := getAccessEvent(ctx, q, mousa.AccessEventID(leaf.recordID))
		if IsCode(err, CodeNotFound) {
			return nil, integrity("get source access", "access event leaf names a missing record")
		}
		if err != nil {
			return nil, err
		}
		if err := checkLeaf(mousa.LogKindAccessEvent, sourceID[:], leaf.hash, data, event.SourceID[:]); err != nil {
			return nil, integrity("get source access", err.Error())
		}
		if latest != nil && event.OccurredAtUsec <= latest.OccurredAtUsec {
			return nil, integrity("get source access", "access event times do not increase in log order")
		}
		latest = &event
	}
	return latest, nil
}

func getAccessEvent(ctx context.Context, q queryRower, id mousa.AccessEventID) (mousa.AccessEvent, []byte, error) {
	var sourceID, data []byte
	var access string
	var occurred int64
	if err := q.QueryRowContext(ctx, `SELECT source_id, access, occurred_at_usec, record_json FROM access_events WHERE id = ?`, id[:]).Scan(&sourceID, &access, &occurred, &data); err != nil {
		return mousa.AccessEvent{}, nil, readError("get access event", err)
	}
	event, err := decodeCanonical(data, mousa.DecodeAccessEvent, mousa.EncodeAccessEvent)
	if err != nil {
		return mousa.AccessEvent{}, nil, wrap(CodeIntegrity, "get access event", err)
	}
	if event.ID != id || !bytes.Equal(sourceID, event.SourceID[:]) || access != string(event.Access) || occurred != event.OccurredAtUsec {
		return mousa.AccessEvent{}, nil, integrity("get access event", "relational projection disagrees with record")
	}
	return event, data, nil
}
