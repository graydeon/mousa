package sqlite

import (
	"reflect"
	"testing"
)

func TestScopedNoMatch(t *testing.T) {
	documentFrequency := map[string]uint64{`"fir"`: 1}
	for _, tt := range []struct {
		name     string
		branches [][]string
		want     []string
	}{
		{
			name:     "one branch missing a repeated term",
			branches: [][]string{{`"fir"`, `"zeppelin"`, `"zeppelin"`}},
			want:     []string{"zeppelin"},
		},
		{
			name: "two branches keep stable unique order",
			branches: [][]string{
				{`"fir"`, `"zeppelin"`},
				{`"fir"`, `"cedar"`, `"zeppelin"`},
			},
			want: []string{"zeppelin", "cedar"},
		},
		{
			name: "one fully matching branch matches",
			branches: [][]string{
				{`"fir"`, `"zeppelin"`},
				{`"fir"`},
			},
			want: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := scopedNoMatch(tt.branches, documentFrequency)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("scopedNoMatch() = %v, want %v", got, tt.want)
			}
		})
	}
}
