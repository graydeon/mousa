package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// First-fit packing always suppresses byte-equal copies of a packed segment and
// skips candidates that do not fit the remaining budget.
func TestFirstFitPackingSuppressionAndHistory(t *testing.T) {
	for _, policy := range []string{"fixed-v1", "passage-v1"} {
		t.Run(policy, func(t *testing.T) {
			run, root := setup(t)
			writeFile(t, root, "copy-a.md", "amber amber")
			writeFile(t, root, "copy-b.md", "amber amber")
			writeFile(t, root, "repair.md", "amber repair code ZX17")
			run.run(false, "sync", "--segment-policy", policy, "--allow", root)
			_, result := run.run(false, "query", "--full", "--budget-bytes", "33", root, "amber")
			if passageBytes(result) != 33 || len(hits(result)) != 2 {
				t.Fatalf("first-fit packing: %v", result)
			}
			retained := hits(result)[0].(map[string]any)
			if retained["text"] != "amber amber" || hits(result)[1].(map[string]any)["text"] != "amber repair code ZX17" {
				t.Fatalf("retained wrong evidence: %v", result)
			}
			if len(hits(result)) != 2 {
				t.Fatalf("byte-equal copy was not suppressed against the packed segment: %v", result)
			}
			if err := os.Remove(filepath.Join(root, retained["item"].(string))); err != nil {
				t.Fatal(err)
			}
			run.run(false, "sync", "--segment-policy", policy, root)
			_, deleted := run.run(false, "query", "--full", "--budget-bytes", "33", root, "amber")
			if passageBytes(deleted) != 33 || hits(deleted)[0].(map[string]any)["segment_id"] == retained["segment_id"] {
				t.Fatalf("deleted packed passage suppressed its surviving copy: %v", deleted)
			}
			writeFile(t, root, retained["item"].(string), "amber amber")
			run.run(false, "sync", "--segment-policy", policy, root)
			_, restored := run.run(false, "query", "--full", "--budget-bytes", "33", root, "amber")
			restoredHits := hits(restored)
			originalHits := hits(result)
			if len(restoredHits) != len(originalHits) || len(restoredHits) == 0 {
				t.Fatalf("restoration returned %d passages, want %d", len(restoredHits), len(originalHits))
			}
			if passageActivation(t, restoredHits[0].(map[string]any)) <= passageActivation(t, originalHits[0].(map[string]any)) {
				t.Fatal("restoration did not record a fresh activation time")
			}
			delete(restoredHits[0].(map[string]any), "activated_at_usec")
			delete(originalHits[0].(map[string]any), "activated_at_usec")
			if !reflect.DeepEqual(restoredHits, originalHits) {
				t.Fatal("restoration changed the released passages")
			}
			_, repeated := run.run(false, "query", "--full", "--budget-bytes", "33", root, "amber")
			repeatedHits := hits(repeated)
			if len(repeatedHits) != len(restoredHits) {
				t.Fatal("an unchanged restored source did not repeat its passages")
			}
			run.run(true, "query", "--mode", "unknown", root, "amber")
		})
	}
}
