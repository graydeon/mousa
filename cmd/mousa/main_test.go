package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	modernsqlite "modernc.org/sqlite"
)

// Tests invoke the built CLI against fresh stores and real directories so each
// command exercises store reopening as well as its requested operation.

var cliBinary string

// The executable is immutable across client tests; stores and processes remain
// isolated per test. Build once rather than charge identical builds to every case.
func TestMain(m *testing.M) {
	directory, err := os.MkdirTemp("", "mousa-cli-tests-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cliBinary = filepath.Join(directory, "mousa")
	// Child CLIs must never read the developer's own client configuration or
	// served-store settings.
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(directory, "config"))
	for _, name := range []string{"MOUSA_CONFIG", "MOUSA_ENDPOINT", "MOUSA_TOKEN", "MOUSA_HARNESS"} {
		os.Unsetenv(name)
	}
	cmd := exec.Command("go", "build", "-ldflags", "-X main.sourceCommit=test-commit -X main.releaseVersion=test-release", "-o", cliBinary, ".")
	cmd.Dir = "."
	code := 1
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build mousa CLI: %v\n%s", err, out)
	} else {
		code = m.Run()
	}
	if err := os.RemoveAll(directory); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

type testRun struct {
	t      *testing.T
	binary string
	store  string
}

func (r testRun) run(expectFail bool, args ...string) (string, map[string]any) {
	return r.runInput("", expectFail, args...)
}

// runInput runs the CLI with input on stdin, for the JSONL stream form. An
// empty input leaves stdin as /dev/null, which is an empty stream.
func (r testRun) runInput(input string, expectFail bool, args ...string) (string, map[string]any) {
	r.t.Helper()
	cmd := exec.Command(r.binary, append([]string{"-store", r.store}, args...)...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if !expectFail && err != nil {
		r.t.Fatalf("mousa %v failed: %v\n%s", args, err, stderr.String())
	}
	if expectFail {
		if err == nil {
			r.t.Fatalf("mousa %v unexpectedly succeeded:\n%s", args, out)
		}
		if len(out) != 0 {
			r.t.Fatalf("failed command emitted a success response: %s", out)
		}
		return stderr.String(), nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		r.t.Fatalf("mousa %v emitted unreadable JSON: %v\n%s", args, err, out)
	}
	return string(out), parsed
}

func lenOf(report map[string]any, key string) int {
	if value, ok := report[key].([]any); ok {
		return len(value)
	}
	return 0
}

func setup(t *testing.T) (testRun, string) {
	t.Helper()
	root := t.TempDir()
	return testRun{t: t, binary: cliBinary, store: filepath.Join(t.TempDir(), "local.sqlite")}, root
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalSliceEndToEnd(t *testing.T) {
	run, root := setup(t)

	// 1. Fresh initial import.
	writeFile(t, root, "alpha.md", "# Alpha\n\nMousa retrieves evidence from canonical records.")
	writeFile(t, root, "beta/gamma.md", "The zebra arc ontology lives here.")
	_, sync1 := run.run(false, "sync", root)
	if got := sync1["total_items"].(float64); got != 2 {
		t.Fatalf("initial import total_items = %v, want 2", got)
	}
	if lenOf(sync1, "added") != 2 {
		t.Fatalf("initial import should report 2 added, got %v", sync1["added"])
	}

	// 2. Repeat sync is a no-op: no duplicate logical records.
	_, sync2 := run.run(false, "sync", root)
	if lenOf(sync2, "added") != 0 || lenOf(sync2, "updated") != 0 || lenOf(sync2, "deleted") != 0 {
		t.Fatalf("no-op sync reported changes: %v", sync2)
	}
	if got := lenOf(sync2, "unchanged"); got != 2 {
		t.Fatalf("no-op sync unchanged = %d, want 2", got)
	}

	// 3. Changed content becomes retrievable; old revision loses index rows.
	writeFile(t, root, "alpha.md", "# Alpha rewritten\n\nMarmalade ferrets dominate the new revision.")
	_, sync3 := run.run(false, "sync", root)
	if lenOf(sync3, "updated") != 1 {
		t.Fatalf("update sync should report 1 updated, got %v", sync3["updated"])
	}
	_, query1 := run.run(false, "query", "--full", root, "ferrets")
	if hits := lenOf(query1, "passages"); hits != 1 {
		t.Fatalf("changed content not retrievable: %v", query1)
	}
	if text := query1["passages"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(text, "Marmalade") {
		t.Fatalf("query returned stale text: %v", text)
	}
	_, queryOld := run.run(false, "query", "--full", root, "canonical records")
	if hits := lenOf(queryOld, "passages"); hits != 0 {
		t.Fatalf("old revision still retrievable after update: %v", queryOld)
	}

	// 4. Deleted items are excluded.
	if err := os.Remove(filepath.Join(root, "beta", "gamma.md")); err != nil {
		t.Fatal(err)
	}
	_, sync4 := run.run(false, "sync", root)
	if lenOf(sync4, "deleted") != 1 {
		t.Fatalf("delete sync should report 1 deleted, got %v", sync4["deleted"])
	}
	_, query2 := run.run(false, "query", "--full", root, "zebra arc")
	if hits := lenOf(query2, "passages"); hits != 0 {
		t.Fatalf("deleted content still retrievable: %v", query2)
	}

	// 5. Restart/retry: sync after every step has been "restart" (fresh
	// process each run); a repeat no-op sync confirms state consistency.
	_, sync5 := run.run(false, "sync", root)
	if lenOf(sync5, "added") != 0 || lenOf(sync5, "updated") != 0 {
		t.Fatalf("post-delete resync reported changes: %v", sync5)
	}

	// 6. Provenance resolves the item's stable path.
	_, query3 := run.run(false, "query", "--full", root, "ferrets")
	hit := query3["passages"].([]any)[0].(map[string]any)
	if hit["item"] != "alpha.md" {
		t.Fatalf("evidence provenance item = %v", hit["item"])
	}
}

func TestSigningCommandsRemoved(t *testing.T) {
	run, _ := setup(t)
	for _, tc := range []struct {
		args       []string
		diagnostic string
	}{
		{[]string{"checkpoint"}, `unknown command "checkpoint"`},
		{[]string{"receipt"}, `unknown command "receipt"`},
		{[]string{"verify", "--receipt", "receipt.json"}, "flag provided but not defined: -receipt"},
		{[]string{"verify", "--against", "checkpoint.jsonl"}, "flag provided but not defined: -against"},
	} {
		code, out, stderr := run.runExit(tc.args...)
		if code != 2 || out != "" || !strings.Contains(stderr, tc.diagnostic) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tc.args, code, out, stderr)
		}
	}
}

// A mistake is answered in two lines, and asking for help is not a mistake.
func TestUsageErrorsAreShortAndHelpSucceeds(t *testing.T) {
	run, _ := setup(t)
	home := t.TempDir()
	cli := func(args ...string) (int, string, string) {
		cmd := exec.Command(run.binary, args...)
		cmd.Env = []string{"HOME=" + home}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		var exit *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}
	for _, tc := range []struct {
		args   []string
		reason string
	}{
		{[]string{"query", "--source", "notes", "harbor"}, "no store configured; run mousa init"},
		{[]string{"-store", "x", "-endpoint", "http://127.0.0.1:1", "stats"}, "choose -store or -endpoint"},
		{[]string{"-stroe", "x", "stats"}, "flag provided but not defined: -stroe"},
		{[]string{"-store", "x", "qurey"}, `unknown command "qurey"`},
		{[]string{"-store", "x", "query", "--limt", "3"}, "flag provided but not defined: -limt"},
	} {
		code, out, stderr := cli(tc.args...)
		if code != 2 || out != "" || !strings.Contains(stderr, tc.reason) || strings.Count(stderr, "\n") != 2 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tc.args, code, out, stderr)
		}
	}
	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}, {"query", "--help"}, {"init", "-h"}} {
		code, out, stderr := cli(args...)
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "usage: mousa") {
			t.Errorf("%v: exit %d, stdout %.60q, stderr %.60q", args, code, out, stderr)
		}
	}
}

func TestLocalSliceErrorsAndEdgeCases(t *testing.T) {
	run, root := setup(t)

	// Unknown commands and missing directories fail without success output.
	run.run(true, "frobnicate")
	run.run(true, "sync", filepath.Join(root, "missing-dir"))

	// Non-UTF-8 files are skipped and reported, not fatal.
	if err := os.WriteFile(filepath.Join(root, "binary.bin"), []byte{0xff, 0xfe, 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "ok.md", "readable text about walruses")
	_, sync1 := run.run(false, "sync", root)
	if lenOf(sync1, "skipped") != 1 {
		t.Fatalf("non-UTF-8 file should be skipped, got %v", sync1["skipped"])
	}

	// Rename = delete + add under the new item identity.
	if err := os.Rename(filepath.Join(root, "ok.md"), filepath.Join(root, "renamed.md")); err != nil {
		t.Fatal(err)
	}
	_, sync2 := run.run(false, "sync", root)
	if lenOf(sync2, "deleted") != 1 || lenOf(sync2, "added") != 1 {
		t.Fatalf("rename should report delete+add: %v", sync2)
	}

	// The renamed item is retrievable under its new identity (same content,
	// same segments re-ingested under the new item path).
	_, query1 := run.run(false, "query", "--full", root, "walruses")
	if hits := lenOf(query1, "passages"); hits != 1 {
		t.Fatalf("renamed content should be retrievable: %v", query1)
	}
	// Status reflects the stored source.
	_, status := run.run(false, "status", root)
	if status["collection_state"] != "active" {
		t.Fatalf("status collection_state = %v, want active", status["collection_state"])
	}
}

func TestLocalSliceBudgetBoundsOutput(t *testing.T) {
	run, root := setup(t)
	// One large file: several 4096-byte segments. Budget must bound output.
	var large strings.Builder
	for i := 0; i < 40; i++ {
		large.WriteString("quokkas graze quietly in segment number ")
		large.WriteString(strings.Repeat("x", 4000))
		large.WriteString("\n")
	}
	writeFile(t, root, "large.md", large.String())
	run.run(false, "sync", root)
	_, query := run.run(false, "query", "--full", root, "quokkas")
	if used := passageBytes(query); used > 8192 {
		t.Fatalf("used bytes %v exceed budget %v", used, 8192)
	}
	if hits := len(query["passages"].([]any)); hits < 2 {
		t.Fatalf("expected several segments selected, got %d", hits)
	}
}

func TestLocalSliceRestoresIndexAfterDeletedFileIsRecreated(t *testing.T) {
	run, root := setup(t)
	content := "Marmalade ferrets dominate the northern shore."
	writeFile(t, root, "a.md", content)
	run.run(false, "sync", root)
	if err := os.Remove(filepath.Join(root, "a.md")); err != nil {
		t.Fatal(err)
	}
	run.run(false, "sync", root)
	_, before := run.run(false, "query", "--full", root, "ferrets")
	if lenOf(before, "passages") != 0 {
		t.Fatalf("deleted content still retrievable: %v", before)
	}
	// Recreating the identical file must restore retrieval, not silently leave
	// a stored-but-unindexed revision behind.
	writeFile(t, root, "a.md", content)
	_, sync := run.run(false, "sync", root)
	if got := lenOf(sync, "restored"); got != 1 {
		t.Fatalf("recreated file should be reported restored, got %d: %v", got, sync)
	}
	if got := lenOf(sync, "unchanged"); got != 0 {
		t.Fatalf("recreated file must not be reported unchanged: %v", sync)
	}
	if got := lenOf(sync, "added"); got != 0 {
		t.Fatalf("recreated file must not be a new item: %v", sync)
	}
	if got := lenOf(sync, "deleted"); got != 0 {
		t.Fatalf("recreated file must not be reported deleted again: %v", sync)
	}
	_, after := run.run(false, "query", "--full", root, "ferrets")
	if lenOf(after, "passages") != 1 {
		t.Fatalf("recreated content not retrievable: %v", after)
	}
}

func TestLocalSliceRevertsToStoredRevisionContent(t *testing.T) {
	run, root := setup(t)
	older := "The older revision mentions aardvarks."
	writeFile(t, root, "a.md", older)
	run.run(false, "sync", root)
	writeFile(t, root, "a.md", "The newer revision mentions beetles.")
	run.run(false, "sync", root)
	// Reverting the file to content the store already accepted must succeed:
	// the revision's delivery evidence is its first acceptance, not the new
	// modification time.
	writeFile(t, root, "a.md", older)
	_, revert := run.run(false, "sync", root)
	if lenOf(revert, "updated") != 1 || lenOf(revert, "restored") != 0 {
		t.Fatalf("revert of an active item should report one update, got %v", revert)
	}
	_, stale := run.run(false, "query", "--full", root, "beetles")
	if lenOf(stale, "passages") != 0 {
		t.Fatalf("reverted-away revision still retrievable: %v", stale)
	}
	_, restored := run.run(false, "query", "--full", root, "aardvarks")
	if lenOf(restored, "passages") != 1 {
		t.Fatalf("reverted-to revision not retrievable: %v", restored)
	}
	for range 3 {
		_, repeated := run.run(false, "sync", root)
		if lenOf(repeated, "unchanged") != 1 || lenOf(repeated, "updated") != 0 || lenOf(repeated, "restored") != 0 {
			t.Fatalf("repeated sync after revert must be unchanged: %v", repeated)
		}
	}
}

func TestLocalSliceEmptyFileIsStoredWithoutRetrievableText(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "empty.md", "")
	writeFile(t, root, "ok.md", "Readable text about walruses.")
	_, sync := run.run(false, "sync", root)
	if got := lenOf(sync, "added"); got != 2 {
		t.Fatalf("empty file must be stored, not fatal; added = %d: %v", got, sync)
	}
	if got := lenOf(sync, "skipped"); got != 0 {
		t.Fatalf("empty file is valid UTF-8 and must not be skipped: %v", sync)
	}
	if got := lenOf(sync, "unchanged"); got != 0 {
		t.Fatalf("first sync of an empty file is an addition, not unchanged: %v", sync)
	}
	_, emptyQuery := run.run(false, "query", "--full", root, "walruses")
	for _, hit := range emptyQuery["passages"].([]any) {
		if item := hit.(map[string]any)["item"].(string); item == "empty.md" {
			t.Fatalf("empty item must not be retrievable: %v", emptyQuery)
		}
	}
	// A later sync reports the empty item as unchanged, not as a repeated add.
	_, resync := run.run(false, "sync", root)
	if got := lenOf(resync, "unchanged"); got != 2 {
		t.Fatalf("resync unchanged = %d, want 2: %v", got, resync)
	}
}

func TestLocalSliceNormalizedFilesRemainUnchanged(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "crlf.md", "Walrus colony\r\nNorthern shore\r\n")
	writeFile(t, root, "bom.md", "\ufeffWalrus habitat\n")
	run.run(false, "sync", root)
	_, resync := run.run(false, "sync", root)
	if lenOf(resync, "unchanged") != 2 || lenOf(resync, "updated") != 0 {
		t.Fatalf("normalization must not change raw-content retry identity: %v", resync)
	}
	_, query := run.run(false, "query", "--full", root, "walrus")
	if lenOf(query, "passages") != 2 {
		t.Fatalf("normalized files must both remain retrievable: %v", query)
	}
}

func TestLocalSliceAtSignPathsRemainDistinct(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc", "Walrus baseline")
	writeFile(t, root, "doc@draft.md", "Walrus draft")
	writeFile(t, root, "nested@folder/note@review.md", "Walrus review")
	run.run(false, "sync", "--all-text", root)
	_, query := run.run(false, "query", "--full", root, "walrus")
	want := map[string]bool{"doc": true, "doc@draft.md": true, "nested@folder/note@review.md": true}
	for _, raw := range query["passages"].([]any) {
		item := raw.(map[string]any)["item"].(string)
		if !want[item] {
			t.Fatalf("unexpected or duplicate item %q: %v", item, query)
		}
		delete(want, item)
	}
	if len(want) != 0 {
		t.Fatalf("missing items: %v; query: %v", want, query)
	}
	if err := os.Remove(filepath.Join(root, "doc")); err != nil {
		t.Fatal(err)
	}
	_, sync := run.run(false, "sync", "--all-text", root)
	if lenOf(sync, "deleted") != 1 || lenOf(sync, "unchanged") != 2 {
		t.Fatalf("deleting a prefix item must leave longer names unchanged: %v", sync)
	}
	_, after := run.run(false, "query", "--full", root, "walrus")
	if lenOf(after, "passages") != 2 {
		t.Fatalf("deleting a prefix item removed other items: %v", after)
	}
}

// A query against a source must not see another source's items.
func TestLocalSliceQueryIsScopedToItsSource(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "only.md", "Private walrus colony on the southern cliff.")
	run.run(false, "sync", root)
	run.runInput(record("leaked.md", "Private walrus colony details."), false, "sync", "--source", "pipeline/other")
	_, scoped := run.run(false, "query", "--full", root, "walrus")
	for _, hit := range scoped["passages"].([]any) {
		if item := hit.(map[string]any)["item"].(string); item == "leaked.md" {
			t.Fatalf("query leaked another source's item: %v", scoped)
		}
	}
	_, stream := run.runInput("", false, "query", "--full", "--source", "pipeline/other", "walrus")
	if item := firstItem(t, stream); item != "leaked.md" {
		t.Fatalf("stream source query did not return its own item: %v", stream)
	}
}

func TestLocalSliceStatusSeparatesCurrentItemsFromHistory(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc", "Old walrus observations.")
	run.run(false, "sync", "--all-text", root)
	writeFile(t, root, "doc", "New ferret observations.")
	run.run(false, "sync", "--all-text", root)
	_, updated := run.run(false, "status", root)
	if updated["active_items"] != float64(1) || updated["observations"] != float64(2) {
		t.Fatalf("status confuses active items with history: %v", updated)
	}
	if err := os.Remove(filepath.Join(root, "doc")); err != nil {
		t.Fatal(err)
	}
	run.run(false, "sync", "--all-text", root)
	_, deleted := run.run(false, "status", root)
	if deleted["active_items"] != float64(0) || deleted["observations"] != float64(2) {
		t.Fatalf("deletion removed history or retained activation: %v", deleted)
	}
}

// runExitInput runs the CLI with input on stdin and reports its exit code, stdout and stderr. The
// exact code is part of the command contract: 2 for an invalid invocation, 1 for a rejected
// operation.
func (r testRun) runExitInput(input string, args ...string) (int, string, string) {
	r.t.Helper()
	cmd := exec.Command(r.binary, append([]string{"-store", r.store}, args...)...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		r.t.Fatalf("run %v: %v", args, err)
	}
	return exitErr.ExitCode(), stdout.String(), stderr.String()
}

func (r testRun) runExit(args ...string) (int, string, string) {
	return r.runExitInput("", args...)
}

// rawExec runs one statement outside the CLI so a test can inject a damaged stored record.
func rawExec(t *testing.T, path, statement string) {
	t.Helper()
	connector, err := modernsqlite.NewConnector("file:" + path + "?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	defer db.Close()
	if _, err := db.Exec(statement); err != nil {
		t.Fatalf("raw exec %q: %v", statement, err)
	}
}

func openRawStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	connector, err := modernsqlite.NewConnector("file:" + path + "?mode=ro&_query_only=1")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// tableDigest reports one table's row count and a digest of the selected columns, so a test compares the
// exact stored bytes rather than a count alone. No column list means every column.
func tableDigest(t *testing.T, path, table string, columns ...string) (int, string) {
	t.Helper()
	db := openRawStore(t, path)
	selected := "*"
	if len(columns) != 0 {
		selected = strings.Join(columns, ",")
	}
	rows, err := db.Query(`SELECT ` + selected + ` FROM ` + table + ` ORDER BY 1`)
	if err != nil {
		t.Fatalf("scan %s: %v", table, err)
	}
	defer rows.Close()
	columnNames, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	count := 0
	for rows.Next() {
		values := make([]any, len(columnNames))
		pointers := make([]any, len(columnNames))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatalf("scan %s row: %v", table, err)
		}
		for _, value := range values {
			switch typed := value.(type) {
			case nil:
				hash.Write([]byte{0})
			case []byte:
				fmt.Fprintf(hash, "%d:", len(typed))
				hash.Write(typed)
			case int64:
				fmt.Fprintf(hash, "i%d;", typed)
			case string:
				fmt.Fprintf(hash, "s%d:%s;", len(typed), typed)
			default:
				fmt.Fprintf(hash, "%v;", typed)
			}
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count, hex.EncodeToString(hash.Sum(nil))
}

// Commands that only work on what is stored refuse a mistyped store path and
// create nothing there.
func TestMistypedStoreIsNotCreated(t *testing.T) {
	for _, args := range [][]string{
		{"status", "--source", "x"},
		{"withdraw", "--source", "x"},
		{"hide", "--source", "x", "item"},
		{"move", "--source", "x", "--item", "item", "--to", "other"},
	} {
		run, _ := setup(t)
		if stderr, _ := run.run(true, args...); !strings.Contains(stderr, "no such file") && !strings.Contains(stderr, "unable to open database file") {
			t.Errorf("%s: stderr = %q", args[0], stderr)
		}
		if _, err := os.Stat(run.store); !os.IsNotExist(err) {
			t.Errorf("%s created the store: %v", args[0], err)
		}
	}
}
