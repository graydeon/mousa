package mousa

import (
	"slices"
	"strings"
	"testing"
)

func digestByte(hexByte string) SHA256 {
	value, err := ParseSHA256(strings.Repeat(hexByte, 32))
	if err != nil {
		panic(err)
	}
	return value
}

func TestApplyFirstFit(t *testing.T) {
	source := SourceID(digestByte("11"))
	content := digestByte("c1")
	candidates := []Candidate{
		{
			ContentSHA256: content, Range: ByteRange{End: 700}, Rank: 1,
			RepresentationID: RepresentationID(digestByte("d1")), SegmentID: SegmentID(digestByte("51")), SourceIDs: []SourceID{source},
		},
		{
			ContentSHA256: digestByte("c2"), Range: ByteRange{Start: 700, End: 1600}, Rank: 2,
			RepresentationID: RepresentationID(digestByte("d1")), SegmentID: SegmentID(digestByte("52")), SourceIDs: []SourceID{source},
		},
		{
			ContentSHA256: content, Range: ByteRange{Start: 1600, End: 2300}, Rank: 3,
			RepresentationID: RepresentationID(digestByte("d1")), SegmentID: SegmentID(digestByte("53")), SourceIDs: []SourceID{source},
		},
		{
			ContentSHA256: digestByte("c4"), Range: ByteRange{Start: 2300, End: 2600}, Rank: 4,
			RepresentationID: RepresentationID(digestByte("d1")), SegmentID: SegmentID(digestByte("54")), SourceIDs: []SourceID{source},
		},
	}
	packing := ApplyFirstFit(candidates, 1024, nil)
	if c := candidates[0]; c.Packed != "full" || c.Cost != 700 {
		t.Errorf("first candidate not packed: %+v", c)
	}
	if c := candidates[1]; c.Packed != "none" || c.Omitted != "budget" || c.Cost != 0 {
		t.Errorf("oversize candidate not omitted: %+v", c)
	}
	if c := candidates[2]; c.Packed != "none" || c.Omitted != "duplicate" || c.DuplicateOf != candidates[0].SegmentID || c.Cost != 0 {
		t.Errorf("duplicate candidate not omitted: %+v", c)
	}
	if c := candidates[3]; c.Packed != "full" || c.Cost != 300 {
		t.Errorf("smaller candidate after omissions not packed: %+v", c)
	}
	if packing.Policy != PackingFirstFitV1 || packing.Used != 1000 {
		t.Errorf("packing = %+v, want first-fit using 1000", packing)
	}
}

// TestApplyAllTermsFirstKeepsRejectedOrder: the full match moves first and
// the rejected tail keeps its incoming order whatever its reason counts.
func TestApplyAllTermsFirstKeepsRejectedOrder(t *testing.T) {
	match := func(id byte, tf ...uint64) Candidate {
		return Candidate{SegmentID: SegmentID{id}, Scores: []TrailScore{{BM25: &BM25Match{Frequencies: tf, Length: 4}}}}
	}
	rejected := func(id byte, reasons ...string) Candidate {
		c := match(id, 1, 1)
		c.Rejected = reasons
		return c
	}
	candidates := []Candidate{
		match(1, 1, 0), match(2, 1, 1),
		rejected(3, "content_mismatch", "source_withdrawn"), rejected(4, "content_mismatch"),
	}
	ApplyAllTermsFirst(candidates, []int{0, 1})
	var got []byte
	for _, c := range candidates {
		got = append(got, c.SegmentID[0])
	}
	if want := []byte{2, 1, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if candidates[0].Rank != 1 || candidates[1].Rank != 2 || candidates[2].Rank != 0 || candidates[3].Rank != 0 {
		t.Fatalf("ranks = %d %d %d %d, want 1 2 0 0", candidates[0].Rank, candidates[1].Rank, candidates[2].Rank, candidates[3].Rank)
	}
}
