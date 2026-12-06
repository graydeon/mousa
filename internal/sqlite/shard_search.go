package sqlite

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

func searchScopedLexical(ctx context.Context, q queryer, quoted []string, sources []mousa.SourceID, limit int, collection, includeSuperseded, includeHidden bool) ([]LexicalCandidate, *mousa.BM25Stats, error) {
	expression := strings.Join(quoted, " OR ")
	if err := validateLexicalQuery(expression, limit); err != nil {
		return nil, nil, err
	}
	stats := &mousa.BM25Stats{Frequencies: make([]uint64, len(quoted))}
	if len(sources) == 0 {
		return nil, stats, nil
	}
	scopes, err := lexicalScopes(ctx, q, sources)
	if err != nil {
		return nil, nil, err
	}
	if len(scopes) == 0 {
		return nil, stats, nil
	}
	stats, err = scopeBM25Stats(ctx, q, scopes, quoted)
	if err != nil {
		return nil, nil, err
	}

	var idf []float64
	if len(scopes) > 1 {
		idf, err = stats.IDF()
		if err != nil {
			return nil, nil, integrity("score lexical candidates", err.Error())
		}
	}
	var scratch *bm25Scratch
	var phrases [][]string
	defer func() {
		if scratch != nil {
			scratch.close()
		}
	}()
	top := make([]lexicalRankRow, 0, limit)
	for _, scope := range scopes {
		hits, err := shardLexicalHits(ctx, q, scope, expression, limit, collection, includeSuperseded, includeHidden)
		if err != nil {
			return nil, nil, err
		}
		if len(scopes) == 1 {
			top = hits
			continue
		}
		if len(hits) == 0 {
			continue
		}
		if scratch == nil {
			scratch, err = openBM25Scratch(ctx)
			if err != nil {
				return nil, nil, err
			}
			if phrases, err = scratch.phrases(ctx, quoted); err != nil {
				return nil, nil, err
			}
		}
		if err := scratch.rescore(ctx, stats, idf, phrases, hits); err != nil {
			return nil, nil, err
		}
		top = append(top, hits...)
		slices.SortFunc(top, func(a, b lexicalRankRow) int {
			if c := cmp.Compare(a.score, b.score); c != 0 {
				return c
			}
			return cmp.Compare(a.rowID, b.rowID)
		})
		top = top[:min(limit, len(top))]
	}
	if len(top) == 0 {
		return nil, stats, nil
	}

	winners := make([]LexicalCandidate, 0, len(top))
	for _, row := range top {
		var rawID []byte
		if err := q.QueryRowContext(ctx, `SELECT segment_id FROM segment_lexical_rows WHERE rowid = ? AND scope_id = ?`, row.rowID, row.scopeID).Scan(&rawID); err != nil {
			return nil, nil, lexicalIntegrityError(ctx, "read lexical winner", err)
		}
		segment, err := lexicalSegmentByRawID(ctx, q, rawID)
		if err != nil {
			return nil, nil, err
		}
		text, err := indexedSegmentText(ctx, q, segment)
		if err != nil {
			return nil, nil, err
		}
		if math.IsNaN(row.score) || math.IsInf(row.score, 0) {
			return nil, nil, integrity("search lexical", "non-finite BM25")
		}
		winners = append(winners, LexicalCandidate{Segment: segment, Text: text, BM25: row.score})
	}
	return winners, stats, nil
}

func shardLexicalHits(ctx context.Context, q queryer, scope lexicalScope, expression string, limit int, collection, includeSuperseded, includeHidden bool) ([]lexicalRankRow, error) {
	table := scope.table()
	query := `WITH hits AS MATERIALIZED (
		SELECT f.rowid, f.rank AS score
		FROM ` + table + ` AS f
		JOIN segment_lexical_rows AS r ON r.rowid = f.rowid AND r.scope_id = ?2
		JOIN segments AS s ON s.id = r.segment_id
		WHERE ` + table + ` MATCH ?1
		  AND f.rank MATCH 'bm25()'
		  AND (?3 = 0 OR NOT EXISTS (
		    SELECT 1 FROM local_items AS item
		    WHERE item.source_id = ?6
		      AND item.representation_id = s.representation_id AND item.active = 1
		      AND substr(item.path,1,1) = '_'
		  ))
		  AND (?4 = 1 OR ?7 = 0 OR NOT EXISTS (
		    SELECT 1 FROM local_items AS item
		    JOIN notes AS note ON note.source_id = item.source_id AND note.item_id = item.item_id
		    JOIN note_supersessions AS edge ON edge.target_id = note.id
		    WHERE item.source_id = ?6
		      AND item.representation_id = s.representation_id AND item.active = 1
		  ))
		  AND (?8 = 1 OR NOT EXISTS (
		    SELECT 1 FROM local_items AS item
		    WHERE item.source_id = ?6
		      AND item.representation_id = s.representation_id AND item.active = 1
		      AND substr(item.path,1,7) = 'hidden/'
		  ))
		ORDER BY f.rank, f.rowid
		LIMIT ?5
	)
	SELECT hits.rowid, shard.text, d.sz, hits.score
	FROM hits
	JOIN ` + table + ` AS shard ON shard.rowid = hits.rowid
	LEFT JOIN ` + table + `_docsize AS d ON d.id = hits.rowid
	ORDER BY hits.score, hits.rowid`
	rows, err := q.QueryContext(ctx, query, expression, scope.id, collection, includeSuperseded, limit, scope.sources[0][:], len(scope.sources) == 1, includeHidden)
	if err != nil {
		return nil, lexicalQueryError(ctx, err)
	}
	var hits []lexicalRankRow
	var scanErr error
	for rows.Next() {
		var hit lexicalRankRow
		var size []byte
		if err := rows.Scan(&hit.rowID, &hit.text, &size, &hit.score); err != nil {
			scanErr = lexicalIntegrityError(ctx, "scan lexical candidate", err)
			break
		}
		hit.scopeID = scope.id
		if hit.length, err = lexicalDocLength(size); err != nil {
			scanErr = err
			break
		}
		hits = append(hits, hit)
	}
	closeErr := rows.Close()
	rowsErr := rows.Err()
	if scanErr != nil {
		return nil, scanErr
	}
	if closeErr != nil {
		return nil, lexicalQueryError(ctx, closeErr)
	}
	if rowsErr != nil {
		return nil, lexicalQueryError(ctx, rowsErr)
	}
	return hits, nil
}
