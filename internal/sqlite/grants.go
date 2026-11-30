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

// A missing key denies the source; a present key with no prefixes grants
// the whole source. A nil set is used only for direct, unscoped reads.
type grantSet map[mousa.SourceID][]string

func (g grantSet) allowsSource(source mousa.SourceID) bool {
	_, granted := g[source]
	return g == nil || granted
}

func (g grantSet) allowsPath(source mousa.SourceID, path string) bool {
	prefixes := g[source]
	if len(prefixes) == 0 {
		return g.allowsSource(source)
	}
	for _, prefix := range prefixes {
		if path == prefix || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix)) {
			return true
		}
	}
	return false
}

func fullSourceGrants(sources map[mousa.SourceID]bool) grantSet {
	if sources == nil {
		return nil
	}
	grants := make(grantSet, len(sources))
	for source, granted := range sources {
		if granted {
			grants[source] = nil
		}
	}
	return grants
}

type sourceGrants struct {
	Read, Write grantSet
}

func currentGrants(ctx context.Context, q queryer, principal string) (sourceGrants, error) {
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
		return sourceGrants{}, classify("read grant events", err)
	}
	defer rows.Close()
	grants := sourceGrants{Read: make(grantSet), Write: make(grantSet)}
	for rows.Next() {
		var record, id, leaf []byte
		if err := rows.Scan(&record, &id, &leaf); err != nil {
			return sourceGrants{}, classify("scan grant event", err)
		}
		if err := checkLeaf(mousa.LogKindGrant, nil, leaf, record, nil); err != nil {
			return sourceGrants{}, wrap(CodeIntegrity, "read grant event", err)
		}
		event, err := mousa.DecodePermissionEvent[mousa.GrantEvent](record)
		if err != nil || event.Principal != principal || !validPermissionEventID(id, record) {
			return sourceGrants{}, integrity("read grant event", "invalid canonical grant event")
		}
		if event.State != mousa.EventOn {
			continue
		}
		dst := grants.Read
		if event.Direction == mousa.GrantWrite {
			dst = grants.Write
		}
		source, collection, prefix, err := mousa.ParseGrantTarget(event.Target)
		if err != nil {
			return sourceGrants{}, wrap(CodeIntegrity, "read grant target", err)
		}
		switch {
		case prefix != "":
			if prefixes, ok := dst[source]; !ok || len(prefixes) != 0 {
				dst[source] = append(prefixes, prefix)
			}
		case source != (mousa.SourceID{}):
			dst[source] = nil
		case collection != "":
			sources, err := collectionSources(ctx, q, collection)
			if err != nil {
				return sourceGrants{}, err
			}
			for _, source := range sources {
				dst[source] = nil
			}
		default:
			if err := grantAllSources(ctx, q, dst); err != nil {
				return sourceGrants{}, err
			}
		}
	}
	return grants, classify("finish reading grants", rows.Err())
}

func writableSourceGrants(ctx context.Context, conn *sql.Conn, principal string, source mousa.SourceID) (sourceGrants, error) {
	grants, err := currentGrants(ctx, conn, principal)
	if err == nil && !grants.Write.allowsSource(source) {
		err = deniedWritePath()
	}
	return grants, err
}

func deniedWritePath() error {
	return wrap(CodeAccessDenied, "write grant", errors.New("destination or record is outside the write grant"))
}

func grantAllSources(ctx context.Context, q queryer, dst grantSet) error {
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
		dst[mousa.SourceID(raw)] = nil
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
