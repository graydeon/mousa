package main

import (
	"context"
	"net/url"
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

func recheckCommand(ctx context.Context, path string, client *nativeClient, args []string) error {
	flags := newCommandFlags("recheck")
	trail := flags.Bool("trail", false, "recheck a trail rather than a note")
	text := flags.Bool("text", false, "release each packed segment's text when available; requires --trail")
	source := flags.String("source", "", "external source ID of a note")
	positional, err := parseQueryFlags(flags, args)
	why := commandWhy(flags)
	if err != nil {
		return usageError{err.Error()}
	}
	if len(positional) != 1 || (*trail == (*source != "")) || (*text && !*trail) {
		return usageError{"recheck requires --trail TRAIL_ID [--text] or --source SOURCE_ID NOTE_ID"}
	}
	id, err := mousa.ParseSHA256(positional[0])
	if err != nil || id == (mousa.SHA256{}) {
		return usageError{"recheck requires a nonzero lowercase SHA-256 ID"}
	}
	if client != nil {
		if !*trail || !*text {
			return usageError{"a served store supports only recheck --trail TRAIL_ID --text"}
		}
		route := "/v1/recheck/" + id.String()
		if why != "" {
			route += "?why=" + url.QueryEscape(why)
		}
		result, err := client.get(ctx, route)
		if err != nil {
			return err
		}
		return emitRawResult(result)
	}
	store, err := sqlite.OpenReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	var result sqlite.RecheckResult
	switch {
	case *trail && *text:
		result, err = store.RecheckTrailText(ctx, mousa.SourceTrailID(id), "")
	case *trail:
		result, err = store.RecheckTrail(ctx, mousa.SourceTrailID(id))
	default:
		record, sourceErr := streamSource(*source)
		if sourceErr != nil {
			return sourceErr
		}
		result, err = store.RecheckNote(ctx, record.ID, id)
	}
	if err != nil {
		return err
	}
	logReads(store.Path(), directAgent(), why, result.ReadItems)
	return emit(result)
}
