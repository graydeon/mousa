package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/mine"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/redact"
	"github.com/graydeon/mousa/internal/sqlite"
)

const (
	initNoteSource = "memory"
	initCollection = "recall"
	initWhy        = "init"
)

// initCommand mines the transcripts into notes and installs the hooks. It can
// be run again at any time: an unchanged pattern writes nothing. memoryFlags are
// the -store or -endpoint given on the command line; the hooks repeat them.
func initCommand(ctx context.Context, storePath string, client *nativeClient, memoryFlags, args []string) error {
	flags := newCommandFlags("init")
	claudeDir := flags.String("claude-dir", "", "Claude Code configuration directory")
	maxSessions := flags.Int("max-sessions", mine.DefaultMaxSessions, "newest transcripts to scan")
	noHooks := flags.Bool("no-hooks", false, "do not install hooks")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 || *maxSessions <= 0 {
		return usageError{"init takes no arguments and a positive --max-sessions"}
	}
	dir, err := resolveClaudeDir(*claudeDir)
	if err != nil {
		return err
	}
	configNote := ""
	if client == nil && storePath == "" {
		data, err := dataDir()
		if err != nil {
			return err
		}
		storePath = filepath.Join(data, "mousa.sqlite")
		if configNote, err = writeStoreConfig(storePath); err != nil {
			return err
		}
		if configNote != "" {
			// The configuration names no store, so the hooks must.
			memoryFlags = []string{"-store", storePath}
		}
	}
	paths, err := mine.Transcripts(filepath.Join(dir, "projects"), *maxSessions)
	if err != nil {
		return fmt.Errorf("list transcripts: %w", err)
	}
	patterns := mine.Patterns(paths)
	why := commandWhy(flags)
	if why == "" {
		why = initWhy
	}
	var counts noteCounts
	memory := "served store"
	if client != nil {
		counts, err = storeServedPatterns(ctx, client, patterns, why)
	} else {
		memory = redact.Text(storePath)
		if err = os.MkdirAll(filepath.Dir(storePath), 0o700); err == nil {
			counts, err = storeLocalPatterns(ctx, storePath, patterns, why)
		}
	}
	if err != nil {
		return fmt.Errorf("store patterns: %w", err)
	}
	hooks := "skipped"
	if !*noHooks {
		changed, err := editHooks(filepath.Join(dir, "settings.json"), wantedHooks, true, client != nil, memoryFlags)
		if err != nil {
			return fmt.Errorf("install hooks (the patterns are stored): %w", err)
		}
		hooks = "already installed"
		if changed {
			hooks = "installed"
		}
	}
	fmt.Printf("sessions scanned: %d (newest %d at most)\n", len(paths), *maxSessions)
	fmt.Printf("patterns: %d found, %d new, %d updated, %d unchanged, %d hidden\n",
		len(patterns), counts.added, counts.updated, counts.unchanged, counts.hidden)
	fmt.Printf("memory: %s\n", memory)
	if configNote != "" {
		fmt.Println(configNote)
	}
	fmt.Printf("hooks: %s\n", hooks)
	fmt.Println("next: mousa doctor")
	return nil
}

// dataDir holds the default local store and the hook files.
func dataDir() (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot resolve the home directory for the default store and hook files")
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "mousa"), nil
}

// writeStoreConfig names the store in a new client configuration. An existing
// configuration is never changed; the returned line then says what to add.
func writeStoreConfig(storePath string) (string, error) {
	path := os.Getenv("MOUSA_CONFIG")
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", errors.New("cannot resolve the configuration directory")
		}
		path = filepath.Join(dir, "mousa", "client.json")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", errors.New("cannot create the client configuration directory")
	}
	data, err := json.Marshal(clientConfig{Store: storePath})
	if err != nil {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return `config: left unchanged; it names no store, so add a "store" field for other commands to find this one`, nil
	}
	if err != nil {
		return "", errors.New("cannot write the client configuration")
	}
	_, writeErr := file.Write(append(data, '\n'))
	return "", errors.Join(writeErr, file.Close())
}

// A note write on a document source conflicts, which must not pass for an
// unchanged pattern.
var errDocumentSource = errors.New("source memory holds document items, not notes")

type noteCounts struct{ added, updated, unchanged, hidden int }

// noteVersions is what the store already holds at one note path.
type noteVersions struct {
	live   []mousa.SHA256
	hidden bool
}

func (v *noteVersions) add(state, id, path string, all map[string]noteVersions) error {
	visible, hidden := strings.CutPrefix(path, mousa.HiddenPrefix)
	if hidden {
		path = visible
	}
	current := all[path]
	switch {
	case hidden || state == "hidden":
		current.hidden = true
	case state == "live":
		parsed, err := mousa.ParseSHA256(id)
		if err != nil {
			return err
		}
		current.live = append(current.live, parsed)
	}
	all[path] = current
	return nil
}

// writePatterns writes each new or changed pattern. A note the user hid stays
// hidden. A changed note supersedes the live ones at its path; a conflict means
// the store already holds exactly this text.
func writePatterns(patterns []mine.Pattern, versions map[string]noteVersions, started time.Time,
	remember func(text, path string, supersedes []mousa.SHA256) (createdAtUsec int64, conflict bool, err error)) (noteCounts, error) {
	var counts noteCounts
	for _, pattern := range patterns {
		path := pattern.Path()
		have := versions[path]
		if have.hidden {
			counts.hidden++
			continue
		}
		created, conflict, err := remember(pattern.Note(), path, have.live)
		switch {
		case conflict || err == nil && created < started.UnixMicro():
			counts.unchanged++
		case err != nil:
			return counts, err
		case len(have.live) != 0:
			counts.updated++
		default:
			counts.added++
		}
	}
	return counts, nil
}

func storeLocalPatterns(ctx context.Context, storePath string, patterns []mine.Pattern, why string) (noteCounts, error) {
	var none noteCounts
	source, err := streamSource(initNoteSource)
	if err != nil {
		return none, err
	}
	store, err := sqlite.Open(ctx, storePath)
	if err != nil {
		return none, err
	}
	defer store.Close()
	store = store.WithActivity(directActivity(why))
	if err := store.PutSource(ctx, source); err != nil {
		return none, err
	}
	if err := store.CreateCollection(ctx, initCollection); err != nil {
		return none, err
	}
	if err := store.SetCollectionSource(ctx, initCollection, source.ID, true); err != nil {
		return none, err
	}
	states, err := store.ItemStates(ctx)
	if err != nil {
		return none, err
	}
	versions := map[string]noteVersions{}
	for _, item := range states {
		if item.SourceID == source.ID && item.NoteID == "" {
			return none, errDocumentSource
		}
		if item.SourceID != source.ID || !item.Active {
			continue
		}
		state := "live"
		if item.Superseded {
			state = "superseded"
		}
		var v noteVersions
		if err := v.add(state, item.NoteID, item.Path, versions); err != nil {
			return none, err
		}
	}
	return writePatterns(patterns, versions, time.Now(), func(text, path string, supersedes []mousa.SHA256) (int64, bool, error) {
		note, err := rememberNote(ctx, store, source, accessActor, []byte(text), nil, supersedes, &path)
		return note.CreatedAtUsec, sqlite.IsCode(err, sqlite.CodeConflict), err
	})
}

// storeServedPatterns writes through the service, as remember does. The stats
// lines are how a client learns which notes sit at which path without reading
// them.
func storeServedPatterns(ctx context.Context, client *nativeClient, patterns []mine.Pattern, why string) (noteCounts, error) {
	var none noteCounts
	var lines bytes.Buffer
	if err := client.getLines(ctx, "/v1/stats", &lines); err != nil {
		return none, err
	}
	versions := map[string]noteVersions{}
	for line := range strings.Lines(lines.String()) {
		// reads last-read writes last-write state source id path
		fields := strings.Fields(line)
		if len(fields) != 8 || fields[5] != readIdentity(initNoteSource) {
			continue
		}
		if _, err := mousa.ParseSHA256(fields[6]); err != nil {
			return none, errDocumentSource
		}
		var v noteVersions
		if err := v.add(fields[4], fields[6], fields[7], versions); err != nil {
			return none, err
		}
	}
	// The service's clock stamps notes; allow for a small difference.
	started := time.Now().Add(-5 * time.Second)
	return writePatterns(patterns, versions, started, func(text, path string, supersedes []mousa.SHA256) (int64, bool, error) {
		reply, err := client.post(ctx, "/v1/notes", nativeNote{
			nativeLabels: nativeLabels{Client: client.metadata, Why: why},
			Scope:        nativeScope{Source: initNoteSource}, Text: text, Path: &path, Supersedes: supersedes,
		})
		var failure *nativeRequestError
		if err != nil {
			return 0, errors.As(err, &failure) && failure.code == "conflict", err
		}
		var note sqlite.RememberedNote
		if err := json.Unmarshal(reply, &note); err != nil {
			return 0, false, errors.New("endpoint returned an unreadable note")
		}
		return note.CreatedAtUsec, false, nil
	})
}
