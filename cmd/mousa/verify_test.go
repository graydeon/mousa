package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestVerifyReadOnlyScopes(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc.md", "Harbor pilot checks the seal.")
	run.run(false, "sync", "--allow", root)
	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(run.store)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read()
	if err := os.Chmod(run.store, 0444); err != nil {
		t.Fatal(err)
	}
	_, full := run.run(false, "verify")
	_, log := run.run(false, "verify", "--log")
	if full["record_counts"].(map[string]any)["segment"] != float64(1) ||
		log["record_counts"].(map[string]any)["segment"] != nil {
		t.Fatalf("store and log checks do not report their own record types: %v and %v", full, log)
	}
	if !bytes.Equal(before, read()) {
		t.Fatal("verification changed the database bytes")
	}
}

func TestVerifyCorruptionMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, damage string
		log          bool
	}{
		{"leaf source", `UPDATE log SET source_id = (SELECT id FROM sources WHERE id != log.source_id LIMIT 1) WHERE kind = 'access_event' AND seq = 3`, true},
		{"access leaves swapped", `UPDATE log SET seq = 100 WHERE seq = 3; UPDATE log SET seq = 3 WHERE seq = 4; UPDATE log SET seq = 4 WHERE seq = 100`, true},
		{"item change bytes", `UPDATE item_changes SET record_json = X'00'`, true},
		{"item change disagrees with active projection", `UPDATE local_items SET active = 0, activation_seq = NULL`, true},
		{"FTS content", `UPDATE segment_lexical_fts_content SET c0 = 'different'`, false},
		{"FTS docsize", `UPDATE segment_lexical_fts_docsize SET sz = X'0400' WHERE id = 1`, false},
		{"note projection", `UPDATE notes SET item_id = 'wrong'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, root := setup(t)
			writeFile(t, root, "doc.md", "Harbor pilot checks the seal.")
			run.run(false, "sync", "--allow", root)
			run.run(false, "access", root, "deny")
			run.run(false, "access", root, "allow")
			run.run(false, "query", "--full", root, "harbor")
			run.run(false, "access", "--source", "memory", "--create", "allow")
			run.run(false, "remember", "--source", "memory", "Seal rules.")
			rawExec(t, run.store, tc.damage)
			// An unrelated status operation must not perform a whole-store scan.
			run.run(false, "status", "--source", "memory")
			stderr, _ := run.run(true, "verify")
			if !strings.Contains(stderr, "integrity") {
				t.Fatalf("unexpected failure: %s", stderr)
			}
			if tc.log {
				run.run(true, "verify", "--log")
			}
			if tc.name == "access leaves swapped" {
				run.run(true, "query", root, "harbor")
			}
		})
	}
}
