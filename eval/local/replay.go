package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/gate"
	"github.com/graydeon/mousa/internal/mine"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/redact"
	"github.com/graydeon/mousa/internal/sqlite"
)

type options struct {
	transcripts string
	maxSessions int
	hookBinary  string
	noLatency   bool
}

const (
	armPull   = "pull_only"
	armAlways = "always_inject"
	armPush   = "deterministic_push"

	// naiveLimit is the k of the always_inject arm.
	naiveLimit = 3
)

// hookedTools are the tools whose successful calls the installed PostToolUse
// hook sees. Keep in step with wantedHooks in cmd/mousa/hooks.go.
var hookedTools = []string{"Bash", "Edit", "Write", "Read"}

// Report is everything a run prints. All of it but Latency is the same for the
// same input.
type Report struct {
	Mode        string     `json:"mode"`
	Seeding     string     `json:"seeding"`
	Sessions    int        `json:"sessions"`
	Calls       int        `json:"calls"`
	Compactions int        `json:"compactions"`
	Skipped     int        `json:"skipped_files"`
	Arms        []*Arm     `json:"arms"`
	Scenarios   []Scenario `json:"scenarios,omitempty"`
	Latency     *Latency   `json:"latency,omitempty"`
}

// Arm is one policy's totals. The pointers are nil, printed as null or n/a,
// when the input has no labels.
type Arm struct {
	Name                  string         `json:"name"`
	Calls                 int            `json:"calls"`
	HookCalls             int            `json:"hook_calls"`
	Injections            int            `json:"injections"`
	TriggerRate           float64        `json:"trigger_rate"`
	RescuePoints          *int           `json:"rescue_points"`
	Rescued               *int           `json:"rescued"`
	Recall                *float64       `json:"recall"`
	FalseInterruptions    *int           `json:"false_interruptions"`
	FalseInterruptionRate *float64       `json:"false_interruption_rate"`
	InjectedBytes         int            `json:"injected_bytes"`
	BytesPerSession       float64        `json:"injected_bytes_per_session"`
	BackgroundLLMTokens   int            `json:"background_llm_tokens"`
	Errors                int            `json:"errors"`
	Decisions             map[string]int `json:"decisions,omitempty"`

	unlabelled int
	samples    []time.Duration
}

// Scenario is what each arm did in one fixture.
type Scenario struct {
	Name  string              `json:"name"`
	Calls int                 `json:"calls"`
	Arms  map[string][]*Event `json:"arms"`
}

// Event is one point at which an arm injected, or looked and stayed silent.
// Step counts calls and compactions from 1.
type Event struct {
	Step   int      `json:"step"`
	Action string   `json:"action"`
	Reason string   `json:"reason,omitempty"`
	Notes  []string `json:"notes,omitempty"`
	Bytes  int      `json:"bytes,omitempty"`
	Rescue bool     `json:"rescue,omitempty"`
	// Text holds write times and IDs that differ between runs.
	Text string `json:"-"`
}

type Latency struct {
	Covers string                 `json:"covers"`
	Arms   map[string]Percentiles `json:"arms"`
	// Process is the built binary run once per hooked call, when asked for.
	Process *Percentiles `json:"hook_process,omitempty"`
}

type Percentiles struct {
	Samples    int     `json:"samples"`
	Injections int     `json:"injections"`
	P50        float64 `json:"p50_ms"`
	P95        float64 `json:"p95_ms"`
	P99        float64 `json:"p99_ms"`
}

// replay loads the input, seeds one store and runs the three arms over it. An
// error about transcripts never quotes them or their paths.
func replay(ctx context.Context, o options) (*Report, error) {
	dir, err := os.MkdirTemp("", "mousa-replay-")
	if err != nil {
		return nil, errors.New("cannot create a temporary directory")
	}
	defer os.RemoveAll(dir)

	report := &Report{Mode: "fixtures"}
	var sessions []session
	var notes []memoryNote
	if o.transcripts == "" {
		if sessions, notes, err = readFixtures(); err != nil {
			return nil, err
		}
		report.Seeding = fmt.Sprintf("%d hand-written synthetic notes from the fixtures", len(notes))
	} else {
		report.Mode = "transcripts"
		if sessions, notes, err = readDirectory(o, report); err != nil {
			return nil, err
		}
	}
	store, storePath, items, err := seed(ctx, dir, notes)
	if err != nil {
		return nil, errors.New("cannot seed the temporary store")
	}
	defer store.Close()
	names := make(map[string]string, len(items))
	for name, item := range items {
		names[item] = redact.Text(name)
	}

	report.Sessions = len(sessions)
	for _, s := range sessions {
		for _, st := range s.steps {
			if st.compact {
				report.Compactions++
			} else {
				report.Calls++
			}
		}
		if report.Mode == "fixtures" {
			report.Scenarios = append(report.Scenarios, Scenario{Name: redact.Text(s.name), Calls: calls(s), Arms: map[string][]*Event{}})
		}
	}

	config := gate.DefaultConfig()
	for _, name := range []string{armPull, armAlways, armPush} {
		// Each arm starts with no memory of any session.
		state, err := gate.OpenState(ctx, filepath.Join(dir, name+"-state.sqlite"), time.Second)
		if err != nil {
			return nil, errors.New("cannot open the gate state")
		}
		g := &gate.Gate{State: state, Recaller: store, Config: config, Now: time.Now}
		arm := &Arm{Name: name, Decisions: map[string]int{}}
		err = arm.run(ctx, g, store, sessions, items, names, report)
		state.Close()
		if err != nil {
			return nil, err
		}
		report.Arms = append(report.Arms, arm)
	}
	if !o.noLatency {
		report.Latency = latency(report.Arms)
		if o.hookBinary != "" {
			process, err := timeBinary(ctx, o.hookBinary, storePath, filepath.Join(dir, "hook"), sessions)
			if err != nil {
				return nil, err
			}
			report.Latency.Process = process
		}
	}
	return report, nil
}

func calls(s session) int {
	n := 0
	for _, st := range s.steps {
		if !st.compact {
			n++
		}
	}
	return n
}

// readDirectory takes the newest transcripts to replay and mines the next older
// ones for the notes. An older file that repeats a replayed call, as the file
// of a resumed session does, is left out of the mining.
func readDirectory(o options, report *Report) ([]session, []memoryNote, error) {
	paths, err := mine.Transcripts(o.transcripts, o.maxSessions+mine.DefaultMaxSessions)
	if err != nil {
		return nil, nil, errors.New("cannot list the transcripts")
	}
	newest := paths[:min(len(paths), o.maxSessions)]
	replayed := map[string]bool{}
	var sessions []session
	// Oldest first, as they happened.
	for _, path := range slices.Backward(newest) {
		steps, err := readTranscript(path)
		if err != nil || len(steps) == 0 {
			report.Skipped++
			continue
		}
		sessions = append(sessions, session{steps: steps})
		if err := mine.File(path, func(c mine.Call) bool { replayed[c.ToolUseID] = true; return true }); err != nil {
			return nil, nil, errors.New("cannot read a transcript")
		}
	}
	if len(sessions) == 0 {
		return nil, nil, errors.New("no transcript with a tool call")
	}
	var older []string
	repeated := 0
	for _, path := range paths[len(newest):] {
		shared := false
		// A file that cannot be read is skipped by the miner too.
		_ = mine.File(path, func(c mine.Call) bool {
			shared = replayed[c.ToolUseID]
			return !shared
		})
		if shared {
			repeated++
			continue
		}
		older = append(older, path)
	}
	notes, err := mined(older)
	if err != nil {
		return nil, nil, err
	}
	report.Seeding = fmt.Sprintf("%d patterns mined from %d transcript files older (by modification time) than the replayed ones; %d older files left out because they repeat a replayed call",
		len(notes), len(older), repeated)
	return sessions, notes, nil
}

// run replays every session through one arm and counts what it did.
func (arm *Arm) run(ctx context.Context, g *gate.Gate, store *sqlite.Store, sessions []session, items, names map[string]string, report *Report) error {
	labelled := report.Mode == "fixtures"
	points, rescued, falsely := 0, 0, 0
	for i, s := range sessions {
		for n, st := range s.steps {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !st.compact {
				arm.Calls++
			}
			if len(st.rescue) != 0 {
				points++
			} else {
				arm.unlabelled++
			}
			decision, ran, took, err := arm.decide(ctx, g, store, st)
			if ran {
				arm.HookCalls++
				arm.samples = append(arm.samples, took)
			}
			if err != nil {
				arm.Errors++
			}
			var found []string
			for _, item := range decision.Items {
				found = append(found, item.ItemID)
			}
			hit := len(st.rescue) != 0
			for _, name := range st.rescue {
				hit = hit && slices.Contains(found, items[name])
			}
			// pull_only never injects; an explicit query in the trace can
			// still find the note.
			if hit {
				rescued++
			}
			injected := decision.Action == gate.Injected
			if injected {
				arm.Injections++
				arm.InjectedBytes += len(decision.Text)
				if len(st.rescue) == 0 {
					falsely++
				}
			}
			looked := decision.Reason != "" && decision.Reason != gate.ReasonNoCue
			if arm.Name == armPush && looked {
				arm.Decisions[decision.Action+" "+decision.Reason]++
			}
			if labelled && (injected || looked) {
				event := &Event{Step: n + 1, Action: decision.Action, Reason: decision.Reason,
					Bytes: len(decision.Text), Rescue: len(st.rescue) != 0, Text: decision.Text}
				for _, item := range found {
					event.Notes = append(event.Notes, names[item])
				}
				report.Scenarios[i].Arms[arm.Name] = append(report.Scenarios[i].Arms[arm.Name], event)
			}
		}
	}
	arm.TriggerRate = ratio(arm.Injections, arm.Calls)
	arm.BytesPerSession = ratio(arm.InjectedBytes, len(sessions))
	if labelled {
		recall, rate := ratio(rescued, points), ratio(falsely, arm.unlabelled)
		arm.RescuePoints, arm.Rescued, arm.Recall = &points, &rescued, &recall
		arm.FalseInterruptions, arm.FalseInterruptionRate = &falsely, &rate
	}
	return nil
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(int(float64(a)/float64(b)*10000+0.5)) / 10000
}

// decide runs one step through the arm's policy. ran is false where the arm has
// nothing to do, which then costs no time.
func (arm *Arm) decide(ctx context.Context, g *gate.Gate, store *sqlite.Store, st step) (decision gate.Decision, ran bool, took time.Duration, err error) {
	switch arm.Name {
	case armPull:
		// No hook. Only the agent's own `mousa query` calls reach memory.
		c := cue.Extract(st.event)
		if c.Primary != "mousa" || !strings.Contains(c.Command, " query ") {
			return decision, false, 0, nil
		}
		result, err := naive(ctx, store, strings.Join(cue.Terms(c.Command), " "))
		for _, p := range result {
			decision.Items = append(decision.Items, mousa.ReadItem{SourceID: p.SourceID, ItemID: p.Item})
		}
		return decision, false, 0, err
	case armAlways:
		if st.compact {
			return decision, false, 0, nil
		}
		start := time.Now()
		decision, err = inject(ctx, store, st.event, g.Config.BudgetBytes)
		return decision, true, time.Since(start), err
	}
	if !hooked(st) {
		return decision, false, 0, nil
	}
	start := time.Now()
	decision, err = g.Decide(ctx, st.event)
	return decision, true, time.Since(start), err
}

// hooked reports whether the installed hooks run for this step.
func hooked(st step) bool {
	return st.compact || st.event.Name == cue.PostToolUseFailure || slices.Contains(hookedTools, st.event.ToolName)
}

// inject is the naive policy: query with the raw text of the call and show
// whatever comes back, within the same byte budget as the gate.
func inject(ctx context.Context, store *sqlite.Store, event cue.Event, budget int) (gate.Decision, error) {
	var input struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Pattern  string `json:"pattern"`
	}
	_ = json.Unmarshal(event.ToolInput, &input)
	query := strings.TrimSpace(strings.Join([]string{input.Command, input.FilePath, input.Pattern, event.Error}, " "))
	passages, err := naive(ctx, store, query)
	if err != nil || len(passages) == 0 {
		return gate.Decision{}, err
	}
	decision := gate.Decision{Action: gate.Injected}
	var text strings.Builder
	for _, p := range passages {
		fmt.Fprintf(&text, "%s: %s\n", p.Path, p.Text)
		decision.Items = append(decision.Items, mousa.ReadItem{SourceID: p.SourceID, ItemID: p.Item})
	}
	decision.Text = strings.ToValidUTF8(text.String()[:min(text.Len(), budget)], "")
	return decision, nil
}

func naive(ctx context.Context, store *sqlite.Store, query string) ([]mousa.Passage, error) {
	query = strings.ToValidUTF8(query[:min(len(query), 1024)], "")
	if query == "" {
		return nil, nil
	}
	result, err := store.Query(ctx, mousa.QueryRequest{
		Scope: mousa.Scope{Collection: "recall"}, Texts: []string{query}, Mode: mousa.QueryLexical,
		Budget: mousa.Budget{Unit: mousa.BudgetBytes, Limit: gate.DefaultBudgetBytes}, Limit: naiveLimit,
	})
	return result.Passages, err
}

func latency(arms []*Arm) *Latency {
	l := &Latency{Covers: "in process, store and state already open: the query for always_inject, Gate.Decide for deterministic_push; no process start, payload decoding, store open or decision log",
		Arms: map[string]Percentiles{}}
	for _, arm := range arms {
		if len(arm.samples) != 0 {
			l.Arms[arm.Name] = percentiles(arm.samples, arm.Injections)
		}
	}
	return l
}

// percentiles uses the nearest rank.
func percentiles(samples []time.Duration, injections int) Percentiles {
	slices.Sort(samples)
	at := func(p int) float64 {
		return float64(samples[(p*len(samples)+99)/100-1].Microseconds()) / 1000
	}
	return Percentiles{Samples: len(samples), Injections: injections, P50: at(50), P95: at(95), P99: at(99)}
}

// timeBinary runs the built hook once per hooked step, as Claude Code does, and
// times the whole process. The timeout is long so that nothing is cut short.
func timeBinary(ctx context.Context, binary, storePath, hookDir string, sessions []session) (*Percentiles, error) {
	var samples []time.Duration
	injections := 0
	for _, s := range sessions {
		for _, st := range s.steps {
			if !hooked(st) {
				continue
			}
			payload, err := json.Marshal(st.event)
			if err != nil {
				return nil, errors.New("cannot encode a hook payload")
			}
			command := exec.CommandContext(ctx, binary, "-store", storePath, "hook", "--event", st.event.Name, "--timeout", "10s")
			command.Env = append(os.Environ(), "MOUSA_HOOK_DIR="+hookDir)
			command.Stdin = bytes.NewReader(payload)
			var stdout bytes.Buffer
			command.Stdout = &stdout
			start := time.Now()
			if err := command.Run(); err != nil {
				return nil, errors.New("the hook binary did not run")
			}
			samples = append(samples, time.Since(start))
			if stdout.Len() != 0 {
				injections++
			}
		}
	}
	if len(samples) == 0 {
		return nil, errors.New("no hooked call to time")
	}
	result := percentiles(samples, injections)
	return &result, nil
}
