package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
)

type proposer func(ctx context.Context, q queryer, quoted []string, sources []mousa.SourceID, limit int) ([]proposal, *mousa.BM25Stats, error)

type proposal struct {
	SegmentID     mousa.SegmentID
	ContentSHA256 mousa.SHA256
	Score         float64
	Sources       []mousa.SourceID
	text          string
	length        uint64
	Match         *mousa.BM25Match
}

func (store *Store) Query(ctx context.Context, request mousa.QueryRequest) (mousa.QueryResult, error) {
	return store.query(ctx, request, "")
}

func (store *Store) QueryForPrincipal(ctx context.Context, request mousa.QueryRequest, principal string) (mousa.QueryResult, error) {
	if !mousa.ValidPrincipalID(principal) {
		return mousa.QueryResult{}, wrap(CodeInvalidQuery, "query", errors.New("invalid principal"))
	}
	return store.query(ctx, request, principal)
}

func (store *Store) query(ctx context.Context, request mousa.QueryRequest, principal string) (mousa.QueryResult, error) {
	request.Scope.Sources = slices.Clone(request.Scope.Sources)
	slices.SortFunc(request.Scope.Sources, compareSourceIDs)
	if request.Mode == "" {
		request.Mode = mousa.QueryLexical
	}
	if request.Budget.Unit == "" {
		request.Budget.Unit = mousa.BudgetBytes
	}
	if request.Limit == 0 {
		request.Limit = mousa.MaxQueryCandidates
	}
	if err := request.Validate(); err != nil {
		return mousa.QueryResult{}, wrap(CodeInvalidQuery, "query", err)
	}
	tx, err := store.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return mousa.QueryResult{}, classify("begin query snapshot", err)
	}
	defer tx.Rollback()
	grants := fullSourceGrants(request.PermittedSources)
	if principal != "" {
		effective, err := currentGrants(ctx, tx, principal)
		if err != nil {
			return mousa.QueryResult{}, err
		}
		grants = effective.Read
	}
	sources := request.Scope.Sources
	switch {
	case request.Scope.Collection != "":
		sources, err = collectionSources(ctx, tx, request.Scope.Collection)
		if err != nil {
			return mousa.QueryResult{}, err
		}
		if len(sources) > mousa.MaxScopeSources {
			return mousa.QueryResult{}, wrap(CodeInvalidQuery, "query", errors.New("collection exceeds query source limit"))
		}
	case request.Scope.Source != (mousa.SourceID{}):
		sources = []mousa.SourceID{request.Scope.Source}
	}
	if request.Scope.Collection == "" {
		if err := requireSourceGrants(sources, grants); err != nil {
			return mousa.QueryResult{}, err
		}
	}
	result := mousa.QueryResult{Passages: []mousa.Passage{}}
	var allowed []mousa.SourceID
	allowedSet := make(map[mousa.SourceID]bool, len(sources))
	for _, id := range sources {
		if !grants.allowsSource(id) {
			result.NotGranted++
			continue
		}
		decision, err := currentSourceDecision(ctx, tx, id)
		if err != nil {
			return mousa.QueryResult{}, err
		}
		if decision.Outcome == "allow" {
			allowed = append(allowed, id)
			allowedSet[id] = true
		}
	}
	if len(allowed) == 0 && len(sources) != 0 {
		result.Access = mousa.SourceAccessDeny
	}
	if len(allowed) != 0 {
		if err := store.retrieve(ctx, tx, request, allowed, allowedSet, grants, &result); err != nil {
			return mousa.QueryResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return mousa.QueryResult{}, classify("finish query snapshot", err)
	}
	return result, nil
}

func requireSourceGrants(sources []mousa.SourceID, grants grantSet) error {
	for _, id := range sources {
		if !grants.allowsSource(id) {
			return readError("resolve scope", sql.ErrNoRows)
		}
	}
	return nil
}

func currentSourceDecision(ctx context.Context, q queryer, id mousa.SourceID) (mousa.SourceDecision, error) {
	decision := mousa.SourceDecision{SourceID: id, Access: "default"}
	if _, err := getSource(ctx, q, id); err != nil {
		if IsCode(err, CodeNotFound) {
			decision.Outcome, decision.Reasons = mousa.DecideSource(decision.Access, "unknown_source")
			return decision, nil
		}
		return decision, err
	}
	event, err := currentAccessEvent(ctx, q, id)
	if err != nil {
		return decision, err
	}
	if event != nil {
		decision.Access, decision.AccessEventID = event.Access, &event.ID
	}
	var lifecycle string
	state, err := getIngestState(ctx, q, id)
	switch {
	case IsCode(err, CodeNotFound):
		lifecycle = "missing_source_state"
	case err != nil:
		return decision, err
	case state.CollectionState == mousa.CollectionWithdrawn:
		lifecycle = "source_withdrawn"
		decision.WithdrawalID = state.CurrentWithdrawalID
	}
	decision.Outcome, decision.Reasons = mousa.DecideSource(decision.Access, lifecycle)
	return decision, nil
}

type queryCandidate struct {
	candidate mousa.Candidate
	paths     []mousa.EvidencePath
	text      string
	location  passageLocation
}

func (store *Store) retrieve(ctx context.Context, q queryer, req mousa.QueryRequest, allowed []mousa.SourceID, allowedSet map[mousa.SourceID]bool, noteGrants grantSet, result *mousa.QueryResult) error {
	getProposals := store.propose
	if getProposals == nil {
		getProposals = func(ctx context.Context, q queryer, quoted []string, sources []mousa.SourceID, limit int) ([]proposal, *mousa.BM25Stats, error) {
			return proposeLexical(ctx, q, quoted, sources, limit, noteGrants)
		}
	}
	retrieval := &mousa.Retrieval{}
	if len(req.Texts) > 1 {
		retrieval.Fusion = "rrf-k60-v1"
	}
	reader := lexicalEvidenceReader{
		q:               q,
		representations: make(map[mousa.RepresentationID]mousa.Representation),
		artifacts:       make(map[mousa.ArtifactID]mousa.Artifact),
		observations:    make(map[mousa.ObservationID]mousa.Observation),
		sources:         make(map[mousa.SourceID]mousa.Source),
	}
	candidates := make(map[mousa.SegmentID]*queryCandidate)
	for i, text := range req.Texts {
		quoted, err := mousa.PrepareLexicalTerms(text, false)
		if err != nil {
			return wrap(CodeInvalidQuery, "prepare lexical query", err)
		}
		branch := mousa.Branch{Kind: "lexical", Scoring: mousa.ScopedBM25, TermPolicy: "original", Text: i}
		for _, term := range quoted {
			// The splitter does not retain quote characters.
			branch.Terms = append(branch.Terms, term[1:len(term)-1])
		}
		proposals, stats, err := getProposals(ctx, q, quoted, allowed, req.Limit)
		if err != nil {
			return err
		}
		if stats != nil {
			branch.Scoring = mousa.SharedBM25
			branch.SharedBM25 = stats
			retrieval.Fusion = mousa.SharedBM25
			if len(req.Texts) > 1 {
				retrieval.Fusion = mousa.SharedBM25RRF
			}
		}
		branch.Proposed = len(proposals)
		if len(proposals) > req.Limit {
			return integrity("query proposals", "proposer exceeded the candidate limit")
		}
		for _, proposed := range proposals {
			row, exists := candidates[proposed.SegmentID]
			if !exists {
				var err error
				row, err = reader.checkProposal(ctx, proposed.SegmentID, allowedSet, noteGrants)
				switch {
				case IsCode(err, CodeNotFound):
					continue
				case err != nil:
					return err
				case row == nil:
					continue
				}
				candidates[proposed.SegmentID] = row
			}
			if proposed.Sources != nil && !slices.Equal(proposed.Sources, row.candidate.SourceIDs) {
				return integrity("verify query scope", "proposal shard disagrees with canonical ancestry")
			}
			if proposed.ContentSHA256 != row.candidate.ContentSHA256 {
				row.candidate.Rejected = []string{"content_mismatch"}
			}
			row.candidate.Scores = append(row.candidate.Scores, mousa.TrailScore{
				Branch: i, Level: "block", BM25: proposed.Match, ValueBits: fmt.Sprintf("%016x", math.Float64bits(proposed.Score)),
			})
		}
		retrieval.Branches = append(retrieval.Branches, branch)
	}
	rows := make([]mousa.Candidate, 0, len(candidates))
	for _, row := range candidates {
		rows = append(rows, row.candidate)
	}
	err := mousa.RankCandidates(rows, len(req.Texts))
	if slots := mousa.AllTermsSlots(*retrieval); err == nil && slots != nil {
		mousa.ApplyAllTermsFirst(rows, slots)
		retrieval.Tier = mousa.AllTermsFirstV1
	}
	if err != nil {
		return wrap(CodeIntegrity, "rank candidates", err)
	}
	// Record snapshot exclusions without changing the ranked candidates.
	supersession := []mousa.SupersessionEffect{}
	var marked map[mousa.SegmentID][]mousa.SHA256
	if req.IncludeSuperseded {
		marked = make(map[mousa.SegmentID][]mousa.SHA256)
	}
	for i := range rows {
		candidate := &rows[i]
		if len(candidate.Rejected) != 0 {
			continue
		}
		if req.Scope.Collection != "" {
			row := candidates[candidate.SegmentID]
			if row.location.item == "" {
				location, err := reader.queryPassageLocation(ctx, row)
				if err != nil {
					return err
				}
				row.location = location
			}
			if strings.HasPrefix(row.location.path, "_") {
				candidate.Omitted = mousa.MetaPathV1
			}
		}
		if len(candidate.SourceIDs) != 1 {
			continue
		}
		effect, err := noteSupersessionEffect(ctx, q, candidate.SourceIDs[0], candidate.RepresentationID, candidate.SegmentID)
		if err != nil {
			return err
		}
		if effect != nil {
			supersession = append(supersession, *effect)
			if marked != nil {
				marked[effect.SegmentID] = effect.SupersededBy
			}
		}
	}
	if len(supersession) == 0 {
		supersession = nil
	} else {
		slices.SortFunc(supersession, func(a, b mousa.SupersessionEffect) int {
			return bytes.Compare(a.SegmentID[:], b.SegmentID[:])
		})
	}
	var packSupersession []mousa.SupersessionEffect
	if !req.IncludeSuperseded {
		packSupersession = supersession
	}
	weights := mousa.ExtractWeights(retrieval.Branches)
	_, err = mousa.ApplyExtractV1(rows, req.Budget.Limit, packSupersession, func(i int) (bool, error) {
		return wholeItem(ctx, reader.representation, rows[i])
	}, func(i int, limit uint64) ([]mousa.ByteRange, error) {
		return mousa.PickExtracts([]byte(candidates[rows[i].SegmentID].text), weights, limit), nil
	})
	if err != nil {
		return wrap(CodeIntegrity, "pack candidates", err)
	}
	if abstention := mousa.DecideAbstention(*retrieval); abstention != nil {
		result.NoMatch = abstention.Missing
	}
	for _, candidate := range rows {
		if candidate.Packed == "none" {
			continue
		}
		row := candidates[candidate.SegmentID]
		passage, err := reader.queryPassage(ctx, row, noteGrants)
		if err != nil {
			return err
		}
		passage.Rank = candidate.Rank
		if marked != nil && passage.Note != nil {
			passage.Note.SupersededBy = marked[candidate.SegmentID]
		}
		if candidate.Packed == "full" {
			result.Passages = append(result.Passages, passage)
			continue
		}
		for _, extract := range candidate.Extracts {
			text := row.text[extract.Range.Start-candidate.Range.Start : extract.Range.End-candidate.Range.Start]
			digest := mousa.SHA256(sha256.Sum256([]byte(text)))
			part := passage
			part.Range, part.Extract, part.ContentSHA256, part.Text = extract.Range, true, digest, text
			result.Passages = append(result.Passages, part)
		}
	}
	return nil
}

const noteSupersessionEffectSQL = `SELECT n.id, r.id, r.record_json, l.source_id, l.leaf_hash
		FROM local_items li
		JOIN notes n ON n.source_id = li.source_id AND n.item_id = li.item_id
		JOIN note_supersessions ns ON ns.target_id = n.id
		JOIN notes r ON r.id = ns.replacement_id
		LEFT JOIN log l ON l.kind = 'note' AND l.record_id = r.id
		WHERE li.source_id = ? AND li.representation_id = ? AND li.active = 1
		ORDER BY r.id`

// noteSupersessionEffect checks whether one candidate segment's note was
// already superseded at asOf. The replacement IDs come from the projection
// but are trusted only after each canonical record and its log leaf confirm
// the edge; a projection row that disagrees with the durable record fails
// integrity. It returns nil for documents and unmodified notes.
func noteSupersessionEffect(ctx context.Context, q queryer, sourceID mousa.SourceID, reprID mousa.RepresentationID, segmentID mousa.SegmentID) (*mousa.SupersessionEffect, error) {
	rows, err := q.QueryContext(ctx, noteSupersessionEffectSQL, sourceID[:], reprID[:])
	if err != nil {
		return nil, classify("note supersession effect", err)
	}
	defer rows.Close()
	var targetID mousa.SHA256
	supersededBy := []mousa.SHA256{}
	for rows.Next() {
		var target, replacement, record, leafSource, leaf []byte
		if err := rows.Scan(&target, &replacement, &record, &leafSource, &leaf); err != nil {
			return nil, classify("note supersession effect", err)
		}
		if len(target) != len(targetID) || len(replacement) != len(targetID) {
			return nil, integrity("note supersession effect", "invalid note identity")
		}
		if len(supersededBy) == 0 {
			copy(targetID[:], target)
		} else if !bytes.Equal(target, targetID[:]) {
			return nil, integrity("note supersession effect", "supersession rows name different targets")
		}
		if err := checkLeaf(mousa.LogKindNote, leafSource, leaf, record, sourceID[:]); err != nil {
			return nil, integrity("note supersession effect", err.Error())
		}
		note, err := decodeCanonical(record, mousa.DecodeNote, mousa.EncodeNote)
		if err != nil {
			return nil, integrity("note supersession effect", "replacement record is not canonical")
		}
		var replacementID mousa.SHA256
		copy(replacementID[:], replacement)
		if note.ID != replacementID || note.SourceID != sourceID || !slices.Contains(note.Supersedes, targetID) {
			return nil, integrity("note supersession effect", "replacement record disagrees with the projection")
		}
		supersededBy = append(supersededBy, replacementID)
	}
	if err := rows.Err(); err != nil {
		return nil, classify("note supersession effect", err)
	}
	if len(supersededBy) == 0 {
		return nil, nil
	}
	return &mousa.SupersessionEffect{NoteID: targetID, SegmentID: segmentID, SupersededBy: supersededBy}, nil
}

func (r lexicalEvidenceReader) checkProposal(ctx context.Context, id mousa.SegmentID, allowed map[mousa.SourceID]bool, grants grantSet) (*queryCandidate, error) {
	segment, err := getSegment(ctx, r.q, id)
	if err != nil {
		return nil, err
	}
	paths, err := r.queryEvidencePaths(ctx, segment)
	if err != nil {
		return nil, err
	}
	sources := evidenceSourceIDs(paths)
	for _, source := range sources {
		if !allowed[source] {
			return nil, nil
		}
	}
	rangeInRepr, ok := segment.Selector.TextByteRange()
	if !ok || len(sources) == 0 {
		return nil, integrity("verify query candidate", "segment has no text range or source ancestry")
	}
	row := &queryCandidate{paths: paths, candidate: mousa.Candidate{
		ContentSHA256: segment.ContentSHA256, SegmentID: segment.ID, RepresentationID: segment.RepresentationID,
		SourceIDs: sources, Range: mousa.ByteRange{End: rangeInRepr.End, Start: rangeInRepr.Start},
	}}
	// Check canonical ancestry as well as the SQL projection. In a mixed
	// shard every contributing path in a limited source must be covered.
	for _, evidence := range paths {
		if len(grants[evidence.SourceID]) == 0 {
			continue
		}
		location, err := r.evidenceLocation(ctx, evidence)
		if err != nil {
			return nil, err
		}
		if !grants.allowsPath(evidence.SourceID, location.path) {
			return nil, nil
		}
		if evidence.SourceID == sources[0] && row.location.item == "" {
			row.location = location
		}
	}
	text, err := indexedSegmentText(ctx, r.q, segment)
	if IsCode(err, CodeIntegrity) || (err == nil && uint64(len(text)) != rangeInRepr.End-rangeInRepr.Start) {
		row.candidate.Rejected = []string{"content_mismatch"}
		return row, nil
	}
	if err != nil {
		return nil, err
	}
	row.text = text
	return row, nil
}

func queryEvidencePaths(ctx context.Context, q queryer, segment mousa.Segment) ([]mousa.EvidencePath, error) {
	return (lexicalEvidenceReader{q: q}).queryEvidencePaths(ctx, segment)
}

func (r lexicalEvidenceReader) queryEvidencePaths(ctx context.Context, segment mousa.Segment) ([]mousa.EvidencePath, error) {
	repr, err := r.representation(ctx, segment.RepresentationID)
	if err != nil {
		return nil, lexicalStructuralError("verify query representation", err)
	}
	if err := segment.ValidateAgainst(repr); err != nil {
		return nil, wrap(CodeIntegrity, "verify query coordinates", err)
	}
	return r.paths(ctx, segment)
}

func evidenceSourceIDs(paths []mousa.EvidencePath) []mousa.SourceID {
	ids := make([]mousa.SourceID, 0, len(paths))
	for _, path := range paths {
		ids = append(ids, path.SourceID)
	}
	slices.SortFunc(ids, compareSourceIDs)
	return slices.Compact(ids)
}

func compareSourceIDs(a, b mousa.SourceID) int { return bytes.Compare(a[:], b[:]) }

type passageLocation struct {
	item, path    string
	activationSeq uint64
}

func queryPassageItem(ctx context.Context, q queryer, paths []mousa.EvidencePath, id mousa.SourceID) (string, bool, error) {
	return (lexicalEvidenceReader{q: q}).queryPassageItem(ctx, paths, id)
}

func (r lexicalEvidenceReader) queryPassageItem(ctx context.Context, paths []mousa.EvidencePath, id mousa.SourceID) (string, bool, error) {
	var path mousa.EvidencePath
	for _, p := range paths {
		if p.SourceID == id {
			path = p
			break
		}
	}
	return r.evidenceItem(ctx, path)
}

func (r lexicalEvidenceReader) evidenceItem(ctx context.Context, path mousa.EvidencePath) (string, bool, error) {
	observation, err := r.observation(ctx, path.ObservationID)
	if err != nil {
		return "", false, err
	}
	item := observation.ExternalObservationID
	rest, isItem := strings.CutPrefix(item, "item/")
	if isItem {
		artifact, err := r.artifact(ctx, path.ArtifactID)
		if err != nil {
			return "", false, err
		}
		var ok bool
		item, ok = strings.CutSuffix(rest, localRevisionSuffix(artifact.ContentSHA256))
		if !ok || item == "" {
			return "", false, integrity("query passage item", "item revision identity disagrees with artifact")
		}
	}
	return item, isItem, nil
}

func (r lexicalEvidenceReader) queryPassageLocation(ctx context.Context, row *queryCandidate) (passageLocation, error) {
	for _, evidence := range row.paths {
		if evidence.SourceID == row.candidate.SourceIDs[0] {
			return r.evidenceLocation(ctx, evidence)
		}
	}
	return passageLocation{}, integrity("query passage path", "missing source ancestry")
}

func (r lexicalEvidenceReader) evidenceLocation(ctx context.Context, evidence mousa.EvidencePath) (passageLocation, error) {
	item, isItem, err := r.evidenceItem(ctx, evidence)
	if err != nil {
		return passageLocation{}, err
	}
	location := passageLocation{item: item, path: mousa.DefaultNotePath}
	if isItem {
		stored, seq, err := localItemLocation(ctx, r.q, evidence.SourceID, item)
		switch {
		case err == nil:
			location.path, location.activationSeq = stored, seq
		case IsCode(err, CodeNotFound):
		default:
			return passageLocation{}, err
		}
	}
	return location, nil
}

func (r lexicalEvidenceReader) queryPassage(ctx context.Context, row *queryCandidate, noteGrants grantSet) (mousa.Passage, error) {
	candidate := row.candidate
	location := row.location
	if location.item == "" {
		var err error
		location, err = r.queryPassageLocation(ctx, row)
		if err != nil {
			return mousa.Passage{}, err
		}
	}
	id := candidate.SourceIDs[0]
	passage := mousa.Passage{
		SourceID: id, Item: location.item, SegmentID: candidate.SegmentID, Range: candidate.Range,
		ContentSHA256: candidate.ContentSHA256, Text: row.text, Path: location.path,
	}
	repr, err := r.representation(ctx, candidate.RepresentationID)
	if err != nil {
		return mousa.Passage{}, err
	}
	if repr.ProcessorID != mousa.UTF8TextProcessorID {
		return mousa.Passage{}, integrity("query passage", "indexed text is not a normalized UTF-8 representation")
	}
	passage.RepresentationID, passage.RepresentationSHA256 = repr.ID, repr.ContentSHA256
	passage.SegmentPolicy, err = mousa.TextSegmentationPolicy(repr)
	if err != nil {
		return mousa.Passage{}, wrap(CodeIntegrity, "read query passage policy", err)
	}
	if passage.SegmentPolicy == mousa.TextSegmentNoteV1 {
		passage.Note, err = queryNoteEvidence(ctx, r.q, id, location.item)
		if err != nil {
			return mousa.Passage{}, err
		}
	} else if location.activationSeq != 0 && (passage.SegmentPolicy == mousa.TextSegmentFixedV1 || passage.SegmentPolicy == mousa.TextSegmentPassageV1) {
		passage.ActivatedAtUsec, err = readItemActivationTime(ctx, r.q, location.activationSeq, id, location.item, repr.ID)
		if err != nil {
			return mousa.Passage{}, err
		}
	}
	return passage, nil
}

// wholeItem reports whether a candidate segment is its representation's
// entire text.
func wholeItem(ctx context.Context, representation func(context.Context, mousa.RepresentationID) (mousa.Representation, error), c mousa.Candidate) (bool, error) {
	if c.Range.Start != 0 {
		return false, nil
	}
	repr, err := representation(ctx, c.RepresentationID)
	return err == nil && repr.ByteLength == c.Range.End, err
}

func localRevisionSuffix(digest mousa.SHA256) string {
	// Local observation IDs use fmt's %x on SHA256's Stringer, not raw bytes.
	return fmt.Sprintf("@%x", digest)
}
