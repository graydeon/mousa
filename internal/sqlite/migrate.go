package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/graydeon/mousa/internal/mousa"
)

// legacyActivationBackfillSQL projects only schema-9 activations proven by a
// committed served document outcome at the next log sequence. Offline records
// and unproven rows stay NULL rather than acquiring a guessed date.
const legacyActivationBackfillSQL = `WITH latest AS MATERIALIZED (
  SELECT i.source_id, json_extract(CAST(i.record_json AS TEXT), '$.item_id') AS item_id, max(l.seq) AS seq
  FROM item_changes i JOIN log l ON l.kind = 'item_change' AND l.record_id = i.id
  GROUP BY i.source_id, item_id
)
UPDATE local_items AS li SET activation_seq = head.seq
FROM latest head
JOIN log cl ON cl.seq = head.seq
JOIN item_changes c ON c.id = cl.record_id
JOIN log ol ON ol.seq = head.seq + 1 AND ol.kind = 'request_outcome'
JOIN request_outcomes o ON o.id = ol.record_id
JOIN request_admissions a ON a.id = ol.record_id
WHERE li.source_id = head.source_id AND li.item_id = head.item_id AND li.active = 1
  AND json_extract(CAST(c.record_json AS TEXT), '$.schema') = 'mousa.item_change.v1'
  AND json_extract(CAST(c.record_json AS TEXT), '$.current') = lower(hex(li.representation_id))
  AND json_extract(CAST(o.record_json AS TEXT), '$.state') = 'committed'
  AND json_extract(CAST(o.record_json AS TEXT), '$.evidence.item_change_id') = lower(hex(c.id))
  AND json_extract(CAST(a.record_json AS TEXT), '$.operation') = 'document'
  AND json_extract(CAST(o.record_json AS TEXT), '$.finished_at_usec') > json_extract(CAST(a.record_json AS TEXT), '$.received_at_usec')`

// Migrate upgrades a schema-7 through schema-11 store to the current schema in
// place. The whole migration is one immediate transaction: the header still
// names its old version on any failure, so a partial upgrade is impossible. A
// store at the current version is a no-op; any older Mousa store keeps the
// re-sync refusal; a missing file is never created. An upgrade from before
// schema 11 requires non-nil grants, which may be empty for an offline store.
func Migrate(ctx context.Context, path string, grants []mousa.GrantEvent, activity Activity) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return wrap(CodeInternal, "resolve database path", err)
	}
	if _, err := os.Stat(absolute); errors.Is(err, os.ErrNotExist) {
		return wrap(CodeNotFound, "migrate store", errors.New("store does not exist"))
	} else if err != nil {
		return wrap(CodeInternal, "stat database", err)
	}
	// Read-only preflight: check application ID, version and grant import
	// before the file is opened writable at all.
	preflight, err := connect(ctx, absolute, true)
	if err != nil {
		return err
	}
	id, version, err := storeHeader(ctx, preflight)
	if closeErr := preflight.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := migratable(id, version); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	if version < 11 && grants == nil {
		return wrap(CodeInvalidRecord, "migrate store", errors.New("migration requires --principals FILE, or --offline for a store without principals"))
	}
	db, err := connect(ctx, absolute, false)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return startupError("acquire migration connection", err)
	}
	defer conn.Close()
	// Keep local_items.activation_seq referencing log while replacing that
	// table. Validate all foreign keys before committing the rebuilt schema.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF; PRAGMA legacy_alter_table = ON`); err != nil {
		return startupError("prepare log migration", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return startupError("begin migration", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()
	// A competing migration cannot pass this recheck: whoever lost the begin
	// sees the finished header and stops before the DDL.
	id, version, err = storeHeader(ctx, conn)
	if err != nil {
		return err
	}
	if err := migratable(id, version); err != nil {
		return err
	}
	if _, err := getStoreID(ctx, conn); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	// No unknown triggers or views may follow the rebuilt log.
	var extras int
	if err := conn.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_schema WHERE type IN ('trigger','view')`).Scan(&extras); err != nil {
		return startupError("inspect migration objects", err)
	}
	if extras != 0 {
		return integrity("migrate store", "store contains triggers or views")
	}
	// Schema 8 already carries paths; schema 7 needs its path backfill.
	statements := []string{}
	if version < 9 {
		if version == 7 {
			statements = append(statements,
				`ALTER TABLE local_items ADD COLUMN path TEXT NOT NULL DEFAULT ''`,
				`UPDATE local_items SET path = CASE
					WHEN EXISTS (SELECT 1 FROM notes n
						WHERE n.source_id = local_items.source_id AND n.item_id = local_items.item_id)
					THEN 'unsorted' ELSE item_id END`)
		}
		if version == 7 {
			statements = append(statements, pathsSQL)
		}
		statements = append(statements, historySQL)
	}
	if version < 11 {
		statements = append(statements,
			`ALTER TABLE log RENAME TO log_old`,
			`DROP INDEX log_source_kind_seq_idx`,
			`DROP INDEX log_source_seq_idx`,
			logSQL,
			`INSERT INTO log SELECT * FROM log_old ORDER BY seq`,
			`DROP TABLE log_old`,
			grantsSQL)
	}
	if version < 10 {
		statements = append(statements,
			`ALTER TABLE local_items ADD COLUMN activation_seq INTEGER REFERENCES log(seq) CHECK (activation_seq IS NULL OR (activation_seq > 0 AND active = 1))`,
			legacyActivationBackfillSQL)
	}
	statements = append(statements, activitySQL)
	for _, statement := range statements {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return startupError("migrate store", err)
		}
	}
	if version < 11 {
		sets, err := readCollections(ctx, conn, "")
		if err != nil {
			return err
		}
		for _, set := range sets {
			for _, id := range set.Sources {
				if err := appendCollectionMember(ctx, conn, set.Name, id, mousa.EventOn, "migration", activity); err != nil {
					return err
				}
			}
		}
		if err := appendGrants(ctx, conn, grants, "migration", activity); err != nil {
			return err
		}
	}
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)`).Scan(&invalid); err != nil {
		return startupError("check migration foreign keys", err)
	}
	if invalid != 0 {
		return integrity("migrate store", "foreign key check failed")
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return startupError("stamp migration", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return startupError("commit migration", err)
	}
	committed = true
	return conn.Close()
}

// migratable accepts the current version as a no-op and every migratable
// version for upgrade; every other header gets the same refusal an open
// would give.
func migratable(id, version int) error {
	switch {
	case id == applicationID && version == schemaVersion:
		return nil
	case id == applicationID && version >= migratableVersion && version < schemaVersion:
		return nil
	case id == applicationID && version > schemaVersion:
		return wrap(CodeIncompatibleSchema, "migrate store", fmt.Errorf("schema version %d is newer than this binary's %d", version, schemaVersion))
	case id == applicationID || id == preReworkApplicationID:
		return wrap(CodeIncompatibleSchema, "migrate store", errResyncRequired)
	default:
		return wrap(CodeIncompatibleSchema, "migrate store", fmt.Errorf("not a Mousa store (SQLite application ID %d)", id))
	}
}
