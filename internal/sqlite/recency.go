package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// Recency and conflict constants. A note's lexical score is multiplied by a
// factor that falls from 1 for a new note towards 1-recencyWeight, halving the
// distance every recencyHalfLife. A match that is more than 1/(1-recencyWeight)
// = 1.25 times better therefore always wins over a merely newer one.
// Documents and imported notes have no Mousa write time and keep the factor 1.
const (
	recencyWeight   = 0.2
	recencyHalfLife = 30 * 24 * time.Hour
	// The age is measured from the start of the current hour, so repeated
	// queries within an hour return identical scores.
	recencyClockStep = time.Hour

	// Recency can lift a note only if it was fetched: read this many times
	// the limit, at least minCandidatePool and at most MaxQueryCandidates.
	candidatePoolFactor = 3
	minCandidatePool    = 30

	// A term is rare when at most rareTermFloor segments in scope hold it, or
	// at most one in rareTermShare, but never more than rareTermCeiling. A
	// term in more than half of them tells no notes apart and is not rare.
	rareTermFloor   = 3
	rareTermShare   = 50
	rareTermCeiling = 20
)

func candidatePool(limit int) int {
	return min(mousa.MaxQueryCandidates, max(minCandidatePool, candidatePoolFactor*limit))
}

func rareTerm(frequency, documents uint64) bool {
	return frequency != 0 && 2*frequency <= documents && frequency <= max(rareTermFloor, min(rareTermCeiling, documents/rareTermShare))
}

func recencyFactor(now time.Time, createdAtUsec int64) float64 {
	age := max(0, now.Truncate(recencyClockStep).Sub(time.UnixMicro(createdAtUsec)))
	return 1 - recencyWeight*(1-math.Exp2(-float64(age)/float64(recencyHalfLife)))
}

type rankedHit struct {
	LexicalCandidate
	score mousa.PassageScore
	note  *hitNote // nil for documents and imported notes
	group int      // nonzero for members of one conflict group
}

type hitNote struct {
	createdAtUsec int64
	superseded    bool
}

// readHitNote reads the write time that ranking needs. A released note is
// still verified against its canonical record afterwards. The join starts from
// the ancestry because the active-item index leads with the source, and the
// fixed order keeps every step a key lookup.
func readHitNote(ctx context.Context, q queryer, id mousa.RepresentationID) (*hitNote, error) {
	var record []byte
	var note hitNote
	err := q.QueryRowContext(ctx, `SELECT n.record_json, EXISTS(SELECT 1 FROM note_supersessions ns WHERE ns.target_id = n.id)
		FROM representation_inputs ri
		CROSS JOIN artifacts a ON a.id = ri.artifact_id
		CROSS JOIN observations o ON o.id = a.observation_id
		CROSS JOIN local_items li ON li.source_id = o.source_id AND li.representation_id = ri.representation_id AND li.active = 1
		CROSS JOIN notes n ON n.source_id = li.source_id AND n.item_id = li.item_id
		WHERE ri.representation_id = ?`, id[:]).Scan(&record, &note.superseded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, classify("read note write time", err)
	}
	var fields struct {
		CreatedAtUsec int64  `json:"created_at_usec"`
		OriginSystem  string `json:"origin_system"`
	}
	if err := json.Unmarshal(record, &fields); err != nil {
		return nil, integrity("read note write time", "note record is not JSON")
	}
	if fields.OriginSystem != "" {
		return nil, nil
	}
	note.createdAtUsec = fields.CreatedAtUsec
	return &note, nil
}

// rankByRecency scores one text's hits and orders them by the final score.
func rankByRecency(ctx context.Context, q queryer, now time.Time, hits []LexicalCandidate) ([]rankedHit, error) {
	ranked := make([]rankedHit, len(hits))
	for i, hit := range hits {
		note, err := readHitNote(ctx, q, hit.Segment.RepresentationID)
		if err != nil {
			return nil, err
		}
		score := mousa.PassageScore{Lexical: -hit.BM25, Recency: 1}
		if note != nil {
			score.Recency = recencyFactor(now, note.createdAtUsec)
		}
		score.Final = score.Lexical * score.Recency
		ranked[i] = rankedHit{LexicalCandidate: hit, score: score, note: note}
	}
	sortByFinal(ranked)
	return ranked, nil
}

// sortByFinal is stable: equal scores keep the lexical order.
func sortByFinal(hits []rankedHit) {
	slices.SortStableFunc(hits, func(a, b rankedHit) int { return cmp.Compare(b.score.Final, a.score.Final) })
}

type cueTerm struct {
	text string
	rare bool
}

// orderConflicts finds active notes that answer the same cue and puts each
// such group newest first in the places, and with the final scores, that the
// group already holds. Two notes answer the same cue when they share a rare
// query term and at least half of the query terms that either one contains.
// Every pair in a group must qualify, so a chain of partial overlaps does not
// join unrelated notes.
func orderConflicts(hits []rankedHit, terms []cueTerm) {
	if !slices.ContainsFunc(terms, func(term cueTerm) bool { return term.rare }) {
		return
	}
	matched := make([][]bool, len(hits))
	for i, hit := range hits {
		if hit.note == nil || hit.note.superseded {
			continue
		}
		// This splits like the query, not exactly like the index. A term
		// that only the index folds is missed, which groups fewer notes.
		tokens := make(map[string]bool)
		for _, token := range mousa.LexicalQueryTerms(hit.Text) {
			tokens[token] = true
		}
		matched[i] = make([]bool, len(terms))
		for j, term := range terms {
			matched[i][j] = tokens[term.text]
		}
	}
	sameCue := func(a, b int) bool {
		if hits[a].note.createdAtUsec == hits[b].note.createdAtUsec {
			return false
		}
		shared, either, rare := 0, 0, false
		for j, term := range terms {
			if matched[a][j] && matched[b][j] {
				shared++
				rare = rare || term.rare
			}
			if matched[a][j] || matched[b][j] {
				either++
			}
		}
		return rare && 2*shared >= either
	}
	groups := 0
	for i := range hits {
		if matched[i] == nil || hits[i].group != 0 {
			continue
		}
		places := []int{i}
		for j := i + 1; j < len(hits); j++ {
			if matched[j] != nil && hits[j].group == 0 &&
				!slices.ContainsFunc(places, func(k int) bool { return !sameCue(k, j) }) {
				places = append(places, j)
			}
		}
		if len(places) == 1 {
			continue
		}
		groups++
		members := make([]rankedHit, len(places))
		for k, place := range places {
			members[k] = hits[place]
		}
		slices.SortFunc(members, func(a, b rankedHit) int {
			return cmp.Compare(b.note.createdAtUsec, a.note.createdAtUsec)
		})
		for k, place := range places {
			members[k].group = groups
			members[k].score.Final = hits[place].score.Final
			// A grouped place is skipped from here on, so matched may go stale.
			hits[place] = members[k]
		}
	}
}

// markConflicts names, on each released note of a group, the other released
// notes of that group. groups aligns with passages.
func markConflicts(passages []mousa.Passage, groups []int) {
	for i := range passages {
		for j := range passages {
			if i != j && groups[i] != 0 && groups[i] == groups[j] && passages[j].Note != nil {
				passages[i].Conflicts = append(passages[i].Conflicts, passages[j].Note.ID)
			}
		}
	}
}
