package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
)

func TestReceiptOffline(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc.md", "Harbor pilot checks the seal.")
	run.run(false, "sync", "--allow", root)
	journal := filepath.Join(t.TempDir(), "checkpoints.jsonl")
	before, _ := run.run(false, "checkpoint", "--append-to", journal)
	old, err := checkpoint.Parse([]byte(strings.TrimSuffix(before, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	_, query := run.run(false, "query", "--full", root, "harbor")
	id := trailIDOf(query)
	stderr, _ := run.run(true, "receipt", "--trail", id, "--against", journal)
	if !strings.Contains(stderr, "outside the checkpoint tree") {
		t.Fatalf("unexpected old checkpoint error: %s", stderr)
	}
	code, wire, notice := run.runExit("receipt", "--trail", id)
	if code != 0 || !strings.Contains(notice, "receipt contains query text and caller") {
		t.Fatalf("receipt export code %d, stderr %q", code, notice)
	}
	valid, err := mousa.ParseReceipt([]byte(wire))
	if err != nil {
		t.Fatal(err)
	}
	run.run(false, "checkpoint", "--append-to", journal)
	run.run(false, "query", root, "pilot")
	later, _ := run.run(false, "checkpoint")
	if err := os.Rename(run.store+".checkpoint-key", run.store+".checkpoint-key.saved"); err != nil {
		t.Fatal(err)
	}
	run.run(true, "receipt", "--trail", id)
	retained, _ := run.run(false, "receipt", "--trail", id, "--against", journal)
	if retained != wire {
		t.Fatal("retained checkpoint export changed after growth and key removal")
	}
	// Offline verification must find an older exact head anywhere in the journal.
	history, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, append(history, later...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(run.store, run.store+".saved"); err != nil {
		t.Fatal(err)
	}

	other, otherRoot := setup(t)
	writeFile(t, otherRoot, "other.md", "Other store.")
	other.run(false, "sync", "--allow", otherRoot)
	_, otherHead := other.run(false, "checkpoint", "--init-key")
	otherKey := otherHead["public_key"].(string)
	key := valid.Checkpoint.PublicKey
	isolated := t.TempDir()
	check := func(t *testing.T, receipt mousa.Receipt, wantError string, trust ...string) {
		t.Helper()
		path := filepath.Join(isolated, "receipt.json")
		wire, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(wire, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		verify := exec.CommandContext(t.Context(), cliBinary, append([]string{"verify", "--receipt", path}, trust...)...)
		verify.Dir = isolated
		verify.Env = append(os.Environ(), "MOUSA_ENDPOINT=http://127.0.0.1:1", "MOUSA_CONFIG="+path)
		out, err := verify.CombinedOutput()
		if wantError != "" {
			if err == nil || !strings.Contains(string(out), wantError) {
				t.Fatalf("want %q failure, got %v\n%s", wantError, err, out)
			}
			return
		}
		var result struct {
			History string `json:"history"`
			TrailID string `json:"trail_id"`
		}
		if err != nil || json.Unmarshal(out, &result) != nil || result.TrailID != id {
			t.Fatalf("offline receipt verification: %v\n%s", err, out)
		}
		wantHistory := "unchecked"
		if slices.Contains(trust, "--against") {
			wantHistory = "anchored"
		}
		if result.History != wantHistory {
			t.Fatalf("history = %q, want %q", result.History, wantHistory)
		}
	}

	check(t, valid, "", "--key", key)
	check(t, valid, "", "--key", key, "--store-id", valid.Checkpoint.StoreID)
	check(t, valid, "trusted store ID", "--key", key, "--store-id", otherHead["store_id"].(string))
	check(t, valid, "", "--against", journal)
	check(t, valid, "trusted public key", "--key", otherKey)
	for _, tc := range []struct {
		name, want string
		change     func(*mousa.Receipt)
	}{
		{"trail", "trail bytes do not match", func(r *mousa.Receipt) {
			r.Trail = bytes.Clone(r.Trail)
			r.Trail[0] ^= 1
		}},
		{"proof", "inclusion proof does not match", func(r *mousa.Receipt) {
			r.Inclusion.Path = slices.Clone(r.Inclusion.Path)
			r.Inclusion.Path[0][0] ^= 1
		}},
		{"root", "invalid checkpoint signature", func(r *mousa.Receipt) {
			r.Checkpoint.RootHash[0] ^= 1
		}},
		{"signature", "invalid checkpoint signature", func(r *mousa.Receipt) {
			first := byte('0')
			if r.Checkpoint.Signature[0] == first {
				first = '1'
			}
			r.Checkpoint.Signature = string(first) + r.Checkpoint.Signature[1:]
		}},
		{"older checkpoint", "outside the checkpoint tree", func(r *mousa.Receipt) {
			r.Checkpoint = old
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corrupt := valid
			tc.change(&corrupt)
			check(t, corrupt, tc.want, "--key", key)
		})
	}

	// Commit a structurally invalid trail under a freshly trusted key. A
	// verifier limited to signatures and inclusion would accept both.
	decoded, err := mousa.DecodeTrail(valid.Trail)
	if err != nil || decoded.Packing == nil || decoded.Packing.Used == 0 {
		t.Fatalf("fixture must have packed evidence: %v", err)
	}
	_, syntheticKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	badPacking := bytes.Replace(valid.Trail, fmt.Appendf(nil, `"used":%d`, decoded.Packing.Used),
		fmt.Appendf(nil, `"used":%d`, decoded.Packing.Used+1), 1)
	digest := fmt.Appendf(nil, `"result_sha256":"%s"`, decoded.ResultSHA256)
	badDigest := bytes.Replace(valid.Trail, digest, fmt.Appendf(nil, `"result_sha256":"%064d"`, 0), 1)
	originalID := fmt.Appendf(nil, `"id":"%s",`, decoded.ID)
	withoutID := bytes.Replace(badDigest, originalID, nil, 1)
	badDigest = bytes.Replace(badDigest, originalID, fmt.Appendf(nil, `"id":"%x",`, sha256.Sum256(withoutID)), 1)
	for _, tc := range []struct {
		trail []byte
		want  string
	}{
		{badPacking, "packing total or policy disagrees with replay"},
		{badDigest, "trail schema or identity disagrees with record"},
	} {
		corrupt := valid
		corrupt.Trail = tc.trail
		tree := make(checkpoint.Tree, valid.Inclusion.LeafIndex+1)
		tree[valid.Inclusion.LeafIndex] = mousa.LogLeafHash(tc.trail)
		corrupt.Inclusion, err = tree.ProveInclusion(valid.Inclusion.LeafIndex)
		if err != nil {
			t.Fatal(err)
		}
		corrupt.Checkpoint = checkpoint.Sign(syntheticKey, valid.Checkpoint.StoreID, uint64(len(tree)), tree.Root())
		check(t, corrupt, tc.want, "--key", corrupt.Checkpoint.PublicKey)
	}
}
