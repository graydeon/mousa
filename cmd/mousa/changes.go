package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func changesCommand(ctx context.Context, path string, client *nativeClient, args []string) error {
	flags := newCommandFlags("changes")
	sinceArg := flags.String("since", "", "last log index already seen (required)")
	source := flags.String("source", "", "external source ID")
	collection := flags.String("collection", "", "named collection")
	activity := flags.Bool("activity", false, "show store-owner write activity")
	plain := flags.Bool("plain", false, "every page after --since as text lines")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	since, err := strconv.ParseUint(*sinceArg, 10, 53)
	if err != nil || flags.NArg() != 0 || (*source != "" && *collection != "") || (*activity && (*source != "" || *collection != "")) {
		return usageError{"changes requires --since SEQ and optional --activity, --source ID or --collection NAME"}
	}
	if client != nil {
		if !*activity || !*plain {
			return usageError{"a served store supports changes --activity --plain --since SEQ"}
		}
		result, err := client.get(ctx, "/v1/changes?since="+strconv.FormatUint(since, 10))
		if err != nil {
			return err
		}
		var reply struct{ Lines []string }
		if err := json.Unmarshal(result, &reply); err != nil {
			return err
		}
		for _, line := range reply.Lines {
			fmt.Println(line)
		}
		return nil
	}
	scope := mousa.Scope{Collection: *collection}
	if *source != "" {
		record, err := streamSource(*source)
		if err != nil {
			return err
		}
		scope.Source = record.ID
	}
	store, err := sqlite.OpenReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	read := func(since uint64) (sqlite.ChangePage, error) {
		if *activity {
			return store.Activity(ctx, since)
		}
		return store.Changes(ctx, since, scope, nil)
	}
	if !*plain {
		page, err := read(since)
		if err != nil {
			return err
		}
		return emit(page)
	}
	out := bufio.NewWriter(os.Stdout)
	if err := writeChanges(since, read, out); err != nil {
		return err
	}
	return out.Flush()
}

// writeChanges prints every page after since, one line per change: seq
// unix-seconds agent kind id why, where why is the rest of the line. A move
// prints one line per item, id old>new.
func writeChanges(since uint64, read func(uint64) (sqlite.ChangePage, error), out io.Writer) error {
	for {
		page, err := read(since)
		if err != nil {
			return err
		}
		for _, change := range page.Changes {
			line := func(id string) {
				fmt.Fprintln(out, change.Seq, change.AtUsec/1e6, readIdentity(change.Agent), change.Kind, readIdentity(id), cmp.Or(strings.Join(strings.Fields(change.Why), " "), "-"))
			}
			switch {
			case change.Kind == "note":
				line(change.RecordID.String())
			case len(change.Moves) != 0:
				for _, move := range change.Moves {
					line(move.OldPath + ">" + move.NewPath)
				}
			default:
				line(change.ItemID)
			}
		}
		if !page.More {
			return nil
		}
		since = page.NextIndex
	}
}

func recheckCommand(ctx context.Context, path string, args []string) error {
	flags := newCommandFlags("recheck")
	source := flags.String("source", "", "external source ID of a note")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if len(flags.Args()) != 1 || *source == "" {
		return usageError{"recheck requires --source SOURCE_ID NOTE_ID"}
	}
	id, err := mousa.ParseSHA256(flags.Arg(0))
	if err != nil || id == (mousa.SHA256{}) {
		return usageError{"recheck requires a nonzero lowercase SHA-256 ID"}
	}
	record, err := streamSource(*source)
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.RecheckNote(ctx, record.ID, id)
	if err != nil {
		return err
	}
	return emit(result)
}
