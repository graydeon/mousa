package mousa

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxQueryCandidates            = 200
	MaxScopeSources               = 128
	ScopedBM25                    = "fts5-bm25-ancestry-shard-v1"
	QueryLexical       QueryMode  = "lexical"
	BudgetBytes        BudgetUnit = "bytes"
)

type QueryMode string
type BudgetUnit string

type QueryRequest struct {
	Scope             Scope
	Texts             []string
	Mode              QueryMode
	Budget            Budget
	Limit             int
	IncludeSuperseded bool
	// Nil is the store owner. Otherwise a caller grant must cover the scope.
	PermittedSources map[SourceID]bool
}

type Scope struct {
	Source     SourceID
	Sources    []SourceID
	Collection string
}

type Budget struct {
	Limit uint64     `json:"limit"`
	Unit  BudgetUnit `json:"unit"`
}

type QueryResult struct {
	NoMatch    []string     `json:"no_match,omitempty"`
	Passages   []Passage    `json:"passages"`
	Access     SourceAccess `json:"access,omitempty"`
	NotGranted int          `json:"not_granted,omitzero"`
}

func (request QueryRequest) Validate() error {
	if request.Mode != QueryLexical || request.Budget.Unit != BudgetBytes || request.Budget.Limit == 0 || request.Budget.Limit > maxJSONSafeInteger || request.Limit < 1 || request.Limit > MaxQueryCandidates {
		return errors.New("invalid query parameters")
	}
	if len(request.Texts) < 1 || len(request.Texts) > 4 {
		return errors.New("query needs 1 to 4 texts")
	}
	for i, text := range request.Texts {
		if len(text) == 0 || len(text) > 4096 || !queryText(text) || slices.Contains(request.Texts[:i], text) {
			return errors.New("query texts must be distinct, valid strings of 1 to 4096 bytes")
		}
	}
	scope := request.Scope
	kinds := 0
	if scope.Source != (SourceID{}) {
		kinds++
	}
	if scope.Sources != nil {
		kinds++
		if len(scope.Sources) == 0 || len(scope.Sources) > MaxScopeSources || !sortedSourceIDs(scope.Sources) {
			return errors.New("invalid query sources")
		}
	}
	if scope.Collection != "" {
		kinds++
		if !ValidCollectionName(scope.Collection) {
			return errors.New("invalid query collection")
		}
	}
	if kinds != 1 {
		return errors.New("choose one query scope")
	}
	return nil
}

type Passage struct {
	ActivatedAtUsec      int64            `json:"activated_at_usec,omitzero"`
	SourceID             SourceID         `json:"source_id"`
	Item                 string           `json:"item"`
	SegmentID            SegmentID        `json:"segment_id"`
	RepresentationID     RepresentationID `json:"representation_id"`
	RepresentationSHA256 SHA256           `json:"representation_sha256"`
	SegmentPolicy        string           `json:"segment_policy"`
	Rank                 int              `json:"rank"`
	Range                ByteRange        `json:"range"`
	Extract              bool             `json:"extract"`
	ContentSHA256        SHA256           `json:"content_sha256"`
	Text                 string           `json:"text"`
	Path                 string           `json:"path"`
	Note                 *NoteEvidence    `json:"note,omitempty"`
}

type GrantCoverage []string

func (coverage GrantCoverage) MarshalJSON() ([]byte, error) {
	if len(coverage) == 0 {
		return []byte(`"full"`), nil
	}
	return json.Marshal([]string(coverage))
}

func (coverage *GrantCoverage) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte(`"full"`)) {
		*coverage = nil
		return nil
	}
	var prefixes []string
	if err := json.Unmarshal(data, &prefixes); err != nil || len(prefixes) == 0 {
		return errors.New("principal source grant must be full or a nonempty prefix list")
	}
	for i, prefix := range prefixes {
		if !ValidPath(strings.TrimSuffix(prefix, "/")) || i > 0 && prefixes[i-1] >= prefix {
			return errors.New("principal grant prefixes must be valid, sorted and unique")
		}
	}
	*coverage = prefixes
	return nil
}

type SupersessionEffect struct {
	NoteID       SHA256    `json:"note_id"`
	SegmentID    SegmentID `json:"segment_id"`
	SupersededBy []SHA256  `json:"superseded_by"`
}

type SourceDecision struct {
	Access        SourceAccess   `json:"access,omitempty"`
	AccessEventID *AccessEventID `json:"access_event_id,omitempty"`
	Outcome       string         `json:"outcome"`
	Reasons       []string       `json:"reasons,omitempty"`
	SourceID      SourceID       `json:"source_id"`
	WithdrawalID  *WithdrawalID  `json:"withdrawal_id,omitempty"`
}

type Retrieval struct {
	Branches []Branch `json:"branches"`
	Fusion   string   `json:"fusion,omitempty"`
	Tier     string   `json:"tier,omitempty"`
}

type Branch struct {
	DroppedNotAllowed int        `json:"dropped_not_allowed"`
	DroppedUnknown    int        `json:"dropped_unknown"`
	Kind              string     `json:"kind"`
	Proposed          int        `json:"proposed"`
	Scoring           string     `json:"scoring"`
	SharedBM25        *BM25Stats `json:"shared_bm25,omitempty"`
	TermPolicy        string     `json:"term_policy"`
	Terms             []string   `json:"terms"`
	Text              int        `json:"text"`
}

type Candidate struct {
	ContentSHA256    SHA256           `json:"content_sha256"`
	Cost             uint64           `json:"cost"`
	DuplicateOf      SegmentID        `json:"duplicate_of,omitzero"`
	Extracts         []TrailExtract   `json:"extracts,omitempty"`
	Omitted          string           `json:"omitted,omitempty"`
	Packed           string           `json:"packed"`
	Range            ByteRange        `json:"range"`
	Rank             int              `json:"rank"`
	Rejected         []string         `json:"rejected,omitempty"`
	RepresentationID RepresentationID `json:"representation_id"`
	Scores           []TrailScore     `json:"scores"`
	SegmentID        SegmentID        `json:"segment_id"`
	SourceIDs        []SourceID       `json:"source_ids"`
}

// MetaPathV1 records a collection candidate whose snapshot path starts with _.
const MetaPathV1 = "meta-path-v1"

type ByteRange struct {
	End   uint64 `json:"end"`
	Start uint64 `json:"start"`
}

type TrailExtract struct {
	Range  ByteRange `json:"range"`
	SHA256 SHA256    `json:"sha256"`
}

type TrailScore struct {
	BM25      *BM25Match `json:"bm25,omitempty"`
	Branch    int        `json:"branch"`
	Level     string     `json:"level"`
	Rank      int        `json:"rank"`
	ValueBits string     `json:"value_bits"`
}

// ZeroDFV1 flags a result whose every branch has a term that occurs in no
// document of the allowed scope. The flag annotates; it never changes packing.
const ZeroDFV1 = "zero-df-v1"

// Abstention names the query terms that match nothing, distinct and in query
// order, so a caller can rephrase or treat the passages as weak evidence.
type Abstention struct {
	Missing []string `json:"missing"`
	Policy  string   `json:"policy"`
}

// DecideAbstention applies ZeroDFV1 to recorded shared BM25 statistics. It
// returns nil when any branch lacks statistics or matches every term.
func DecideAbstention(retrieval Retrieval) *Abstention {
	var missing []string
	for _, branch := range retrieval.Branches {
		if branch.SharedBM25 == nil || len(branch.SharedBM25.Frequencies) != len(branch.Terms) {
			return nil
		}
		found := false
		for i, df := range branch.SharedBM25.Frequencies {
			if df == 0 {
				found = true
				if !slices.Contains(missing, branch.Terms[i]) {
					missing = append(missing, branch.Terms[i])
				}
			}
		}
		if !found {
			return nil
		}
	}
	if missing == nil {
		return nil
	}
	return &Abstention{Missing: missing, Policy: ZeroDFV1}
}

type Packing struct {
	Policy string `json:"policy"`
	Used   uint64 `json:"used"`
}

func queryText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsAny(value, "\u2028\u2029")
}

func sortedSourceIDs(ids []SourceID) bool {
	for i, id := range ids {
		if id == (SourceID{}) || (i > 0 && bytes.Compare(ids[i-1][:], id[:]) >= 0) {
			return false
		}
	}
	return true
}

// DecideSource combines the source's lifecycle reason, if any, with its access setting.
func DecideSource(access SourceAccess, lifecycle string) (string, []string) {
	if lifecycle == "unknown_source" {
		return "deny", []string{lifecycle}
	}
	var reasons []string
	if lifecycle != "" {
		reasons = append(reasons, lifecycle)
	}
	switch access {
	case "default":
		reasons = append(reasons, "access_default")
	case SourceAccessDeny:
		reasons = append(reasons, "access_denied")
	}
	if len(reasons) != 0 {
		return "deny", reasons
	}
	return "allow", []string{"allow"}
}

const ReasonNotGranted = "not_granted"

func (source SourceDecision) NotGranted() bool {
	return len(source.Reasons) == 1 && source.Reasons[0] == ReasonNotGranted
}

// AllTermsFirstV1 ranks candidates whose match evidence contains every
// distinct informative query term ahead of the rest, keeping BM25 order within
// each tier. It runs on one shared BM25 branch with at least two such terms.
const AllTermsFirstV1 = "all-terms-first-v1"

// stopWordsV1 is the Lucene English stop set. Changing it needs a new policy name.
var stopWordsV1 = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be but by for if in into is it no not of on or such " +
		"that the their then there these they this to was will with") {
		stopWordsV1[w] = true
	}
}

// AllTermsSlots returns the term slot of each distinct informative term when
// AllTermsFirstV1 applies, otherwise nil.
func AllTermsSlots(retrieval Retrieval) []int {
	if len(retrieval.Branches) != 1 || retrieval.Branches[0].SharedBM25 == nil {
		return nil
	}
	terms := retrieval.Branches[0].Terms
	var slots []int
	for i, term := range terms {
		if !stopWordsV1[term] && !slices.Contains(terms[:i], term) {
			slots = append(slots, i)
		}
	}
	if len(slots) < 2 {
		return nil
	}
	return slots
}

// ApplyAllTermsFirst stably moves ranked candidates that match every slot
// ahead of the others and renumbers their ranks. Rejected candidates stay last.
func ApplyAllTermsFirst(candidates []Candidate, slots []int) {
	full := func(c Candidate) bool {
		if len(c.Rejected) != 0 || len(c.Scores) == 0 || c.Scores[0].BM25 == nil {
			return false
		}
		for _, slot := range slots {
			if slot >= len(c.Scores[0].BM25.Frequencies) || c.Scores[0].BM25.Frequencies[slot] == 0 {
				return false
			}
		}
		return true
	}
	rejected := func(c Candidate) int {
		if len(c.Rejected) != 0 {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(candidates, func(a, b Candidate) int {
		if n := cmp.Compare(rejected(a), rejected(b)); n != 0 {
			return n
		}
		fa, fb := full(a), full(b)
		switch {
		case fa && !fb:
			return -1
		case fb && !fa:
			return 1
		}
		return 0
	})
	for i := range candidates {
		if len(candidates[i].Rejected) == 0 {
			candidates[i].Rank = i + 1
		}
	}
}

// RankCandidates ranks accepted scores by numeric value per branch, then
// sorts the candidate list by single-branch rank or exact reciprocal rank.
func RankCandidates(candidates []Candidate, branchCount int) error {
	type scored struct {
		index, entry int
		value        float64
	}
	var ranked [4][]scored
	if branchCount < 1 || branchCount > len(ranked) {
		return errors.New("invalid branch count")
	}
	for i := range candidates {
		c := &candidates[i]
		if len(c.Scores) == 0 {
			return errors.New("candidate has no scores")
		}
		c.Rank = 0
		for j := range c.Scores {
			score := &c.Scores[j]
			score.Rank = 0
			bits, err := strconv.ParseUint(score.ValueBits, 16, 64)
			value := math.Float64frombits(bits)
			if err != nil || len(score.ValueBits) != 16 || strings.ToLower(score.ValueBits) != score.ValueBits ||
				math.IsNaN(value) || math.IsInf(value, 0) || score.Branch < 0 || score.Branch >= branchCount {
				return errors.New("invalid candidate score bits or branch")
			}
			if len(c.Rejected) == 0 {
				ranked[score.Branch] = append(ranked[score.Branch], scored{i, j, value})
			}
		}
	}
	for _, branch := range ranked[:branchCount] {
		slices.SortFunc(branch, func(a, b scored) int {
			aid, bid := candidates[a.index].SegmentID, candidates[b.index].SegmentID
			return cmp.Or(cmp.Compare(a.value, b.value), bytes.Compare(aid[:], bid[:]))
		})
		for rank, score := range branch {
			candidates[score.index].Scores[score.entry].Rank = rank + 1
		}
	}

	fused := make(map[SegmentID]*big.Rat)
	if branchCount > 1 {
		for _, c := range candidates {
			if len(c.Rejected) == 0 {
				sum := new(big.Rat)
				for _, score := range c.Scores {
					sum.Add(sum, big.NewRat(1, 60+int64(score.Rank)))
				}
				fused[c.SegmentID] = sum
			}
		}
	}
	slices.SortFunc(candidates, func(a, b Candidate) int {
		if n := cmp.Compare(len(a.Rejected), len(b.Rejected)); n != 0 {
			return n
		}
		if len(a.Rejected) == 0 {
			if branchCount == 1 {
				return cmp.Compare(a.Scores[0].Rank, b.Scores[0].Rank)
			}
			if n := fused[b.SegmentID].Cmp(fused[a.SegmentID]); n != 0 {
				return n
			}
		}
		return bytes.Compare(a.SegmentID[:], b.SegmentID[:])
	})
	for i := range candidates {
		if len(candidates[i].Rejected) == 0 {
			candidates[i].Rank = i + 1
		}
	}
	return nil
}

// ApplyFirstFit packs whole segments, skipping over budget omissions and
// suppressing duplicates of segments already packed. Every segment a
// supersession effect names is omitted; callers pass nil when the request
// asked for superseded passages. MetaPathV1 is a recorded snapshot decision
// and is not recomputed by packing; all other omissions are derived.
func ApplyFirstFit(candidates []Candidate, budget uint64, supersession []SupersessionEffect) Packing {
	return applyPacking(candidates, budget, supersession, nil)
}

// ApplyExtractV1 packs as ApplyFirstFit, except that a candidate larger than
// min(budget/4, remaining room) is released as the extracts pick returns for
// that limit, relative to the candidate's start. A candidate that whole
// reports as its item's entire text, or for which pick returns nothing, is
// held only to the remaining room, as first-fit would hold it. Both callbacks run only when needed,
// so text and representation reads may be lazy.
func ApplyExtractV1(candidates []Candidate, budget uint64, supersession []SupersessionEffect,
	whole func(i int) (bool, error), pick func(i int, limit uint64) ([]ByteRange, error)) (Packing, error) {
	if whole == nil || pick == nil {
		return Packing{}, errors.New("extract-v1 packing requires callbacks")
	}
	var err error
	packing := applyPacking(candidates, budget, supersession, &extractor{
		whole: func(i int) bool {
			if err != nil {
				return false
			}
			var ok bool
			ok, err = whole(i)
			return ok
		},
		pick: func(i int, limit uint64) []ByteRange {
			if err != nil {
				return nil
			}
			var ranges []ByteRange
			ranges, err = pick(i, limit)
			return ranges
		},
	})
	return packing, err
}

type extractor struct {
	whole func(int) bool
	pick  func(int, uint64) []ByteRange
}

func applyPacking(candidates []Candidate, budget uint64, supersession []SupersessionEffect, extract *extractor) Packing {
	excluded := make(map[SegmentID]bool, len(supersession))
	for _, effect := range supersession {
		excluded[effect.SegmentID] = true
	}
	packing := Packing{Policy: PackingFirstFitV1}
	share := budget
	if extract != nil {
		packing.Policy, share = PackingExtractV1, budget/extractV1Share
	}
	packed := make(map[SHA256]SegmentID)
	for i := range candidates {
		c := &candidates[i]
		metaPath := c.Omitted == MetaPathV1
		c.Packed, c.Omitted, c.DuplicateOf, c.Cost, c.Extracts = "none", "", SegmentID{}, 0, nil
		if len(c.Rejected) != 0 {
			continue
		}
		if metaPath {
			c.Omitted = MetaPathV1
			continue
		}
		if excluded[c.SegmentID] {
			c.Omitted = "superseded"
			continue
		}
		size := c.Range.End - c.Range.Start
		room := budget - packing.Used
		limit := min(share, room)
		if previous, ok := packed[c.ContentSHA256]; ok {
			c.Omitted, c.DuplicateOf = "duplicate", previous
			continue
		}
		// extract-v1 never does worse than first-fit: a candidate that fits the
		// room is released whole when it is its item's entire text or yields
		// no extract (no line with a query term, or no line within the limit).
		fits := extract != nil && size <= room
		var ranges []ByteRange
		if size > limit && !(fits && extract.whole(i)) {
			ranges = pickWithin(extract, i, limit, size)
		}
		if size <= limit || (fits && ranges == nil) {
			c.Packed, c.Cost = "full", size
			packing.Used += size
			packed[c.ContentSHA256] = c.SegmentID
		} else if ranges != nil {
			c.Packed = "extract"
			for _, r := range ranges {
				c.Extracts = append(c.Extracts, TrailExtract{Range: ByteRange{Start: c.Range.Start + r.Start, End: c.Range.Start + r.End}})
				c.Cost += r.End - r.Start
			}
			packing.Used += c.Cost
			packed[c.ContentSHA256] = c.SegmentID
		} else {
			c.Omitted = "budget"
		}
	}
	return packing
}

// pickWithin discards a pick that is not sorted, disjoint, nonempty and
// inside both the segment and the limit.
func pickWithin(extract *extractor, i int, limit, size uint64) []ByteRange {
	if extract == nil || limit == 0 {
		return nil
	}
	ranges := extract.pick(i, limit)
	total, at := uint64(0), uint64(0)
	for j, r := range ranges {
		if r.Start >= r.End || r.End > size || (j > 0 && r.Start < at) {
			return nil
		}
		total += r.End - r.Start
		at = r.End
	}
	if len(ranges) == 0 || total > limit {
		return nil
	}
	return ranges
}
