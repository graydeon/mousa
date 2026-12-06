package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

func (store *Store) ApplyItemIngest(ctx context.Context, source mousa.Source, observation mousa.Observation, artifact mousa.Artifact, originTime *int64) error {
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
		if err := scoped.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state) VALUES(?, 'active') ON CONFLICT(source_id) DO NOTHING`, source.ID[:]); err != nil {
			return classify("initialize source state", err)
		}
		if originTime != nil {
			return store.putLegacyItemOrigin(ctx, conn, source, observation, artifact, *originTime)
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
	var raw []byte
	if err := q.QueryRowContext(ctx, `SELECT record_json FROM ingest_receipts WHERE observation_id = ?`, id[:]).Scan(&raw); err != nil {
		return 0, readError("get item origin time", err)
	}
	receipt, err := mousa.DecodeIngestReceipt(raw)
	if err != nil || receipt.ObservationID != id {
		return 0, integrity("get item origin time", "invalid legacy receipt")
	}
	if receipt.SourceReportedAtUsec == nil {
		return 0, readError("get item origin time", sql.ErrNoRows)
	}
	return *receipt.SourceReportedAtUsec, nil
}

// The legacy receipt bridge exists only to carry the origin time until schema
// 13 adds observations.origin_time_usec; no other new item uses receipts.
func (store *Store) putLegacyItemOrigin(ctx context.Context, conn *sql.Conn, source mousa.Source, observation mousa.Observation, artifact mousa.Artifact, origin int64) error {
	old, err := legacyItemOrigin(ctx, conn, observation.ID)
	if err == nil {
		if old != origin {
			return wrap(CodeConflict, "ingest item", errors.New("origin time conflicts with accepted item"))
		}
		return nil
	}
	if !IsCode(err, CodeNotFound) {
		return err
	}
	var exists bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ingest_receipts WHERE observation_id = ?)`, observation.ID[:]).Scan(&exists); err != nil {
		return classify("check legacy item origin", err)
	}
	if exists {
		return wrap(CodeConflict, "ingest item", errors.New("accepted item has no origin time"))
	}
	batch := mousa.IngestBatch{AdapterID: "mousa-local", AdapterVersion: "1", Initiative: mousa.InitiativePush, Form: mousa.FormItem, CapturedAtUsec: time.Now().UnixMicro(), SourceReportedAtUsec: &origin, Source: source, Observation: observation, Artifacts: []mousa.Artifact{artifact}}
	receipt, err := batch.Receipt()
	if err != nil {
		return wrap(CodeInvalidRecord, "ingest item", err)
	}
	raw, err := mousa.EncodeIngestReceipt(receipt)
	if err != nil {
		return wrap(CodeInvalidRecord, "ingest item", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO ingest_receipts(observation_id, source_id, initiative, form, captured_at_usec, record_json) VALUES(?, ?, ?, ?, ?, ?)`, observation.ID[:], source.ID[:], receipt.Initiative, receipt.Form, receipt.CapturedAtUsec, raw); err != nil {
		return classify("ingest item", err)
	}
	return store.activity.appendLog(ctx, conn, mousa.LogKindIngestReceipt, observation.ID[:], source.ID[:], raw)
}
