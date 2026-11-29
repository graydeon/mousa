package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
)

func TestCheckpointAgainstRewrite(t *testing.T) {
	for _, tc := range []struct{ name, damage, want string }{
		{"leaf", `UPDATE log SET leaf_hash = zeroblob(32) WHERE kind = 'trail'`, "checkpoint root"},
		{"record", `UPDATE trails SET record_json = x'00'`, "integrity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, root := setup(t)
			writeFile(t, root, "doc.md", "Harbor pilot checks the seal.")
			run.run(false, "sync", "--allow", root)
			_, query := run.run(false, "query", "--full", root, "harbor")
			trailID := trailIDOf(query)
			journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
			first, _ := run.run(false, "checkpoint", "--append-to", journal)
			trusted, err := checkpoint.Parse([]byte(strings.TrimSuffix(first, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			run.run(false, "verify", "--against", journal)

			inclusionJSON, _ := run.run(false, "checkpoint", "--trail", trailID)
			var inclusion struct {
				Checkpoint checkpoint.Checkpoint
				Inclusion  checkpoint.InclusionProof
			}
			readProof(t, inclusionJSON, &inclusion)
			var record []byte
			if err := openRawStore(t, run.store).QueryRow(`SELECT record_json FROM trails`).Scan(&record); err != nil {
				t.Fatal(err)
			}
			proof := inclusion.Inclusion
			if inclusion.Checkpoint != trusted || proof.LeafHash != mousa.LogLeafHash(record) ||
				!checkpoint.VerifyInclusion(proof.LeafHash, proof.LeafIndex, trusted.TreeSize, proof.Path, trusted.RootHash) {
				t.Fatal("checkpoint did not prove inclusion of the stored trail bytes")
			}

			run.run(false, "query", root, "pilot")
			consistencyJSON, _ := run.run(false, "checkpoint", "--since", journal)
			var growth struct {
				Checkpoint  checkpoint.Checkpoint
				Consistency []checkpoint.Hash
				Previous    checkpoint.Checkpoint
			}
			readProof(t, consistencyJSON, &growth)
			newer := growth.Checkpoint
			if growth.Previous != trusted || newer.Verify() != nil || newer.TreeSize != trusted.TreeSize+1 ||
				newer.PublicKey != trusted.PublicKey || newer.StoreID != trusted.StoreID ||
				!checkpoint.VerifyConsistency(trusted.TreeSize, newer.TreeSize, trusted.RootHash, newer.RootHash, growth.Consistency) {
				t.Fatal("appended leaf did not produce a valid consistency proof")
			}
			run.run(false, "verify", "--against", journal)

			rewriteSQLite(t, run.store, tc.damage)
			stderr, _ := run.run(true, "verify", "--against", journal)
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("unexpected anchored verification failure: %s", stderr)
			}
			if tc.name == "leaf" {
				run.run(true, "checkpoint", "--append-to", journal)
			}
			saved, err := os.ReadFile(journal)
			if err != nil || string(saved) != first {
				t.Fatalf("journal changed: %q, %v", saved, err)
			}
		})
	}
}

func TestCheckpointRejectsCoherentRewrite(t *testing.T) {
	original, root := setup(t)
	writeFile(t, root, "doc.md", "Original evidence.")
	original.run(false, "sync", "--allow", root)
	journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
	first, _ := original.run(false, "checkpoint", "--append-to", journal)
	trusted, err := checkpoint.Parse([]byte(strings.TrimSuffix(first, "\n")))
	if err != nil {
		t.Fatal(err)
	}

	rewritten, otherRoot := setup(t)
	writeFile(t, otherRoot, "doc.md", "Different evidence.")
	rewritten.run(false, "sync", "--allow", otherRoot)
	rewriteSQLite(t, rewritten.store, `UPDATE store_identity SET id = x'`+trusted.StoreID+`'`)
	rewritten.run(false, "verify")
	stderr, _ := rewritten.run(true, "verify", "--against", journal)
	if !strings.Contains(stderr, "checkpoint root") {
		t.Fatalf("coherent replacement did not reach the checkpoint root comparison: %s", stderr)
	}
}

func readProof[T any](t *testing.T, wire string, proof *T) {
	t.Helper()
	if err := json.Unmarshal([]byte(wire), proof); err != nil {
		t.Fatal(err)
	}
}

func rewriteSQLite(t *testing.T, path, statement string) {
	t.Helper()
	binary, err := exec.LookPath("sqlite3")
	if err != nil {
		// The Go test suite can also exercise the SQLite rewrite on machines
		// without the separate command-line shell.
		rawExec(t, path, statement)
		return
	}
	if out, err := exec.Command(binary, "-batch", "-bail", path, statement).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 rewrite failed: %v\n%s", err, out)
	}
}

func TestCheckpointRejectsAppendedFork(t *testing.T) {
	original, root := setup(t)
	writeFile(t, root, "doc.md", "Original evidence.")
	original.run(false, "sync", "--allow", root)
	journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
	_, initial := original.run(false, "checkpoint", "--append-to", journal)

	forged, otherRoot := setup(t)
	writeFile(t, otherRoot, "doc.md", "Different evidence.")
	writeFile(t, otherRoot, "more.md", "More evidence so the tree is larger.")
	forged.run(false, "sync", "--allow", otherRoot)
	rewriteSQLite(t, forged.store, `UPDATE store_identity SET id = x'`+initial["store_id"].(string)+`'`)
	if err := os.Link(original.store+".checkpoint-key", forged.store+".checkpoint-key"); err != nil {
		t.Fatal(err)
	}
	line, later := forged.run(false, "checkpoint")
	if later["tree_size"].(float64) <= initial["tree_size"].(float64) {
		t.Fatal("fork must have more leaves than the earlier checkpoint")
	}
	file, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := forged.runExit("verify", "--against", journal)
	if code == 0 {
		t.Fatalf("accepted a signed fork appended after the genuine checkpoint: %s", stdout)
	}
	if !strings.Contains(stderr, "checkpoint root") {
		t.Fatalf("failed before comparing retained checkpoint roots: %s", stderr)
	}
	forged.run(true, "checkpoint", "--append-to", journal)
	forged.run(true, "checkpoint", "--since", journal)
}

func TestCheckpointKeyRequiresInitialization(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc.md", "Original evidence.")
	run.run(false, "sync", "--allow", root)
	run.run(true, "checkpoint")
	_, first := run.run(false, "checkpoint", "--init-key")
	_, again := run.run(false, "checkpoint")
	if first["public_key"] != again["public_key"] {
		t.Fatal("checkpoint signing replaced the initialized key")
	}
	journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
	run.run(false, "checkpoint", "--append-to", journal)
	if err := os.Rename(run.store+".checkpoint-key", run.store+".checkpoint-key.saved"); err != nil {
		t.Fatal(err)
	}
	run.run(true, "checkpoint")
	run.run(true, "checkpoint", "--append-to", journal)
	_, anchored := run.run(false, "verify", "--against", journal)
	anchor, ok := anchored["anchor"].(map[string]any)
	if !ok || anchor["public_key"] != first["public_key"] || anchor["tree_size"] != first["tree_size"] {
		t.Fatalf("verification did not identify its trusted anchor: %v", anchored)
	}
}
