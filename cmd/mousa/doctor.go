package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/sqlite"
)

const (
	latencyTarget = 20 * time.Millisecond
	latencyRuns   = 7
)

// doctorCommand checks the installation and prints one line per check.
func doctorCommand(ctx context.Context, storePath string, client *nativeClient, args []string) error {
	flags := newCommandFlags("doctor")
	claudeDir := flags.String("claude-dir", "", "Claude Code configuration directory")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 {
		return usageError{"doctor takes no arguments"}
	}
	dir, err := resolveClaudeDir(*claudeDir)
	if err != nil {
		return err
	}
	failed := false
	report := func(state, name, detail string) {
		failed = failed || state == "fail"
		fmt.Printf("%s %s %s\n", state, name, detail)
	}
	executable, err := os.Executable()
	if err != nil {
		report("fail", "binary", "cannot resolve the path of this binary")
	} else {
		report("ok", "binary", executable+" commit "+buildCommit())
	}
	switch {
	case client != nil:
		checkServed(ctx, client, report)
	case storePath == "":
		report("fail", "store", "none configured; run mousa init")
	default:
		checkStore(ctx, storePath, report)
	}
	if command := checkHooks(dir, executable, report); command != nil {
		checkLatency(ctx, command, report)
	} else {
		report("warn", "latency", "not measured; no usable hook")
	}
	if failed {
		return errors.New("doctor found failures")
	}
	return nil
}

func checkStore(ctx context.Context, path string, report func(state, name, detail string)) {
	store, err := sqlite.OpenReadOnly(ctx, path)
	if err != nil {
		report("fail", "store", err.Error())
		return
	}
	defer store.Close()
	// quick_check, not verify: verify copies the whole store.
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: store.Path(), RawQuery: "mode=ro"}).String())
	if err != nil {
		report("fail", "store", err.Error())
		return
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil || result != "ok" {
		report("fail", "store", "quick_check failed: "+path)
		return
	}
	report("ok", "store", path)
	sets, err := store.Collections(ctx)
	if err != nil {
		report("fail", "collection", err.Error())
		return
	}
	for _, set := range sets {
		if set.Name == initCollection && len(set.Sources) != 0 {
			return
		}
	}
	report("warn", "collection", "recall is missing or empty; run mousa init")
}

func checkServed(ctx context.Context, client *nativeClient, report func(state, name, detail string)) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := client.post(ctx, "/v1/query", nativeQuery{
		nativeLabels: nativeLabels{Client: client.metadata, Why: "doctor"},
		Scope:        nativeScope{Collection: initCollection}, Text: "mousa doctor", Limit: 1,
	})
	var failure *nativeRequestError
	switch {
	case err == nil:
		report("ok", "store", "served at "+client.base)
	case errors.As(err, &failure) && failure.code == "source_denied":
		report("warn", "store", "served at "+client.base+" but collection recall is missing; see \"Share a store on loopback\" in docs/USAGE.md")
	default:
		report("fail", "store", "served at "+client.base+": "+err.Error())
	}
}

// checkHooks returns the program and arguments of the installed failure hook
// when it can be run.
func checkHooks(dir, executable string, report func(state, name, detail string)) []string {
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		report("fail", "hooks", "cannot read settings.json; run mousa hooks install")
		return nil
	}
	settings, err := parseObject(data)
	if err != nil {
		report("fail", "hooks", "settings.json: "+err.Error())
		return nil
	}
	hooks, _ := parseObject(settings.get("hooks"))
	var failureHook []string
	for _, want := range wantedHooks {
		var groups []json.RawMessage
		_ = json.Unmarshal(hooks.get(want.event), &groups)
		var words []string
		for _, raw := range groups {
			group := splitGroup(raw, executable)
			if group.matcher != want.matcher {
				continue
			}
			for _, entry := range group.ours {
				var hook struct{ Command string }
				_ = json.Unmarshal(entry, &hook)
				if found := hookWords(hook.Command, executable); slices.Contains(found, want.argument) {
					words = found
				}
			}
		}
		name := "hook-" + want.argument
		if words == nil {
			report("fail", name, "not installed; run mousa hooks install")
			continue
		}
		info, err := os.Stat(words[0])
		if err != nil || !filepath.IsAbs(words[0]) || info.IsDir() || info.Mode()&0o111 == 0 {
			report("fail", name, "not an executable: "+words[0])
			continue
		}
		if words[0] != executable {
			report("warn", name, "runs a different binary: "+words[0])
		} else {
			report("ok", name, words[0])
		}
		if want.argument == wantedHooks[0].argument {
			failureHook = words
		}
	}
	return failureHook
}

// checkLatency times the installed hook on a synthetic failure. Its state and
// log go to a temporary directory.
func checkLatency(ctx context.Context, command []string, report func(state, name, detail string)) {
	dir, err := os.MkdirTemp("", "mousa-doctor-")
	if err != nil {
		report("warn", "latency", "cannot create a temporary directory")
		return
	}
	defer os.RemoveAll(dir)
	payload := `{"session_id":"mousa-doctor","cwd":"/","hook_event_name":"PostToolUseFailure","tool_name":"Bash",` +
		`"tool_use_id":"mousa-doctor","tool_input":{"command":"mousa-doctor"},"error":"Exit code 1\nmousa doctor synthetic error"}`
	var times []time.Duration
	for range latencyRuns {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		run := exec.CommandContext(ctx, command[0], command[1:]...)
		run.Stdin = strings.NewReader(payload)
		run.Env = append(os.Environ(), "MOUSA_HOOK_DIR="+dir)
		start := time.Now()
		err := run.Run()
		times = append(times, time.Since(start))
		cancel()
		if err != nil {
			report("fail", "latency", "the hook exited with an error: "+err.Error())
			return
		}
	}
	slices.Sort(times)
	p50, worst := times[len(times)/2], times[len(times)-1]
	state := "ok"
	if p50 > latencyTarget {
		state = "warn"
	}
	report(state, "latency", fmt.Sprintf("p50 %s max %s target %s", p50.Round(100*time.Microsecond),
		worst.Round(100*time.Microsecond), latencyTarget))
}
