package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// queryCommand names its source with a directory argument or --source, and
// always takes the query text as the remaining argument. With an endpoint
// client the scope stays external and travels in the request body.
func queryCommand(ctx context.Context, storePath string, client *nativeClient, args []string) error {
	flags := newCommandFlags("query")
	var externalSources []string
	flags.Func("source", "external source ID (repeatable)", func(value string) error {
		if _, err := streamSource(value); err != nil {
			return err
		}
		externalSources = append(externalSources, value)
		return nil
	})
	collection := flags.String("collection", "", "named collection instead of explicit sources")
	budget := flags.Uint64("budget-bytes", 8<<10, "UTF-8 text budget, divided by --limit per passage")
	limit := flags.Int("limit", 0, fmt.Sprintf("maximum passages; default %d, range 1 to %d", mousa.DefaultQueryLimit, mousa.MaxQueryCandidates))
	mode := flags.String("mode", string(mousa.QueryLexical), "query mode: lexical")
	includeSuperseded := flags.Bool("include-superseded", false, "include passages whose notes were superseded")
	includeHidden := flags.Bool("include-hidden", false, "also search items under hidden/")
	full := flags.Bool("full", false, "show passage metadata")
	plain := flags.Bool("plain", false, "print passages as plain text")
	positional, err := parseQueryFlags(flags, args)
	why := commandWhy(flags)
	if err != nil {
		return usageError{err.Error()}
	}
	if *mode != string(mousa.QueryLexical) {
		return usageError{"query mode must be lexical"}
	}
	if *budget == 0 {
		return usageError{"query byte budget must be positive"}
	}
	if len(positional) == 0 {
		return usageError{"query requires a source and query text"}
	}
	if *full && *plain {
		return usageError{"choose --full or --plain"}
	}
	if client != nil {
		return runEndpointQuery(ctx, client, externalSources, *collection, *budget, *limit, *includeSuperseded, *includeHidden, *full, *plain, positional, why)
	}
	var sources []mousa.SourceID
	for _, external := range externalSources {
		source, err := streamSource(external)
		if err != nil {
			return err
		}
		sources = append(sources, source.ID)
	}
	scope := mousa.Scope{Collection: *collection}
	switch {
	case *collection != "" || len(sources) != 0:
		if len(positional) != 1 || (*collection != "" && len(sources) != 0) {
			return usageError{"choose a directory, --source IDs, or --collection"}
		}
		if len(sources) == 1 {
			scope.Source = sources[0]
		} else {
			scope.Sources = sources
		}
	default:
		source, _, err := selectSource("", positional[:len(positional)-1], "query")
		if err != nil {
			return err
		}
		scope.Source = source.ID
	}
	store, err := sqlite.OpenReadOnly(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.Query(ctx, mousa.QueryRequest{
		Scope:             scope,
		Texts:             []string{positional[len(positional)-1]},
		Mode:              mousa.QueryMode(*mode),
		Budget:            mousa.Budget{Unit: mousa.BudgetBytes, Limit: *budget},
		Limit:             *limit,
		IncludeSuperseded: *includeSuperseded,
		IncludeHidden:     *includeHidden,
	})
	if err != nil {
		return err
	}
	logReads(store.Path(), directAgent(), why, passageReadItems(result.Passages))
	if *full {
		return emit(result)
	}
	return emitCompactQuery(result, *plain)
}

// parseQueryFlags separates positionals so flag.FlagSet can parse every option
// before the terminator, even when an option follows the query text.
func parseQueryFlags(flags *flag.FlagSet, args []string) ([]string, error) {
	var options, positional []string
	for len(args) != 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			positional = append(positional, args...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, arg)
			continue
		}
		options = append(options, arg)
		name, _ := strings.CutPrefix(arg[1:], "-")
		if _, _, inline := strings.Cut(name, "="); inline || len(args) == 0 {
			continue
		}
		if option := flags.Lookup(name); option != nil {
			if value, ok := option.Value.(interface{ IsBoolFlag() bool }); ok && value.IsBoolFlag() {
				continue
			}
			options = append(options, args[0])
			args = args[1:]
		}
	}
	return positional, flags.Parse(options)
}

// runEndpointQuery sends the query to the served store. Directory scopes have
// no external identifier and stay offline.
func runEndpointQuery(ctx context.Context, client *nativeClient, externalSources []string, collection string, budget uint64, limit int, includeSuperseded, includeHidden, full, plain bool, positional []string, why string) error {
	scope := nativeScope{Collection: collection}
	switch {
	case collection != "" || len(externalSources) != 0:
		if len(positional) != 1 || (collection != "" && len(externalSources) != 0) {
			return usageError{"choose --source IDs or --collection"}
		}
		if len(externalSources) == 1 {
			scope.Source = externalSources[0]
		} else {
			scope.Sources = externalSources
		}
	default:
		return usageError{"endpoint query requires --source or --collection; directory scopes stay offline"}
	}
	result, err := client.post(ctx, "/v1/query", nativeQuery{
		nativeLabels: nativeLabels{Client: client.metadata, Why: why},
		Scope:        scope, Text: positional[len(positional)-1], BudgetBytes: budget,
		Limit:             limit,
		IncludeSuperseded: includeSuperseded,
		IncludeHidden:     includeHidden,
	})
	if err != nil {
		return err
	}
	if full {
		return emitRawResult(result)
	}
	var reply mousa.QueryResult
	if err := json.Unmarshal(result, &reply); err != nil {
		return fmt.Errorf("decode endpoint query result: %w", err)
	}
	return emitCompactQuery(reply, plain)
}

type compactPassage struct {
	Item       string         `json:"item"`
	SourceID   mousa.SourceID `json:"source_id"`
	Path       string         `json:"path"`
	Date       string         `json:"date,omitempty"`
	Kind       string         `json:"kind"`
	Author     string         `json:"author,omitempty"`
	Note       string         `json:"note,omitempty"`
	Text       string         `json:"text"`
	Extract    bool           `json:"extract,omitzero"`
	Superseded bool           `json:"superseded,omitzero"`
	Citations  []string       `json:"citations,omitempty"`
	Conflicts  []mousa.SHA256 `json:"conflicts,omitempty"`
}

// emitCompactQuery prints the passages as one JSON line, or with plain as
// text: a header line "== time kind path id", a line "conflicts: id ..." when
// other notes in the result answer the same cue, the passage text, a blank line.
func emitCompactQuery(result mousa.QueryResult, plain bool) error {
	reply := struct {
		NoMatch    []string           `json:"no_match,omitempty"`
		Passages   []compactPassage   `json:"passages"`
		Access     mousa.SourceAccess `json:"access,omitempty"`
		NotGranted int                `json:"not_granted,omitzero"`
	}{NoMatch: result.NoMatch, Passages: make([]compactPassage, 0, len(result.Passages)), Access: result.Access, NotGranted: result.NotGranted}
	for _, passage := range result.Passages {
		compact := compactPassage{
			Path: passage.Path, Text: passage.Text, Kind: "item", Extract: passage.Extract,
			Item: passage.Item, SourceID: passage.SourceID, Conflicts: passage.Conflicts,
		}
		switch {
		case passage.Note != nil:
			note := passage.Note
			compact.Kind, compact.Author, compact.Note = "note", note.Author, note.ID.String()
			compact.Date = outputTime(note.CreatedAtUsec)
			compact.Superseded = len(note.SupersededBy) != 0
			compact.Citations = note.Citations
		case passage.SegmentPolicy == mousa.TextSegmentFixedV1 || passage.SegmentPolicy == mousa.TextSegmentPassageV1:
			compact.Kind = "document"
			// Imported memory keeps the time its source reported.
			if at := cmp.Or(passage.OriginAtUsec, passage.ActivatedAtUsec); at != 0 {
				compact.Date = outputTime(at)
			}
		}
		reply.Passages = append(reply.Passages, compact)
	}
	if plain {
		out := bufio.NewWriter(os.Stdout)
		if len(reply.NoMatch) != 0 {
			fmt.Fprintf(out, "no match: %s\n\n", strings.Join(reply.NoMatch, " "))
		}
		for _, p := range reply.Passages {
			fmt.Fprintln(out, "==", cmp.Or(p.Date, "-"), p.Kind, readIdentity(p.Path), readIdentity(cmp.Or(p.Note, p.Item)))
			if len(p.Conflicts) != 0 {
				fmt.Fprint(out, "conflicts:")
				for _, id := range p.Conflicts {
					fmt.Fprint(out, " ", id)
				}
				fmt.Fprintln(out)
			}
			fmt.Fprintf(out, "%s\n\n", strings.TrimRight(p.Text, "\n"))
		}
		return out.Flush()
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(reply)
}

// outputTime has no spaces, so a plain header keeps its five fields.
func outputTime(usec int64) string { return time.UnixMicro(usec).UTC().Format(time.RFC3339) }
