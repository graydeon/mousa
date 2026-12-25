package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	staleText = "tidewatch is built, nothing deployed"
	liveText  = "tidewatch is live"
)

// rememberFiller adds unrelated notes, so a term in two notes is rare.
func rememberFiller(t *testing.T, run testRun) {
	t.Helper()
	for _, text := range []string{"The walrus sleeps.", "Cedar grows slowly.", "Harbor lights stay on.", "Tea needs hot water.", "Boats return at dusk."} {
		if code, _, stderr := run.runExit("remember", "--source", "notes", text); code != 0 || stderr != "" {
			t.Fatalf("unrelated note: %d %q", code, stderr)
		}
	}
}

func TestConflictOutput(t *testing.T) {
	run, _ := setup(t)
	_, stale := run.run(false, "remember", "--quiet", "--source", "notes", "--path", "work/plans", staleText)
	_, live := run.run(false, "remember", "--quiet", "--source", "notes", "--path", "infra/services", liveText)
	staleID, liveID := noteIDOf(t, stale), noteIDOf(t, live)
	rememberFiller(t, run)

	_, out, _ := run.runExit("query", "--plain", "--source", "notes", "tidewatch deployed")
	want := "== " + noteFixtureDate(t, live) + " note infra/services " + liveID + "\nconflicts: " + staleID + "\n" + liveText + "\n\n" +
		"== " + noteFixtureDate(t, stale) + " note work/plans " + staleID + "\nconflicts: " + liveID + "\n" + staleText + "\n\n"
	if out != want {
		t.Fatalf("plain conflict:\n%s\nwant\n%s", out, want)
	}
	if header := strings.Fields(strings.SplitN(out, "\n", 2)[0]); len(header) != 5 {
		t.Fatalf("header has %d fields: %v", len(header), header)
	} else if _, err := time.Parse(time.RFC3339, header[1]); err != nil {
		t.Fatal(err)
	}
	_, report := run.run(false, "query", "--source", "notes", "tidewatch deployed")
	first := hits(report)[0].(map[string]any)
	if first["date"] != noteFixtureDate(t, live) || fmt.Sprint(first["conflicts"]) != "["+staleID+"]" {
		t.Fatalf("compact conflict: %v", first)
	}
	_, report = run.run(false, "query", "--full", "--source", "notes", "tidewatch deployed")
	score, _ := hits(report)[0].(map[string]any)["score"].(map[string]any)
	if score["lexical"] == nil || score["recency"] == nil || score["final"] == nil {
		t.Fatalf("full score: %v", score)
	}

	run.run(false, "remember", "--source", "notes", "--supersedes", staleID, "--supersedes", liveID, "tidewatch is deployed")
	_, out, _ = run.runExit("query", "--plain", "--source", "notes", "tidewatch deployed")
	if strings.Contains(out, "conflicts:") || strings.Contains(out, staleID) || strings.Contains(out, liveID) {
		t.Fatalf("conflict remains after supersession:\n%s", out)
	}
}

func TestRememberSuggestsNotesToSupersede(t *testing.T) {
	run, _ := setup(t)
	_, stale := run.run(false, "remember", "--source", "notes", "--path", "work/plans", staleText)
	rememberFiller(t, run)
	run.run(false, "remember", "--source", "other", "tidewatch belongs to another source")
	staleID := noteIDOf(t, stale)

	code, stdout, stderr := run.runExit("remember", "--source", "notes", "--path", "infra/services", liveText)
	liveID := noteIDOf(t, decodeObject(t, stdout))
	want := "mousa: this source has active notes on a similar topic:\n  " + staleID + " " + noteFixtureDate(t, stale) + " work/plans\n" +
		"mousa: if one is out of date, remember a merged note with --supersedes ID --supersedes " + liveID + "\n"
	if code != 0 || stderr != want {
		t.Fatalf("suggestion = %d %q, want %q", code, stderr, want)
	}
	for i, flag := range []string{"--quiet", "--no-suggest"} {
		if code, _, stderr := run.runExit("remember", "--source", "notes", flag, fmt.Sprintf("tidewatch check %d", i)); code != 0 || stderr != "" {
			t.Fatalf("%s: %d %q", flag, code, stderr)
		}
	}
	if code, _, stderr := run.runExit("remember", "--source", "notes", "--supersedes", staleID, "--supersedes", liveID, "tidewatch is deployed"); code != 0 || stderr != "" {
		t.Fatalf("superseding write: %d %q", code, stderr)
	}
}

func TestServedRememberSuggestion(t *testing.T) {
	run, _ := setup(t)
	_, stale := run.run(false, "remember", "--source", "notes", "--path", "work/plans", staleText)
	rememberFiller(t, run)
	config := filepath.Join(t.TempDir(), "serve.json")
	principals := fmt.Sprintf(`{"principals":[
		{"id":"writer","token_sha256":%q}]}`, tokenHash("writer-token"))
	if err := os.WriteFile(config, []byte(principals), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := startDaemon(t, run.store, config)
	code, stdout, stderr := runEndpoint(t, daemon.url, "writer-token", "", "remember", "--source", "notes", liveText)
	if code != 0 || noteIDOf(t, decodeObject(t, stdout)) == "" || !strings.Contains(stderr, noteIDOf(t, stale)+" "+noteFixtureDate(t, stale)+" work/plans\n") {
		t.Fatalf("served suggestion: %d %q", code, stderr)
	}
	// The suggestion is in the read log, but stats counts no read.
	logs, err := filepath.Glob(filepath.Join(filepath.Dir(run.store), "reads-*.log"))
	if err != nil || len(logs) == 0 {
		t.Fatalf("read logs = %v, %v", logs, err)
	}
	if data, err := os.ReadFile(logs[0]); err != nil || !strings.Contains(string(data), " writer ") || !strings.Contains(string(data), " "+suggestionWhy+"\n") {
		t.Fatalf("read log = %q, %v", data, err)
	}
	if _, stats, _ := runEndpoint(t, daemon.url, "writer-token", "", "stats"); !strings.HasPrefix(stats, "0 0 ") || strings.Contains(stats, "\n1 ") {
		t.Fatalf("stats counted a suggestion: %s", stats)
	}
	for _, flag := range []string{"--quiet", "--no-suggest"} {
		if code, _, stderr := runEndpoint(t, daemon.url, "writer-token", "", "remember", "--source", "notes", flag, "tidewatch "+flag); code != 0 || stderr != "" {
			t.Fatalf("%s: %d %q", flag, code, stderr)
		}
	}
}

// An older server knows neither scores nor rare terms, and a broken one must
// not turn a committed write into a failure.
func TestSuggestionToleratesOtherServers(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, reply := range []string{
		`{"result":{"passages":[]}}`,
		`{"error":{"code":"internal"}}`,
		`{"error":{"code":"source_denied"}}`,
		`not json`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/notes" {
				reply := `{"result":{"id":"` + id + `"}}`
				_, _ = w.Write([]byte(reply))
				return
			}
			_, _ = w.Write([]byte(reply))
		}))
		code, stdout, stderr := runEndpoint(t, server.URL, "fixture-token", "", "remember", "--source", "notes", liveText)
		server.Close()
		if code != 0 || stderr != "" || noteIDOf(t, decodeObject(t, stdout)) != id {
			t.Fatalf("reply %s: %d %q %q", reply, code, stdout, stderr)
		}
	}
}

func decodeObject(t *testing.T, data string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(data), &object); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return object
}
