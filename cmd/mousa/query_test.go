package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func passageBytes(report map[string]any) int {
	used := 0
	for _, raw := range hits(report) {
		passage, _ := raw.(map[string]any)
		text, _ := passage["text"].(string)
		used += len(text)
	}
	return used
}

func TestQueryBudgetAndPassages(t *testing.T) {
	run, _ := setup(t)
	const source = "query-policy"
	jsonlSync(t, run, source, strings.Join([]string{
		record("a", "apple"), record("b", "banana filler"), record("c", "orange distractor"),
	}, "\n"))
	original := querySource(t, run, source, "apple banana banana")
	if firstItem(t, original) != "b" {
		t.Fatalf("repetition did not contribute to the ranking: %v", original)
	}
	_, packed := run.run(false, "query", "--full", "--budget-bytes", "5", "--source", source, "apple banana banana")
	if len(hits(packed)) != 1 || firstItem(t, packed) != "a" || passageBytes(packed) != 5 {
		t.Fatalf("packing did not skip the oversized first candidate and continue: %v", packed)
	}
	hit := hits(packed)[0].(map[string]any)
	if hit["text"] != "apple" || hit["content_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("apple"))) {
		t.Fatalf("released text disagrees with its content digest: %v", hit)
	}
	jsonlSync(t, run, source, record("unicode", "é"))
	_, tooSmall := run.run(false, "query", "--full", "--budget-bytes", "1", "--source", source, "é")
	if len(hits(tooSmall)) != 0 || passageBytes(tooSmall) != 0 {
		t.Fatalf("byte budget was treated as a character budget: %v", tooSmall)
	}
	_, fits := run.run(false, "query", "--full", "--budget-bytes", "2", "--source", source, "é")
	if firstItem(t, fits) != "unicode" || passageBytes(fits) != 2 {
		t.Fatalf("exact UTF-8 byte boundary did not fit: %v", fits)
	}
	missing := querySource(t, run, source, "absentword")
	if len(hits(missing)) != 0 {
		t.Fatalf("empty lexical result was not empty: %v", missing)
	}
	run.run(true, "query", "--mode", "vector", "--source", source, "apple")
	run.run(true, "query", "--budget-bytes", "0", "--source", source, "apple")
	run.run(true, "query", "--policy", "dedup", "--source", source, "apple")
}

func TestQueryAuthorizationRevisionAndWithdrawal(t *testing.T) {
	run, root := setup(t)
	const oldText = "Cedar launch is Tuesday."
	const newText = "Cedar launch moved to Friday."
	writeFile(t, root, "schedule.md", oldText)
	run.run(false, "sync", "--allow", root)
	_, original := run.run(false, "query", "--full", root, "cedar")
	oldHit := hits(original)[0].(map[string]any)
	jsonlSync(t, run, "peer", record("peer-note", "Cedar peer collection."))
	writeFile(t, root, "schedule.md", newText)
	run.run(false, "sync", root)
	_, revised := run.run(false, "query", "--full", root, "cedar")
	if len(hits(revised)) != 1 || hits(revised)[0].(map[string]any)["text"] != newText {
		t.Fatalf("revision query mixed stale or peer-source evidence: %v", revised)
	}
	run.run(false, "access", root, "deny")
	deniedJSON, denied := run.run(false, "query", "--full", root, "cedar")
	if denied["access"] != "deny" || len(hits(denied)) != 0 {
		t.Fatalf("source denial did not stop retrieval: %v", denied)
	}
	for _, forbidden := range []string{oldText, newText, oldHit["segment_id"].(string), oldHit["content_sha256"].(string)} {
		if strings.Contains(deniedJSON, forbidden) {
			t.Fatalf("denied query released source evidence: %s", deniedJSON)
		}
	}
	run.run(false, "access", root, "allow")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	run.run(true, "sync", root)
	run.run(false, "withdraw", root)
	run.run(false, "access", root, "allow")
	withdrawnJSON, withdrawn := run.run(false, "query", "--full", root, "cedar")
	if withdrawn["access"] != "deny" || len(hits(withdrawn)) != 0 {
		t.Fatalf("access allow overrode source withdrawal: %v", withdrawn)
	}
	if strings.Contains(withdrawnJSON, newText) {
		t.Fatalf("withdrawn query released source evidence: %s", withdrawnJSON)
	}
	if firstItem(t, querySource(t, run, "peer", "cedar")) != "peer-note" {
		t.Fatal("withdrawal affected a different source")
	}
}

func TestCLIQueryResultStable(t *testing.T) {
	run, _ := setup(t)
	const source = "digest-stable"
	jsonlSync(t, run, source, record("doc", "Stable digest evidence about otters."))
	first := querySource(t, run, source, "otters")
	second := querySource(t, run, source, "otters")
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("identical queries produced different results: %v vs %v", first, second)
	}
	run.run(false, "query", "--full", "--source", source, "--limit", "200", "otters")
	run.run(true, "query", "--full", "--source", source, "--limit", "201", "otters")
}

func TestQueryInterspersedFlags(t *testing.T) {
	run, root := setup(t)
	const source = "query-flags"
	jsonlSync(t, run, source, record("one", "apple"))
	writeFile(t, root, "one.md", "apple")
	run.run(false, "sync", "--allow", root)

	for _, tc := range []struct {
		name string
		args []string
		hits int
	}{
		{"before", []string{"--source", source, "--budget-bytes", "5", "--full", "apple"}, 1},
		{"after", []string{"--source", source, "apple", "--full", "--budget-bytes", "5"}, 1},
		{"between", []string{"--budget-bytes", "1", root, "--budget-bytes=5", "apple", "--full"}, 1},
		{"terminator", []string{root, "--full", "--budget-bytes", "5", "--", "--apple"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := run
			sub.t = t
			_, result := sub.run(false, append([]string{"query"}, tc.args...)...)
			if len(hits(result)) != tc.hits {
				t.Fatalf("query parsing returned %d passages, want %d: %v", len(hits(result)), tc.hits, result)
			}
		})
	}

	for _, tc := range []struct{ arg, want string }{
		{"--not-a-query-flag", "flag provided but not defined: -not-a-query-flag"},
		{"--budget-bytes", "flag needs an argument: -budget-bytes"},
	} {
		stderr, _ := run.run(true, "query", "--source", source, "apple", tc.arg)
		if !strings.Contains(stderr, tc.want) {
			t.Errorf("query with %s: want %q, got %q", tc.arg, tc.want, stderr)
		}
	}
}
