package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// migrateCommand upgrades a migratable store to the current schema in place.
func migrateCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("migrate")
	path := flags.String("principals", "", "import grants from this legacy principal file")
	offline := flags.Bool("offline", false, "confirm this store has no principal file")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 || (*path != "" && *offline) {
		return usageError{"migrate accepts --principals FILE or --offline"}
	}
	var events []mousa.GrantEvent
	if *offline {
		events = []mousa.GrantEvent{}
	}
	if *path != "" {
		var err error
		events, err = legacyGrants(*path)
		if err != nil {
			return err
		}
	}
	if err := sqlite.Migrate(ctx, storePath, events, directActivity(commandWhy(flags))); err != nil {
		return err
	}
	return emit(struct {
		Schema int `json:"schema"`
	}{Schema: sqlite.SchemaVersion})
}

func legacyGrants(path string) ([]mousa.GrantEvent, error) {
	data, err := readNativeConfig(path)
	if err != nil {
		return nil, err
	}
	if _, err := parseNativeConfig(data); err != nil {
		return nil, err
	}
	var config nativeConfig
	if err := decodeNative(data, &config); err != nil {
		return nil, err
	}
	events := []mousa.GrantEvent{}
	seen := make(map[mousa.GrantEvent]bool)
	for _, principal := range config.Principals {
		total := 0
		for _, grants := range []struct {
			direction mousa.GrantDirection
			raw       json.RawMessage
		}{{mousa.GrantRead, principal.ReadSources}, {mousa.GrantWrite, principal.WriteSources}} {
			var sources []string
			if len(grants.raw) != 0 && json.Unmarshal(grants.raw, &sources) != nil {
				return nil, errors.New("invalid legacy principal grants")
			}
			total += len(sources)
			if total > nativeMaxGrantEntries {
				return nil, errors.New("principal source grants exceed their bound")
			}
			for _, source := range sources {
				if _, err := streamSource(source); err != nil {
					return nil, errors.New("legacy principal grant is not a valid source identifier")
				}
				event := mousa.GrantEvent{Principal: principal.ID, Direction: grants.direction, Target: "source:" + source, State: mousa.EventOn}
				if !seen[event] {
					seen[event] = true
					events = append(events, event)
				}
			}
		}
	}
	return events, nil
}

// moveCommand relocates one note, one document item, or every item under a
// path prefix inside one source, logging the move. Offline the source may be
// a directory argument; a served move needs --source like query.
func moveCommand(ctx context.Context, storePath string, client *nativeClient, args []string) error {
	flags := newCommandFlags("move")
	sourceID := flags.String("source", "", "external source ID")
	note := flags.String("note", "", "note ID to move")
	item := flags.String("item", "", "document item ID to move")
	prefix := flags.String("prefix", "", "path prefix ending in / to rewrite")
	to := flags.String("to", "", "destination path, or destination prefix ending in /")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	selector := mousa.MoveSelector{ItemID: *item, Prefix: *prefix, To: *to}
	if *note != "" {
		id, err := mousa.ParseSHA256(*note)
		if err != nil {
			return usageError{"--note must be a lowercase SHA-256 note ID"}
		}
		selector.NoteID = id
	}
	if client != nil {
		if *sourceID == "" || len(flags.Args()) != 0 {
			return usageError{"endpoint move requires --source <external-id>; directory moves stay offline"}
		}
		result, err := client.post(ctx, "/v1/moves", nativeMove{
			nativeLabels: nativeLabels{Client: client.metadata, Why: commandWhy(flags)},
			Source:       *sourceID, Note: *note, Item: *item, Prefix: *prefix, To: *to,
		})
		if err != nil {
			return err
		}
		return emitRawResult(result)
	}
	source, _, err := selectSource(*sourceID, flags.Args(), "move")
	if err != nil {
		return err
	}
	store, err := sqlite.Open(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	store = store.WithActivity(directActivity(commandWhy(flags)))
	entries, err := store.Move(ctx, source.ID, selector, accessActor, false)
	if err != nil {
		return err
	}
	return emit(struct {
		Source string                `json:"source"`
		Moved  []mousa.PathMoveEntry `json:"moved"`
	}{Source: source.ExternalSourceID, Moved: entries})
}
