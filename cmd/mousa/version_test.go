package main

import (
	"encoding/json"
	"os/exec"
	"testing"
)

func TestVersionReportsSourceCommitWithoutStore(t *testing.T) {
	out, err := exec.Command(cliBinary, "version").Output()
	if err != nil {
		t.Fatalf("version without a store: %v", err)
	}
	var report struct {
		SourceCommit string `json:"source_commit"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("version emitted unreadable JSON: %v\n%s", err, out)
	}
	if report.SourceCommit != "test-commit" {
		t.Fatalf("source_commit = %q, want test-commit", report.SourceCommit)
	}

	run, _ := setup(t)
	_, withStore := run.run(false, "version")
	if withStore["source_commit"] != "test-commit" {
		t.Fatalf("version with a store = %v", withStore)
	}
}
