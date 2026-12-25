package sqlite

import (
	"slices"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

func TestAffordableTerms(t *testing.T) {
	const documents = 50_000
	frequency := map[string]uint64{"the": 49_000, "of": 48_000, "water": 20_000, "gate": 9_000, "quokka": 12, "absent": 0}
	work := func(terms []string) (total uint64) {
		for _, term := range terms {
			total += frequency[term]
		}
		return total * uint64(len(terms))
	}
	for _, test := range []struct {
		name string
		text string
		want []string // nil means unchanged
	}{
		{"ordinary question keeps every term", "the gate of the quokka absent water", nil},
		{"common words go before repeats", strings.Repeat("the of ", 40) + "water quokka gate water absent",
			strings.Fields("water quokka gate water")},
		{"then repeats", strings.Repeat("water ", 60) + "gate gate quokka the", strings.Fields("water gate quokka")},
		{"the last matching word stays", strings.Repeat("the ", 80), []string{"the"}},
		{"common words stay while they fit", strings.Repeat("the ", 40) + "of quokka", strings.Fields("of quokka")},
		{"a rare word is enough", strings.Repeat("the ", 80) + "quokka", []string{"quokka"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			quoted := strings.Fields(test.text)
			stats := &mousa.BM25Stats{Documents: documents, Tokens: 1 << 24}
			for _, term := range quoted {
				stats.Frequencies = append(stats.Frequencies, frequency[term])
			}
			before := slices.Clone(stats.Frequencies)
			want := test.want
			if want == nil {
				want = slices.Clone(quoted)
			} else if work(quoted) <= maxLexicalWork {
				t.Fatalf("fixture is within the bound: %d", work(quoted))
			}
			got, kept := affordableTerms(quoted, stats)
			if !slices.Equal(got, want) {
				t.Fatalf("terms = %v, want %v", got, want)
			}
			if work(got) > maxLexicalWork || kept.Documents != documents || len(kept.Frequencies) != len(got) {
				t.Fatalf("kept statistics do not match the terms: %+v", kept)
			}
			for i, term := range got {
				if kept.Frequencies[i] != frequency[term] {
					t.Fatalf("frequency of %q = %d, want %d", term, kept.Frequencies[i], frequency[term])
				}
			}
			// The caller still reports on every term it asked for.
			if !slices.Equal(stats.Frequencies, before) || quoted[0] != strings.Fields(test.text)[0] {
				t.Fatal("affordableTerms changed its input")
			}
		})
	}
}
