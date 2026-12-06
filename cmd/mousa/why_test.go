package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func copyGzipFixture(t *testing.T, name, destination string) {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func activityPage(t *testing.T, run testRun, since uint64, extra ...string) map[string]any {
	t.Helper()
	args := append([]string{"changes", "--activity", "--since", strconv.FormatUint(since, 10)}, extra...)
	_, page := run.run(false, args...)
	return page
}

func activityEntries(page map[string]any) []map[string]any {
	rows, _ := page["changes"].([]any)
	entries := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		entries = append(entries, entry)
	}
	return entries
}

func requireActivityWhy(t *testing.T, entries []map[string]any, reason, kind, agent string) {
	t.Helper()
	for _, entry := range entries {
		if entry["why"] == reason && entry["kind"] == kind {
			if entry["agent"] != agent || entry["at_usec"].(float64) <= 0 {
				t.Fatalf("activity row for %q = %v, want agent %s positive at_usec", reason, entry, agent)
			}
			return
		}
	}
	t.Fatalf("missing %s activity row with why %q in %v", kind, reason, entries)
}

func activityHasWhy(entries []map[string]any, reason string) bool {
	for _, entry := range entries {
		if entry["why"] == reason {
			return true
		}
	}
	return false
}

func TestMigrateSchema11WriteWhy(t *testing.T) {
	run, _ := setup(t)
	copyGzipFixture(t, "schema11_fixture.sqlite.gz", run.store)
	tables := []string{"notes", "note_citations", "trails", "request_admissions", "request_outcomes", "grant_events"}
	digests := make(map[string]string)
	for _, table := range tables {
		_, digests[table] = tableDigest(t, run.store, table)
	}
	_, logDigest := tableDigest(t, run.store, "log", "seq", "kind", "record_id", "source_id", "leaf_hash")

	_, migration := run.run(false, "migrate")
	if migration["schema"] != float64(12) {
		t.Fatalf("schema-11 migration = %v, want schema 12", migration)
	}
	_, repeat := run.run(false, "migrate")
	if repeat["schema"] != float64(12) {
		t.Fatalf("repeat migration = %v, want schema 12", repeat)
	}
	_, verified := run.run(false, "verify")
	counts := verified["record_counts"].(map[string]any)
	for _, kind := range []string{"note", "grant", "collection_member"} {
		if counts[kind].(float64) == 0 {
			t.Fatalf("migrated fixture has no %s rows: %v", kind, counts)
		}
	}
	db := openRawStore(t, run.store)
	var legacyRows int
	if err := db.QueryRow(`SELECT count(*) FROM log WHERE kind IN ('trail', 'request_admission', 'request_outcome')`).Scan(&legacyRows); err != nil {
		t.Fatal(err)
	}
	if legacyRows == 0 {
		t.Fatal("schema-11 fixture no longer pins legacy trail/request verification")
	}
	for _, table := range tables {
		if _, digest := tableDigest(t, run.store, table); digest != digests[table] {
			t.Fatalf("schema-12 migration changed %s", table)
		}
	}
	if _, digest := tableDigest(t, run.store, "log", "seq", "kind", "record_id", "source_id", "leaf_hash"); digest != logDigest {
		t.Fatal("schema-12 migration changed existing log identity columns")
	}

	before := activityEntries(activityPage(t, run, 0))
	if len(before) == 0 {
		t.Fatal("owner activity omitted existing write rows")
	}
	for _, entry := range before {
		if _, present := entry["why"]; present {
			t.Fatalf("pre-migration row acquired a why: %v", entry)
		}
	}
	t.Setenv("MOUSA_HARNESS", "fixture-harness")
	run.runInput(record("postmigration", "Cedar evidence after the additive migration.")+"\n", false,
		"sync", "--source", "fixture-docs", "--why", "post migration exact reason")
	after := activityEntries(activityPage(t, run, 0))
	requireActivityWhy(t, after, "post migration exact reason", "added", "fixture-harness")
}

func TestWriteWhyDirect(t *testing.T) {
	run, root := setup(t)
	t.Setenv("MOUSA_HARNESS", "fixture-harness")

	run.run(false, "access", "--source", "docs", "--create", "--why", "direct access allow exact", "allow")
	run.run(false, "access", "--source", "blocked", "--create", "allow")
	run.run(false, "access", "--source", "blocked", "--why", "direct access deny exact", "deny")
	run.run(false, "access", "--source", "docs", "--history", "on", "--why", "direct history exact")

	run.runInput(record("doc", "Cedar evidence first.")+"\n"+record("obsolete", "retire me")+"\n", false,
		"sync", "--source", "docs", "--why", "direct sync add exact")
	run.runInput(record("doc", "Cedar evidence revised.")+"\n", false,
		"sync", "--source", "docs", "--why", "direct sync update exact")
	run.runInput(`{"id":"obsolete","deleted":true}`+"\n", false,
		"sync", "--source", "docs", "--why", "direct sync delete exact")

	tree := filepath.Join(root, "tree")
	writeFile(t, tree, "alpha.md", "Directory cedar evidence.")
	run.run(false, "sync", "--why", "direct directory add exact", tree)
	if err := os.Remove(filepath.Join(tree, "alpha.md")); err != nil {
		t.Fatal(err)
	}
	run.run(false, "sync", "--why", "direct directory retire exact", tree)

	run.run(false, "access", "--source", "notes", "--create", "allow")
	run.run(false, "move", "--source", "docs", "--item", "doc", "--to", "shelf/doc", "--why", "direct move exact")
	_, note := run.run(false, "remember", "--source", "notes", "--why", "direct remember exact", "A durable cedar note.")
	noteID := note["id"].(string)
	run.run(false, "remember", "--source", "notes", "--supersedes", noteID, "--why", "direct supersede exact", "A replacement cedar note.")
	memory := `{"text":"Imported cedar memory.","time":1000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"memory/cedar.md"}` + "\n"
	run.runInput(memory, false, "notes", "import", "--source", "notes", "--why", "direct notes import exact")
	_, docsScoped := run.run(false, "changes", "--since", "0", "--source", "docs")
	if !activityHasWhy(activityEntries(docsScoped), "direct sync update exact") {
		t.Fatalf("scoped changes lost why metadata: %v", docsScoped)
	}

	run.run(false, "withdraw", "--source", "docs", "--why", "direct withdraw exact")

	run.run(false, "collection", "create", "sample")
	run.run(false, "collection", "add", "--source", "docs", "--why", "direct collection add exact", "sample")
	run.run(false, "collection", "remove", "--source", "docs", "--why", "direct collection remove exact", "sample")

	config := filepath.Join(root, "principals.json")
	run.run(false, "agent", "add", "writer", "--config", config, "--read", "source:docs", "--why", "direct agent add exact")
	run.run(false, "agent", "grant", "writer", "--write", "source:docs", "--why", "direct grant exact 100%")
	run.run(false, "agent", "revoke", "writer", "--write", "source:docs", "--why", "direct revoke exact")

	os.Unsetenv("MOUSA_HARNESS")
	run.run(false, "access", "--source", "fallback", "--create", "--why", "direct missing harness exact", "allow")
	os.Setenv("MOUSA_HARNESS", "fixture-harness")

	run.runInput(record("doc", "Cedar evidence revised.")+"\n", false,
		"sync", "--source", "docs", "--why", "direct no-op reason must not appear")

	entries := activityEntries(activityPage(t, run, 0))
	for _, expectation := range []struct{ reason, kind string }{
		{"direct access allow exact", "access_changed"},
		{"direct access deny exact", "access_changed"},
		{"direct history exact", "history_changed"},
		{"direct sync add exact", "added"},
		{"direct sync update exact", "updated"},
		{"direct sync delete exact", "retired"},
		{"direct directory add exact", "added"},
		{"direct directory retire exact", "retired"},
		{"direct move exact", "moved"},
		{"direct remember exact", "note"},
		{"direct supersede exact", "note"},
		{"direct notes import exact", "note"},
		{"direct withdraw exact", "withdrawn"},
		{"direct collection add exact", "collection_member"},
		{"direct collection remove exact", "collection_member"},
		{"direct agent add exact", "grant"},
		{"direct grant exact 100%", "grant"},
		{"direct revoke exact", "grant"},
	} {
		requireActivityWhy(t, entries, expectation.reason, expectation.kind, "fixture-harness")
	}
	requireActivityWhy(t, entries, "direct missing harness exact", "access_changed", "-")
	if activityHasWhy(entries, "direct no-op reason must not appear") {
		t.Fatal("a no-op sync recorded its reason")
	}

	_, blockedScoped := run.run(false, "changes", "--since", "0", "--source", "blocked")
	if len(activityEntries(blockedScoped)) != 0 {
		t.Fatalf("denied source visible in scoped changes: %v", blockedScoped)
	}
	requireActivityWhy(t, entries, "direct access allow exact", "access_changed", "fixture-harness")
	requireActivityWhy(t, entries, "direct access deny exact", "access_changed", "fixture-harness")

	for _, extra := range [][]string{{"--source", "docs"}, {"--collection", "sample"}} {
		args := append([]string{"changes", "--activity", "--since", "0"}, extra...)
		stderr, _ := run.run(true, args...)
		if !strings.Contains(stderr, "--activity") {
			t.Fatalf("owner activity accepted a scope: %s", stderr)
		}
	}

	firstSeq := uint64(entries[0]["seq"].(float64))
	cursorEntries := activityEntries(activityPage(t, run, firstSeq))
	for _, entry := range cursorEntries {
		if uint64(entry["seq"].(float64)) <= firstSeq {
			t.Fatalf("since cursor repeated %d in %v", firstSeq, entry)
		}
	}

	tail := uint64(activityPage(t, run, 0)["next_index"].(float64))
	since := uint64(0)
	if tail > 130 {
		since = tail - 130
	}
	var stream strings.Builder
	for index := range 130 {
		stream.WriteString(record(fmt.Sprintf("page-%03d", index), "pagination cedar evidence") + "\n")
	}
	run.run(false, "access", "--source", "pages", "--create", "allow")
	run.runInput(stream.String(), false, "sync", "--source", "pages", "--why", "direct pagination exact")
	first := activityPage(t, run, since)
	firstEntries := activityEntries(first)
	if len(firstEntries) != 256 || first["more"] != true {
		t.Fatalf("first activity page len/more = %d/%v, want 256/true", len(firstEntries), first["more"])
	}
	second := activityPage(t, run, uint64(first["next_index"].(float64)))
	combined := append(firstEntries, activityEntries(second)...)
	for index := 1; index < len(combined); index++ {
		if uint64(combined[index]["seq"].(float64)) != uint64(combined[index-1]["seq"].(float64))+1 {
			t.Fatalf("activity pages dropped sequence rows around %v and %v", combined[index-1], combined[index])
		}
	}
	requireActivityWhy(t, combined, "direct pagination exact", "added", "fixture-harness")
}

func TestWriteWhyServed(t *testing.T) {
	run, root := setup(t)
	config := filepath.Join(root, "principals.json")
	tokenFile := filepath.Join(root, "writer.token")
	tree := filepath.Join(root, "served-tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	run.run(false, "access", "--source", "served", "--create", "allow")
	run.run(false, "access", "--source", "served-notes", "--create", "allow")
	run.run(false, "sync", "--allow", tree)
	run.run(false, "agent", "add", "writer", "--config", config, "--all", "--token-file", tokenFile)
	tokenBytes, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	t.Setenv("MOUSA_HARNESS", "wrong-harness")
	daemon := startDaemon(t, run.store, config)

	post := func(path string, body string) {
		t.Helper()
		status, _, reply := postNative(t, daemon.url+path, token, []byte(body))
		if status != 200 {
			t.Fatalf("POST %s = %d %s", path, status, reply)
		}
	}
	post("/v1/documents", `{"source":"served","record":{"id":"doc","text":"Served cedar first."},"why":"served native add exact"}`)
	post("/v1/moves", `{"source":"served","item":"doc","to":"shelf/doc","why":"served native move exact"}`)

	code, stdout, stderr := runEndpoint(t, daemon.url, token, record("doc", "Served cedar revised.")+"\n",
		"sync", "--source", "served", "--why", "served cli update exact")
	if code != 0 {
		t.Fatalf("served sync update failed: %d %s %s", code, stdout, stderr)
	}
	post("/v1/documents", `{"source":"served","record":{"id":"doc","deleted":true},"why":"served native delete exact"}`)
	code, stdout, stderr = runEndpoint(t, daemon.url, token, "",
		"remember", "--source", "served-notes", "--why", "served cli note exact", "A served cedar note.")
	if code != 0 {
		t.Fatalf("served note failed: %d %s %s", code, stdout, stderr)
	}

	writeFile(t, tree, "alpha.md", "Served directory cedar evidence.")
	code, stdout, stderr = runEndpoint(t, daemon.url, token, "", "sync", "--why", "served directory exact", tree)
	if code != 0 {
		t.Fatalf("served directory add failed: %d %s %s", code, stdout, stderr)
	}
	if err := os.Remove(filepath.Join(tree, "alpha.md")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runEndpoint(t, daemon.url, token, "", "sync", "--why", "served directory exact", tree)
	if code != 0 {
		t.Fatalf("served directory retirement failed: %d %s %s", code, stdout, stderr)
	}
	daemon.stop(t)

	entries := activityEntries(activityPage(t, run, 0))
	for _, expectation := range []struct{ reason, kind string }{
		{"served native add exact", "added"},
		{"served native move exact", "moved"},
		{"served native delete exact", "retired"},
		{"served cli update exact", "updated"},
		{"served cli note exact", "note"},
		{"served directory exact", "added"},
		{"served directory exact", "retired"},
	} {
		requireActivityWhy(t, entries, expectation.reason, expectation.kind, "writer")
	}
	for _, entry := range entries {
		if entry["agent"] == "wrong-harness" && entry["why"] != nil {
			t.Fatalf("harness overrode the token principal: %v", entry)
		}
	}
}
