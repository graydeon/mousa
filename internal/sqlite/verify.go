package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
	modernsqlite "modernc.org/sqlite"
)

const logCountsSQL = `
	SELECT 'access_event', count(*) FROM access_events
	UNION ALL SELECT 'grant', count(*) FROM grant_events
	UNION ALL SELECT 'collection_member', count(*) FROM collection_member_events
	UNION ALL SELECT 'ingest_receipt', count(*) FROM ingest_receipts
	UNION ALL SELECT 'item_change', count(*) FROM item_changes
	UNION ALL SELECT 'note', count(*) FROM notes
	UNION ALL SELECT 'path_move', count(*) FROM path_moves
	UNION ALL SELECT 'request_admission', count(*) FROM request_admissions
	UNION ALL SELECT 'request_outcome', count(*) FROM request_outcomes
	UNION ALL SELECT 'source_history', count(*) FROM source_history_events
	UNION ALL SELECT 'source_withdrawal', count(*) FROM source_withdrawals
	UNION ALL SELECT 'trail', count(*) FROM trails`

const storeCountsSQL = logCountsSQL + `
	UNION ALL SELECT 'artifact', count(*) FROM artifacts
	UNION ALL SELECT 'observation', count(*) FROM observations
	UNION ALL SELECT 'representation', count(*) FROM representations
	UNION ALL SELECT 'segment', count(*) FROM segments
	UNION ALL SELECT 'source', count(*) FROM sources
	UNION ALL SELECT 'source_ingest_state', count(*) FROM source_ingest_state`

func verificationCounts(ctx context.Context, q queryer, statement string) (map[string]int64, error) {
	rows, err := q.QueryContext(ctx, statement)
	if err != nil {
		return nil, classify("count verified records", err)
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var kind string
		var total int64
		if err := rows.Scan(&kind, &total); err != nil {
			return nil, classify("count verified records", err)
		}
		counts[kind] = total
	}
	return counts, classify("count verified records", rows.Err())
}

type Verification struct {
	RecordCounts map[string]int64 `json:"record_counts"`
	TrailVerificationLimits
}

// TrailVerificationLimits counts historical claims that cannot be re-derived.
type TrailVerificationLimits struct {
	UnverifiableMetaPathOmissions int64 `json:"unverifiable_meta_path_omissions,omitzero"`
	UnverifiableExtractCandidates int64 `json:"unverifiable_extract_candidates,omitzero"`
}

func (limits *TrailVerificationLimits) add(other TrailVerificationLimits) {
	limits.UnverifiableMetaPathOmissions += other.UnverifiableMetaPathOmissions
	limits.UnverifiableExtractCandidates += other.UnverifiableExtractCandidates
}

// Verify checks a consistent page snapshot, without a writable connection to
// the original store. FTS5's integrity command needs write permission on the copy.
func (store *Store) Verify(ctx context.Context) (Verification, error) {
	return store.verify(ctx, nil)
}

// VerifyAgainst verifies every trusted prefix and store records on one copy.
func (store *Store) VerifyAgainst(ctx context.Context, retained []checkpoint.Checkpoint) (Verification, error) {
	if len(retained) == 0 {
		return Verification{}, integrity("verify checkpoints", "at least one checkpoint is required")
	}
	for _, trusted := range retained {
		if err := trusted.Verify(); err != nil {
			return Verification{}, wrap(CodeIntegrity, "verify checkpoint signature", err)
		}
	}
	return store.verify(ctx, retained)
}

func (store *Store) verify(ctx context.Context, retained []checkpoint.Checkpoint) (Verification, error) {
	if err := store.foldPending(ctx); err != nil {
		return Verification{}, err
	}
	dir, err := os.MkdirTemp("", "mousa-verify-")
	if err != nil {
		return Verification{}, wrap(CodeInternal, "create verify snapshot directory", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "snapshot.sqlite")
	if err := store.copyPages(ctx, path); err != nil {
		return Verification{}, err
	}
	db, err := connect(ctx, path, false)
	if err != nil {
		return Verification{}, err
	}
	defer db.Close()
	if _, err := checkStoreIdentity(ctx, db); err != nil {
		return Verification{}, err
	}
	if len(retained) != 0 {
		if err := verifyCheckpoints(ctx, db, retained); err != nil {
			return Verification{}, err
		}
	}
	limits, err := verifyStore(ctx, db, true, false)
	if err != nil {
		return Verification{}, err
	}
	counts, err := verificationCounts(ctx, db, storeCountsSQL)
	if err != nil {
		return Verification{}, err
	}
	return Verification{RecordCounts: counts, TrailVerificationLimits: limits}, nil
}

func (store *Store) copyPages(ctx context.Context, path string) error {
	conn, err := store.db.Conn(ctx)
	if err != nil {
		return classify("open verify snapshot source", err)
	}
	defer conn.Close()
	err = conn.Raw(func(driverConn any) error {
		source, ok := driverConn.(interface {
			NewBackup(string) (*modernsqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite binding has no online backup API")
		}
		destination := (&url.URL{Scheme: "file", Path: path}).String()
		backup, err := source.NewBackup(destination)
		if err != nil {
			return err
		}
		more, err := backup.Step(-1)
		if more && err == nil {
			err = errors.New("SQLite page snapshot did not finish")
		}
		return errors.Join(err, backup.Finish())
	})
	return classify("copy verify snapshot pages", err)
}

func (store *Store) VerifyLog(ctx context.Context) (map[string]int64, error) {
	return verifyLog(ctx, store.db, pathHistories{})
}

// VerifyTrails verifies the named records in one read snapshot, as the store owner.
func (store *Store) VerifyTrails(ctx context.Context, ids []mousa.SourceTrailID) (Verification, error) {
	if err := store.foldPending(ctx); err != nil {
		return Verification{}, err
	}
	verification, err := store.verifyTrails(ctx, ids)
	if store.stage != nil && IsCode(err, CodeNotFound) {
		for _, id := range ids {
			if store.isStaged(ctx, queryTrailKind, id[:]) {
				return verification, wrap(CodeBusy, "verify trails", errors.New("a named trail is staged and not yet in the log; retry"))
			}
		}
		// None is staged now; any folded meanwhile is in the log.
		return store.verifyTrails(ctx, ids)
	}
	return verification, err
}

func (store *Store) verifyTrails(ctx context.Context, ids []mousa.SourceTrailID) (Verification, error) {
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Verification{}, classify("begin named trail verification", err)
	}
	defer tx.Rollback()
	seen := make(map[mousa.SourceTrailID]bool, len(ids))
	histories := pathHistories{}
	var limits TrailVerificationLimits
	for _, id := range ids {
		if seen[id] {
			continue
		}
		trail, _, err := readTrailRecord(ctx, tx, id)
		if err != nil {
			return Verification{}, err
		}
		trailLimits, err := verifyTrailReferences(ctx, tx, trail, histories)
		if err != nil {
			return Verification{}, err
		}
		limits.add(trailLimits)
		seen[id] = true
	}
	if err := classify("finish named trail verification", tx.Commit()); err != nil {
		return Verification{}, err
	}
	return Verification{
		RecordCounts:            map[string]int64{"trail": int64(len(seen))},
		TrailVerificationLimits: limits,
	}, nil
}
