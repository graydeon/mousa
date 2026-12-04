package sqlite

import (
	"context"
	"encoding/json"

	"github.com/graydeon/mousa/internal/mousa"
)

func searchGlobalLexical(ctx context.Context, q queryer, expression string, sources []mousa.SourceID, limit int, collection, includeSuperseded bool) ([]LexicalCandidate, error) {
	if err := validateLexicalQuery(expression, limit); err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, nil
	}
	scopes, err := lexicalScopes(ctx, q, sources)
	if err != nil || len(scopes) == 0 {
		return nil, err
	}
	ids := make([]int64, len(scopes))
	for i, scope := range scopes {
		ids[i] = scope.id
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, classify("encode lexical scope IDs", err)
	}
	return queryLexicalCandidates(ctx, q, globalLexicalQuery, expression, string(encoded), collection, includeSuperseded, limit)
}

// The caller selects active sources from the same snapshot. Check the whole
// ancestry set, and apply collection and note eligibility before the FTS limit.
const globalLexicalQuery = `
	SELECT r.segment_id, f.text, f.content_sha256, bm25(segment_lexical_fts)
	FROM segment_lexical_fts AS f
	JOIN segment_lexical_rows AS r ON r.rowid = f.rowid
	JOIN lexical_scopes AS scope ON scope.id = r.scope_id
	JOIN segments AS s ON s.id = r.segment_id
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
	ORDER BY bm25(segment_lexical_fts), f.rowid
	LIMIT ?5`
