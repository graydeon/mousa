package mousa

import (
	"slices"
	"strings"
	"testing"
)

func BenchmarkPickExtractsShortLinesWithoutHeadings(b *testing.B) {
	text := []byte(strings.Repeat("x.\n", 1360))
	weights := map[string]uint64{"x": 1}
	want := []ByteRange{{End: 999}}
	for b.Loop() {
		if got := PickExtracts(text, weights, 1000); !slices.Equal(got, want) {
			b.Fatalf("ranges = %v, want %v", got, want)
		}
	}
}

func TestPickExtractsTakesHeadingAndBestLines(t *testing.T) {
	text := []byte("Intro line that mentions nothing.\n" +
		"Dock Status\n" +
		"The ferry left on time and nobody asked.\n" +
		"The harbor crane is offline until Monday.\n" +
		"Filler sentence about weather.\n")
	weights := map[string]uint64{"harbor": 3, "crane": 5}
	ranges := PickExtracts(text, weights, 200)
	var got []string
	for _, r := range ranges {
		got = append(got, string(text[r.Start:r.End]))
	}
	want := []string{"Dock Status\n", "The harbor crane is offline until Monday.\n"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("extracts = %q, want %q", got, want)
	}
	// A matched line is never released without its heading.
	if got := PickExtracts(text, weights, 45); got != nil {
		t.Fatalf("tight extracts = %v, want nil", got)
	}
	if got := PickExtracts(text, map[string]uint64{"absent": 1}, 200); got != nil {
		t.Fatalf("unmatched extracts = %v, want nil", got)
	}
}

func TestExtractWeightsUseSharedFrequencies(t *testing.T) {
	got := ExtractWeights([]Branch{
		{Terms: []string{"rare", "common"}, SharedBM25: &BM25Stats{Documents: 1000, Frequencies: []uint64{3, 900}, Tokens: 1}},
		{Terms: []string{"common", "plain"}},
	})
	if got["rare"] != 9 || got["common"] != 1 || got["plain"] != 1 {
		t.Fatalf("weights = %v", got)
	}
}

func TestExtractV1LiteralAccents(t *testing.T) {
	text := []byte("Café service resumes Monday.\n")
	if got := PickExtracts(text, map[string]uint64{"cafe": 1}, 64); len(got) != 0 {
		t.Fatalf("unaccented term selected an accented line: %v", got)
	}
	if got := PickExtracts(text, map[string]uint64{"café": 1}, 64); !slices.Equal(got, []ByteRange{{End: uint64(len(text))}}) {
		t.Fatalf("accented term did not select its original bytes: %v", got)
	}
}

func TestTrailReplaysExtractV1(t *testing.T) {
	_, two, _, _ := trailVectors()
	budget := two.Request.Budget.Limit
	pick := func(i int, limit uint64) ([]ByteRange, error) {
		return []ByteRange{{Start: 10, End: 10 + limit/2}}, nil
	}
	notWhole := func(int) (bool, error) { return false, nil }
	packing, err := ApplyExtractV1(two.Candidates, budget, nil, notWhole, pick)
	if err != nil {
		t.Fatal(err)
	}
	if packing.Policy != PackingExtractV1 {
		t.Fatalf("policy = %q", packing.Policy)
	}
	extracted := -1
	for i, c := range two.Candidates {
		if c.Packed == "extract" {
			extracted = i
			if len(c.Extracts) != 1 || c.Cost != c.Extracts[0].Range.End-c.Extracts[0].Range.Start ||
				c.Extracts[0].Range.Start != c.Range.Start+10 {
				t.Fatalf("extract candidate = %+v", c)
			}
			two.Candidates[i].Extracts[0].SHA256 = vectorDigest("e1")
		} else if c.Packed == "full" && c.Cost > budget/4 {
			t.Fatalf("full candidate larger than the share: %+v", c)
		}
	}
	if extracted < 0 {
		t.Fatalf("no candidate extracted: %+v", two.Candidates)
	}
	two.Packing = &packing
	if _, err := NewTrail(two); err != nil {
		t.Fatalf("extract-v1 trail rejected: %v", err)
	}
	forged := two
	forged.Candidates = append([]Candidate(nil), two.Candidates...)
	forged.Candidates[extracted].Extracts = []TrailExtract{{Range: ByteRange{Start: forged.Candidates[extracted].Range.Start, End: forged.Candidates[extracted].Range.End}, SHA256: vectorDigest("e1")}}
	if _, err := NewTrail(forged); err == nil {
		t.Fatal("extract over the share was accepted")
	}
	first := two
	first.Packing = &Packing{Policy: PackingFirstFitV1, Used: packing.Used}
	if _, err := NewTrail(first); err == nil {
		t.Fatal("first-fit trail with extracts was accepted")
	}
}

func TestExtractV1KeepsWholeItems(t *testing.T) {
	_, two, _, _ := trailVectors()
	budget := two.Request.Budget.Limit
	c := two.Candidates[0]
	if size := c.Range.End - c.Range.Start; size <= budget/4 || size > budget {
		t.Fatalf("vector size %d does not exercise the share", size)
	}
	pick := func(int, uint64) ([]ByteRange, error) { return []ByteRange{{Start: 0, End: 1}}, nil }
	for _, whole := range []bool{true, false} {
		candidates := append([]Candidate(nil), two.Candidates...)
		if _, err := ApplyExtractV1(candidates, budget, nil, func(i int) (bool, error) { return whole && i == 0, nil }, pick); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: "full", false: "extract"}[whole]; candidates[0].Packed != want {
			t.Fatalf("whole=%v packed %q, want %q", whole, candidates[0].Packed, want)
		}
	}
}
