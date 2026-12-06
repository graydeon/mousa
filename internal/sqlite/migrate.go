package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// Keep the historical attribution defaults for schema 11. Neither ALTER
// rewrites any canonical record.
const legacyActivitySQL = `
ALTER TABLE log ADD COLUMN change_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE log ADD COLUMN change_at_usec INTEGER NOT NULL DEFAULT 0;
ALTER TABLE log ADD COLUMN change_why TEXT NOT NULL DEFAULT '';
`

// Migrate upgrades an offline schema-11 or schema-12 store in one transaction.
// It reports the number of legacy citation segment references with no local
// item target. It never deletes an external file or creates a missing store.
func Migrate(ctx context.Context, path string, activity Activity) (int, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return 0, wrap(CodeInternal, "resolve database path", err)
	}
	if _, err := os.Stat(absolute); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, wrap(CodeNotFound, "migrate store", errors.New("store does not exist"))
		}
		return 0, wrap(CodeInternal, "stat database", err)
	}
	preflight, err := connect(ctx, absolute, true)
	if err != nil {
		return 0, err
	}
	id, version, err := storeHeader(ctx, preflight)
	if closeErr := preflight.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, err
	}
	if err := migratable(id, version); err != nil {
		return 0, err
	}
	if version == schemaVersion {
		return 0, nil
	}
	db, err := openPool(ctx, absolute, url.Values{"mode": {"rw"}}, 1)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, startupError("acquire migration connection", err)
	}
	defer conn.Close()
	// Keep local_items.activation_seq referencing log while replacing that
	// table. Validate all foreign keys before committing the rebuilt schema.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF; PRAGMA legacy_alter_table = ON`); err != nil {
		return 0, startupError("prepare log migration", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return 0, startupError("begin migration", err)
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
		return 0, err
	}
	if err := migratable(id, version); err != nil {
		return 0, err
	}
	if version == schemaVersion {
		return 0, nil
	}
	if err := checkLegacyStage(ctx, absolute+".stage"); err != nil {
		return 0, err
	}
	// No unknown triggers or views may follow the rebuilt log.
	var extras int
	if err := conn.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_schema WHERE type IN ('trigger','view')`).Scan(&extras); err != nil {
		return 0, startupError("inspect migration objects", err)
	}
	if extras != 0 {
		return 0, integrity("migrate store", "store contains triggers or views")
	}
	if version == 11 {
		if _, err := conn.ExecContext(ctx, legacyActivitySQL); err != nil {
			return 0, startupError("add legacy activity columns", err)
		}
	}
	for _, statement := range []string{
		`ALTER TABLE local_items ADD COLUMN ` + activationColumn,
		`ALTER TABLE observations ADD COLUMN ` + originTimeColumn,
		noteItemCitationsSQL,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return 0, startupError("add retained migration projections", err)
		}
	}
	if err := backfillActivationDates(ctx, conn); err != nil {
		return 0, err
	}
	if err := backfillOriginTimes(ctx, conn); err != nil {
		return 0, err
	}
	unresolved, err := backfillItemCitations(ctx, conn)
	if err != nil {
		return 0, err
	}
	denied, err := legacyDeniedSources(ctx, conn)
	if err != nil {
		return 0, err
	}
	if err := dropLegacySchema(ctx, conn); err != nil {
		return 0, err
	}
	if err := withdrawLegacyDenied(ctx, conn, denied, activity); err != nil {
		return 0, err
	}
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)`).Scan(&invalid); err != nil {
		return 0, startupError("check migration foreign keys", err)
	}
	if invalid != 0 {
		return 0, integrity("migrate store", "foreign key check failed")
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return 0, startupError("stamp migration", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return 0, startupError("commit migration", err)
	}
	committed = true
	return unresolved, nil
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
	case id == applicationID && version >= 7 && version < 11:
		return wrap(CodeIncompatibleSchema, "migrate store",
			fmt.Errorf("schema version %d: first migrate to schema 12 with the previous binary (commit 5534521), then retry", version))
	case id == applicationID && version > schemaVersion:
		return wrap(CodeIncompatibleSchema, "migrate store", fmt.Errorf("schema version %d is newer than this binary's %d", version, schemaVersion))
	case id == applicationID || id == preReworkApplicationID:
		return wrap(CodeIncompatibleSchema, "migrate store", errResyncRequired)
	default:
		return wrap(CodeIncompatibleSchema, "migrate store", fmt.Errorf("not a Mousa store (SQLite application ID %d)", id))
	}
}

func checkLegacyStage(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return wrap(CodeInternal, "stat old request stage", err)
	}
	stage, err := connect(ctx, path, true)
	if err != nil {
		return err
	}
	defer stage.Close()
	var hasTable, pending bool
	if err := stage.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name = 'staged' AND type = 'table')`).Scan(&hasTable); err != nil {
		return startupError("inspect old request stage", err)
	}
	if hasTable {
		if err := stage.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM staged)`).Scan(&pending); err != nil {
			return startupError("check old request stage", err)
		}
	}
	if pending {
		return wrap(CodeConflict, "migrate store", errors.New("old request stage has pending rows; recover and stop the previous binary before migrating"))
	}
	return nil
}

func legacyDeniedSources(ctx context.Context, conn *sql.Conn) ([]mousa.SourceID, error) {
	const op = "migrate source visibility"
	rows, err := conn.QueryContext(ctx, `SELECT s.id, st.collection_state, st.current_withdrawal_id
		FROM sources s LEFT JOIN source_ingest_state st ON st.source_id = s.id ORDER BY s.id`)
	if err != nil {
		return nil, startupError(op, err)
	}
	defer rows.Close()
	var denied []mousa.SourceID
	for rows.Next() {
		var raw, withdrawal []byte
		var state sql.NullString
		if err := rows.Scan(&raw, &state, &withdrawal); err != nil {
			return nil, startupError(op, err)
		}
		if len(raw) != len(mousa.SourceID{}) {
			return nil, integrity(op, "invalid source ID")
		}
		id := mousa.SourceID(raw)
		if state.String == "withdrawn" {
			if len(withdrawal) != len(mousa.WithdrawalID{}) {
				return nil, integrity(op, "withdrawn source has no withdrawal")
			}
			record, err := getSourceWithdrawal(ctx, conn, mousa.WithdrawalID(withdrawal))
			if err != nil {
				return nil, err
			}
			if record.SourceID != id {
				return nil, integrity(op, "withdrawal belongs to another source")
			}
			continue
		}
		event, err := currentAccessEvent(ctx, conn, id)
		if err != nil {
			return nil, err
		}
		if event == nil || event.Access != mousa.SourceAccessAllow {
			denied = append(denied, id)
		}
	}
	return denied, classify(op, rows.Err())
}

func dropLegacySchema(ctx context.Context, conn *sql.Conn) error {
	scopes, err := lexicalScopes(ctx, conn, nil)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		var disagreeing bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+scope.table()+` AS shard LEFT JOIN segment_lexical_rows AS r ON r.rowid = shard.rowid WHERE r.scope_id IS NOT ?) OR EXISTS(SELECT 1 FROM segment_lexical_rows AS r LEFT JOIN `+scope.table()+` AS shard ON shard.rowid = r.rowid LEFT JOIN segment_lexical_fts AS old ON old.rowid = r.rowid WHERE r.scope_id = ? AND (shard.text IS NULL OR old.text IS NULL OR CAST(shard.text AS BLOB) <> CAST(old.text AS BLOB)))`, scope.id, scope.id).Scan(&disagreeing); err != nil {
			return startupError("check legacy lexical shard", err)
		}
		if disagreeing {
			return integrity("migrate store", "lexical shard disagrees with global index")
		}
	}
	var unmapped bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM segment_lexical_fts AS old LEFT JOIN segment_lexical_rows AS r ON r.rowid = old.rowid WHERE r.rowid IS NULL)`).Scan(&unmapped); err != nil {
		return startupError("check legacy lexical text", err)
	}
	if unmapped {
		return integrity("migrate store", "global lexical text has no relation row")
	}
	_, err = conn.ExecContext(ctx, `DROP TABLE segment_lexical_fts;
		ALTER TABLE log RENAME TO log_old;
		DROP INDEX log_source_kind_seq_idx;
		DROP INDEX log_source_seq_idx;`+logSQL+`
		UPDATE log_migration_tail SET seq = (SELECT coalesce(max(seq), 0) FROM log_old);
		INSERT INTO log(seq, kind, record_id, source_id, leaf_hash, change_agent, change_at_usec, change_why)
			SELECT seq, kind, record_id, source_id, leaf_hash, change_agent, change_at_usec, change_why
			FROM log_old WHERE kind IN ('item_change','source_withdrawal','note','path_move') ORDER BY seq;
		DROP TABLE log_old;
		ALTER TABLE source_ingest_state DROP COLUMN checkpoint;
		ALTER TABLE source_ingest_state DROP COLUMN high_sequence;
		ALTER TABLE source_ingest_state DROP COLUMN last_observation_id;
		ALTER TABLE source_ingest_state DROP COLUMN last_captured_at_usec;
		DROP TABLE note_citations;
		DROP TABLE trail_segments;
		DROP TABLE trail_sources;
		DROP TABLE trails;
		DROP TABLE request_outcomes;
		DROP TABLE request_admissions;
		DROP TABLE segment_history;
		DROP TABLE source_history_events;
		DROP TABLE ingest_gaps;
		DROP TABLE ingest_receipts;
		DROP TABLE access_events;
		DROP TABLE grant_events;
		DROP TABLE collection_member_events;
		DROP TABLE store_identity;
	`)
	return startupError("remove old schema", err)
}

func withdrawLegacyDenied(ctx context.Context, conn *sql.Conn, sources []mousa.SourceID, activity Activity) error {
	const op = "withdraw legacy denied source"
	for _, source := range sources {
		const externalID = "schema13-access-denied"
		id, err := mousa.NewWithdrawalID(source, externalID)
		if err != nil {
			return wrap(CodeIntegrity, op, err)
		}
		record := mousa.SourceWithdrawal{
			Schema: mousa.SourceWithdrawalSchema, ID: id, SourceID: source,
			ExternalWithdrawalID: externalID, AdapterID: "mousa-migrate", AdapterVersion: "13",
			OccurredAtUsec: time.Now().UnixMicro(),
		}
		data, err := mousa.EncodeSourceWithdrawal(record)
		if err != nil {
			return wrap(CodeIntegrity, op, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_withdrawals(id, source_id, occurred_at_usec, record_json) VALUES (?, ?, ?, ?)`,
			id[:], source[:], record.OccurredAtUsec, data); err != nil {
			return startupError(op, err)
		}
		if err := activity.appendLog(ctx, conn, "source_withdrawal", id[:], source[:], data); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state, current_withdrawal_id)
			VALUES (?, 'withdrawn', ?) ON CONFLICT(source_id) DO UPDATE SET collection_state = 'withdrawn', current_withdrawal_id = excluded.current_withdrawal_id`,
			source[:], id[:]); err != nil {
			return startupError(op, err)
		}
	}
	return nil
}
