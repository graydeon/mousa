package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

const (
	maxSuggestions    = 3
	suggestionPool    = 6 // the new note, the suggestions and two spares
	suggestionTimeout = time.Second
	// suggestionWhy marks these reads in the read log. stats leaves them out:
	// nobody asked for the notes, and every write would count its own note.
	suggestionWhy = "suggest-superseded"
)

type noteSuggestion struct {
	passage mousa.Passage
	shared  int
}

// suggestSuperseded names stored notes that a new note may replace. The note
// is already written, so every failure here is silent. A store older than v0.2
// reports no rare terms and gets no suggestion.
func suggestSuperseded(ctx context.Context, query func(context.Context) (mousa.QueryResult, error), written mousa.SHA256) []mousa.Passage {
	ctx, cancel := context.WithTimeout(ctx, suggestionTimeout)
	defer cancel()
	result, err := query(ctx)
	if err != nil {
		return nil
	}
	return pickSuggestions(result, written)
}

// pickSuggestions prefers the most shared rare terms, then the newest note.
func pickSuggestions(result mousa.QueryResult, written mousa.SHA256) []mousa.Passage {
	var found []noteSuggestion
	for _, passage := range result.Passages {
		if passage.Note == nil || passage.Note.ID == written || len(passage.Note.SupersededBy) != 0 {
			continue
		}
		terms := mousa.LexicalQueryTerms(passage.Text)
		shared := 0
		for _, rare := range result.RareTerms {
			if slices.Contains(terms, rare) {
				shared++
			}
		}
		if shared != 0 {
			found = append(found, noteSuggestion{passage, shared})
		}
	}
	slices.SortStableFunc(found, func(a, b noteSuggestion) int {
		return cmp.Or(cmp.Compare(b.shared, a.shared), cmp.Compare(b.passage.Note.CreatedAtUsec, a.passage.Note.CreatedAtUsec))
	})
	var picked []mousa.Passage
	for _, suggestion := range found[:min(maxSuggestions, len(found))] {
		picked = append(picked, suggestion.passage)
	}
	return picked
}

// printSuggestions explains the way to reconcile. Repeating the same text with
// a new --supersedes list is refused, so the hint asks for a merged note.
func printSuggestions(out io.Writer, picked []mousa.Passage, written mousa.SHA256) {
	if len(picked) == 0 {
		return
	}
	fmt.Fprintln(out, "mousa: this source has active notes on a similar topic:")
	for _, passage := range picked {
		fmt.Fprintln(out, " ", passage.Note.ID, outputTime(passage.Note.CreatedAtUsec), readIdentity(passage.Path))
	}
	fmt.Fprintf(out, "mousa: if one is out of date, remember a merged note with --supersedes ID --supersedes %s\n", written)
}

// suggestionQuery keeps each word once and drops stop words: search cost grows
// with every term, and neither kind can point to a topic.
func suggestionQuery(text string) string {
	var words []string
	seen := make(map[string]bool)
	for _, word := range mousa.LexicalQueryTerms(text) {
		if !seen[word] && !mousa.IsStopWord(word) {
			seen[word] = true
			words = append(words, word)
		}
	}
	return strings.Join(words, " ")
}

func suggestFromStore(ctx context.Context, store *sqlite.Store, source mousa.SourceID, text string, written mousa.SHA256) {
	picked := suggestSuperseded(ctx, func(ctx context.Context) (mousa.QueryResult, error) {
		return store.Query(ctx, mousa.QueryRequest{
			Scope: mousa.Scope{Source: source}, Texts: []string{suggestionQuery(text)}, Mode: mousa.QueryLexical,
			Budget: mousa.Budget{Unit: mousa.BudgetBytes, Limit: suggestionPool * mousa.MaxUTF8TextSegmentBytes}, Limit: suggestionPool,
		})
	}, written)
	if len(picked) != 0 {
		logReads(store.Path(), directAgent(), suggestionWhy, passageReadItems(picked))
	}
	printSuggestions(os.Stderr, picked, written)
}

// suggestFromEndpoint uses only request fields that older servers accept.
func suggestFromEndpoint(ctx context.Context, client *nativeClient, source, text string, written mousa.SHA256) {
	picked := suggestSuperseded(ctx, func(ctx context.Context) (mousa.QueryResult, error) {
		var reply mousa.QueryResult
		result, err := client.post(ctx, "/v1/query", nativeQuery{
			nativeLabels: nativeLabels{Client: client.metadata, Why: suggestionWhy},
			Scope:        nativeScope{Source: source}, Text: suggestionQuery(text),
			BudgetBytes: suggestionPool * mousa.MaxUTF8TextSegmentBytes, Limit: suggestionPool,
		})
		if err != nil {
			return reply, err
		}
		err = json.Unmarshal(result, &reply)
		return reply, err
	}, written)
	printSuggestions(os.Stderr, picked, written)
}
