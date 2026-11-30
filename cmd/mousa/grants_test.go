package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTrailPrincipal(t *testing.T) {
	run, root := setup(t)
	run.run(false, "access", "--create", "--source", "docs", "allow")
	run.runInput(`{"id":"in","path":"guide/in","text":"walrus inside"}`+"\n"+
		`{"id":"out","path":"guides/out","text":"walrus outside"}`+"\n", false, "sync", "--source", "docs")
	run.run(false, "collection", "create", "sample")
	run.run(false, "collection", "add", "--source", "docs", "sample")
	config := filepath.Join(root, "principals.json")
	args := []string{"--read", "path:docs:manual/", "--read", "path:docs:guide/", "--write", "path:docs:guide/"}
	reader := addTestAgent(t, run, config, "reader", args...)
	run.run(false, "agent", "grant", "reader", "--write", "path:docs:guide/")
	peer := addTestAgent(t, run, config, "peer", args...)
	member := addTestAgent(t, run, config, "member", "--read", "collection:sample")
	empty := addTestAgent(t, run, config, "empty")
	d := startDaemon(t, run.store, config)
	query := func(token string) map[string]any {
		t.Helper()
		status, envelope := postJSON(t, d.url+"/v1/query", token, []byte(`{"scope":{"collection":"sample"},"text":"walrus"}`))
		if status != http.StatusOK && status != http.StatusForbidden {
			t.Fatalf("query: HTTP %d: %v", status, envelope)
		}
		return envelopeResultJSON(t, envelope)
	}
	first, same := query(reader), query(peer)
	firstTrail := first["trail"].(map[string]any)
	firstID := firstTrail["id"].(string)
	memberID := query(member)["trail"].(map[string]any)["id"].(string)
	emptyTrail := query(empty)["trail"].(map[string]any)
	for path, want := range map[string]int{"guide/new": http.StatusOK, "guides/new": http.StatusForbidden, "manual/new": http.StatusForbidden} {
		body := fmt.Appendf(nil, `{"source":"docs","record":{"id":%q,"path":%q,"text":"new entry"}}`, path, path)
		status, reply := postJSON(t, d.url+"/v1/documents", reader, body)
		if status != want {
			t.Fatalf("write at %s: HTTP %d, want %d: %v", path, status, want, reply)
		}
	}
	d.stop(t)

	_, stored := run.run(false, "trail", firstID)
	source := stored["sources"].([]any)[0].(map[string]any)["source_id"].(string)
	db := openRawStore(t, run.store)
	var grantSeq int
	if err := db.QueryRow(`SELECT max(l.seq) FROM log l JOIN grant_events g ON g.id = l.record_id WHERE l.kind = 'grant' AND g.principal = 'reader'`).Scan(&grantSeq); err != nil {
		t.Fatal(err)
	}
	t.Run("principal and digest", func(t *testing.T) {
		want := fmt.Sprintf(`{"grant_seq":%d,"id":"reader","sources":{"%s":["guide/","manual/"]}}`, grantSeq, source)
		got, err := json.Marshal(stored["principal"])
		if err != nil || string(got) != want {
			t.Fatalf("principal = %s, want %s: %v", got, want, err)
		}
		if _, ok := firstTrail["principal"]; ok {
			t.Fatal("served caller view exposed a global log position")
		}
		if firstTrail["result_sha256"] != same["trail"].(map[string]any)["result_sha256"] {
			t.Fatal("principal changed the result digest")
		}
		_, emptyStored := run.run(false, "trail", emptyTrail["id"].(string))
		got, _ = json.Marshal(emptyStored["principal"])
		if string(got) != `{"grant_seq":0,"id":"empty","sources":{}}` {
			t.Fatalf("no-grant principal: %s", got)
		}
		run.run(false, "verify", "--trail", firstID)
	})
	t.Run("show agrees with enforcement", func(t *testing.T) {
		_, show := run.run(false, "agent", "show", "reader")
		got, _ := json.Marshal(show)
		want := fmt.Sprintf(`{"grant_seq":%d,"id":"reader","read":{"sources":{"%s":["guide/","manual/"]},"targets":["path:docs:guide/","path:docs:manual/"]},"write":{"sources":{"%s":["guide/"]},"targets":["path:docs:guide/"]}}`, grantSeq, source, source)
		if string(got) != want {
			t.Fatalf("agent show = %s, want %s", got, want)
		}
		passages := first["passages"].([]any)
		if len(passages) != 1 || passages[0].(map[string]any)["path"] != "guide/in" {
			t.Fatalf("read did not enforce the shown set: %v", passages)
		}
	})
	t.Run("history", func(t *testing.T) {
		run.run(false, "move", "--source", "docs", "--item", "in", "--to", "other/in")
		run.run(false, "verify", "--trail", firstID)
		run.run(false, "agent", "revoke", "reader", "--read", "path:docs:guide/")
		run.run(false, "verify", "--trail", firstID)
		run.run(false, "collection", "remove", "--source", "docs", "sample")
		run.run(false, "verify", "--trail", firstID, "--trail", memberID)
		run.run(false, "verify")
	})
	t.Run("direct query", func(t *testing.T) {
		_, result := run.run(false, "query", "--full", "--source", "docs", "walrus")
		trail := result["trail"].(map[string]any)
		if _, ok := trail["principal"]; ok {
			t.Fatal("direct query recorded a principal")
		}
		run.run(false, "verify", "--trail", trail["id"].(string))
	})
	for _, tc := range []struct{ name, field, change, reason string }{
		{"prefixes", "sources", fmt.Sprintf(`{"%s":["other/"]}`, source), "principal source grants"},
		{"grant sequence", "grant_seq", "0", "principal grant_seq"},
		{"allowed source", "sources", `{}`, "source decision disagrees"},
		{"released path", "sources", fmt.Sprintf(`{"%s":["manual/","other/"]}`, source), "released passage is outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalStore := run.store
			run := run
			run.t, run.store = t, filepath.Join(t.TempDir(), "tampered.sqlite")
			rawExec(t, originalStore, fmt.Sprintf("VACUUM INTO '%s'", run.store))
			// Keep the leaf, projections and outcome consistent so only the grant proof can reject the edit.
			var original []byte
			if err := db.QueryRow(`SELECT record_json FROM trails WHERE lower(hex(id)) = ?`, firstID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			var trail map[string]json.RawMessage
			var principal map[string]json.RawMessage
			if err := json.Unmarshal(original, &trail); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(trail["principal"], &principal); err != nil {
				t.Fatal(err)
			}
			principal[tc.field] = json.RawMessage(tc.change)
			trail["principal"], _ = json.Marshal(principal)
			delete(trail, "id")
			body, _ := json.Marshal(trail)
			id := fmt.Sprintf("%x", sha256.Sum256(body))
			trail["id"] = json.RawMessage(fmt.Sprintf("%q", id))
			forged, _ := json.Marshal(trail)
			leaf := sha256.Sum256(append([]byte{0}, forged...))
			var outcome, outcomeID []byte
			if err := db.QueryRow(`SELECT id, record_json FROM request_outcomes
				WHERE json_extract(CAST(record_json AS TEXT), '$.evidence.trail_id') = ?`, firstID).Scan(&outcomeID, &outcome); err != nil {
				t.Fatal(err)
			}
			outcome = []byte(strings.Replace(string(outcome), firstID, id, 1))
			outcomeLeaf := sha256.Sum256(append([]byte{0}, outcome...))
			if tc.name == "allowed source" || tc.name == "released path" {
				// Keep the grant history and claim consistent, but remove access to the released source or path.
				rows, err := db.Query(`SELECT id, record_json FROM grant_events WHERE principal = 'reader'
					AND direction = 'read' AND json_extract(CAST(record_json AS TEXT), '$.state') = 'on'`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				for rows.Next() {
					var grantID, grant []byte
					if err := rows.Scan(&grantID, &grant); err != nil {
						t.Fatal(err)
					}
					old, new := "path:docs:guide/", "path:docs:other/"
					if tc.name == "allowed source" {
						old, new = `"state":"on"`, `"state":"off"`
					}
					grant = []byte(strings.Replace(string(grant), old, new, 1))
					newID, newLeaf := sha256.Sum256(grant), sha256.Sum256(append([]byte{0}, grant...))
					rawExec(t, run.store, fmt.Sprintf(`
						UPDATE grant_events SET id = x'%[1]x', record_json = x'%[2]x' WHERE id = x'%[3]x';
						UPDATE log SET record_id = x'%[1]x', leaf_hash = x'%[4]x' WHERE kind = 'grant' AND record_id = x'%[3]x';`,
						newID, grant, grantID, newLeaf))
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
			}
			rawExec(t, run.store, fmt.Sprintf(`
				INSERT INTO trails(id, requested_at_usec, record_json)
					SELECT x'%[1]s', requested_at_usec, x'%[2]x' FROM trails WHERE id = x'%[3]s';
				UPDATE trail_sources SET trail_id = x'%[1]s' WHERE trail_id = x'%[3]s';
				UPDATE trail_segments SET trail_id = x'%[1]s' WHERE trail_id = x'%[3]s';
				UPDATE log SET record_id = x'%[1]s', leaf_hash = x'%[4]x' WHERE kind = 'trail' AND record_id = x'%[3]s';
				UPDATE request_outcomes SET record_json = x'%[5]x' WHERE id = x'%[6]x';
				UPDATE log SET leaf_hash = x'%[7]x' WHERE kind = 'request_outcome' AND record_id = x'%[6]x';
				DELETE FROM trails WHERE id = x'%[3]s';`, id, forged, firstID, leaf, outcome, outcomeID, outcomeLeaf))
			for _, args := range [][]string{{"verify", "--trail", id}, {"verify"}} {
				if stderr, _ := run.run(true, args...); !strings.Contains(stderr, tc.reason) {
					t.Fatalf("verification failed for the wrong reason: %s", stderr)
				}
			}
		})
	}
	t.Run("deleted grant row", func(t *testing.T) {
		rawExec(t, run.store, `DELETE FROM grant_events WHERE id = (
			SELECT g.id FROM grant_events g JOIN log l ON l.kind = 'grant' AND l.record_id = g.id
			WHERE g.principal = 'reader' AND g.direction = 'write' ORDER BY l.seq LIMIT 1)`)
		for _, args := range [][]string{{"verify"}, {"verify", "--trail", firstID}} {
			if stderr, _ := run.run(true, args...); !strings.Contains(stderr, "grant") {
				t.Fatalf("verification failed for the wrong reason: %s", stderr)
			}
		}
	})
}

func TestTrailPrincipalAllUsesLoggedSourceExistence(t *testing.T) {
	run, root := setup(t)
	run.run(false, "access", "--create", "--source", "empty", "allow")
	// Reproduce the state between registering a source and logging its first
	// access event. Nothing in the log can yet prove when it was registered.
	rawExec(t, run.store, `DELETE FROM log WHERE kind = 'access_event'; DELETE FROM access_events;`)
	config := filepath.Join(root, "principals.json")
	token := addTestAgent(t, run, config, "reader", "--read", "all")
	d := startDaemon(t, run.store, config)
	code, out, stderr := runEndpoint(t, d.url, token, "", "query", "--full", "--source", "empty", "walrus")
	if code != 0 || !strings.Contains(out, `"outcome": "deny"`) {
		t.Fatalf("unlogged source should still return the usual denied trail: %d %s %s", code, out, stderr)
	}
	d.stop(t)
	var result struct {
		Trail struct{ ID string }
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	run.run(false, "access", "--source", "empty", "allow")
	_, trail := run.run(false, "trail", result.Trail.ID)
	if sources := trail["principal"].(map[string]any)["sources"].(map[string]any); len(sources) != 0 {
		t.Fatalf("all granted a source without evidence at as_of: %v", sources)
	}
	run.run(false, "verify", "--trail", result.Trail.ID)
	run.run(false, "verify")
}

func addTestAgent(t *testing.T, run testRun, config, name string, grants ...string) string {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	run.run(false, append([]string{"agent", "add", name, "--config", config, "--token-file", tokenFile}, grants...)...)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(token))
}

func TestLoggedGrants(t *testing.T) {
	run, _ := setup(t)
	for _, source := range []string{"public", "private"} {
		run.run(false, "access", "--create", "--source", source, "allow")
		run.runInput(record("entry", "Walruses in the "+source+" annex.")+"\n", false, "sync", "--source", source)
	}
	run.run(false, "collection", "create", "sample")
	run.run(false, "collection", "add", "--source", "public", "sample")
	run.run(false, "collection", "add", "--source", "private", "sample")
	config := filepath.Join(t.TempDir(), "principals.json")
	scoped := addTestAgent(t, run, config, "scoped", "--read", "source:public")
	member := addTestAgent(t, run, config, "member", "--read", "collection:sample")
	empty := addTestAgent(t, run, config, "empty")
	all := addTestAgent(t, run, config, "all", "--all")
	d := startDaemon(t, run.store, config)
	call := func(t *testing.T, token, input string, fail bool, args ...string) string {
		t.Helper()
		code, out, stderr := runEndpoint(t, d.url, token, input, args...)
		if (code != 0) != fail || fail && !strings.Contains(out+stderr, "source_denied") {
			t.Fatalf("%v: code %d, stdout %s, stderr %s", args, code, out, stderr)
		}
		return out
	}
	query := func(t *testing.T, token, source string, fail bool) {
		t.Helper()
		call(t, token, "", fail, "query", "--source", source, "walruses")
	}
	t.Run("partial collection", func(t *testing.T) {
		out := call(t, scoped, "", false, "query", "--full", "--collection", "sample", "walruses")
		var full struct {
			Trail struct {
				ID         string `json:"id"`
				NotGranted int    `json:"not_granted"`
			} `json:"trail"`
		}
		if err := json.Unmarshal([]byte(out), &full); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; {
			code, _, stderr := run.runExit("trail", full.Trail.ID)
			if code == 0 {
				break
			}
			if time.Now().After(deadline) || !strings.Contains(stderr, "busy") {
				t.Fatalf("read stored trail: %d %s", code, stderr)
			}
			time.Sleep(20 * time.Millisecond)
		}
		var stored string
		db := openRawStore(t, run.store)
		if err := db.QueryRow(`SELECT CAST(record_json AS TEXT) FROM trails WHERE lower(hex(id)) = ?`, full.Trail.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stored, `"not_granted"`) || full.Trail.NotGranted != 1 ||
			!strings.Contains(out, "public annex") || strings.Contains(out, "private annex") {
			t.Fatalf("unexpected partial collection result: %s", out)
		}
		var deniedID string
		if err := db.QueryRow(`SELECT json_extract(value, '$.source_id')
			FROM json_each(?, '$.sources') WHERE json_extract(value, '$.reasons[0]') = 'not_granted'`, stored).Scan(&deniedID); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, deniedID) {
			t.Fatal("caller saw the ungranted source ID")
		}
		compact := call(t, scoped, "", false, "query", "--collection", "sample", "walruses")
		if !strings.Contains(compact, `"not_granted":1`) {
			t.Fatalf("compact response omitted the count: %s", compact)
		}
	})
	t.Run("live revoke", func(t *testing.T) {
		query(t, scoped, "public", false)
		run.run(false, "agent", "revoke", "scoped", "--read", "source:public")
		query(t, scoped, "public", true)
	})
	t.Run("live membership", func(t *testing.T) {
		query(t, member, "private", false)
		run.run(false, "collection", "remove", "--source", "private", "sample")
		query(t, member, "private", true)
		run.run(false, "collection", "add", "--source", "private", "sample")
		query(t, member, "private", false)
	})
	t.Run("no grants", func(t *testing.T) {
		run.run(false, "access", "--create", "--source", "notes", "allow")
		call(t, empty, "", true, "remember", "--source", "notes", "Denied note.")
		for _, source := range []string{"public", "private"} {
			query(t, empty, source, true)
			call(t, empty, record("denied", "Denied document.")+"\n", true, "sync", "--source", source)
			call(t, empty, "", true, "move", "--source", source, "--item", "entry", "--to", "elsewhere")
		}
		out := call(t, empty, "", false, "query", "--full", "--collection", "sample", "walruses")
		if strings.Contains(out, "annex") || !strings.Contains(out, `"not_granted": 2`) {
			t.Fatalf("empty grants released a collection member or missed its count: %s", out)
		}
	})
	t.Run("all covers future sources", func(t *testing.T) {
		run.run(false, "access", "--create", "--source", "later", "allow")
		run.runInput(record("entry", "Walruses reach the new annex.")+"\n", false, "sync", "--source", "later")
		if out := call(t, all, "", false, "query", "--source", "later", "walruses"); !strings.Contains(out, "new annex") {
			t.Fatalf("future source did not release its passage: %s", out)
		}
	})
	d.stop(t)
	t.Run("audit", func(t *testing.T) {
		_, report := run.run(false, "verify")
		counts := report["record_counts"].(map[string]any)
		if counts["collection_member"] != float64(4) || counts["grant"] != float64(5) {
			t.Fatalf("event counts: %v", counts)
		}
	})
}

func TestPathGrants(t *testing.T) {
	run, root := setup(t)
	run.run(false, "access", "--create", "--source", "memory", "allow")
	run.run(false, "access", "--create", "--source", "docs", "allow")
	_, outside := run.run(false, "remember", "--source", "memory", "--path", "projects/ab/n", "walrus outside")
	run.run(false, "remember", "--source", "memory", "walrus unsorted")
	_, first := run.run(false, "remember", "--source", "memory", "--path", "projects/a/one", "walrus in the first synthetic directory")
	run.run(false, "remember", "--source", "memory", "--path", "projects/a/two", "walrus in the second synthetic directory")
	run.runInput(`{"id":"in","path":"projects/a/in","text":"walrus inside"}`+"\n"+
		`{"id":"out","path":"projects/ab/out","text":"walrus outside"}`+"\n", false, "sync", "--source", "docs")
	config := filepath.Join(root, "principals.json")
	full := addTestAgent(t, run, config, "full", "--source", "memory", "--source", "docs", "--read", "path:memory:projects/a/", "--write", "path:memory:projects/a/")
	scoped := addTestAgent(t, run, config, "scoped", "--read", "path:memory:projects/a/", "--write", "path:memory:projects/a/",
		"--read", "path:docs:projects/a/", "--write", "path:docs:projects/a/", "--write", "path:docs:elsewhere/a/")
	for _, target := range []string{"path:memory:", "path:memory:/", "path:memory:projects//a", "path:memory:Upper/"} {
		run.run(true, "agent", "grant", "scoped", "--read", target)
	}
	d := startDaemon(t, run.store, config)
	post := func(t *testing.T, token, route, body string, want int) map[string]any {
		t.Helper()
		status, envelope := postJSON(t, d.url+"/v1/"+route, token, []byte(body))
		if status != want {
			t.Fatalf("%s: HTTP %d, want %d: %v", body, status, want, envelope)
		}
		if status == http.StatusOK {
			return envelopeResultJSON(t, envelope)
		}
		return nil
	}
	query := func(t *testing.T, token, source, text string, limit int) map[string]any {
		t.Helper()
		return post(t, token, "query", fmt.Sprintf(`{"scope":{"source":%q},"text":%q,"limit":%d}`, source, text, limit), http.StatusOK)
	}
	paths := func(result map[string]any) []string {
		var paths []string
		for _, passage := range result["passages"].([]any) {
			paths = append(paths, passage.(map[string]any)["path"].(string))
		}
		return paths
	}
	t.Run("before limit", func(t *testing.T) {
		base := paths(query(t, full, "memory", "walrus", 10))
		if len(base) != 4 || strings.HasPrefix(base[0], "projects/a/") || strings.HasPrefix(base[1], "projects/a/") {
			t.Fatalf("fixture must rank both denied notes first: %v", base)
		}
		want := slices.DeleteFunc(base, func(path string) bool { return !strings.HasPrefix(path, "projects/a/") })
		if got := paths(query(t, scoped, "memory", "walrus", 2)); !slices.Equal(got, want) {
			t.Fatalf("scoped packet paths %v, want %v", got, want)
		}
	})
	t.Run("full overrides path", func(t *testing.T) {
		post(t, full, "notes", `{"scope":{"source":"memory"},"text":"outside full write","path":"projects/ab/full"}`, http.StatusOK)
		if got := paths(query(t, full, "memory", "outside full write", 1)); !slices.Equal(got, []string{"projects/ab/full"}) {
			t.Fatalf("full read: %v", got)
		}
	})
	t.Run("note writes", func(t *testing.T) {
		for _, tc := range []struct{ name, text, extra string }{
			{"default unsorted", "new unsorted note", ""},
			{"sibling segment", "new sibling note", `,"path":"projects/ab/new"`},
			{"outside supersedes", "new replacement outside grant", fmt.Sprintf(`,"path":"projects/a/allowed","supersedes":[%q]`, outside["id"])},
			{"replay outside", "walrus outside", `,"path":"projects/a/allowed"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				post(t, scoped, "notes", fmt.Sprintf(`{"scope":{"source":"memory"},"text":%q%s}`, tc.text, tc.extra), http.StatusForbidden)
			})
		}
		post(t, scoped, "notes", fmt.Sprintf(`{"scope":{"source":"memory"},"text":"walrus replacement","path":"projects/a/replacement","supersedes":[%q]}`, first["id"]), http.StatusOK)
	})
	t.Run("document writes", func(t *testing.T) {
		for _, record := range []string{
			`{"id":"new","path":"projects/ab/new","text":"denied"}`,
			`{"id":"in","path":"projects/ab/in","text":"denied"}`,
			`{"id":"out","path":"projects/a/out","text":"denied"}`,
			`{"id":"out","deleted":true}`,
		} {
			post(t, scoped, "documents", `{"source":"docs","record":`+record+`}`, http.StatusForbidden)
		}
		post(t, scoped, "documents", `{"source":"docs","record":{"id":"in","text":"walrus inside updated"}}`, http.StatusOK)
	})
	t.Run("moves", func(t *testing.T) {
		for _, body := range []string{
			`{"source":"docs","item":"in","to":"projects/ab/in"}`,
			`{"source":"docs","item":"out","to":"projects/a/out"}`,
			`{"source":"docs","item":"out","to":"projects/ab/out"}`,
			`{"source":"docs","prefix":"projects/","to":"elsewhere/"}`,
		} {
			post(t, scoped, "moves", body, http.StatusForbidden)
		}
		if got := paths(query(t, full, "docs", "walrus inside", 1)); !slices.Equal(got, []string{"projects/a/in"}) {
			t.Fatalf("refused move changed state: %v", got)
		}
	})
	t.Run("historical read", func(t *testing.T) {
		id := query(t, full, "docs", "walrus outside", 1)["trail"].(map[string]any)["id"].(string)
		post(t, full, "moves", `{"source":"docs","item":"out","to":"projects/a/out"}`, http.StatusOK)
		for _, tc := range []struct {
			token string
			want  int
		}{{full, http.StatusOK}, {scoped, http.StatusNotFound}} {
			getNative(t, d.url+"/v1/recheck/"+id, tc.token, tc.want, "historical path")
		}
		post(t, scoped, "notes", fmt.Sprintf(`{"scope":{"source":"memory"},"text":"cite outside","path":"projects/a/cite","citations":[{"trail_id":%q}]}`, id), http.StatusForbidden)
		newID := query(t, scoped, "docs", "walrus outside", 1)["trail"].(map[string]any)["id"].(string)
		getNative(t, d.url+"/v1/recheck/"+newID, scoped, http.StatusOK, "allowed historical path")
		post(t, scoped, "notes", fmt.Sprintf(`{"scope":{"source":"memory"},"text":"cite inside","path":"projects/a/cite","citations":[{"trail_id":%q}]}`, newID), http.StatusOK)
	})
	t.Run("exact grant and revoke", func(t *testing.T) {
		post(t, full, "documents", `{"source":"docs","record":{"id":"neighbor","path":"projects/a/outside","text":"walrus nearby"}}`, http.StatusOK)
		run.run(false, "agent", "revoke", "scoped", "--read", "path:docs:projects/a/")
		run.run(false, "agent", "grant", "scoped", "--read", "path:docs:projects/a/out")
		if got := paths(query(t, scoped, "docs", "walrus", 10)); !slices.Equal(got, []string{"projects/a/out"}) {
			t.Fatalf("exact grant: %v", got)
		}
	})
	t.Run("mixed source scope", func(t *testing.T) {
		result := post(t, scoped, "query", `{"scope":{"sources":["memory","docs"]},"text":"walrus"}`, http.StatusOK)
		got := paths(result)
		if !slices.Contains(got, "projects/a/out") || !slices.Contains(got, "projects/a/two") ||
			slices.Contains(got, "projects/a/outside") || slices.Contains(got, "projects/ab/n") {
			t.Fatalf("mixed scope paths: %v", got)
		}
	})
	d.stop(t)
	run.run(false, "verify")
}

func TestVerifyGrantAndMembershipTampering(t *testing.T) {
	for _, table := range []string{"grant_events", "collection_member_events", "collection_sources"} {
		t.Run(table, func(t *testing.T) {
			run, _ := setup(t)
			run.run(false, "access", "--create", "--source", "public", "allow")
			run.run(false, "collection", "create", "sample")
			run.run(false, "collection", "add", "--source", "public", "sample")
			run.run(false, "agent", "grant", "reader", "--read", "collection:sample")
			run.run(false, "verify")
			stmt := `UPDATE ` + table + ` SET record_json = CAST(replace(CAST(record_json AS TEXT), '"on"', '"off"') AS BLOB)`
			if table == "collection_sources" {
				stmt = `DELETE FROM collection_sources`
			}
			rawExec(t, run.store, stmt)
			stderr, _ := run.run(true, "verify")
			if !strings.Contains(stderr, "leaf hash disagrees") && !strings.Contains(stderr, "membership disagrees") {
				t.Fatalf("verify failed on the wrong check: %s", stderr)
			}
		})
	}
}

func TestMigrateSchema10Grants(t *testing.T) {
	run, root := setup(t)
	file, err := os.Open(filepath.Join("testdata", "schema10_fixture.sqlite.gz"))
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
	if err := os.WriteFile(run.store, data, 0o600); err != nil {
		t.Fatal(err)
	}
	tables := []string{"notes", "note_citations", "trails", "request_admissions", "request_outcomes"}
	digests := make(map[string]string)
	for _, table := range tables {
		_, digests[table] = tableDigest(t, run.store, table)
	}
	if stderr, _ := run.run(true, "migrate"); !strings.Contains(stderr, "--principals") {
		t.Fatalf("schema 10 did not require principals: %s", stderr)
	}
	config := filepath.Join(root, "principals.json")
	writeFile(t, root, "principals.json", fmt.Sprintf(`{"principals":[
		{"id":"reader","token_sha256":%q,"read_sources":["fixture-docs"]},
		{"id":"writer","token_sha256":%q,"read_sources":["second"],"write_sources":["second"]}
	]}`, tokenHash("reader-token"), tokenHash("writer-token")))
	_, migration := run.run(false, "migrate", "--principals", config)
	if migration["schema"] != float64(11) {
		t.Fatalf("unexpected schema: %v", migration)
	}
	run.run(false, "migrate")
	_, verified := run.run(false, "verify")
	counts := verified["record_counts"].(map[string]any)
	if counts["grant"] != float64(3) || counts["collection_member"] != float64(1) {
		t.Fatalf("migration event counts: %v", counts)
	}
	for _, table := range tables {
		if _, digest := tableDigest(t, run.store, table); digest != digests[table] {
			t.Fatalf("migration changed %s", table)
		}
	}
	d := startDaemon(t, run.store, config)
	for _, test := range []struct {
		token, source string
		read, write   bool
	}{
		{"reader-token", "fixture-docs", true, false},
		{"reader-token", "second", false, false},
		{"reader-token", "fixture-notes", false, false},
		{"writer-token", "fixture-docs", false, false},
		{"writer-token", "second", true, true},
		{"writer-token", "fixture-notes", false, false},
	} {
		code, out, stderr := runEndpoint(t, d.url, test.token, "", "query", "--source", test.source, "restored")
		if (code == 0) != test.read {
			t.Errorf("%s read %s: %d %s %s", test.token, test.source, code, out, stderr)
		}
		code, out, stderr = runEndpoint(t, d.url, test.token, "", "remember", "--source", test.source, "A migrated writer can write.")
		if (code == 0) != test.write {
			t.Errorf("%s write %s: %d %s %s", test.token, test.source, code, out, stderr)
		}
	}
	run.run(false, "agent", "revoke", "reader", "--read", "source:fixture-docs")
	if code, _, stderr := runEndpoint(t, d.url, "reader-token", "", "query", "--source", "fixture-docs", "restored"); code == 0 || !strings.Contains(stderr, "source_denied") {
		t.Fatalf("legacy file grant survived revocation: %d %s", code, stderr)
	}
	d.stop(t)
	if strings.Count(d.stderr.String(), "in the principal file are ignored") != 1 {
		t.Fatalf("expected one legacy config warning, got %s", d.stderr)
	}
}
