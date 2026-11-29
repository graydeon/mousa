package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A receipt is made in a second store that shares the first store ID and key but has a different log.
// --against compares key and store ID only, so the receipt is accepted. It should be rejected.
func TestReceiptHeadNotInJournal(t *testing.T) {
	original, root := setup(t)
	writeFile(t, root, "doc.md", "Original harbor evidence.")
	original.run(false, "sync", "--allow", root)
	journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
	_, initial := original.run(false, "checkpoint", "--append-to", journal)

	other, otherRoot := setup(t)
	writeFile(t, otherRoot, "doc.md", "Planted harbor evidence.")
	other.run(false, "sync", "--allow", otherRoot)
	rewriteSQLite(t, other.store, `UPDATE store_identity SET id = x'`+initial["store_id"].(string)+`'`)
	if err := os.Link(original.store+".checkpoint-key", other.store+".checkpoint-key"); err != nil {
		t.Fatal(err)
	}
	_, query := other.run(false, "query", "--full", otherRoot, "harbor")
	receipt, _ := other.run(false, "receipt", "--trail", trailIDOf(query))
	path := filepath.Join(t.TempDir(), "receipt.json")
	if err := os.WriteFile(path, []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), other.binary, "verify", "--receipt", path, "--against", journal).CombinedOutput()
	if err == nil {
		t.Fatalf("receipt with a head absent from the journal was accepted: %s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "receipt checkpoint is not retained in the trusted journal") {
		t.Fatalf("unexpected verification error: %s", out)
	}
}
