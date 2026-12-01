package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// An Obsidian-style vault imports with plain directory sync: notes keep their
// file path as item and path, app state, trash and attachments stay out, a
// repeat run changes nothing, and an edited note becomes a revision in place.
func TestMarkdownVaultSyncKeepsFileLineage(t *testing.T) {
	run, root := setup(t)
	for name, content := range map[string]string{
		"Harbor.md":                 "---\ntags: [harbor]\n---\n# Harbor\nInspection on Friday. See [[Crew]].\n",
		"Crew.md":                   "# Crew\nAda leads the harbor crew.\n",
		"daily/2026-11-30.md":       "Harbor standup moved.\n",
		".obsidian/workspace.md":    "Harbor workspace state.\n",
		".trash/Old harbor.md":      "Harbor note already deleted in the app.\n",
		"attachments/harbor.png":    "not text",
		"attachments/harbor.canvas": `{"nodes":[{"text":"Harbor"}]}`,
	} {
		writeFile(t, root, name, content)
	}
	want := []string{"Crew.md", "Harbor.md", "daily/2026-11-30.md"}
	_, first := run.run(false, "sync", "--allow", root)
	if added := stringsOf(first["added"]); !slices.Equal(added, want) {
		t.Fatalf("vault sync selected %v, want %v", added, want)
	}
	// A copy, checkout or sync client rewrites modification times; that alone
	// is not a change.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(root, "Crew.md"), later, later); err != nil {
		t.Fatal(err)
	}
	_, again := run.run(false, "sync", root)
	if unchanged := stringsOf(again["unchanged"]); !slices.Equal(unchanged, want) || lenOf(again, "added")+lenOf(again, "updated") != 0 {
		t.Fatalf("repeat vault sync changed the store: %v", again)
	}
	writeFile(t, root, "Harbor.md", "# Harbor\nInspection moved to Saturday.\n")
	_, edited := run.run(false, "sync", root)
	if updated := stringsOf(edited["updated"]); !slices.Equal(updated, []string{"Harbor.md"}) || lenOf(edited, "added") != 0 {
		t.Fatalf("edited note was not a revision of the same item: %v", edited)
	}
	_, status := run.run(false, "status", root)
	if status["active_items"] != 3.0 || status["observations"] != 4.0 {
		t.Fatalf("vault status after one edit: %v", status)
	}
	_, queried := run.run(false, "query", root, "saturday")
	passages := hits(queried)
	if len(passages) != 1 || passages[0].(map[string]any)["path"] != "Harbor.md" {
		t.Fatalf("query did not name the source file: %v", queried)
	}
	run.run(false, "verify")
}

func stringsOf(value any) []string {
	var out []string
	for _, item := range value.([]any) {
		out = append(out, item.(string))
	}
	return out
}
