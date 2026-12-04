package main

import "testing"

func TestQueryLimitOnlyCountsEligiblePassages(t *testing.T) {
	run, _ := setup(t)
	query := func(want string, args ...string) {
		t.Helper()
		_, reply := run.run(false, append([]string{"query", "--full", "--limit", "1"}, args...)...)
		passages := hits(reply)
		if len(passages) != 1 {
			t.Fatalf("query %v: want one passage, got %v", args, passages)
		}
		p, ok := passages[0].(map[string]any)
		if !ok || p["text"] != want {
			t.Fatalf("query %v: want text %q, got %v", args, want, p)
		}
	}
	const old = "quokka quokka"
	const fresh = "quokka seen on a clear afternoon at the north entrance"
	_, original := run.run(false, "remember", "--source", "notes", old)
	run.run(false, "remember", "--source", "notes", "--supersedes", noteIDOf(t, original), fresh)
	query(fresh, "--source", "notes", "quokka")
	query(old, "--source", "notes", "--include-superseded", "quokka")

	const meta = "walrus walrus"
	const content = "walrus observed at low tide beside the harbor entrance"
	run.runInput(`{"id":"layout","path":"_guide/index","text":"walrus walrus"}`+"\n"+record("doc", content)+"\n", false, "sync", "--source", "docs")
	run.runInput(record("outside", "walrus walrus walrus")+"\n", false, "sync", "--source", "outside")
	run.runInput(record("hidden", "walrus walrus walrus walrus")+"\n", false, "sync", "--source", "hidden")
	run.run(false, "withdraw", "--source", "hidden")
	run.run(false, "collection", "create", "sample")
	run.run(false, "collection", "add", "--source", "docs", "sample")
	run.run(false, "collection", "add", "--source", "hidden", "sample")
	query(meta, "--source", "docs", "walrus")
	query(content, "--collection", "sample", "walrus")
}
