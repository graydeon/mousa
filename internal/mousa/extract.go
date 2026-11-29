package mousa

import (
	"bytes"
	"cmp"
	"math/bits"
	"slices"
)

const (
	PackingFirstFitV1 = "first-fit-v1"
	// PackingExtractV1 packs a whole segment while it fits a quarter of the
	// budget and the remaining room; otherwise it releases marked extracts:
	// the segment's lines with the highest query-term weight, each with its
	// nearest preceding heading line, in source order.
	PackingExtractV1 = "extract-v1"
	// extractV1Share is the budget divisor for one candidate's release.
	extractV1Share = 4
)

// ExtractWeights gives each branch term an integer weight: the bit length of
// documents/frequency under shared BM25 statistics, at least 1, and 1 without
// them. A term in several branches keeps its largest weight. Integers keep
// replay exact across platforms.
func ExtractWeights(branches []Branch) map[string]uint64 {
	weights := make(map[string]uint64)
	for _, branch := range branches {
		for i, term := range branch.Terms {
			weight := uint64(1)
			if stats := branch.SharedBM25; stats != nil && i < len(stats.Frequencies) {
				weight = max(1, uint64(bits.Len64(stats.Documents/max(stats.Frequencies[i], 1))))
			}
			weights[term] = max(weights[term], weight)
		}
	}
	return weights
}

// PickExtracts returns sorted, disjoint, nonempty ranges relative to text
// whose total length is at most limit, or nil when no line has a query term.
func PickExtracts(text []byte, weights map[string]uint64, limit uint64) []ByteRange {
	var lines []ByteRange
	for start := 0; start < len(text); {
		end := len(text)
		if n := bytes.IndexByte(text[start:], '\n'); n >= 0 {
			end = start + n + 1
		}
		lines = append(lines, ByteRange{Start: uint64(start), End: uint64(end)})
		start = end
	}
	weight := make([]uint64, len(lines))
	headings := make([]int, len(lines))
	heading := -1
	order := []int{}
	for i, line := range lines {
		lineText := text[line.Start:line.End]
		headings[i] = heading
		if extractHeading(lineText) {
			heading = i
		}
		seen := map[string]bool{}
		for _, term := range LexicalQueryTerms(string(lineText)) {
			if !seen[term] {
				seen[term] = true
				weight[i] += weights[term]
			}
		}
		if weight[i] > 0 {
			order = append(order, i)
		}
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(weight[b], weight[a]), cmp.Compare(a, b))
	})
	chosen := make([]bool, len(lines))
	used := uint64(0)
	for _, i := range order {
		add := []int{i}
		if h := headings[i]; h >= 0 {
			add = append(add, h)
		}
		cost := uint64(0)
		for _, j := range add {
			if !chosen[j] {
				cost += lines[j].End - lines[j].Start
			}
		}
		if used+cost > limit {
			continue
		}
		for _, j := range add {
			chosen[j] = true
		}
		used += cost
	}
	var ranges []ByteRange
	for i, line := range lines {
		if !chosen[i] {
			continue
		}
		if n := len(ranges); n > 0 && ranges[n-1].End == line.Start {
			ranges[n-1].End = line.End
		} else {
			ranges = append(ranges, line)
		}
	}
	return ranges
}

// extractHeading recognizes a Markdown heading or a short title-like line of
// converted markup: at most 60 bytes, no closing punctuation, not a list or
// table row.
func extractHeading(line []byte) bool {
	s := bytes.TrimSpace(line)
	if bytes.HasPrefix(s, []byte("#")) {
		return true
	}
	if len(s) == 0 || len(s) > 60 || bytes.ContainsAny(s[len(s)-1:], ".:;,)!?") || bytes.Contains(s, []byte("  ")) {
		return false
	}
	return !bytes.HasPrefix(s, []byte("- ")) && !bytes.HasPrefix(s, []byte("* ")) && !bytes.HasPrefix(s, []byte("| "))
}
