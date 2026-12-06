package main

import (
	"context"
	"strconv"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func changesCommand(ctx context.Context, path string, args []string) error {
	flags := newCommandFlags("changes")
	sinceArg := flags.String("since", "", "last log index already seen (required)")
	source := flags.String("source", "", "external source ID")
	collection := flags.String("collection", "", "named collection")
	activity := flags.Bool("activity", false, "show store-owner write activity")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	since, err := strconv.ParseUint(*sinceArg, 10, 53)
	if err != nil || flags.NArg() != 0 || (*source != "" && *collection != "") || (*activity && (*source != "" || *collection != "")) {
		return usageError{"changes requires --since SEQ and optional --activity, --source ID or --collection NAME"}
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
	var page sqlite.ChangePage
	if *activity {
		page, err = store.Activity(ctx, since)
	} else {
		page, err = store.Changes(ctx, since, scope, nil)
	}
	if err != nil {
		return err
	}
	return emit(page)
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
