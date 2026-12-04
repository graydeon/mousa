package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// SetGrants records the requested changes as one transaction. Principal IDs
// are local names; the daemon still requires a matching credential.
func (store *Store) SetGrants(ctx context.Context, events []mousa.GrantEvent) error {
	return store.writeImmediate(ctx, "change grants", func(conn *sql.Conn) error {
		return appendGrants(ctx, conn, events, "cli", store.activity)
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
		return appendGrants(ctx, conn, events, "cli", store.activity)
	})
}

func appendGrants(ctx context.Context, conn *sql.Conn, events []mousa.GrantEvent, actor string, activity Activity) error {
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
		if err := appendPermissionEvent(ctx, conn, "grant_events", mousa.LogKindGrant, data, activity); err != nil {
			return err
		}
	}
	return nil
}

func appendPermissionEvent(ctx context.Context, conn *sql.Conn, table, kind string, data []byte, activity Activity) error {
	id := sha256.Sum256(data)
	if _, err := conn.ExecContext(ctx, `INSERT INTO `+table+`(id, record_json) VALUES(?, ?)`, id[:], data); err != nil {
		return classify("record "+kind, err)
	}
	return activity.appendLog(ctx, conn, kind, id[:], nil, data)
}

func appendCollectionMember(ctx context.Context, conn *sql.Conn, name string, id mousa.SourceID, state mousa.EventState, actor string, activity Activity) error {
	data, err := mousa.EncodePermissionEvent(mousa.CollectionMemberEvent{
		Actor: actor, Collection: name, OccurredAtUsec: time.Now().UnixMicro(), SourceID: id, State: state,
	})
	if err != nil {
		return wrap(CodeInvalidRecord, "change collection", err)
	}
	return appendPermissionEvent(ctx, conn, "collection_member_events", mousa.LogKindCollectionMember, data, activity)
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
	Read, Write               grantSet
	ReadTargets, WriteTargets []string
	Seq                       uint64
}

func currentGrants(ctx context.Context, q queryer, principal string) (sourceGrants, error) {
	return grantsAt(ctx, q, principal, math.MaxInt64)
}

func grantsAt(ctx context.Context, q queryer, principal string, asOf uint64) (sourceGrants, error) {
	// Log order, not wall-clock order, determines the latest state.
	rows, err := q.QueryContext(ctx, `
		WITH heads AS (
			SELECT max(l.seq) AS seq
			FROM grant_events g JOIN log l ON l.kind = 'grant' AND l.record_id = g.id
			WHERE g.principal = ? AND l.seq <= ? GROUP BY g.direction, g.target
		)
		SELECT g.record_json, l.record_id, l.leaf_hash, l.seq
		FROM heads h JOIN log l ON l.seq = h.seq JOIN grant_events g ON g.id = l.record_id
		ORDER BY g.target`, principal, asOf)
	if err != nil {
		return sourceGrants{}, classify("read grant events", err)
	}
	defer rows.Close()
	grants := sourceGrants{Read: make(grantSet), Write: make(grantSet)}
	for rows.Next() {
		var record, id, leaf []byte
		var seq uint64
		if err := rows.Scan(&record, &id, &leaf, &seq); err != nil {
			return sourceGrants{}, classify("scan grant event", err)
		}
		if err := checkLeaf(mousa.LogKindGrant, nil, leaf, record, nil); err != nil {
			return sourceGrants{}, wrap(CodeIntegrity, "read grant event", err)
		}
		event, err := mousa.DecodePermissionEvent[mousa.GrantEvent](record)
		if err != nil || event.Principal != principal || !validPermissionEventID(id, record) {
			return sourceGrants{}, integrity("read grant event", "invalid canonical grant event")
		}
		grants.Seq = max(grants.Seq, seq)
		if event.State != mousa.EventOn {
			continue
		}
		dst := grants.Read
		if event.Direction == mousa.GrantWrite {
			dst = grants.Write
			grants.WriteTargets = append(grants.WriteTargets, event.Target)
		} else {
			grants.ReadTargets = append(grants.ReadTargets, event.Target)
		}
		source, collection, prefix, err := mousa.ParseGrantTarget(event.Target)
		if err != nil {
			return sourceGrants{}, wrap(CodeIntegrity, "read grant target", err)
		}
		switch {
		case prefix != "":
			if prefixes, ok := dst[source]; !ok || len(prefixes) != 0 {
				if !slices.Contains(prefixes, prefix) {
					dst[source] = append(prefixes, prefix)
				}
			}
		case source != (mousa.SourceID{}):
			dst[source] = nil
		case collection != "":
			sources, err := grantCollectionSources(ctx, q, collection, asOf)
			if err != nil {
				return sourceGrants{}, err
			}
			for _, source := range sources {
				dst[source] = nil
			}
		default:
			if err := grantAllSources(ctx, q, dst, asOf); err != nil {
				return sourceGrants{}, err
			}
		}
	}
	return grants, classify("finish reading grants", rows.Err())
}

func (g grantSet) coverage(scope []mousa.SourceID) map[string]mousa.GrantCoverage {
	sources := make(map[string]mousa.GrantCoverage)
	for source, prefixes := range g {
		if scope == nil || slices.Contains(scope, source) {
			sources[source.String()] = slices.Sorted(slices.Values(prefixes))
		}
	}
	return sources
}

type AgentGrants struct {
	ID       string       `json:"id"`
	GrantSeq uint64       `json:"grant_seq"`
	Read     GrantSummary `json:"read"`
	Write    GrantSummary `json:"write"`
}

type GrantSummary struct {
	Targets []string                       `json:"targets"`
	Sources map[string]mousa.GrantCoverage `json:"sources"`
}

func (store *Store) AgentGrants(ctx context.Context, principal string) (AgentGrants, error) {
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AgentGrants{}, classify("begin agent show", err)
	}
	defer tx.Rollback()
	grants, err := currentGrants(ctx, tx, principal)
	if err != nil {
		return AgentGrants{}, err
	}
	return AgentGrants{
		ID: principal, GrantSeq: grants.Seq,
		Read:  GrantSummary{Targets: append([]string{}, grants.ReadTargets...), Sources: grants.Read.coverage(nil)},
		Write: GrantSummary{Targets: append([]string{}, grants.WriteTargets...), Sources: grants.Write.coverage(nil)},
	}, classify("finish agent show", tx.Commit())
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

func grantAllSources(ctx context.Context, q queryer, dst grantSet, asOf uint64) error {
	statement := `SELECT id FROM sources`
	var args []any
	if asOf != math.MaxInt64 {
		statement += ` WHERE EXISTS (SELECT 1 FROM log l WHERE l.source_id = sources.id AND l.seq <= ?)`
		args = append(args, asOf)
	}
	rows, err := q.QueryContext(ctx, statement, args...)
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

func grantCollectionSources(ctx context.Context, q queryer, collection string, asOf uint64) ([]mousa.SourceID, error) {
	if asOf == math.MaxInt64 {
		return collectionSources(ctx, q, collection)
	}
	rows, err := q.QueryContext(ctx, `
		SELECT l.record_id, l.leaf_hash, m.record_json
		FROM log l LEFT JOIN collection_member_events m ON m.id = l.record_id
		WHERE l.kind = 'collection_member' AND l.seq <= ? ORDER BY l.seq`, asOf)
	if err != nil {
		return nil, classify("read historical collection membership", err)
	}
	defer rows.Close()
	members := make(map[mousa.SourceID]bool)
	for rows.Next() {
		var id, leaf, record []byte
		if err := rows.Scan(&id, &leaf, &record); err != nil {
			return nil, classify("scan historical collection member", err)
		}
		event, err := mousa.DecodePermissionEvent[mousa.CollectionMemberEvent](record)
		if err != nil || !validPermissionEventID(id, record) || checkLeaf(mousa.LogKindCollectionMember, nil, leaf, record, nil) != nil {
			return nil, integrity("read historical collection membership", "invalid or missing collection member event")
		}
		if event.Collection == collection {
			if event.State == mousa.EventOn {
				members[event.SourceID] = true
			} else {
				delete(members, event.SourceID)
			}
		}
	}
	return slices.Collect(maps.Keys(members)), classify("finish historical collection membership", rows.Err())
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
