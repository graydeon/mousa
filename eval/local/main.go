// Command local replays ordered tool-call streams against three recall policies
// and reports what each one would have injected. It runs offline, on a
// temporary store, and calls no model.
//
//	go run ./eval/local replay
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "replay" {
		return errors.New("usage: go run ./eval/local replay [flags]")
	}
	var o options
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	flags.StringVar(&o.transcripts, "transcripts", "", "replay the newest Claude Code transcripts under this directory instead of the fixtures (read only, aggregates only)")
	flags.IntVar(&o.maxSessions, "max-sessions", 20, "transcript files to replay with --transcripts")
	flags.StringVar(&o.hookBinary, "hook-binary", "", "also time this built mousa binary's hook command, one process per call")
	flags.BoolVar(&o.noLatency, "no-latency", false, "leave latency out, so that two runs print the same bytes")
	format := flags.String("format", "markdown", "markdown or json")
	out := flags.String("out", "", "write the report to this file instead of stdout")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || o.maxSessions <= 0 || *format != "markdown" && *format != "json" {
		return errors.New("replay takes no arguments, a positive --max-sessions and --format markdown or json")
	}
	report, err := replay(ctx, o)
	if err != nil {
		return err
	}
	var data []byte
	if *format == "json" {
		if data, err = json.MarshalIndent(report, "", "  "); err != nil {
			return err
		}
		data = append(data, '\n')
	} else {
		data = []byte(report.markdown())
	}
	if *out != "" {
		return os.WriteFile(*out, data, 0o600)
	}
	_, err = stdout.Write(data)
	return err
}
