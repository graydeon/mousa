package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/gate"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

const hookStateFile = "hook-state.sqlite"

type hookOptions struct {
	event   string
	timeout time.Duration
	config  gate.Config
	store   string
	client  func() (*nativeClient, error)
	// dir is empty when there is no home directory to put the hook files in.
	dir string
	// session is nil until a memory is known, then "" until stdin is decoded.
	session atomic.Pointer[string]
	// claimed goes to the first of the worker and the deadline. Only the winner
	// writes a decision, so nothing is printed after a timeout.
	claimed atomic.Bool
}

// hookCommand handles one Claude Code hook event from stdin. It always returns
// normally: a hook that cannot help stays silent.
func hookCommand(ctx context.Context, storePath, endpoint string, args []string) {
	deadline := time.Now()
	debug.SetGCPercent(-1) // The process ends before a collection pays off.
	options := &hookOptions{config: gate.DefaultConfig()}
	options.dir, _ = hookDir()
	flags := newCommandFlags("hook")
	flags.StringVar(&options.event, "event", "", "hook event")
	flags.DurationVar(&options.timeout, "timeout", 50*time.Millisecond, "hard deadline")
	flags.StringVar(&options.config.Collection, "collection", options.config.Collection, "collection to query")
	flags.IntVar(&options.config.BudgetBytes, "budget-bytes", options.config.BudgetBytes, "injected bytes")
	if flags.Parse(args) != nil || flags.NArg() != 0 || options.timeout <= 0 {
		return
	}
	switch options.event {
	case cue.PostToolUse, cue.PostToolUseFailure, cue.SessionStartCompact:
	default:
		return
	}
	deadline = deadline.Add(options.timeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		if !options.resolve(storePath, endpoint) {
			// Claude Code must not see a broken pipe while it writes the event.
			_, _ = io.Copy(io.Discard, os.Stdin)
			return
		}
		options.session.Store(new(string))
		// The work ends a little early, so that a compaction can still print the
		// notes it has checked by then.
		early, stop := context.WithTimeout(ctx, options.timeout*9/10)
		defer stop()
		options.run(early)
	}()
	// SQLite and a blocked stdin do not watch the context, so the process ends
	// at the deadline whatever the worker is doing.
	select {
	case <-done:
	case <-ctx.Done():
		if !options.claimed.CompareAndSwap(false, true) {
			<-done // The decision is being written; that is a few system calls.
			return
		}
		if session := options.session.Load(); session != nil && options.dir != "" {
			appendDecision(options.dir, time.Now(), *session, options.event, gate.Decision{Action: gate.Suppressed, Reason: gate.ReasonTimeout})
		}
	}
}

// resolve finds the memory in the order every command uses: -store, -endpoint,
// MOUSA_ENDPOINT, then the configured endpoint and store.
func (o *hookOptions) resolve(storePath, endpoint string) bool {
	var config clientConfig
	if storePath == "" {
		var err error
		if config, err = loadClientConfig(); err != nil {
			return false
		}
		if endpoint = cmp.Or(endpoint, os.Getenv("MOUSA_ENDPOINT"), config.Endpoint); endpoint == "" {
			storePath = config.Store
		}
	}
	if storePath == "" && endpoint == "" {
		return false
	}
	o.store = storePath
	if storePath == "" {
		o.client = func() (*nativeClient, error) {
			// A token command can prompt or outlive the deadline, and it would run
			// again on every failure.
			if os.Getenv("MOUSA_TOKEN") == "" && len(config.TokenCommand) != 0 {
				return nil, errors.New("the hook does not run token_command")
			}
			return newNativeClient(endpoint, config)
		}
	}
	return true
}

func (o *hookOptions) run(ctx context.Context) {
	event, err := cue.Decode(os.Stdin)
	if err != nil || event.SessionID == "" {
		return
	}
	event.Name = o.event
	o.session.Store(&event.SessionID)
	decision, err := o.decide(ctx, event)
	if err != nil {
		decision = gate.Decision{Action: gate.Suppressed, Reason: gate.ReasonError}
		if ctx.Err() != nil {
			decision.Reason = gate.ReasonTimeout
		}
	}
	if decision.Reason == gate.ReasonNoCue || !o.claimed.CompareAndSwap(false, true) {
		return
	}
	now := time.Now()
	if decision.Action == gate.Injected && o.client == nil {
		_ = appendReads(o.store, now, directAgent(), "hook", decision.Items)
	}
	if o.dir != "" {
		appendDecision(o.dir, now, event.SessionID, o.event, decision)
	}
	if decision.Action != gate.Injected {
		return
	}
	if o.event == cue.SessionStartCompact {
		fmt.Fprintln(os.Stdout, decision.Text)
		return
	}
	var reply struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	reply.Output.Event, reply.Output.Context = o.event, decision.Text
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(reply)
}

func (o *hookOptions) decide(ctx context.Context, event cue.Event) (gate.Decision, error) {
	if o.dir == "" {
		return gate.Decision{}, errors.New("no directory for the hook files")
	}
	if err := os.MkdirAll(o.dir, 0o700); err != nil {
		return gate.Decision{}, err
	}
	state, err := gate.OpenState(ctx, filepath.Join(o.dir, hookStateFile), o.timeout/2)
	if err != nil {
		return gate.Decision{}, err
	}
	g := gate.Gate{State: state, Recaller: hookRecaller{o}, Config: o.config, Now: time.Now}
	return g.Decide(ctx, event)
}

// hookRecaller opens the memory only when the gate asks for it: most calls
// decide without a query.
type hookRecaller struct{ options *hookOptions }

func (r hookRecaller) Query(ctx context.Context, request mousa.QueryRequest) (mousa.QueryResult, error) {
	var result mousa.QueryResult
	if r.options.client == nil {
		store, err := sqlite.OpenReadOnly(ctx, r.options.store)
		if err != nil {
			return result, err
		}
		// The process ends right after, which closes the store for free.
		return store.Query(ctx, request)
	}
	client, err := r.options.client()
	if err != nil {
		return result, err
	}
	raw, err := client.post(ctx, "/v1/query", nativeQuery{
		nativeLabels: nativeLabels{Client: client.metadata, Why: "hook"},
		Scope:        nativeScope{Collection: request.Scope.Collection}, Text: request.Texts[0],
		BudgetBytes: request.Budget.Limit, Limit: request.Limit, IncludeSuperseded: request.IncludeSuperseded,
	})
	if err != nil {
		return result, err
	}
	return result, json.Unmarshal(raw, &result)
}

// hookDir holds the gate state and the decision log: $MOUSA_HOOK_DIR, else the
// directory of the default local store.
func hookDir() (string, error) {
	if dir := os.Getenv("MOUSA_HOOK_DIR"); dir != "" {
		return dir, nil
	}
	return dataDir()
}

// appendDecision appends "unix-seconds session event action reason items" to
// the monthly decision log. It never holds a command, an error or note text.
func appendDecision(dir string, at time.Time, session, event string, decision gate.Decision) {
	at = at.UTC()
	items := make([]string, 0, len(decision.Items))
	for _, item := range decision.Items {
		items = append(items, strings.ReplaceAll(readIdentity(item.ItemID), ",", "%2C"))
	}
	file, err := os.OpenFile(filepath.Join(dir, "hooks-"+at.Format("2006-01")+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%d %s %s %s %s %s\n", at.Unix(), readIdentity(session), event, decision.Action, decision.Reason,
		cmp.Or(strings.Join(items, ","), "-"))
}
