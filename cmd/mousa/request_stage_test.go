package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestServeStagesOnAnOldStore serves a store written before the request stage
// existed. A served query's trail is readable by the read-only CLI once
// folded (busy, never not-found, before that) and the stage is empty after
// shutdown. Old and new trails still verify.
func TestServeStagesOnAnOldStore(t *testing.T) {
	fixture := schema9Fixture(t)
	run := testRun{t: t, binary: cliBinary, store: fixture}
	_, oldTrail := schema9RestoredActivationProof(t, fixture)
	run.run(false, "migrate", "--offline")
	if _, err := os.Stat(fixture + ".stage"); !os.IsNotExist(err) {
		t.Fatalf("offline commands created a stage file: %v", err)
	}
	token := rand.Text()
	config := fmt.Sprintf(`{"principals":[{"id":"reader","token_sha256":%q,"read_sources":["fixture-docs"],"write_sources":[]}]}`, tokenHash(token))
	configPath := filepath.Join(t.TempDir(), "serve-config.json")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	seedTestGrants(t, fixture, configPath)
	daemon := startDaemon(t, fixture, configPath)

	code, out, stderr := runEndpoint(t, daemon.url, token, "", "query", "--source", "fixture-docs", "fixture document")
	if code != 0 {
		t.Fatalf("served query: %d %s", code, stderr)
	}
	var answer struct {
		Trail string `json:"trail"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.Trail == "" {
		t.Fatalf("served answer %q: %v", out, err)
	}
	// The read-only CLI sees the trail once the server folds it.
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, _, stderr := run.runExit("trail", answer.Trail)
		if code == 0 {
			break
		}
		if !strings.Contains(stderr, "busy") || time.Now().After(deadline) {
			t.Fatalf("read-only trail read: %d %s", code, stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	daemon.stop(t)

	var staged int
	if err := openRawStore(t, fixture+".stage").QueryRow(`SELECT count(*) FROM staged`).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("staged after shutdown = %d, %v", staged, err)
	}

	run.run(false, "verify", "--trail", oldTrail)
	run.run(false, "verify", "--trail", answer.Trail)
}
