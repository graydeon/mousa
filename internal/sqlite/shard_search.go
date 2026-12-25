package sqlite

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

// maxLexicalWork bounds the scoring of one query text: matched postings times
// query terms, which is how FTS5's ranking cost grows. It sits well above an
// ordinary question on a large source.
const maxLexicalWork = 60_000_000

// affordableTerms returns the terms to rank by, and their statistics. A query
// within maxLexicalWork keeps every term. Beyond it, the terms that matter
// least go first: words in at least half of the segments, which BM25 gives no
// weight, then repeats, then the most common word left. The last matching word
// always stays.
func affordableTerms(quoted []string, stats *mousa.BM25Stats) ([]string, *mousa.BM25Stats) {
	var matched uint64
	for _, count := range stats.Frequencies {
		matched += count
	}
	if matched*uint64(len(quoted)) <= maxLexicalWork {
		return quoted, stats
	}
	terms := make([]string, 0, len(quoted))
	kept := &mousa.BM25Stats{Documents: stats.Documents, Tokens: stats.Tokens}
	matching := map[string]bool{}
	for i, term := range quoted {
		if stats.Frequencies[i] != 0 {
			matching[term] = true
			terms = append(terms, term)
			kept.Frequencies = append(kept.Frequencies, stats.Frequencies[i])
		}
	}
	remove := func(drop func(i int) bool) {
		n := 0
		for i, term := range terms {
			if drop(i) {
				matched -= kept.Frequencies[i]
				continue
			}
			terms[n], kept.Frequencies[n] = term, kept.Frequencies[i]
			n++
		}
		terms, kept.Frequencies = terms[:n], kept.Frequencies[:n]
	}
	repeats := true
	for matched*uint64(len(terms)) > maxLexicalWork && (repeats || len(matching) > 1) {
		common := 0
		for i, count := range kept.Frequencies {
			if count > kept.Frequencies[common] {
				common = i
			}
		}
		if repeats && (len(matching) == 1 || kept.Frequencies[common] < stats.Documents-stats.Documents/2) {
			repeats = false
			seen := map[string]bool{}
			remove(func(i int) bool {
				again := seen[terms[i]]
				seen[terms[i]] = true
				return again
			})
			continue
		}
		word := terms[common]
		delete(matching, word)
		remove(func(i int) bool { return terms[i] == word })
	}
	return terms, kept
}

func searchScopedLexical(ctx context.Context, q queryer, quoted []string, sources []mousa.SourceID, limit int, collection, includeSuperseded, includeHidden bool) ([]LexicalCandidate, *mousa.BM25Stats, error) {
	if err := validateLexicalQuery(strings.Join(quoted, " OR "), limit); err != nil {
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
	terms, termStats := affordableTerms(quoted, stats)
	expression := strings.Join(terms, " OR ")

	var idf []float64
	if len(scopes) > 1 {
		idf, err = termStats.IDF()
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
			if phrases, err = scratch.phrases(ctx, terms); err != nil {
				return nil, nil, err
			}
		}
		if err := scratch.rescore(ctx, termStats, idf, phrases, hits); err != nil {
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
	// Build the exclusion set from active items before walking their segments.
	query := `WITH excluded AS MATERIALIZED (
		SELECT r.rowid
		FROM local_items AS item
		CROSS JOIN segments AS s ON s.representation_id = item.representation_id
		CROSS JOIN segment_lexical_rows AS r ON r.segment_id = s.id AND r.scope_id = ?2
		WHERE item.source_id = ?6 AND item.active = 1
		  AND ((?3 = 1 AND substr(item.path,1,1) = '_')
			OR (?8 = 0 AND substr(item.path,1,7) = 'hidden/')
			OR (?4 = 0 AND ?7 = 1 AND EXISTS (
			  SELECT 1 FROM notes AS note
			  JOIN note_supersessions AS edge ON edge.target_id = note.id
			  WHERE note.source_id = item.source_id AND note.item_id = item.item_id
			)))
	), hits AS MATERIALIZED (
		SELECT f.rowid, f.rank AS score
		FROM ` + table + ` AS f
		WHERE ` + table + ` MATCH ?1
		  AND f.rank MATCH 'bm25()'
		  AND f.rowid NOT IN (SELECT rowid FROM excluded)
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
