package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

func (store *Store) ApplyItemIngest(ctx context.Context, source mousa.Source, observation mousa.Observation, artifact mousa.Artifact, originTime *int64) error {
	if err := store.requireWritable("ingest item"); err != nil {
		return err
	}
	if observation.SourceID != source.ID || artifact.ObservationID != observation.ID || (observation.Schema == mousa.ObservationSchemaV2) != (originTime != nil) || (originTime != nil && *originTime <= 0) {
		return wrap(CodeInvalidRecord, "ingest item", errors.New("invalid item lineage or origin time"))
	}
	return store.writeImmediate(ctx, "ingest item", func(conn *sql.Conn) error {
		if store.noteWrite {
			if err := requireSourceWritable(ctx, conn, source.ID); err != nil {
				return err
			}
		} else if err := requireDocumentSource(ctx, conn, source.ID); err != nil {
			return err
		}
		scoped := *store
		scoped.writeConn = conn
		if err := scoped.PutSource(ctx, source); err != nil {
			return err
		}
		if err := scoped.PutObservation(ctx, observation); err != nil {
			return err
		}
		if originTime != nil {
			// Only the item's current text keeps its time. Earlier text that
			// comes back is a change and takes the time it came back with.
			itemID := strings.TrimPrefix(observation.ExternalObservationID, "item/")
			if at := strings.LastIndexByte(itemID, '@'); at >= 0 {
				itemID = itemID[:at]
			}
			result, err := conn.ExecContext(ctx, `UPDATE observations SET origin_time_usec = ?1 WHERE id = ?2 AND (
				origin_time_usec IS NULL OR origin_time_usec = ?1 OR EXISTS (
					SELECT 1 FROM local_items li
					JOIN representation_inputs ri ON ri.representation_id = li.representation_id
					JOIN artifacts a ON a.id = ri.artifact_id
					WHERE li.source_id = ?3 AND li.item_id = ?4 AND a.observation_id <> ?2))`,
				*originTime, observation.ID[:], source.ID[:], itemID)
			if err != nil {
				return classify("write item origin time", err)
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return classify("write item origin time", err)
			}
			if changed != 1 {
				return wrap(CodeConflict, "ingest item", errors.New("origin time conflicts with accepted item"))
			}
		}
		if err := scoped.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state) VALUES(?, 'active') ON CONFLICT(source_id) DO NOTHING`, source.ID[:]); err != nil {
			return classify("initialize source state", err)
		}
		return nil
	})
}

func (store *Store) ItemOriginTime(ctx context.Context, id mousa.ObservationID) (int64, error) {
	if store.writeConn != nil {
		return legacyItemOrigin(ctx, store.writeConn, id)
	}
	return legacyItemOrigin(ctx, store.db, id)
}

func legacyItemOrigin(ctx context.Context, q queryRower, id mousa.ObservationID) (int64, error) {
	var at sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT origin_time_usec FROM observations WHERE id = ?`, id[:]).Scan(&at); err != nil {
		return 0, readError("get item origin time", err)
	}
	if !at.Valid {
		return 0, readError("get item origin time", sql.ErrNoRows)
	}
	if at.Int64 <= 0 {
		return 0, integrity("get item origin time", "invalid origin time")
	}
	return at.Int64, nil
}
