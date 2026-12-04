package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/graydeon/mousa/internal/mousa"
)

const activationColumn = `activated_at_usec INTEGER CHECK (
	activated_at_usec IS NULL OR (activated_at_usec > 0 AND activation_seq IS NOT NULL AND active = 1)
)`
const originTimeColumn = `origin_time_usec INTEGER CHECK (origin_time_usec IS NULL OR origin_time_usec > 0)`
const noteItemCitationsSQL = `CREATE TABLE note_item_citations (
	note_id BLOB NOT NULL REFERENCES notes(id) ON DELETE RESTRICT,
	item_id TEXT NOT NULL CHECK (length(item_id) BETWEEN 1 AND 4096 AND instr(item_id, char(0)) = 0),
	PRIMARY KEY (note_id, item_id)
) STRICT;`

func backfillActivationDates(ctx context.Context, conn *sql.Conn) error {
	const op = "migrate activation dates"
	// Read the old projection completely before updating it on this connection.
	rows, err := conn.QueryContext(ctx, `SELECT source_id, item_id, representation_id, activation_seq
		FROM local_items WHERE active = 1 AND activation_seq IS NOT NULL`)
	if err != nil {
		return startupError(op, err)
	}
	defer rows.Close()
	type activation struct {
		source mousa.SourceID
		item   string
		repr   mousa.RepresentationID
		seq    uint64
	}
	var items []activation
	for rows.Next() {
		var item activation
		var source, repr []byte
		if err := rows.Scan(&source, &item.item, &repr, &item.seq); err != nil {
			return startupError(op, err)
		}
		if len(source) != len(item.source) || len(repr) != len(item.repr) || item.seq == 0 {
			return integrity(op, "invalid item activation projection")
		}
		item.source, item.repr = mousa.SourceID(source), mousa.RepresentationID(repr)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return startupError(op, err)
	}
	for _, item := range items {
		at, err := readMigrationActivationTime(ctx, conn, item.seq, item.source, item.item, item.repr)
		if err != nil {
			return err
		}
		if at <= 0 {
			return integrity(op, "referenced activation has no verified date")
		}
		if err := migrateUpdateOne(ctx, conn, op, `UPDATE local_items SET activated_at_usec = ?
			WHERE source_id = ? AND item_id = ?`, at, item.source[:], item.item); err != nil {
			return err
		}
	}
	return nil
}

func readMigrationActivationTime(ctx context.Context, q queryer, seq uint64, source mousa.SourceID, item string, repr mousa.RepresentationID) (int64, error) {
	const op = "migrate item activation"
	var id, leafSource, leaf, record, recordSource []byte
	err := q.QueryRowContext(ctx, `SELECT l.record_id, l.source_id, l.leaf_hash, c.record_json, c.source_id
		FROM log l LEFT JOIN item_changes c ON c.id = l.record_id WHERE l.seq = ? AND l.kind = 'item_change'`, seq).
		Scan(&id, &leafSource, &leaf, &record, &recordSource)
	if err != nil {
		return 0, lexicalStructuralError(op, readError(op, err))
	}
	if err := checkLeaf("item_change", leafSource, leaf, record, recordSource); err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	change, err := readItemChange(seq, id, leafSource, record)
	if err != nil {
		return 0, err
	}
	if change.SourceID != source || change.ItemID != item || change.Current == nil || *change.Current != repr {
		return 0, integrity(op, "item change does not activate the projected revision")
	}
	if change.Schema != mousa.ItemChangeSchemaV1 {
		return change.ActivatedAtUsec, nil
	}
	var outcomeID, outcomeSource, outcomeLeaf, outcomeRecord, admissionSource, admissionLeaf, admissionRecord []byte
	var admissionSeq uint64
	err = q.QueryRowContext(ctx, `SELECT ol.record_id, ol.source_id, ol.leaf_hash, o.record_json,
			al.seq, al.source_id, al.leaf_hash, a.record_json
		FROM log ol LEFT JOIN request_outcomes o ON o.id = ol.record_id
		JOIN log al ON al.kind = 'request_admission' AND al.record_id = ol.record_id
		LEFT JOIN request_admissions a ON a.id = al.record_id
		WHERE ol.seq = ? AND ol.kind = 'request_outcome'`, seq+1).
		Scan(&outcomeID, &outcomeSource, &outcomeLeaf, &outcomeRecord, &admissionSeq, &admissionSource, &admissionLeaf, &admissionRecord)
	if err != nil {
		return 0, lexicalStructuralError(op, readError(op, err))
	}
	if err := checkLeaf("request_outcome", outcomeSource, outcomeLeaf, outcomeRecord, nil); err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	if err := checkLeaf("request_admission", admissionSource, admissionLeaf, admissionRecord, nil); err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	outcome, err := mousa.DecodeRequestOutcome(outcomeRecord)
	if err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	admission, err := mousa.DecodeRequestAdmission(admissionRecord)
	if err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	requestID := sha256.Sum256([]byte(outcome.RequestID))
	if !bytes.Equal(outcomeID, requestID[:]) || admissionSeq >= seq+1 {
		return 0, integrity(op, "invalid legacy request log projection")
	}
	if err := mousa.CheckRequestOutcomePair(admission, outcome); err != nil {
		return 0, wrap(CodeIntegrity, op, err)
	}
	return legacyActivationTime(change, admission, outcome), nil
}

func backfillOriginTimes(ctx context.Context, conn *sql.Conn) error {
	const op = "migrate origin dates"
	rows, err := conn.QueryContext(ctx, `SELECT r.observation_id, r.source_id, r.record_json, l.source_id, l.leaf_hash
		FROM ingest_receipts r LEFT JOIN log l ON l.kind = 'ingest_receipt' AND l.record_id = r.observation_id
		WHERE json_extract(CAST(r.record_json AS TEXT), '$.source_reported_at_usec') IS NOT NULL`)
	if err != nil {
		return startupError(op, err)
	}
	defer rows.Close()
	for rows.Next() {
		var observation, source, record, leafSource, leaf []byte
		if err := rows.Scan(&observation, &source, &record, &leafSource, &leaf); err != nil {
			return startupError(op, err)
		}
		var legacy struct {
			ObservationID mousa.ObservationID `json:"observation_id"`
			SourceID      mousa.SourceID      `json:"source_id"`
			SourceTime    int64               `json:"source_reported_at_usec"`
		}
		if err := json.Unmarshal(record, &legacy); err != nil {
			return wrap(CodeIntegrity, op, err)
		}
		if !bytes.Equal(observation, legacy.ObservationID[:]) || !bytes.Equal(source, legacy.SourceID[:]) || legacy.SourceTime <= 0 {
			return integrity(op, "invalid origin date or receipt projection")
		}
		if err := checkLeaf("ingest_receipt", leafSource, leaf, record, source); err != nil {
			return wrap(CodeIntegrity, op, err)
		}
		if err := migrateUpdateOne(ctx, conn, op, `UPDATE observations SET origin_time_usec = ?
			WHERE id = ? AND source_id = ?`, legacy.SourceTime, observation, source); err != nil {
			return err
		}
	}
	return classify(op, rows.Err())
}

func backfillItemCitations(ctx context.Context, conn *sql.Conn) (int, error) {
	const op = "migrate note citations"
	rows, err := conn.QueryContext(ctx, `SELECT n.id, n.record_json, l.source_id, l.leaf_hash,
		c.citation_ordinal, c.segment_ordinal, c.trail_id, c.segment_id
		FROM notes n LEFT JOIN note_citations c ON c.note_id = n.id
		LEFT JOIN log l ON l.kind = 'note' AND l.record_id = n.id
		ORDER BY n.id, c.citation_ordinal, c.segment_ordinal`)
	if err != nil {
		return 0, startupError(op, err)
	}
	defer rows.Close()
	var note mousa.Note
	var ci, si, unresolved int
	reader := lexicalEvidenceReader{q: conn}
	for rows.Next() {
		var nid, canonical, source, leaf, tid, sid []byte
		var citation, segment sql.NullInt64
		if err := rows.Scan(&nid, &canonical, &source, &leaf, &citation, &segment, &tid, &sid); err != nil {
			return 0, startupError(op, err)
		}
		if !bytes.Equal(nid, note.ID[:]) {
			if ci != len(note.DerivedFrom) {
				return 0, integrity(op, "canonical note has missing citation projections")
			}
			note, err = decodeCanonical(canonical, mousa.DecodeNote, mousa.EncodeNote)
			if err != nil {
				return 0, wrap(CodeIntegrity, op, err)
			}
			if !bytes.Equal(nid, note.ID[:]) {
				return 0, integrity(op, "note ID disagrees with canonical bytes")
			}
			if err := checkLeaf("note", source, leaf, canonical, note.SourceID[:]); err != nil {
				return 0, wrap(CodeIntegrity, op, err)
			}
			ci, si = 0, 0
		}
		if !citation.Valid {
			continue
		}
		if !segment.Valid || citation.Int64 != int64(ci) || segment.Int64 != int64(si) ||
			ci >= len(note.DerivedFrom) || si >= len(note.DerivedFrom[ci].SegmentIDs) {
			return 0, integrity(op, "invalid citation projection")
		}
		ref := note.DerivedFrom[ci]
		segID := ref.SegmentIDs[si]
		if !bytes.Equal(tid, ref.TrailID[:]) || !bytes.Equal(sid, segID[:]) {
			return 0, integrity(op, "citation projection disagrees with note")
		}
		si++
		if si == len(ref.SegmentIDs) {
			ci, si = ci+1, 0
		}
		item, err := legacyCitationItem(ctx, reader, tid, segID)
		if err != nil {
			return 0, err
		}
		if item == "" {
			unresolved++
		} else if _, err := conn.ExecContext(ctx, `INSERT INTO note_item_citations(note_id, item_id)
			VALUES(?, ?) ON CONFLICT(note_id, item_id) DO NOTHING`, nid, item); err != nil {
			return 0, startupError(op, err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, startupError(op, err)
	}
	if ci != len(note.DerivedFrom) {
		return 0, integrity(op, "canonical note has missing citation projections")
	}
	return unresolved, nil
}

func legacyCitationItem(ctx context.Context, reader lexicalEvidenceReader, trailID []byte, id mousa.SegmentID) (string, error) {
	const op = "resolve legacy citation"
	var record, leaf, leafSource []byte
	var ordinal sql.NullInt64
	err := reader.q.QueryRowContext(ctx, `SELECT t.record_json, l.leaf_hash, l.source_id, ts.ordinal
		FROM trails t LEFT JOIN log l ON l.kind = 'trail' AND l.record_id = t.id
		LEFT JOIN trail_segments ts ON ts.trail_id = t.id AND ts.segment_id = ?
		WHERE t.id = ?`, id[:], trailID).Scan(&record, &leaf, &leafSource, &ordinal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil // An imported note may cite evidence from another store.
	}
	if err != nil {
		return "", startupError(op, err)
	}
	if err := checkLeaf("trail", leafSource, leaf, record, nil); err != nil {
		return "", wrap(CodeIntegrity, op, err)
	}
	var trail struct {
		ID         mousa.SHA256 `json:"id"`
		Schema     string       `json:"schema"`
		Candidates []struct {
			SegmentID mousa.SegmentID  `json:"segment_id"`
			Sources   []mousa.SourceID `json:"source_ids"`
			Packed    string           `json:"packed"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(record, &trail); err != nil {
		return "", wrap(CodeIntegrity, op, err)
	}
	if trail.Schema != "mousa.trail.v1" || !bytes.Equal(trailID, trail.ID[:]) ||
		!ordinal.Valid || ordinal.Int64 < 0 || ordinal.Int64 >= int64(len(trail.Candidates)) {
		return "", integrity(op, "local trail or cited segment projection is invalid")
	}
	candidate := trail.Candidates[ordinal.Int64]
	if candidate.SegmentID != id || len(candidate.Sources) == 0 ||
		(candidate.Packed != "full" && candidate.Packed != "extract") {
		return "", integrity(op, "local citation does not name a released segment")
	}
	segment, err := getSegment(ctx, reader.q, id)
	if err != nil {
		return "", err
	}
	paths, err := reader.queryEvidencePaths(ctx, segment)
	if err != nil {
		return "", err
	}
	source := candidate.Sources[0]
	item, local, err := reader.queryPassageItem(ctx, paths, source)
	if err != nil || !local {
		return "", err
	}
	var exists bool
	if err := reader.q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM local_items WHERE source_id = ? AND item_id = ?)`,
		source[:], item).Scan(&exists); err != nil {
		return "", startupError(op, err)
	}
	if !exists {
		return "", nil
	}
	return item, nil
}

func migrateUpdateOne(ctx context.Context, conn *sql.Conn, op, statement string, args ...any) error {
	result, err := conn.ExecContext(ctx, statement, args...)
	if err != nil {
		return startupError(op, err)
	}
	if err := oneRow(result); err != nil {
		return wrap(CodeIntegrity, op, err)
	}
	return nil
}
