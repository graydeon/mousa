package sqlite

import "slices"

func scopedNoMatch(branches [][]string, documentFrequency map[string]uint64) []string {
	var missing []string
	for _, branch := range branches {
		branchMissing := false
		for _, quoted := range branch {
			if documentFrequency[quoted] != 0 {
				continue
			}
			branchMissing = true
			term := quoted[1 : len(quoted)-1]
			if !slices.Contains(missing, term) {
				missing = append(missing, term)
			}
		}
		if !branchMissing {
			return nil
		}
	}
	return missing
}
