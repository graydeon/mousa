package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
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
	budget := flags.Uint64("budget-bytes", 8<<10, "positive released-text byte budget")
	limit := flags.Int("limit", 0, fmt.Sprintf("lexical candidate limit 1 to %d; zero uses the default %d", mousa.MaxQueryCandidates, mousa.MaxQueryCandidates))
	mode := flags.String("mode", string(mousa.QueryLexical), "query mode: lexical")
	includeSuperseded := flags.Bool("include-superseded", false, "pack superseded passages instead of omitting them")
	full := flags.Bool("full", false, "show the full trail and passage metadata")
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
	if client != nil {
		return runEndpointQuery(ctx, client, externalSources, *collection, *budget, *limit, *includeSuperseded, *full, positional, why)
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
	store, err := sqlite.Open(ctx, storePath)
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
		Caller:            accessActor,
		IncludeSuperseded: *includeSuperseded,
	})
	if err != nil {
		return err
	}
	logReads(store.Path(), directAgent(), why, passageReadItems(result.Passages))
	if *full {
		return emit(result)
	}
	state, _ := mousa.RequestTrailState(result.Trail)
	return emitCompactQuery(result.Trail.ID, result.Trail.Abstention, result.Passages, state == mousa.RequestStateDenied, 0)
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
func runEndpointQuery(ctx context.Context, client *nativeClient, externalSources []string, collection string, budget uint64, limit int, includeSuperseded, full bool, positional []string, why string) error {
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
	})
	if err != nil {
		return err
	}
	if full {
		return emitRawResult(result)
	}
	var reply nativeQueryResult
	if err := json.Unmarshal(result, &reply); err != nil {
		return fmt.Errorf("decode endpoint query result: %w", err)
	}
	denied := len(reply.Trail.Sources)+reply.Trail.NotGranted != 0 && !slices.ContainsFunc(reply.Trail.Sources, func(source mousa.CallerSource) bool {
		return source.Outcome != "deny"
	})
	return emitCompactQuery(reply.Trail.ID, reply.Trail.Abstention, reply.Passages, denied, reply.Trail.NotGranted)
}

type compactPassage struct {
	Path       string `json:"path"`
	Date       string `json:"date,omitempty"`
	Kind       string `json:"kind"`
	Author     string `json:"author,omitempty"`
	Note       string `json:"note,omitempty"`
	Text       string `json:"text"`
	Extract    bool   `json:"extract,omitzero"`
	Stale      bool   `json:"stale,omitzero"`
	Superseded bool   `json:"superseded,omitzero"`
}

func emitCompactQuery(id mousa.SourceTrailID, abstention *mousa.Abstention, passages []mousa.Passage, denied bool, notGranted int) error {
	reply := struct {
		Trail      mousa.SourceTrailID `json:"trail"`
		NoMatch    []string            `json:"no_match,omitempty"`
		Passages   []compactPassage    `json:"passages"`
		Access     mousa.SourceAccess  `json:"access,omitempty"`
		NotGranted int                 `json:"not_granted,omitzero"`
	}{Trail: id, Passages: make([]compactPassage, 0, len(passages)), NotGranted: notGranted}
	if abstention != nil {
		reply.NoMatch = abstention.Missing
	}
	if denied {
		reply.Access = mousa.SourceAccessDeny
	}
	for _, passage := range passages {
		compact := compactPassage{Path: passage.Path, Text: passage.Text, Kind: "item", Extract: passage.Extract}
		switch {
		case passage.Note != nil:
			note := passage.Note
			compact.Kind, compact.Author, compact.Note = "note", note.Author, note.ID.String()
			compact.Date = time.UnixMicro(note.CreatedAtUsec).Local().Format(time.DateOnly)
			compact.Stale = len(note.Stale) != 0
			compact.Superseded = len(note.SupersededBy) != 0
		case passage.SegmentPolicy == mousa.TextSegmentFixedV1 || passage.SegmentPolicy == mousa.TextSegmentPassageV1:
			compact.Kind = "document"
			if passage.ActivatedAtUsec != 0 {
				compact.Date = time.UnixMicro(passage.ActivatedAtUsec).Local().Format(time.DateOnly)
			}
		}
		reply.Passages = append(reply.Passages, compact)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(reply)
}
