package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// statsCommand prints one line per note or document item, computed now from
// the store, the change log and every read log beside the store:
//
//	reads last-read writes last-write state source id path
//
// Times are Unix seconds, 0 for never. state is live, hidden, superseded, withdrawn or
// retired. id is the note ID for a note and the item ID otherwise.
func statsCommand(ctx context.Context, storePath string, client *nativeClient, args []string) error {
	flags := newCommandFlags("stats")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return usageError{"stats takes no arguments"}
	}
	if client != nil {
		return client.getLines(ctx, "/v1/stats", os.Stdout)
	}
	store, err := sqlite.OpenReadOnly(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	out := bufio.NewWriter(os.Stdout)
	if err := writeStats(ctx, store, out); err != nil {
		return err
	}
	return out.Flush()
}

func writeStats(ctx context.Context, store *sqlite.Store, out io.Writer) error {
	type key struct {
		source mousa.SourceID
		item   string
	}
	type count struct{ n, last int64 }
	writes := map[key]count{}
	for since := uint64(0); ; {
		page, err := store.Activity(ctx, since)
		if err != nil {
			return err
		}
		for _, change := range page.Changes {
			// A note also activates its item, so added and updated
			// count every content write of notes and documents once.
			if change.Kind != "added" && change.Kind != "updated" {
				continue
			}
			k := key{change.SourceID, change.ItemID}
			writes[k] = count{writes[k].n + 1, max(writes[k].last, change.AtUsec/1e6)}
		}
		if !page.More {
			break
		}
		since = page.NextIndex
	}
	reads := map[string]count{}
	logs, err := filepath.Glob(filepath.Join(filepath.Dir(store.Path()), "reads-*.log"))
	if err != nil {
		return err
	}
	for _, name := range logs {
		if err := readLogCounts(name, func(at int64, item string) {
			reads[item] = count{reads[item].n + 1, max(reads[item].last, at)}
		}); err != nil {
			return err
		}
	}
	states, err := store.ItemStates(ctx)
	if err != nil {
		return err
	}
	for _, item := range states {
		state := "live"
		switch {
		case !item.Active:
			state = "retired"
		case item.Withdrawn:
			state = "withdrawn"
		case item.Superseded:
			state = "superseded"
		case strings.HasPrefix(item.Path, mousa.HiddenPrefix):
			state = "hidden"
		}
		id := item.ItemID
		if item.NoteID != "" {
			id = item.NoteID
		}
		r, w := reads[readIdentity(item.ItemID)], writes[key{item.SourceID, item.ItemID}]
		if _, err := fmt.Fprintln(out, r.n, r.last, w.n, w.last, state, readIdentity(item.Source), readIdentity(id), readIdentity(item.Path)); err != nil {
			return err
		}
	}
	return nil
}

// readLogCounts calls seen for each well-formed line of one read log, except
// the reads that remember makes to find notes to supersede.
func readLogCounts(name string, seen func(at int64, item string)) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewReader(file)
	for {
		line, err := lines.ReadString('\n') // a line can be longer than a Scanner takes
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if line == "" {
			return nil
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || len(fields) > 3 && fields[3] == suggestionWhy {
			continue
		}
		if at, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
			seen(at, fields[2])
		}
	}
}
