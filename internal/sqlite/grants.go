package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// SetGrants records the requested changes as one transaction. Principal IDs
// are local names; the daemon still requires a matching credential.
func (store *Store) SetGrants(ctx context.Context, events []mousa.GrantEvent) error {
	return store.writeImmediate(ctx, "change grants", func(conn *sql.Conn) error {
		return appendGrants(ctx, conn, events, "cli")
	})
}

func (store *Store) AddAgentGrants(ctx context.Context, principal string, events []mousa.GrantEvent) error {
	return store.writeImmediate(ctx, "add agent grants", func(conn *sql.Conn) error {
		var exists bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM grant_events WHERE principal = ?)`, principal).Scan(&exists); err != nil {
			return classify("check principal grants", err)
		}
		if exists {
			return wrap(CodeConflict, "add agent", errors.New("principal ID already has grant history; choose a new ID"))
		}
		return appendGrants(ctx, conn, events, "cli")
	})
}

func appendGrants(ctx context.Context, conn *sql.Conn, events []mousa.GrantEvent, actor string) error {
	at := time.Now().UnixMicro()
	for _, event := range events {
		event.Actor, event.OccurredAtUsec = actor, at
		data, err := mousa.EncodePermissionEvent(event)
		if err != nil {
			return wrap(CodeInvalidRecord, "change grants", err)
		}
		if name, ok := strings.CutPrefix(event.Target, "collection:"); ok {
			if _, err := collectionSources(ctx, conn, name); err != nil {
				return err
			}
		}
		if err := appendPermissionEvent(ctx, conn, "grant_events", mousa.LogKindGrant, data); err != nil {
			return err
		}
	}
	return nil
}

func appendPermissionEvent(ctx context.Context, conn *sql.Conn, table, kind string, data []byte) error {
	id := sha256.Sum256(data)
	if _, err := conn.ExecContext(ctx, `INSERT INTO `+table+`(id, record_json) VALUES(?, ?)`, id[:], data); err != nil {
		return classify("record "+kind, err)
	}
	return appendLog(ctx, conn, kind, id[:], nil, data)
}

func appendCollectionMember(ctx context.Context, conn *sql.Conn, name string, id mousa.SourceID, state mousa.EventState, actor string) error {
	data, err := mousa.EncodePermissionEvent(mousa.CollectionMemberEvent{
		Actor: actor, Collection: name, OccurredAtUsec: time.Now().UnixMicro(), SourceID: id, State: state,
	})
	if err != nil {
		return wrap(CodeInvalidRecord, "change collection", err)
	}
	return appendPermissionEvent(ctx, conn, "collection_member_events", mousa.LogKindCollectionMember, data)
}

type SourceGrants struct {
	Read  map[mousa.SourceID]bool
	Write map[mousa.SourceID]bool
}

func (store *Store) CurrentGrants(ctx context.Context, principal string) (SourceGrants, error) {
	tx, err := store.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SourceGrants{}, classify("begin grant snapshot", err)
	}
	defer tx.Rollback()
	grants, err := currentGrants(ctx, tx, principal)
	if err != nil {
		return SourceGrants{}, err
	}
	return grants, classify("finish grant snapshot", tx.Commit())
}

func currentGrants(ctx context.Context, q queryer, principal string) (SourceGrants, error) {
	// Log order, not wall-clock order, determines the latest state.
	rows, err := q.QueryContext(ctx, `
		WITH heads AS (
			SELECT max(l.seq) AS seq
			FROM grant_events g JOIN log l ON l.kind = 'grant' AND l.record_id = g.id
			WHERE g.principal = ? GROUP BY g.direction, g.target
		)
		SELECT g.record_json, l.record_id, l.leaf_hash
		FROM heads h JOIN log l ON l.seq = h.seq JOIN grant_events g ON g.id = l.record_id`, principal)
	if err != nil {
		return SourceGrants{}, classify("read grant events", err)
	}
	defer rows.Close()
	grants := SourceGrants{Read: make(map[mousa.SourceID]bool), Write: make(map[mousa.SourceID]bool)}
	for rows.Next() {
		var record, id, leaf []byte
		if err := rows.Scan(&record, &id, &leaf); err != nil {
			return SourceGrants{}, classify("scan grant event", err)
		}
		if err := checkLeaf(mousa.LogKindGrant, nil, leaf, record, nil); err != nil {
			return SourceGrants{}, wrap(CodeIntegrity, "read grant event", err)
		}
		event, err := mousa.DecodePermissionEvent[mousa.GrantEvent](record)
		if err != nil || event.Principal != principal || !validPermissionEventID(id, record) {
			return SourceGrants{}, integrity("read grant event", "invalid canonical grant event")
		}
		if event.State != mousa.EventOn {
			continue
		}
		dst := grants.Read
		if event.Direction == mousa.GrantWrite {
			dst = grants.Write
		}
		source, collection, err := mousa.ParseGrantTarget(event.Target)
		if err != nil {
			return SourceGrants{}, wrap(CodeIntegrity, "read grant target", err)
		}
		switch {
		case source != (mousa.SourceID{}):
			dst[source] = true
		case collection != "":
			sources, err := collectionSources(ctx, q, collection)
			if err != nil {
				return SourceGrants{}, err
			}
			for _, source := range sources {
				dst[source] = true
			}
		default:
			if err := grantAllSources(ctx, q, dst); err != nil {
				return SourceGrants{}, err
			}
		}
	}
	return grants, classify("finish reading grants", rows.Err())
}

func grantAllSources(ctx context.Context, q queryer, dst map[mousa.SourceID]bool) error {
	rows, err := q.QueryContext(ctx, `SELECT id FROM sources`)
	if err != nil {
		return classify("read all grant sources", err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return classify("scan grant source", err)
		}
		if len(raw) != len(mousa.SourceID{}) {
			return integrity("read all grant sources", "invalid source ID")
		}
		dst[mousa.SourceID(raw)] = true
	}
	return classify("finish reading grant sources", rows.Err())
}

func validPermissionEventID(id, record []byte) bool {
	want := sha256.Sum256(record)
	return bytes.Equal(id, want[:])
}

type collectionMember struct {
	name   string
	source mousa.SourceID
}

func verifyCollectionMembers(ctx context.Context, q queryer, want map[collectionMember]bool) error {
	sets, err := readCollections(ctx, q, "")
	if err != nil {
		return err
	}
	got := make(map[collectionMember]bool)
	for _, set := range sets {
		for _, source := range set.Sources {
			got[collectionMember{set.Name, source}] = true
		}
	}
	if !maps.Equal(got, want) {
		return integrity("verify collections", "membership disagrees with log")
	}
	return nil
}
