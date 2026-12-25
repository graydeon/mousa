package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// hideCommand moves notes or document items under the hidden/ path, which
// query leaves out unless asked. Text and history stay; moving an item back
// unhides it. IDs come as arguments or, with "-", one per line on stdin, where
// they may be percent-escaped as stats prints them. A
// lowercase SHA-256 names a note, or a document item when no such note exists;
// anything else names a document item.
func hideCommand(ctx context.Context, storePath string, client *nativeClient, args []string) error {
	flags := newCommandFlags("hide")
	sourceID := flags.String("source", "", "external source ID (required)")
	prefix := flags.String("prefix", "", "hide every item under this path prefix ending in /")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	ids := flags.Args()
	if len(ids) == 1 && ids[0] == "-" {
		ids = nil
		lines := bufio.NewScanner(os.Stdin)
		for lines.Scan() {
			if id := strings.TrimSpace(lines.Text()); id != "" {
				if plain, err := url.PathUnescape(id); err == nil {
					id = plain
				}
				ids = append(ids, id)
			}
		}
		if err := lines.Err(); err != nil {
			return err
		}
	}
	if *sourceID == "" || (len(ids) == 0) == (*prefix == "") {
		return usageError{"hide requires --source ID and either --prefix P/ or note or item IDs (- reads them from stdin)"}
	}
	requests := []nativeMove{}
	if *prefix != "" {
		requests = append(requests, nativeMove{Prefix: *prefix})
	}
	for _, id := range ids {
		if note, err := mousa.ParseSHA256(id); err == nil && note != (mousa.SHA256{}) {
			requests = append(requests, nativeMove{Note: id})
		} else {
			requests = append(requests, nativeMove{Item: id})
		}
	}
	why := commandWhy(flags)
	var move func(nativeMove) ([]mousa.PathMoveEntry, error)
	if client != nil {
		move = func(request nativeMove) ([]mousa.PathMoveEntry, error) {
			request.nativeLabels = nativeLabels{Client: client.metadata, Why: why}
			request.Source, request.Hide = *sourceID, true
			result, err := client.post(ctx, "/v1/moves", request)
			if err != nil {
				return nil, err
			}
			var reply nativeMoveResult
			if err := json.Unmarshal(result, &reply); err != nil {
				return nil, err
			}
			return reply.Moved, nil
		}
	} else {
		source, err := streamSource(*sourceID)
		if err != nil {
			return err
		}
		store, err := sqlite.OpenExisting(ctx, storePath)
		if err != nil {
			return err
		}
		defer store.Close()
		store = store.WithActivity(directActivity(why))
		move = func(request nativeMove) ([]mousa.PathMoveEntry, error) {
			selector := mousa.MoveSelector{ItemID: request.Item, Prefix: request.Prefix, Hide: true}
			selector.NoteID, _ = mousa.ParseSHA256(request.Note)
			return store.Move(ctx, source.ID, selector, accessActor, false)
		}
	}
	moved := []mousa.PathMoveEntry{}
	for i, request := range requests {
		entries, err := move(request)
		var served *nativeRequestError
		if err != nil && request.Note != "" && (sqlite.IsCode(err, sqlite.CodeNotFound) || errors.As(err, &served) && served.code == "source_denied") {
			// No such note: a document item may have a 64-hex ID too. A served
			// store reports a missing record as source_denied.
			entries, err = move(nativeMove{Item: request.Note})
		}
		if err != nil {
			err = fmt.Errorf("hide %q: %w", cmp.Or(request.Prefix, request.Note, request.Item), err)
			if i > 0 {
				err = fmt.Errorf("%w; the IDs before it, %d in all, are hidden", err, i)
			}
			return err
		}
		moved = append(moved, entries...)
	}
	return emit(struct {
		Source string                `json:"source"`
		Moved  []mousa.PathMoveEntry `json:"moved"`
	}{Source: *sourceID, Moved: moved})
}
