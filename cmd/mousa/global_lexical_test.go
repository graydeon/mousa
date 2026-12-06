package main

import (
	"bytes"
	"encoding/hex"
	"testing"
)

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

	const hidden = "walrus walrus walrus walrus walrus"
	run.runInput(`{"id":"concealed","path":"hidden/short","text":"walrus walrus walrus walrus walrus"}`+"\n", false, "sync", "--source", "docs")
	query(meta, "--source", "docs", "walrus")
	query(content, "--collection", "sample", "walrus")
	query(hidden, "--include-hidden", "--collection", "sample", "walrus")
}

func TestQueryTieKeepsInsertionOrder(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("second", "walrus beach")+"\n"+record("first", "walrus shell")+"\n", false, "sync", "--source", "ties")
	_, report := run.run(false, "query", "--full", "--source", "ties", "--limit", "2", "walrus")
	passages := hits(report)
	if len(passages) != 2 {
		t.Fatalf("want two tied passages, got %v", passages)
	}
	const beachSegment = "986307e73d66cccde296ecc17456b130646e7eda940c473b303801ab8b0220c0"
	const shellSegment = "37d36104545ab5595b595a37ce5991f27dddcd57a05a7176575e88ac31de3373"
	beachID, err := hex.DecodeString(beachSegment)
	if err != nil {
		t.Fatal(err)
	}
	shellID, err := hex.DecodeString(shellSegment)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Compare(beachID, shellID) <= 0 {
		t.Fatal("tie fixture insertion order is not the reverse of segment-ID byte order")
	}
	want := []struct {
		item, text, segment string
	}{
		{"second", "walrus beach", beachSegment},
		{"first", "walrus shell", shellSegment},
	}
	for i, passage := range passages {
		got, ok := passage.(map[string]any)
		if !ok {
			t.Fatalf("passage %d has unexpected shape: %v", i, passage)
		}
		if got["item"] != want[i].item || got["text"] != want[i].text || got["segment_id"] != want[i].segment {
			t.Fatalf("passage %d = %v, want item %q text %q segment %q", i, got, want[i].item, want[i].text, want[i].segment)
		}
	}
}
