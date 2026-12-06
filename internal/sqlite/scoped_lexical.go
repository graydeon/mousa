package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

// A shard contains precisely one canonical ancestry set. Copying a
// multi-source segment into each source would let denied ancestry affect BM25.
type lexicalScope struct {
	id      int64
	sources []mousa.SourceID
}

func (s lexicalScope) table() string { return "lexical_scope_" + strconv.FormatInt(s.id, 10) }

func decodeLexicalScope(id int64, raw []byte) (lexicalScope, error) {
	const width = len(mousa.SourceID{})
	if id <= 0 || len(raw) == 0 || len(raw)%width != 0 || len(raw)/width > mousa.MaxScopeSources {
		return lexicalScope{}, integrity("read lexical scope", "invalid shard ID or ancestry size")
	}
	scope := lexicalScope{id: id, sources: make([]mousa.SourceID, 0, len(raw)/width)}
	for i := 0; i < len(raw); i += width {
		source := mousa.SourceID(raw[i : i+width])
		if source == (mousa.SourceID{}) || (i != 0 && bytes.Compare(raw[i-width:i], source[:]) >= 0) {
			return lexicalScope{}, integrity("read lexical scope", "invalid or unordered source IDs")
		}
		scope.sources = append(scope.sources, source)
	}
	return scope, nil
}

func getLexicalScope(ctx context.Context, q queryRower, raw []byte) (lexicalScope, error) {
	var id int64
	if err := q.QueryRowContext(ctx, `SELECT id FROM lexical_scopes WHERE source_ids = ?`, raw).Scan(&id); err != nil {
		return lexicalScope{}, readError("find lexical scope", err)
	}
	return decodeLexicalScope(id, raw)
}

func ensureLexicalScope(ctx context.Context, conn *sql.Conn, sources []mousa.SourceID) (lexicalScope, error) {
	raw := make([]byte, 0, len(sources)*len(mousa.SourceID{}))
	for _, id := range sources {
		raw = append(raw, id[:]...)
	}
	scope, err := getLexicalScope(ctx, conn, raw)
	if !IsCode(err, CodeNotFound) {
		return scope, err
	}
	if len(sources) == 0 || len(sources) > mousa.MaxScopeSources {
		return lexicalScope{}, wrap(CodeResourceLimit, "create lexical scope", errors.New("invalid ancestry size"))
	}
	result, err := conn.ExecContext(ctx, `INSERT INTO lexical_scopes(source_ids) VALUES(?)`, raw)
	if err != nil {
		return lexicalScope{}, classify("register lexical scope", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return lexicalScope{}, classify("register lexical scope", err)
	}
	scope, err = decodeLexicalScope(id, raw)
	if err != nil {
		return lexicalScope{}, err
	}
	if _, err := conn.ExecContext(ctx, "CREATE VIRTUAL TABLE "+scope.table()+" USING fts5(text, tokenize='"+lexicalTokenizer+"')"); err != nil {
		return lexicalScope{}, classify("create lexical scope index", err)
	}
	return scope, nil
}

// A nil filter is used only by verify. In queries the indexed first member
// excludes unrelated shards before we check the full ancestry set.
func lexicalScopes(ctx context.Context, q queryer, filter []mousa.SourceID) ([]lexicalScope, error) {
	statement := `SELECT id, source_ids FROM lexical_scopes`
	var args []any
	if filter != nil {
		if len(filter) == 0 {
			return nil, nil
		}
		statement += ` WHERE substr(source_ids, 1, 32) IN (` + strings.Repeat("?,", len(filter)-1) + `?)`
		for _, id := range filter {
			args = append(args, id[:])
		}
	}
	rows, err := q.QueryContext(ctx, statement+` ORDER BY id`, args...)
	if err != nil {
		return nil, classify("read lexical scopes", err)
	}
	defer rows.Close()
	var scopes []lexicalScope
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, classify("read lexical scope", err)
		}
		scope, err := decodeLexicalScope(id, raw)
		if err != nil {
			return nil, err
		}
		if filter == nil || !slices.ContainsFunc(scope.sources, func(id mousa.SourceID) bool { return !slices.Contains(filter, id) }) {
			scopes = append(scopes, scope)
		}
	}
	return scopes, classify("finish lexical scopes", rows.Err())
}

func verifyLexicalScopes(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return classify("verify lexical scopes", err)
	}
	defer conn.Close()
	scopes, err := lexicalScopes(ctx, conn, nil)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		for _, id := range scope.sources {
			if _, err := getSource(ctx, conn, id); err != nil {
				return lexicalStructuralError("verify lexical scope source", err)
			}
		}
		if err := verifyShardContent(ctx, conn, scope); err != nil {
			return err
		}
		if err := verifyLexicalScopeAncestry(ctx, conn, scope); err != nil {
			return err
		}
	}
	return nil
}

func verifyShardContent(ctx context.Context, q queryer, scope lexicalScope) error {
	var invalid bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+scope.table()+` AS shard LEFT JOIN segment_lexical_rows AS r ON r.rowid = shard.rowid WHERE r.scope_id IS NOT ?)`, scope.id).Scan(&invalid); err != nil {
		return lexicalIntegrityError(ctx, "verify lexical shard", err)
	}
	if invalid {
		return integrity("verify lexical shard", "shard row is orphaned or belongs to another scope")
	}
	rows, err := q.QueryContext(ctx, `SELECT r.segment_id,s.representation_id,s.selector_start,s.selector_end,s.record_json,shard.text FROM segment_lexical_rows r JOIN segments s ON s.id=r.segment_id LEFT JOIN `+scope.table()+` AS shard ON shard.rowid=r.rowid WHERE r.scope_id=? ORDER BY r.rowid`, scope.id)
	if err != nil {
		return lexicalIntegrityError(ctx, "verify lexical shard", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, representationID, start, end, record []byte
		var text sql.NullString
		if err := rows.Scan(&id, &representationID, &start, &end, &record, &text); err != nil {
			return lexicalIntegrityError(ctx, "verify lexical shard", err)
		}
		if !text.Valid {
			return integrity("verify lexical shard", "relation has no shard row")
		}
		if len(id) != len(mousa.SegmentID{}) {
			return integrity("verify lexical shard", "invalid Segment ID")
		}
		segment, err := decodeSegmentProjection(mousa.SegmentID(id), representationID, start, end, record)
		if err != nil {
			return err
		}
		if err := verifyLexicalPayload(segment, []byte(text.String), segment.ContentSHA256[:]); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return lexicalIntegrityError(ctx, "verify lexical shard", err)
	}
	return nil
}

func verifyLexicalScopeAncestry(ctx context.Context, q queryer, scope lexicalScope) error {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT s.representation_id FROM segment_lexical_rows r JOIN segments s ON s.id = r.segment_id WHERE r.scope_id = ?`, scope.id)
	if err != nil {
		return lexicalIntegrityError(ctx, "verify lexical scope members", err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return lexicalIntegrityError(ctx, "verify lexical scope member", err)
		}
		if len(raw) != len(mousa.RepresentationID{}) {
			return integrity("verify lexical scope member", "invalid representation ID")
		}
		visited := 0
		paths, err := lexicalRepresentationPaths(ctx, q, mousa.RepresentationID(raw), nil, make(map[mousa.RepresentationID]struct{}), &visited)
		if err != nil {
			return err
		}
		if !slices.Equal(scope.sources, evidenceSourceIDs(paths)) {
			return integrity("verify lexical scope member", "scope source IDs disagree with canonical ancestry")
		}
	}
	return classify("finish lexical scope verification", rows.Err())
}
