package mousa

import (
	"slices"
	"testing"
)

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
