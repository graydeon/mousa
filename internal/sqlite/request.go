package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"

	"github.com/graydeon/mousa/internal/mousa"
)

// requestRecordID derives the shared record id of one request's admission and
// outcome records; the log kind disambiguates them.
func requestRecordID(requestID string) []byte {
	sum := sha256.Sum256([]byte(requestID))
	return sum[:]
}

func requestTable(kind string) string {
	if kind == mousa.LogKindRequestAdmission {
		return "request_admissions"
	}
	return "request_outcomes"
}

// readRequestRecord reads one request record's stored bytes with its leaf. A
// record without a leaf or a leaf without a record is integrity damage.
func readRequestRecord(ctx context.Context, q queryer, requestID, kind, op string) ([]byte, int64, error) {
	id := requestRecordID(requestID)
	var record []byte
	recordErr := q.QueryRowContext(ctx, `SELECT record_json FROM `+requestTable(kind)+` WHERE id = ?`, id).Scan(&record)
	var seq int64
	var leafSource, leaf []byte
	leafErr := q.QueryRowContext(ctx, `SELECT seq, source_id, leaf_hash FROM log WHERE kind = ? AND record_id = ?`, kind, id).
		Scan(&seq, &leafSource, &leaf)
	switch {
	case errors.Is(recordErr, sql.ErrNoRows) && errors.Is(leafErr, sql.ErrNoRows):
		return nil, 0, readError(op, sql.ErrNoRows)
	case errors.Is(recordErr, sql.ErrNoRows) || errors.Is(leafErr, sql.ErrNoRows):
		return nil, 0, integrity(op, "request record and leaf disagree about existence")
	case recordErr != nil:
		return nil, 0, readError(op, recordErr)
	case leafErr != nil:
		return nil, 0, classify(op+" leaf", leafErr)
	case seq <= 0:
		return nil, 0, integrity(op, "request leaf has an invalid sequence")
	}
	if err := checkLeaf(kind, leafSource, leaf, record, nil); err != nil {
		return nil, 0, integrity(op, err.Error())
	}
	return record, seq, nil
}

// readRequestAdmissionAt reads the verified stored admission of one request
// with its leaf sequence.
func readRequestAdmissionAt(ctx context.Context, q queryer, requestID string) (mousa.RequestAdmission, int64, error) {
	record, seq, err := readRequestRecord(ctx, q, requestID, mousa.LogKindRequestAdmission, "read request admission")
	if err != nil {
		return mousa.RequestAdmission{}, 0, err
	}
	admission, err := mousa.DecodeRequestAdmission(record)
	if err != nil {
		return mousa.RequestAdmission{}, 0, wrap(CodeIntegrity, "decode request admission", err)
	}
	if admission.RequestID != requestID {
		return mousa.RequestAdmission{}, 0, integrity("read request admission", "record names another request")
	}
	return admission, seq, nil
}

// checkRequestOutcomeAdmission verifies an outcome against its stored
// admission: the admission leaf must precede the outcome and the pair must be
// a lawful request record.
func checkRequestOutcomeAdmission(ctx context.Context, q queryer, outcome mousa.RequestOutcome) (mousa.RequestAdmission, error) {
	admission, seq, err := readRequestAdmissionAt(ctx, q, outcome.RequestID)
	if err != nil {
		return mousa.RequestAdmission{}, err
	}
	if uint64(seq) >= outcome.Seq {
		return mousa.RequestAdmission{}, integrity("request outcome pairing", "admission leaf does not precede the outcome")
	}
	if err := mousa.CheckRequestOutcomePair(admission, outcome); err != nil {
		return mousa.RequestAdmission{}, wrap(CodeIntegrity, "request outcome pairing", err)
	}
	return admission, nil
}
