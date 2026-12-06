package sqlite

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

const lexicalBatchSize = 128

type rankedID struct {
	RowID int64   `json:"rowid"`
	Score float64 `json:"score"`
}

func searchGlobalLexical(ctx context.Context, q queryer, quoted []string, sources []mousa.SourceID, limit int, collection, includeSuperseded bool) ([]LexicalCandidate, *mousa.BM25Stats, error) {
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
	ids := make([]int64, len(scopes))
	for i, scope := range scopes {
		ids[i] = scope.id
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, nil, classify("encode lexical scope IDs", err)
	}
	stats, err = scopeBM25Stats(ctx, q, string(encoded), quoted)
	if err != nil {
		return nil, nil, err
	}
	idf, err := stats.IDF()
	if err != nil {
		return nil, nil, integrity("score lexical candidates", err.Error())
	}

	rows, err := q.QueryContext(ctx, globalLexicalQuery, expression, string(encoded), collection, includeSuperseded)
	if err != nil {
		return nil, nil, lexicalQueryError(ctx, err)
	}
	var scratch *bm25Scratch
	var phrases [][]string
	defer func() {
		if scratch != nil {
			scratch.close()
		}
	}()
	top := make([]lexicalRankRow, 0, limit)
	batch := make([]lexicalRankRow, 0, lexicalBatchSize)
	rescoreBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if scratch == nil {
			var err error
			scratch, err = openBM25Scratch(ctx)
			if err != nil {
				return err
			}
			if phrases, err = scratch.phrases(ctx, quoted); err != nil {
				return err
			}
		}
		if err := scratch.rescore(ctx, stats, idf, phrases, batch); err != nil {
			return err
		}
		top = append(top, batch...)
		slices.SortFunc(top, func(a, b lexicalRankRow) int {
			if c := cmp.Compare(a.score, b.score); c != 0 {
				return c
			}
			return cmp.Compare(a.rowID, b.rowID)
		})
		top = top[:min(limit, len(top))]
		batch = batch[:0]
		return nil
	}
	var batchErr error
	for rows.Next() {
		var hit lexicalRankRow
		var size []byte
		if err := rows.Scan(&hit.rowID, &hit.text, &size); err != nil {
			batchErr = lexicalIntegrityError(ctx, "scan lexical candidate", err)
			break
		}
		if hit.length, err = lexicalDocLength(size); err != nil {
			batchErr = err
			break
		}
		batch = append(batch, hit)
		if len(batch) == lexicalBatchSize {
			if err := rescoreBatch(); err != nil {
				batchErr = err
				break
			}
		}
	}
	if batchErr == nil {
		batchErr = rescoreBatch()
	}
	closeErr := rows.Close()
	rowsErr := rows.Err()
	if batchErr != nil {
		return nil, nil, batchErr
	}
	if closeErr != nil {
		return nil, nil, lexicalQueryError(ctx, closeErr)
	}
	if rowsErr != nil {
		return nil, nil, lexicalQueryError(ctx, rowsErr)
	}
	if len(top) == 0 {
		return nil, stats, nil
	}

	rankedIDs := make([]rankedID, len(top))
	for i, row := range top {
		rankedIDs[i] = rankedID{RowID: row.rowID, Score: row.score}
	}
	winnerIDs, err := json.Marshal(rankedIDs)
	if err != nil {
		return nil, nil, classify("encode lexical winners", err)
	}
	winners, err := queryLexicalCandidates(ctx, q, scopedWinnerSQL, string(winnerIDs), limit)
	if err != nil {
		return nil, nil, err
	}
	if len(winners) != len(top) {
		return nil, nil, integrity("search lexical", "winner rows disagree with ranked matches")
	}
	return winners, stats, nil
}

// The caller selects active sources from the same snapshot. Check the whole
// ancestry set, and apply collection and note eligibility before rescoring.
const globalLexicalQuery = `
	SELECT f.rowid, f.text, d.sz
	FROM segment_lexical_fts AS f
	JOIN segment_lexical_rows AS r ON r.rowid = f.rowid
	JOIN lexical_scopes AS scope ON scope.id = r.scope_id
	JOIN segments AS s ON s.id = r.segment_id
	LEFT JOIN segment_lexical_fts_docsize AS d ON d.id = f.rowid
	WHERE segment_lexical_fts MATCH ?1
	  AND r.scope_id IN (SELECT value FROM json_each(?2))
	  AND (?3 = 0 OR NOT EXISTS (
	    SELECT 1 FROM local_items AS item
	    WHERE item.source_id = substr(scope.source_ids, 1, 32)
	      AND item.representation_id = s.representation_id AND item.active = 1
	      AND substr(item.path, 1, 1) = '_'
	  ))
	  AND (?4 = 1 OR length(scope.source_ids) != 32 OR NOT EXISTS (
	    SELECT 1 FROM local_items AS item
	    JOIN notes AS note ON note.source_id = item.source_id AND note.item_id = item.item_id
	    JOIN note_supersessions AS edge ON edge.target_id = note.id
	    WHERE item.source_id = scope.source_ids
	      AND item.representation_id = s.representation_id AND item.active = 1
	  ))
	ORDER BY f.rowid`

const scopedWinnerSQL = `
	SELECT r.segment_id, f.text, f.content_sha256, json_extract(j.value,'$.score')
	FROM json_each(?) AS j
	JOIN segment_lexical_rows AS r ON r.rowid = json_extract(j.value,'$.rowid')
	JOIN segment_lexical_fts AS f ON f.rowid = r.rowid
	ORDER BY CAST(j.key AS INTEGER)
	LIMIT ?`
