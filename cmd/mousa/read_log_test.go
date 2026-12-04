package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

func readLogPath(store string, at time.Time) string {
	return filepath.Join(filepath.Dir(store), "reads-"+at.UTC().Format("2006-01")+".log")
}

func readLogRows(t *testing.T, store string) [][]string {
	t.Helper()
	data, err := os.ReadFile(readLogPath(store, time.Now()))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, " ")
		if len(fields) != 4 {
			t.Fatalf("read log line does not have four fields: %q", line)
		}
		rows = append(rows, fields)
	}
	return rows
}

func runReadCLI(t *testing.T, store string, args ...string) (string, string) {
	t.Helper()
	cmd := exec.Command(cliBinary, append([]string{"-store", store}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mousa %v failed: %v\n%s", args, err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

func TestReadLogDirectQueryWhy(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "reads", strings.Join([]string{
		record("first", "shared cedar evidence"),
		record("second", "shared cedar corroboration"),
	}, "\n"))

	before := time.Now().Unix()
	_, result := run.run(false, "query", "--full", "--source", "reads", "--why", "purpose with spaces", "shared cedar")
	after := time.Now().Unix()
	rows := readLogRows(t, run.store)
	if len(rows) != 2 {
		t.Fatalf("query wrote %d read rows, want 2: %v", len(rows), rows)
	}
	passages := hits(result)
	if len(passages) != 2 {
		t.Fatalf("fixture query returned %d passages, want 2", len(passages))
	}
	for i, row := range rows {
		item, _ := passages[i].(map[string]any)["item"].(string)
		if row[1] != "-" || row[2] != item || row[3] != "purpose-with-spaces" {
			t.Fatalf("row %d = %v, want agent -, item %q, reason purpose-with-spaces", i, row, item)
		}
		stamp, err := strconv.ParseInt(row[0], 10, 64)
		if err != nil || stamp < before || stamp > after {
			t.Fatalf("row %d timestamp %q outside [%d,%d]", i, row[0], before, after)
		}
	}

	t.Setenv("MOUSA_HARNESS", "harness/ x%")
	run.run(false, "query", "--full", "--source", "reads", "shared cedar")
	rows = readLogRows(t, run.store)
	if len(rows) != 4 {
		t.Fatalf("second query wrote %d total rows, want 4", len(rows))
	}
	for _, row := range rows[2:] {
		if row[1] != "harness/%20x%25" || row[3] != "-" {
			t.Fatalf("harness row = %v, want escaped harness and missing reason -", row)
		}
	}
}

func readLogDaemon(t *testing.T, run testRun, openMonitor bool) (string, string, string) {
	t.Helper()
	writerToken := "writer-token"
	readerToken := "reader-token"
	config := fmt.Sprintf(`{"principals":[
		{"id":"writer","token_sha256":%q,"read_sources":["docs"],"write_sources":["docs"],"operator":true},
		{"id":"reader","token_sha256":%q,"read_sources":[],"write_sources":[]}
	]}`, tokenHash(writerToken), tokenHash(readerToken))
	configPath := filepath.Join(t.TempDir(), "serve-config.json")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	seedTestGrants(t, run.store, configPath)
	var daemon *daemonHandle
	if openMonitor {
		daemon = startDaemonFlags(t, run.store, configPath, "--open-monitor")
	} else {
		daemon = startDaemon(t, run.store, configPath)
	}
	return daemon.url, writerToken, readerToken
}

func TestReadLogServedQueryPrincipalOnceAndEmptyReads(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "docs", record("a.md", "Walruses read the northern shore.")+"\n")
	t.Setenv("MOUSA_HARNESS", "harness-must-not-win")
	endpoint, writerToken, readerToken := readLogDaemon(t, run, false)

	code, _, stderr := runEndpoint(t, endpoint, writerToken, "", "query", "--full", "--source", "docs", "--why", "served reason", "walruses")
	if code != 0 {
		t.Fatalf("served query failed: %d %s", code, stderr)
	}
	rows := readLogRows(t, run.store)
	if len(rows) != 1 || rows[0][1] != "writer" || rows[0][2] != "a.md" || rows[0][3] != "served-reason" {
		t.Fatalf("served query rows = %v, want one writer/a.md/served-reason row", rows)
	}

	code, _, stderr = runEndpoint(t, endpoint, writerToken, "", "query", "--full", "--source", "docs", "--why", "again", "walruses")
	if code != 0 {
		t.Fatalf("second served query failed: %d %s", code, stderr)
	}
	rows = readLogRows(t, run.store)
	if len(rows) != 2 {
		t.Fatalf("served CLI query wrote %d rows, want exactly one server-side row per read", len(rows))
	}

	for _, tc := range []struct {
		name  string
		token string
		text  string
	}{
		{"denied", readerToken, "walruses"},
		{"empty", writerToken, "no-such-term"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(readLogRows(t, run.store))
			code, out, errout := runEndpoint(t, endpoint, tc.token, "", "query", "--source", "docs", "--why", "must not log", tc.text)
			if tc.name == "denied" {
				if code == 0 {
					t.Fatalf("denied read unexpectedly succeeded: %s", out)
				}
			} else if code != 0 {
				t.Fatalf("%s read failed: %d %s %s", tc.name, code, out, errout)
			}
			if got := len(readLogRows(t, run.store)); got != before {
				t.Fatalf("%s read wrote rows: before %d after %d", tc.name, before, got)
			}
		})
	}
}

func TestWhyReadRecheckNotesAndMetadata(t *testing.T) {
	run, _ := setup(t)
	t.Setenv("MOUSA_HARNESS", "direct-harness")
	jsonlSync(t, run, "docs", record("doc", "Cedar recheck evidence.")+"\n")
	_, queried := run.run(false, "query", "--full", "--source", "docs", "--why", "initial", "cedar")
	trailID := trailIDOf(queried)
	before := len(readLogRows(t, run.store))

	run.run(false, "recheck", "--trail", trailID, "--text", "--why", "check text")
	rows := readLogRows(t, run.store)
	if len(rows) != before+1 || rows[len(rows)-1][1] != "direct-harness" || rows[len(rows)-1][2] != "doc" || rows[len(rows)-1][3] != "check-text" {
		t.Fatalf("direct recheck rows = %v, want one direct%%2Dharness/doc/check-text row", rows[before:])
	}

	before = len(rows)
	run.run(false, "trail", trailID)
	run.run(false, "recheck", "--trail", trailID, "--why", "metadata only")
	if got := len(readLogRows(t, run.store)); got != before {
		t.Fatalf("metadata-only reads wrote rows: before %d after %d", before, got)
	}

	run.run(false, "access", "--source", "memory", "--create", "allow")
	_, note := run.run(false, "remember", "--source", "memory", "Remembered cedar fact.")
	run.run(false, "notes", "export", "--source", "memory", "--why", "export notes")
	rows = readLogRows(t, run.store)
	item, _ := note["item_id"].(string)
	if len(rows) != before+1 || rows[len(rows)-1][2] != item || rows[len(rows)-1][3] != "export-notes" {
		t.Fatalf("notes export rows = %v, want one row for item %q", rows[before:], item)
	}
}

func TestWhyReadRecheckKeptAndNotKept(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "kept", record("doc", "old cedar text")+"\n")
	run.run(false, "access", "--source", "kept", "--history", "on")
	_, queried := run.run(false, "query", "--full", "--source", "kept", "cedar")
	trailID := trailIDOf(queried)
	jsonlSync(t, run, "kept", record("doc", "new cedar text")+"\n")
	before := len(readLogRows(t, run.store))
	_, rechecked := run.run(false, "recheck", "--trail", trailID, "--text", "--why", "kept read")
	rows := readLogRows(t, run.store)
	released, _ := rechecked["released"].([]any)
	if len(released) != 1 || released[0].(map[string]any)["status"] != "kept" {
		t.Fatalf("kept recheck released = %v", rechecked["released"])
	}
	if len(rows) != before+1 || rows[len(rows)-1][2] != "doc" || rows[len(rows)-1][3] != "kept-read" {
		t.Fatalf("kept recheck rows = %v, want one doc/kept-read row", rows[before:])
	}

	jsonlSync(t, run, "plain", record("doc", "old plain text")+"\n")
	_, plainQuery := run.run(false, "query", "--full", "--source", "plain", "plain")
	plainTrail := trailIDOf(plainQuery)
	jsonlSync(t, run, "plain", record("doc", "new plain text")+"\n")
	before = len(readLogRows(t, run.store))
	_, notKept := run.run(false, "recheck", "--trail", plainTrail, "--text", "--why", "gone read")
	released, _ = notKept["released"].([]any)
	if len(released) != 1 || released[0].(map[string]any)["status"] != "not_kept" {
		t.Fatalf("not-kept recheck released = %v", notKept["released"])
	}
	if got := len(readLogRows(t, run.store)); got != before {
		t.Fatalf("not-kept recheck wrote rows: before %d after %d", before, got)
	}
}

func TestWhyReadServedRecheckAndOpenMonitor(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "docs", record("doc", "Cedar monitor evidence.")+"\n")
	t.Setenv("MOUSA_HARNESS", "harness-must-not-win")
	endpoint, writerToken, _ := readLogDaemon(t, run, true)

	status, headers, body := postNative(t, endpoint+"/v1/query", writerToken, []byte(`{"scope":{"source":"docs"},"text":"cedar","why":"monitor seed"}`))
	if status != http.StatusOK {
		t.Fatalf("monitor seed query = %d: %s", status, body)
	}
	result := envelopeResult(t, body)
	trail, _ := result["trail"].(map[string]any)
	trailID, _ := trail["id"].(string)
	requestID := headers.Get("X-Mousa-Request-ID")
	if trailID == "" || requestID == "" {
		t.Fatalf("query result lacks trail or request header: %s %v", body, headers)
	}
	before := len(readLogRows(t, run.store))

	code, _, stderr := runEndpoint(t, endpoint, writerToken, "", "recheck", "--trail", trailID, "--text", "--why", "served check")
	if code != 0 {
		t.Fatalf("served recheck failed: %d %s", code, stderr)
	}
	rows := readLogRows(t, run.store)
	if len(rows) != before+1 || rows[len(rows)-1][1] != "writer" || rows[len(rows)-1][2] != "doc" || rows[len(rows)-1][3] != "served-check" {
		t.Fatalf("served recheck rows = %v, want writer/doc/served-check", rows[before:])
	}

	before = len(rows)
	getNative(t, endpoint+"/v1/requests/"+requestID+"?why=inspect%20read", "", http.StatusOK, "open request content")
	rows = readLogRows(t, run.store)
	if len(rows) != before+1 || rows[len(rows)-1][1] != "-" || rows[len(rows)-1][2] != "doc" || rows[len(rows)-1][3] != "inspect-read" {
		t.Fatalf("unauthenticated open-monitor rows = %v, want -/doc/inspect-read", rows[before:])
	}
	getNative(t, endpoint+"/v1/requests/"+requestID+"?why=operator%20read", writerToken, http.StatusOK, "authenticated request content")
	rows = readLogRows(t, run.store)
	if len(rows) != before+2 || rows[len(rows)-1][1] != "writer" || rows[len(rows)-1][3] != "operator-read" {
		t.Fatalf("authenticated open-monitor rows = %v, want writer/operator-read", rows[before:])
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodHead, endpoint+"/v1/requests/"+requestID+"?why=head", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("HEAD request detail = %d", response.StatusCode)
	}
	if got := len(readLogRows(t, run.store)); got != before+2 {
		t.Fatalf("HEAD request content wrote rows: before %d after %d", before+2, got)
	}
}

func TestReadLogFailureDoesNotFailDirectRead(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "docs", record("doc", "Cedar logging failure evidence.")+"\n")
	if err := os.Mkdir(readLogPath(run.store, time.Now()), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := runReadCLI(t, run.store, "query", "--source", "docs", "--why", "logging failure", "cedar")
	var reply map[string]any
	if err := json.Unmarshal([]byte(stdout), &reply); err != nil || len(hits(reply)) != 1 {
		t.Fatalf("query did not succeed with its passage despite log failure: %v %s", err, stdout)
	}
	if !strings.Contains(stderr, "append read log") {
		t.Fatalf("log failure was not surfaced on stderr: %q", stderr)
	}
}

func TestReadLogAppendFormat(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store.sqlite")
	at := time.Date(2026, 1, 1, 0, 30, 5, 0, time.FixedZone("east", 3600))
	sourceA := mousa.SourceID{1}
	sourceB := mousa.SourceID{2}
	items := []mousa.ReadItem{
		{SourceID: sourceA, ItemID: "a/%\nb\u00a0c"},
		{SourceID: sourceA, ItemID: "a/%\nb\u00a0c"},
		{SourceID: sourceA, ItemID: "-"},
		{SourceID: sourceA, ItemID: "embedded-hyphen"},
		{SourceID: sourceA, ItemID: "same"},
		{SourceID: sourceB, ItemID: "same"},
		{SourceID: sourceA, ItemID: "unicode/é"},
	}
	if err := appendReads(store, at, "harness", "purpose\twith\u00a0space\x00", items); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(filepath.Dir(store), "reads-2025-12.log")
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	want := "1767223805 harness a/%25%0Ab%C2%A0c purpose-with-space-\n" +
		"1767223805 harness %2D purpose-with-space-\n" +
		"1767223805 harness embedded-hyphen purpose-with-space-\n" +
		"1767223805 harness same purpose-with-space-\n" +
		"1767223805 harness same purpose-with-space-\n" +
		"1767223805 harness unicode/é purpose-with-space-\n"
	if string(data) != want {
		t.Fatalf("read log mismatch:\n got %q\nwant %q", data, want)
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("read log mode = %o, want 600", info.Mode().Perm())
	}

	if err := appendReads(store, at, "-", "", []mousa.ReadItem{{SourceID: sourceA}}); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	want += "1767223805 %2D - -\n"
	if string(data) != want {
		t.Fatalf("second append did not retain prior rows:\n got %q\nwant %q", data, want)
	}
}
