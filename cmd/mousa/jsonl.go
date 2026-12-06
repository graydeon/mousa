package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// JSONL records replace one item or explicitly delete it. Absence never deletes.
// Each item activation commits independently; a failed stream retains its accepted
// prefix and emits no success report. Replay compares content with current activation.
const (
	inputDirectory = "directory"
	inputJSONL     = "jsonl"

	maxItemRecordBytes = 1 << 20
	maxItemIDBytes     = 4096
	maxItemStreamBytes = 64 << 20
	maxItemRecords     = 10000
)

type itemRecord struct {
	ID           string
	Text         *string
	Deleted      bool
	Path         *string
	Time         int64
	Author       string
	OriginSystem string
	OriginID     string
	Origin       *itemOrigin
}

type recordError struct {
	Line int
	Err  error
}

func (e recordError) Error() string { return fmt.Sprintf("line %d: %v", e.Line, e.Err) }

func (e recordError) Unwrap() error { return e.Err }

// decodeItemRecord accepts one object with id and exactly one of text or deleted.
// Duplicate keys, nulls, unknown fields and lossy Unicode decoding are rejected.
func decodeItemRecord(line []byte) (itemRecord, error) {
	if !utf8.Valid(line) {
		return itemRecord{}, errors.New("record is not valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return itemRecord{}, errors.New("record must be a JSON object")
	}
	var record itemRecord
	var seen uint16
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return itemRecord{}, err
		}
		key, ok := token.(string)
		if !ok {
			return itemRecord{}, errors.New("record field must be a string")
		}
		var bit uint16
		switch key {
		case "id":
			bit = 1
		case "text":
			bit = 2
		case "deleted":
			bit = 4
		case "path":
			bit = 8
		case "time":
			bit = 16
		case "author":
			bit = 32
		case "origin_system":
			bit = 64
		case "origin_id":
			bit = 128
		default:
			return itemRecord{}, fmt.Errorf("unknown field %q", key)
		}
		if seen&bit != 0 {
			return itemRecord{}, fmt.Errorf("duplicate field %q", key)
		}
		seen |= bit
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return itemRecord{}, err
		}
		if bytes.Equal(raw, []byte("null")) {
			return itemRecord{}, fmt.Errorf("field %q must not be null", key)
		}
		switch key {
		case "id", "text":
			value, err := decodeItemString(raw)
			if err != nil {
				return itemRecord{}, fmt.Errorf("field %q: %w", key, err)
			}
			if key == "id" {
				record.ID = value
			} else {
				record.Text = &value
			}
		case "deleted":
			if err := json.Unmarshal(raw, &record.Deleted); err != nil {
				return itemRecord{}, err
			}
		case "path":
			value, err := decodeItemString(raw)
			if err != nil {
				return itemRecord{}, fmt.Errorf("field %q: %w", key, err)
			}
			record.Path = &value
		case "time":
			if err := json.Unmarshal(raw, &record.Time); err != nil {
				return itemRecord{}, fmt.Errorf("field %q: %w", key, err)
			}
		case "author", "origin_system", "origin_id":
			value, err := decodeItemString(raw)
			if err != nil {
				return itemRecord{}, fmt.Errorf("field %q: %w", key, err)
			}
			switch key {
			case "author":
				record.Author = value
			case "origin_system":
				record.OriginSystem = value
			case "origin_id":
				record.OriginID = value
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return itemRecord{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return itemRecord{}, errors.New("record has trailing data")
	}
	const importedFields = uint16(16 | 32 | 64 | 128)
	if seen&importedFields != 0 {
		record.Origin = &itemOrigin{System: record.OriginSystem, ID: record.OriginID, Author: record.Author, Time: record.Time}
		if seen&(1|4) != 0 {
			return itemRecord{}, errors.New("an imported memory record cannot mix id or deleted with origin fields")
		}
		for _, required := range []struct {
			field string
			bit   uint16
		}{
			{"time", 16}, {"author", 32}, {"origin_system", 64}, {"origin_id", 128},
		} {
			if seen&required.bit == 0 {
				return itemRecord{}, fmt.Errorf("imported memory record needs %s", required.field)
			}
		}
		if record.Text == nil || *record.Text == "" {
			return itemRecord{}, errors.New("imported memory record needs non-empty text")
		}
		if record.Time <= 0 || record.Time > 1<<53-1 {
			return itemRecord{}, errors.New("time must be a positive JSON-safe integer microsecond value")
		}
		if record.Author == "" {
			return itemRecord{}, errors.New("author must not be empty")
		}
		if err := mousa.ValidateOriginPair(record.OriginSystem, record.OriginID); err != nil {
			return itemRecord{}, err
		}
		record.ID = mousa.OriginItemID(record.OriginSystem, record.OriginID)
	}
	switch {
	case record.ID == "":
		return itemRecord{}, errors.New("id must not be empty")
	case len(record.ID) > maxItemIDBytes:
		return itemRecord{}, fmt.Errorf("id exceeds %d bytes", maxItemIDBytes)
	case strings.IndexByte(record.ID, 0) >= 0:
		return itemRecord{}, errors.New("id must not contain NUL")
	case seen&2 != 0 && seen&4 != 0:
		return itemRecord{}, errors.New("a record must carry text or deleted, not both")
	case record.Text == nil && !record.Deleted:
		return itemRecord{}, errors.New("record needs text, or deleted: true")
	case record.Deleted && record.Path != nil:
		return itemRecord{}, errors.New("a deleted record cannot name a path")
	case record.Path != nil && !mousa.ValidPath(*record.Path):
		return itemRecord{}, errors.New("path must be lowercase segments of letters, digits, '.', '_' and '-' joined by single slashes")
	}
	return record, nil
}

func decodeItemString(raw []byte) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	// encoding/json replaces unpaired UTF-16 surrogates with U+FFFD. Reject that
	// lossy conversion so two different external IDs cannot become the same item.
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return "", err
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return "", errors.New("unpaired Unicode surrogate")
		}
		if code >= 0xd800 && code <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return "", errors.New("unpaired Unicode surrogate")
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return "", errors.New("unpaired Unicode surrogate")
			}
			i += 6
		}
	}
	return value, nil
}

// scanItemStream walks one bounded JSONL item stream and visits each valid,
// non-duplicate record in line order. The stream, record, and record-count
// limits and the recordError line attribution are identical for the offline
// store writer and the served endpoint client.
func scanItemStream(ctx context.Context, input io.Reader, visit func(line int, raw []byte, record itemRecord) error) error {
	limited := &io.LimitedReader{R: input, N: maxItemStreamBytes + 1}
	scanner := bufio.NewScanner(limited)
	// Allow a maximum-sized record followed by CRLF, then check record size.
	scanner.Buffer(make([]byte, 0, 64<<10), maxItemRecordBytes+2)
	line := 0
	seen := make(map[string]int)
	for scanner.Scan() {
		line++
		if err := ctx.Err(); err != nil {
			return err
		}
		if limited.N == 0 {
			return recordError{Line: line, Err: fmt.Errorf("input exceeds %d bytes", maxItemStreamBytes)}
		}
		raw := scanner.Bytes()
		if len(raw) > maxItemRecordBytes {
			return recordError{Line: line, Err: fmt.Errorf("record exceeds %d bytes", maxItemRecordBytes)}
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		if len(seen) == maxItemRecords {
			return recordError{Line: line, Err: fmt.Errorf("input exceeds %d records", maxItemRecords)}
		}
		record, err := decodeItemRecord(raw)
		if err != nil {
			return recordError{Line: line, Err: err}
		}
		if first, duplicate := seen[record.ID]; duplicate {
			return recordError{Line: line, Err: fmt.Errorf("item %q was already named on line %d", record.ID, first)}
		}
		seen[record.ID] = line
		if err := visit(line, raw, record); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return recordError{Line: line + 1, Err: fmt.Errorf("record exceeds %d bytes", maxItemRecordBytes)}
		}
		return recordError{Line: line + 1, Err: err}
	}
	return nil
}

func runSyncJSONL(ctx context.Context, storePath, externalSourceID string, input io.Reader, segmentPolicy string, allow bool, why string) error {
	started := time.Now()
	source, err := streamSource(externalSourceID)
	if err != nil {
		return err
	}
	store, err := sqlite.Open(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	store = store.WithActivity(directActivity(why))
	if err := store.RequireDocumentSource(ctx, source.ID); err != nil {
		return err
	}
	result := syncResult{Source: externalSourceID, Input: inputJSONL, SegmentPolicy: segmentPolicy}
	lineOf := make(map[string]int)
	pending := make([]itemInput, 0, syncBatchItems)
	flush := func() error {
		batch := pending
		pending = pending[:0]
		n, err := applyItemBatch(ctx, store, source, batch, segmentPolicy, &result)
		if err != nil {
			id := batch[n].ID
			return recordError{Line: lineOf[id], Err: fmt.Errorf("item %q: %w", id, err)}
		}
		return nil
	}
	scanErr := scanItemStream(ctx, input, func(line int, raw []byte, record itemRecord) error {
		lineOf[record.ID] = line
		item := itemInput{ID: record.ID, Deleted: record.Deleted, Path: record.Path}
		item.Origin = record.Origin
		if record.Text != nil {
			item.Content = []byte(*record.Text)
		}
		pending = append(pending, item)
		if len(pending) == syncBatchItems {
			return flush()
		}
		return nil
	})
	if err := flush(); err != nil {
		return err
	}
	if scanErr != nil {
		// The served path reports this count. The rows above the bad line are already stored.
		committed := len(result.Added) + len(result.Updated) + len(result.Restored) + len(result.Unchanged) + len(result.Deleted) + len(result.Absent)
		fmt.Fprintf(os.Stderr, "committed prefix: %d row(s)\n", committed)
		return scanErr
	}
	result.TotalItems = len(lineOf)
	if allow {
		if err := allowAfterSync(ctx, store, source.ID, &result); err != nil {
			return err
		}
	}
	result.StoreBytes = store.MainFileBytes()
	result.ElapsedSecs = time.Since(started).Seconds()
	return emit(result)
}

// runSyncEndpoint streams the same records to the served store, one request
// per row and no retry of an unknown outcome. A failure after a committed
// prefix says exactly how many rows the service confirmed.
func runSyncEndpoint(ctx context.Context, client *nativeClient, externalSourceID string, input io.Reader, segmentPolicy string, why string) error {
	started := time.Now()
	result := syncResult{Source: externalSourceID, Input: inputJSONL, SegmentPolicy: segmentPolicy}
	committed := 0
	scanErr := scanItemStream(ctx, input, func(line int, raw []byte, record itemRecord) error {
		response, err := client.post(ctx, "/v1/documents", nativeDocument{
			nativeLabels: nativeLabels{Client: client.metadata, Why: why},
			Source:       externalSourceID, Record: json.RawMessage(raw), SegmentPolicy: segmentPolicy,
		})
		if err != nil {
			return recordError{Line: line, Err: err}
		}
		var applied nativeDocumentResult
		if err := json.Unmarshal(response, &applied); err != nil {
			return recordError{Line: line, Err: fmt.Errorf("endpoint document reply is unreadable: %w", err)}
		}
		result.record(applied.Action, record.ID)
		result.StoreBytes = applied.StoreBytes
		committed++
		return nil
	})
	if scanErr != nil {
		fmt.Fprintf(os.Stderr, "committed prefix: %d row(s)\n", committed)
		return scanErr
	}
	result.TotalItems = committed
	result.ElapsedSecs = time.Since(started).Seconds()
	return emit(result)
}

// runSyncDirectoryEndpoint applies a directory selection through the document
// endpoint, then deletes the source items the selection no longer names. The
// local directory read happens once up front; a selection error sends nothing.
func runSyncDirectoryEndpoint(ctx context.Context, client *nativeClient, root string, options directoryOptions, segmentPolicy string, why string) error {
	started := time.Now()
	_, absolute, err := directorySource(root)
	if err != nil {
		return err
	}
	selection, err := selectDirectory(absolute, options)
	if err != nil {
		return err
	}
	result := syncResult{Source: absolute, Root: absolute, Input: inputDirectory, Skipped: selection.Skipped, SegmentPolicy: segmentPolicy}
	type directorySyncRecord struct {
		ID      string  `json:"id"`
		Text    *string `json:"text,omitempty"`
		Deleted bool    `json:"deleted,omitempty"`
	}
	committed := 0
	fail := func(err error) error {
		fmt.Fprintf(os.Stderr, "committed prefix: %d row(s)\n", committed)
		return err
	}
	post := func(id string, raw json.RawMessage) error {
		response, err := client.post(ctx, "/v1/documents", nativeDocument{
			nativeLabels: nativeLabels{Client: client.metadata, Why: why},
			Directory:    absolute, Record: raw, SegmentPolicy: segmentPolicy,
		})
		if err != nil {
			return fmt.Errorf("item %s: %w", id, err)
		}
		var applied nativeDocumentResult
		if err := json.Unmarshal(response, &applied); err != nil {
			return fmt.Errorf("item %s: endpoint document reply is unreadable: %w", id, err)
		}
		result.record(applied.Action, id)
		result.StoreBytes = applied.StoreBytes
		committed++
		return nil
	}
	type preparedRecord struct {
		id  string
		raw json.RawMessage
	}
	selected := make(map[string]struct{}, len(selection.Items))
	prepared := make([]preparedRecord, 0, len(selection.Items))
	for _, item := range selection.Items {
		selected[item.ID] = struct{}{}
		text := string(item.content)
		raw, err := json.Marshal(directorySyncRecord{ID: item.ID, Text: &text})
		if err != nil {
			return fail(fmt.Errorf("item %s: %w", item.ID, err))
		}
		if len(raw) > maxItemRecordBytes {
			return fail(fmt.Errorf("item %s: served sync limits the encoded record to 1 MiB (lower --max-file-bytes or sync offline)", item.ID))
		}
		prepared = append(prepared, preparedRecord{id: item.ID, raw: raw})
	}
	for _, item := range prepared {
		if err := post(item.id, item.raw); err != nil {
			return fail(err)
		}
	}
	response, err := client.get(ctx, "/v1/items?directory="+url.QueryEscape(absolute))
	if err != nil {
		return fail(err)
	}
	var listing struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(response, &listing); err != nil {
		return fail(fmt.Errorf("endpoint items reply is unreadable: %w", err))
	}
	for _, id := range listing.Items {
		if _, exists := selected[id]; exists {
			continue
		}
		raw, err := json.Marshal(directorySyncRecord{ID: id, Deleted: true})
		if err != nil {
			return fail(fmt.Errorf("item %s: %w", id, err))
		}
		if err := post(id, raw); err != nil {
			return fail(err)
		}
	}
	result.TotalItems = len(selection.Items)
	result.ElapsedSecs = time.Since(started).Seconds()
	return emit(result)
}
