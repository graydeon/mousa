package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentAddWithoutStore(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "principals.json")
	token := filepath.Join(dir, "agent.token")
	cmd := exec.Command(cliBinary, "agent", "add", "test-agent", "--config", config, "--token-file", token)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("agent add without a store: %v\n%s", err, out)
	}
	principals, err := loadNativeConfig(config)
	if err != nil || len(principals) != 1 || principals[0].id != "test-agent" {
		t.Fatalf("load created credentials: count %d, err %v", len(principals), err)
	}
	info, err := os.Stat(token)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %o", info.Mode().Perm())
	}
}

func TestServedTokenNeedsNoSourceSetup(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("hidden", "withdrawn quokka")+"\n", false, "sync", "--source", "hidden")
	run.run(false, "withdraw", "--source", "hidden")
	config := filepath.Join(t.TempDir(), "principals.json")
	token := func(name string) string {
		t.Helper()
		tokenFile := filepath.Join(t.TempDir(), "token")
		cmd := exec.Command(cliBinary, "agent", "add", name, "--config", config, "--token-file", tokenFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("agent add: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(tokenFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	writer, reader := token("writer"), token("reader")
	daemon := startDaemon(t, run.store, config)
	invoke := func(credential, input string, args ...string) map[string]any {
		t.Helper()
		code, out, stderr := runEndpoint(t, daemon.url, credential, input, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out, stderr)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	invoke(writer, record("doc", "visible quokka document")+"\n", "sync", "--source", "fresh-docs")
	invoke(reader, "", "remember", "--source", "fresh-notes", "shared platypus note")
	for _, tt := range []struct{ token, source, term, want string }{{reader, "fresh-docs", "quokka", "visible quokka document"}, {writer, "fresh-notes", "platypus", "shared platypus note"}, {reader, "hidden", "quokka", ""}} {
		result := invoke(tt.token, "", "query", "--source", tt.source, tt.term)
		passages, ok := result["passages"].([]any)
		if !ok {
			t.Fatalf("invalid query result: %v", result)
		}
		if tt.want == "" {
			if len(passages) != 0 {
				t.Fatalf("withdrawn source released passages: %v", passages)
			}
			continue
		}
		if len(passages) != 1 || passages[0].(map[string]any)["text"] != tt.want {
			t.Fatalf("query %s passages = %v, want %q", tt.source, passages, tt.want)
		}
	}
	if code, _, _ := runEndpoint(t, daemon.url, writer, record("other", "new hidden text")+"\n", "sync", "--source", "hidden"); code == 0 {
		t.Fatal("wrote to withdrawn source")
	}
}

func addTestAgent(t *testing.T, run testRun, config, name string) string {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	run.run(false, "agent", "add", name, "--config", config, "--token-file", tokenFile)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(token))
}
