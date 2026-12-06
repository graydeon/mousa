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

func TestExtractV1KeepsWholeItems(t *testing.T) {
	budget := uint64(1024)
	candidates := []Candidate{{
		ContentSHA256: digestByte("c1"), Range: ByteRange{End: 700}, Rank: 1,
		RepresentationID: RepresentationID(digestByte("d1")), SegmentID: SegmentID(digestByte("51")),
	}}
	if size := candidates[0].Range.End - candidates[0].Range.Start; size <= budget/4 || size > budget {
		t.Fatalf("fixture size %d does not exercise the share", size)
	}
	pick := func(int, uint64) ([]ByteRange, error) { return []ByteRange{{Start: 0, End: 1}}, nil }
	for _, whole := range []bool{true, false} {
		rows := slices.Clone(candidates)
		if _, err := ApplyExtractV1(rows, budget, nil, func(int) (bool, error) { return whole, nil }, pick); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: "full", false: "extract"}[whole]; rows[0].Packed != want {
			t.Fatalf("whole=%v packed %q, want %q", whole, rows[0].Packed, want)
		}
	}
}
