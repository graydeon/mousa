package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/graydeon/mousa/internal/mousa"
)

type RecheckResult struct {
	ID        mousa.SHA256        `json:"id"`
	AsOf      uint64              `json:"as_of,omitempty"`
	Status    string              `json:"status"`
	Stale     []NoteStale         `json:"stale"`
	Released  *[]RecheckedSegment `json:"released,omitempty"`
	ReadItems []mousa.ReadItem    `json:"-"`
	TrailVerificationLimits
}

// RecheckedSegment is one released passage's current text availability:
// indexed when the live index still serves it, kept when only the
// revision-history archive holds it, not_kept when neither does.
type RecheckedSegment struct {
	SegmentID     mousa.SegmentID  `json:"segment_id"`
	Text          *string          `json:"text,omitempty"`
	Status        string           `json:"status"`
	Extract       bool             `json:"extract,omitzero"`
	Range         *mousa.ByteRange `json:"range,omitempty"`
	ContentSHA256 *mousa.SHA256    `json:"content_sha256,omitempty"`
}

// segmentReadItem resolves the logical item for a read-log row. Metadata
// damage or retirement must not revoke text the read has already verified.
func segmentReadItem(ctx context.Context, q queryer, segment mousa.Segment, source mousa.SourceID) mousa.ReadItem {
	item := mousa.ReadItem{SourceID: source}
	paths, err := queryEvidencePaths(ctx, q, segment)
	if err != nil {
		return item
	}
	logical, _, err := queryPassageItem(ctx, q, paths, source)
	if err == nil {
		item.ItemID = logical
	}
	return item
}

func (store *Store) RecheckNote(ctx context.Context, source mousa.SourceID, id mousa.SHA256) (RecheckResult, error) {
	return store.recheck(ctx, id, func(q queryer, _ *RecheckResult) (string, []NoteStale, error) {
		decision, err := currentSourceDecision(ctx, q, source)
		if err != nil {
			return "", nil, err
		}
		if decision.Outcome != "allow" {
			return "", nil, readError("recheck note", sql.ErrNoRows)
		}
		var item string
		if err := q.QueryRowContext(ctx, `SELECT item_id FROM notes WHERE source_id = ? AND id = ?`,
			source[:], id[:]).Scan(&item); err != nil {
			return "", nil, readError("recheck note", err)
		}
		note, _, err := getNote(ctx, q, source, item)
		if err != nil {
			return "", nil, err
		}
		if note.ID != id {
			return "", nil, integrity("recheck note", "lookup and record disagree")
		}
		if len(note.DerivedFrom) == 0 {
			return "unsourced", []NoteStale{}, nil
		}
		stale, err := noteStaleness(ctx, q, note)
		return "fresh", stale, err
	})
}

func (store *Store) RecheckTrail(ctx context.Context, id mousa.SourceTrailID) (RecheckResult, error) {
	return store.recheckTrail(ctx, id, "", false)
}

// RecheckTrailText is RecheckTrail plus each released passage's current text
// availability. All reads require current source access. Served reads also
// require caller grants. Both report the same not-found a missing trail
// reports.
func (store *Store) RecheckTrailText(ctx context.Context, id mousa.SourceTrailID, principal string) (RecheckResult, error) {
	return store.recheckTrail(ctx, id, principal, true)
}

func (store *Store) recheckTrail(ctx context.Context, id mousa.SourceTrailID, principal string, text bool) (RecheckResult, error) {
	return stagedRead(ctx, store, queryTrailKind, id[:], func() (RecheckResult, error) { return store.recheckTrailOnce(ctx, id, principal, text) })
}

func (store *Store) recheckTrailOnce(ctx context.Context, id mousa.SourceTrailID, principal string, text bool) (RecheckResult, error) {
	return store.recheck(ctx, mousa.SHA256(id), func(q queryer, result *RecheckResult) (string, []NoteStale, error) {
		var grants grantSet
		if principal != "" {
			effective, err := currentGrants(ctx, q, principal)
			if err != nil {
				return "", nil, err
			}
			grants = effective.Read
		}
		trail, _, err := readTrailRecord(ctx, q, id)
		if err != nil {
			if grants != nil && IsCode(err, CodeIntegrity) {
				return "", nil, missingTrail()
			}
			return "", nil, err
		}
		if grants != nil {
			// The served read reports the trail, not the store's log index.
			result.AsOf = 0
		}
		histories := pathHistories{}
		if text {
			// Nil grants skip the caller grant check, not source access.
			// Access is checked before references so an unauthorized caller
			// cannot distinguish integrity failures on the trail's records.
			if err := checkTrailAccess(ctx, q, trail, grants); err != nil {
				if grants != nil && IsCode(err, CodeIntegrity) {
					return "", nil, missingTrail()
				}
				return "", nil, err
			}
			if err := checkTrailPaths(ctx, q, trail, grants, nil, histories); err != nil {
				if grants != nil && IsCode(err, CodeIntegrity) {
					return "", nil, missingTrail()
				}
				return "", nil, err
			}
		}
		limits, err := verifyTrailReferences(ctx, q, trail, histories)
		if err != nil {
			return "", nil, err
		}
		result.TrailVerificationLimits = limits
		var segments []mousa.SegmentID
		for _, candidate := range trail.Candidates {
			if candidate.Packed != "none" {
				segments = append(segments, candidate.SegmentID)
			}
		}
		if text {
			released := []RecheckedSegment{}
			packed := slices.DeleteFunc(slices.Clone(trail.Candidates), func(c mousa.Candidate) bool { return c.Packed == "none" })
			slices.SortFunc(packed, func(a, b mousa.Candidate) int { return cmp.Compare(a.Rank, b.Rank) })
			for _, candidate := range packed {
				segment, err := getSegment(ctx, q, candidate.SegmentID)
				if err != nil {
					return "", nil, lexicalStructuralError("recheck trail text", err)
				}
				text, status, err := currentOrKeptText(ctx, q, segment)
				if err != nil && !errors.Is(err, errTextGone) {
					return "", nil, err
				}
				if err == nil {
					var source mousa.SourceID
					if len(candidate.SourceIDs) != 0 {
						source = candidate.SourceIDs[0]
					}
					result.ReadItems = append(result.ReadItems, segmentReadItem(ctx, q, segment, source))
				}
				entry := RecheckedSegment{SegmentID: candidate.SegmentID, Status: status}
				if candidate.Packed == "full" {
					if err == nil {
						entry.Text = &text
					}
					released = append(released, entry)
					continue
				}
				entry.Extract = true
				for _, extract := range candidate.Extracts {
					entry.Range, entry.ContentSHA256 = &extract.Range, &extract.SHA256
					if err == nil {
						piece, err := checkedExtractText(candidate, extract, text)
						if err != nil {
							return "", nil, err
						}
						entry.Text = &piece
					}
					released = append(released, entry)
				}
			}
			result.Released = &released
		}
		stale := []NoteStale{}
		if trail.Retrieval != nil && len(trail.Retrieval.Branches) != 0 && trail.Retrieval.Branches[0].SharedBM25 != nil {
			changed, err := sharedBM25Changed(ctx, q, trail)
			if err != nil {
				return "", nil, err
			}
			if changed {
				stale = append(stale, NoteStale{TrailID: trail.ID, Reason: "bm25_statistics_changed"})
			}
		}
		if len(segments) == 0 {
			return "empty", stale, nil
		}
		cited, err := citationStaleness(ctx, q, trail, segments)
		return "fresh", append(stale, cited...), err
	})
}

// A nil or empty selection checks every released segment. Citations with an
// explicit selection only need that evidence's paths.
func checkTrailPaths(ctx context.Context, q queryer, trail mousa.Trail, grants grantSet, selected []mousa.SegmentID, histories pathHistories) error {
	reader := lexicalEvidenceReader{q: q}
	for _, candidate := range trail.Candidates {
		if candidate.Packed == "none" || len(selected) != 0 && !slices.Contains(selected, candidate.SegmentID) {
			continue
		}
		if !slices.ContainsFunc(candidate.SourceIDs, func(source mousa.SourceID) bool { return len(grants[source]) != 0 }) {
			continue
		}
		segment, err := getSegment(ctx, q, candidate.SegmentID)
		if err != nil {
			return err
		}
		paths, err := reader.queryEvidencePaths(ctx, segment)
		if err != nil {
			return err
		}
		for _, evidence := range paths {
			source := evidence.SourceID
			if len(grants[source]) == 0 {
				continue
			}
			item, isItem, err := reader.evidenceItem(ctx, evidence)
			if err != nil {
				return err
			}
			path := mousa.DefaultNotePath
			if isItem {
				if err := histories.loadSource(ctx, q, source); err != nil {
					return err
				}
				history, found := histories[source][item]
				at, known := history.pathAtSeq(trail.AsOf)
				if !found || !known || trail.AsOf < history.createdAt {
					return missingTrail()
				}
				path = at
			}
			if !grants.allowsPath(source, path) {
				return missingTrail()
			}
		}
	}
	return nil
}

func (store *Store) recheck(ctx context.Context, id mousa.SHA256, check func(queryer, *RecheckResult) (string, []NoteStale, error)) (RecheckResult, error) {
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RecheckResult{}, classify("begin recheck", err)
	}
	defer tx.Rollback()
	result := RecheckResult{ID: id}
	if err := tx.QueryRowContext(ctx, logIndexSQL).Scan(&result.AsOf); err != nil {
		return RecheckResult{}, classify("read recheck index", err)
	}
	result.Status, result.Stale, err = check(tx, &result)
	if err != nil {
		return RecheckResult{}, err
	}
	if len(result.Stale) != 0 {
		result.Status = "stale"
	}
	if err := tx.Commit(); err != nil {
		return RecheckResult{}, classify("finish recheck", err)
	}
	return result, nil
}
