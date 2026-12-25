package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startServedDirectoryTest(t *testing.T, run testRun) (endpoint, token string) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "principals.json")
	token = addTestAgent(t, run, config, "writer")
	initStore(t, run)
	daemon := startDaemon(t, run.store, config)
	return daemon.url, token
}

func runServedDirectorySync(t *testing.T, endpoint, token, root string) map[string]any {
	t.Helper()
	code, stdout, stderr := runEndpoint(t, endpoint, token, "", "sync", root)
	if code != 0 {
		t.Fatalf("served directory sync failed: %d %s %s", code, stdout, stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("served directory sync emitted unreadable JSON: %v\n%s", err, stdout)
	}
	return report
}

func requireItemList(t *testing.T, report map[string]any, key string, want ...string) {
	t.Helper()
	raw, _ := report[key].([]any)
	got := make([]string, 0, len(raw))
	for _, item := range raw {
		got = append(got, item.(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v (report %v)", key, got, want, report)
	}
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestServedDirectorySyncTracksFolderEditsAndDeletions(t *testing.T) {
	run, root := setup(t)
	// A collection takes a source that exists, so an offline sync creates it.
	writeFile(t, root, "seed.md", "Seed file.")
	run.run(false, "sync", root)
	run.run(false, "collection", "create", "folder")
	run.run(false, "collection", "add", "folder", root)
	if err := os.Remove(filepath.Join(root, "seed.md")); err != nil {
		t.Fatal(err)
	}
	endpoint, token := startServedDirectoryTest(t, run)
	db := openRawStore(t, run.store)

	writeFile(t, root, "alpha.md", "Marmosets appear in the served folder.")
	writeFile(t, root, "beta/gamma.md", "Otters remain in the served folder.")
	first := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, first, "added", "alpha.md", "beta/gamma.md")
	if first["total_items"] != float64(2) || first["source"] != root || first["root"] != root || first["input"] != "directory" {
		t.Fatalf("initial served directory report = %v", first)
	}

	// Touching only mtimes leaves every item unchanged and writes no item change.
	now := time.Now()
	for _, name := range []string{"alpha.md", "beta/gamma.md"} {
		path := filepath.Join(root, name)
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	before := countRows(t, db, "item_changes")
	second := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, second, "unchanged", "alpha.md", "beta/gamma.md")
	for _, key := range []string{"added", "updated", "deleted"} {
		requireItemList(t, second, key)
	}
	if after := countRows(t, db, "item_changes"); after != before {
		t.Fatalf("mtime-only sync wrote item changes: before %d after %d", before, after)
	}

	writeFile(t, root, "alpha.md", "Marmosets edited in the same item.")
	third := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, third, "updated", "alpha.md")
	requireItemList(t, third, "unchanged", "beta/gamma.md")

	if err := os.Remove(filepath.Join(root, "alpha.md")); err != nil {
		t.Fatal(err)
	}
	fourth := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, fourth, "deleted", "alpha.md")
	requireItemList(t, fourth, "unchanged", "beta/gamma.md")

	code, stdout, stderr := runEndpoint(t, endpoint, token, "", "query", "--full", "--collection", "folder", "marmosets")
	if code != 0 {
		t.Fatalf("served collection query failed: %d %s %s", code, stdout, stderr)
	}
	var query map[string]any
	if err := json.Unmarshal([]byte(stdout), &query); err != nil {
		t.Fatalf("served query emitted unreadable JSON: %v\n%s", err, stdout)
	}
	if lenOf(query, "passages") != 0 {
		t.Fatalf("deleted file remained in served query results: %v", query)
	}
}

func TestServedDirectorySyncReusesOfflineFolderSource(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "alpha.md", "Walruses share one offline and served source.")
	writeFile(t, root, "beta/gamma.md", "The same relative item IDs stay active.")
	run.run(false, "sync", root)
	endpoint, token := startServedDirectoryTest(t, run)

	report := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, report, "unchanged", "alpha.md", "beta/gamma.md")
	for _, key := range []string{"added", "updated", "deleted"} {
		requireItemList(t, report, key)
	}
}

func TestServedDirectorySyncRejectsOversizedEncodedRecordBeforeSending(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", root)
	endpoint, token := startServedDirectoryTest(t, run)
	db := openRawStore(t, run.store)

	// Quotes double when JSON-encoded, so this file is inside the offline byte
	// limit while its encoded document record is outside the served record limit.
	content := strings.Repeat(`"`, 600_000)
	if len(content) >= maxItemRecordBytes {
		t.Fatalf("test file must stay below the offline per-file limit: %d", len(content))
	}
	writeFile(t, root, "big.md", content)
	beforeChanges := countRows(t, db, "item_changes")
	code, stdout, stderr := runEndpoint(t, endpoint, token, "", "sync", root)
	if code == 0 {
		t.Fatalf("oversized encoded record sync succeeded: %s", stdout)
	}
	if stdout != "" {
		t.Fatalf("failed sync emitted a success response: %s", stdout)
	}
	for _, want := range []string{"big.md", "served sync limits the encoded record to 1 MiB", "lower --max-file-bytes or sync offline"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	}
	if after := countRows(t, db, "item_changes"); after != beforeChanges {
		t.Fatalf("oversized encoded record wrote item changes: before %d after %d", beforeChanges, after)
	}
}

func TestDocumentDirectoryRejectsNonPlainRecordsAndBadIdentity(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", root)
	endpoint, token := startServedDirectoryTest(t, run)

	valid := fmt.Sprintf(`{"directory":%q,"record":{"id":"seed.md","text":"a valid directory item"}}`, root)
	status, _, data := postNative(t, endpoint+"/v1/documents", token, []byte(valid))
	if status != http.StatusOK {
		t.Fatalf("valid directory document status = %d: %s", status, data)
	}

	unclean := root + "/../" + filepath.Base(root)
	for _, test := range []struct {
		name string
		body string
	}{
		{"source and directory", fmt.Sprintf(`{"source":"docs","directory":%q,"record":{"id":"x.md","text":"x"}}`, root)},
		{"neither source nor directory", `{"record":{"id":"x.md","text":"x"}}`},
		{"relative directory", `{"directory":"relative/folder","record":{"id":"x.md","text":"x"}}`},
		{"unclean directory", fmt.Sprintf(`{"directory":%q,"record":{"id":"x.md","text":"x"}}`, unclean)},
		{"record path", fmt.Sprintf(`{"directory":%q,"record":{"id":"x.md","text":"x","path":"guide/x"}}`, root)},
		{"origin record", fmt.Sprintf(`{"directory":%q,"record":{"text":"x","time":1,"author":"author","origin_system":"memory","origin_id":"one"}}`, root)},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, _, data := postNative(t, endpoint+"/v1/documents", token, []byte(test.body))
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", status, data)
			}
			if _, code := envelopeError(t, data); code != "invalid_request" {
				t.Fatalf("error code = %q, want invalid_request: %s", code, data)
			}
		})
	}
}

// A directory never synced lists no items: every token reads everything, and
// a first served sync of a new folder starts from this empty list.
func TestItemsListsNothingForANewDirectory(t *testing.T) {
	run, root := setup(t)
	endpoint, token := startServedDirectoryTest(t, run)

	_, data := getNative(t, endpoint+"/v1/items?directory="+url.QueryEscape(root), token, http.StatusOK, "new directory")
	if items, ok := envelopeResult(t, data)["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("new directory items: %s", data)
	}
}

func TestServedDirectoryPreviewDoesNotContactEndpoint(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "alpha.md", "Alpha is selected without network access.")
	writeFile(t, root, "beta/gamma.md", "Gamma is selected without network access.")
	run.run(false, "sync", root)
	db := openRawStore(t, run.store)
	before := countRows(t, db, "item_changes")

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer server.Close()

	code, stdout, stderr := runEndpoint(t, server.URL, "unused", "", "sync", "--preview", root)
	if code != 0 {
		t.Fatalf("served preview failed: %d %s %s", code, stdout, stderr)
	}
	var preview map[string]any
	if err := json.Unmarshal([]byte(stdout), &preview); err != nil {
		t.Fatalf("preview emitted unreadable JSON: %v\n%s", err, stdout)
	}
	if preview["preview"] != true || preview["source"] != root {
		t.Fatalf("preview report = %v", preview)
	}
	var selected []string
	for _, value := range preview["selected"].([]any) {
		selected = append(selected, value.(map[string]any)["item"].(string))
	}
	if !slices.Equal(selected, []string{"alpha.md", "beta/gamma.md"}) {
		t.Fatalf("preview selected %v", selected)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("preview sent %d request(s)", got)
	}
	if after := countRows(t, db, "item_changes"); after != before {
		t.Fatalf("preview changed the store: before %d after %d", before, after)
	}
}

func TestItemsRejectsBadDirectoryIdentity(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", root)
	endpoint, token := startServedDirectoryTest(t, run)

	unclean := root + "/../" + filepath.Base(root)
	for name, directory := range map[string]string{
		"relative": "relative/path",
		"unclean":  unclean,
	} {
		t.Run(name, func(t *testing.T) {
			_, data := getNative(t, endpoint+"/v1/items?directory="+url.QueryEscape(directory), token, http.StatusBadRequest, name+" directory")
			if _, code := envelopeError(t, data); code != "invalid_request" {
				t.Fatalf("error code = %q, want invalid_request: %s", code, data)
			}
		})
	}
}

func TestServedDirectorySyncEscapesSpaceAndPlusInDirectory(t *testing.T) {
	run, base := setup(t)
	root := filepath.Join(base, "folder with space+plus")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	run.run(false, "sync", root)
	writeFile(t, root, "alpha.md", "Alpha survives directory query escaping.")
	writeFile(t, root, "beta.md", "Beta survives directory query escaping.")
	endpoint, token := startServedDirectoryTest(t, run)

	first := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, first, "added", "alpha.md", "beta.md")

	if err := os.Remove(filepath.Join(root, "alpha.md")); err != nil {
		t.Fatal(err)
	}
	second := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, second, "deleted", "alpha.md")
	requireItemList(t, second, "unchanged", "beta.md")
}

func TestServedDirectorySyncDeletesEveryFileThenReportsNothing(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", root)
	writeFile(t, root, "alpha.md", "Alpha is deleted with the whole folder selection.")
	writeFile(t, root, "beta/gamma.md", "Gamma is deleted with the whole folder selection.")
	endpoint, token := startServedDirectoryTest(t, run)

	first := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, first, "added", "alpha.md", "beta/gamma.md")

	for _, name := range []string{"alpha.md", "beta/gamma.md"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	deleted := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, deleted, "deleted", "alpha.md", "beta/gamma.md")
	requireItemList(t, deleted, "unchanged")
	if deleted["total_items"] != float64(0) {
		t.Fatalf("delete-all total_items = %v, want 0: %v", deleted["total_items"], deleted)
	}

	empty := runServedDirectorySync(t, endpoint, token, root)
	for _, key := range []string{"added", "updated", "restored", "unchanged", "deleted", "absent"} {
		requireItemList(t, empty, key)
	}
	if empty["total_items"] != float64(0) {
		t.Fatalf("empty re-run total_items = %v, want 0: %v", empty["total_items"], empty)
	}
}

// TestServedSyncKeepsMarkupRecordsWithinTheLimit sends text that HTML escaping
// would grow sixfold, both as a JSONL record and as a directory file.
func TestServedSyncKeepsMarkupRecordsWithinTheLimit(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", root)
	endpoint, token := startServedDirectoryTest(t, run)
	markup := strings.Repeat("<a> & <b>\n", 40_000)

	raw, err := marshalPlainJSON(map[string]string{"id": "page", "text": markup})
	if err != nil {
		t.Fatal(err)
	}
	stream := string(raw) + "\n" + record("later", "The later walrus record.") + "\n"
	code, stdout, stderr := runEndpoint(t, endpoint, token, stream, "sync", "--source", "pages")
	if code != 0 {
		t.Fatalf("served markup sync failed: %s", stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	requireItemList(t, report, "added", "page", "later")

	writeFile(t, root, "page.md", markup)
	requireItemList(t, runServedDirectorySync(t, endpoint, token, root), "added", "page.md")
	// The stored text is the text sent: an offline sync finds nothing to change.
	if replay := jsonlSync(t, run, "pages", stream); lenOf(replay, "unchanged") != 2 {
		t.Fatalf("offline replay = %v, want both unchanged", replay)
	}

	// A record over the limit gets a code that says so.
	body := fmt.Sprintf(`{"source":"pages","record":%s}`, record("huge", strings.Repeat("x", maxItemRecordBytes)))
	status, _, data := postNative(t, endpoint+"/v1/documents", token, []byte(body))
	if _, code := envelopeError(t, data); status != http.StatusRequestEntityTooLarge || code != "too_large" {
		t.Fatalf("oversized record = %d %s, want 413 too_large", status, data)
	}
}
