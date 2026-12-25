package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func (r *Report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Mode: %s. %d sessions, %d tool calls, %d compaction boundaries, %d files skipped.\n",
		r.Mode, r.Sessions, r.Calls, r.Compactions, r.Skipped)
	fmt.Fprintf(&b, "Store: %s.\n\n", r.Seeding)
	b.WriteString("| Arm | Calls | Injections | Trigger rate | Recall | False interruptions | Injected bytes per session | Background LLM tokens |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, a := range r.Arms {
		recall, falsely := "n/a", "n/a"
		if a.Recall != nil {
			recall = fmt.Sprintf("%.1f%% (%d/%d)", *a.Recall*100, *a.Rescued, *a.RescuePoints)
			falsely = fmt.Sprintf("%.1f%% (%d)", *a.FalseInterruptionRate*100, *a.FalseInterruptions)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %.1f%% | %s | %s | %.0f | %d |\n",
			a.Name, a.Calls, a.Injections, a.TriggerRate*100, recall, falsely, a.BytesPerSession, a.BackgroundLLMTokens)
	}
	b.WriteString("\nTrigger rate is injections per tool call (target below 5%). A false interruption is an injection\n" +
		"at a call or boundary not labelled as a rescue; its rate is over all such points. Background LLM\n" +
		"tokens are 0 by construction, not measured: no arm calls a model.\n")
	for _, a := range r.Arms {
		if a.Errors != 0 {
			fmt.Fprintf(&b, "%s had %d errors.\n", a.Name, a.Errors)
		}
		for _, key := range slices.Sorted(maps.Keys(a.Decisions)) {
			fmt.Fprintf(&b, "%s: %s %d\n", a.Name, key, a.Decisions[key])
		}
	}
	if len(r.Scenarios) != 0 {
		b.WriteString("\n| Scenario | Calls | always_inject injections | deterministic_push injections |\n| --- | ---: | ---: | ---: |\n")
		for _, s := range r.Scenarios {
			count := func(arm string) (n int) {
				for _, e := range s.Arms[arm] {
					if e.Action == "INJECTED" {
						n++
					}
				}
				return n
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d |\n", s.Name, s.Calls, count(armAlways), count(armPush))
		}
	}
	if r.Latency != nil {
		fmt.Fprintf(&b, "\nLatency (machine dependent), %s.\n\n| Path | Samples | p50 ms | p95 ms | p99 ms |\n| --- | ---: | ---: | ---: | ---: |\n", r.Latency.Covers)
		row := func(name string, p Percentiles) {
			fmt.Fprintf(&b, "| %s | %d | %.2f | %.2f | %.2f |\n", name, p.Samples, p.P50, p.P95, p.P99)
		}
		for _, name := range []string{armAlways, armPush} {
			if p, ok := r.Latency.Arms[name]; ok {
				row(name+" (in process)", p)
			}
		}
		if p := r.Latency.Process; p != nil {
			row("mousa hook (whole process)", *p)
			fmt.Fprintf(&b, "\nThe processes injected %d times.\n", p.Injections)
		}
	}
	return b.String()
}
