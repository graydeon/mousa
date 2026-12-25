package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// The native service serves one owned store over loopback HTTP. Principals
// authenticate with a bearer token whose verifier (not the token) lives in the
// daemon configuration; read and write source grants are separate facts.

const (
	nativeMaxConfigBytes   = 64 << 10
	nativeMaxPrincipals    = 256
	nativeMaxGrantEntries  = 4096
	nativeMaxTokenBytes    = 512
	nativeMaxSmallBody     = 64 << 10
	nativeMaxDocumentBody  = 2 << 20
	nativeMaxQueryBudget   = 1 << 20
	nativeMaxQueryBytes    = 4096
	nativeMaxInFlight      = 8
	nativeMaxWriteBodies   = 16
	nativeHandlerBound     = 30 * time.Second
	nativeShutdownBound    = 10 * time.Second
	nativeCitationsBound   = 128
	nativePrincipalIDShape = "principal IDs match [A-Za-z0-9][A-Za-z0-9._-]{0,63}"
)

// nativeWriteWait bounds how long a write waits for the write gate before it
// is refused busy. A variable so tests can shorten it.
var nativeWriteWait = 5 * time.Second

type nativeConfig struct {
	Principals []nativePrincipalConfig `json:"principals"`
}

type nativePrincipalConfig struct {
	ID           string          `json:"id"`
	TokenSHA256  string          `json:"token_sha256"`
	ReadSources  json.RawMessage `json:"read_sources,omitempty"`
	WriteSources json.RawMessage `json:"write_sources,omitempty"`
	Operator     bool            `json:"operator,omitzero"`
}

type nativePrincipal struct {
	id           string
	verifier     [32]byte
	legacyGrants bool
}

// loadNativeConfig reads the bounded daemon configuration and validates every
// principal. Configuration problems are reported without echoing values.
func loadNativeConfig(path string) ([]nativePrincipal, error) {
	data, err := readNativeConfig(path)
	if err != nil {
		return nil, err
	}
	return parseNativeConfig(data)
}

func readNativeConfig(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open serve configuration")
	}
	defer file.Close()
	return readBoundedInput(file, nativeMaxConfigBytes, "serve configuration")
}

// parseNativeConfig validates serve configuration bytes; agent add runs the
// same checks on what it is about to write.
func parseNativeConfig(data []byte) ([]nativePrincipal, error) {
	var config nativeConfig
	if err := decodeNative(data, &config); err != nil {
		return nil, errors.New("invalid serve configuration")
	}
	if len(config.Principals) == 0 || len(config.Principals) > nativeMaxPrincipals {
		return nil, errors.New("serve configuration needs 1 to 256 principals")
	}
	principals := make([]nativePrincipal, 0, len(config.Principals))
	ids := make(map[string]bool, len(config.Principals))
	verifiers := make(map[[32]byte]bool, len(config.Principals))
	for _, entry := range config.Principals {
		if !mousa.ValidPrincipalID(entry.ID) {
			return nil, fmt.Errorf("invalid principal id: %s", nativePrincipalIDShape)
		}
		if ids[entry.ID] {
			return nil, errors.New("serve configuration repeats a principal id")
		}
		ids[entry.ID] = true
		raw, err := hex.DecodeString(entry.TokenSHA256)
		if err != nil || len(raw) != sha256.Size || strings.ToLower(entry.TokenSHA256) != entry.TokenSHA256 {
			return nil, errors.New("principal token_sha256 must be 64 lowercase hex characters")
		}
		var verifier [32]byte
		copy(verifier[:], raw)
		if verifiers[verifier] {
			return nil, errors.New("serve configuration repeats a credential verifier")
		}
		verifiers[verifier] = true
		principals = append(principals, nativePrincipal{
			id: entry.ID, verifier: verifier,
			legacyGrants: entry.ReadSources != nil || entry.WriteSources != nil,
		})
	}
	return principals, nil
}

// decodeNative applies the shared request/config boundary rules: UTF-8, one
// object, known fields only, no trailing data.
func decodeNative[T any](data []byte, target *T) error {
	if !utf8.Valid(data) {
		return errors.New("input is not valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("input has trailing data")
	}
	return nil
}

type nativeService struct {
	store      *sqlite.Store
	principals []nativePrincipal
	slots      chan struct{}
	// writes gates notes, documents and moves apart from the query slots, so
	// queries cannot starve them. The store has one writer connection, so
	// waiting here instead of inside the store keeps the wait FIFO and bounded.
	writes chan struct{}
	// bodies bounds the write requests held in memory. Each is read before it
	// asks for the write gate, so a client that stalls holds up no other.
	bodies chan struct{}
}

func newNativeService(store *sqlite.Store, principals []nativePrincipal) *nativeService {
	return &nativeService{store: store, principals: principals, slots: make(chan struct{}, nativeMaxInFlight),
		writes: make(chan struct{}, 1), bodies: make(chan struct{}, nativeMaxWriteBodies)}
}

// routes installs the outer no-store header and loopback Host check above
// method-aware routes.
func (s *nativeService) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /v1/query", serveOperation(s, false, nativeMaxSmallBody, s.handleQuery))
	mux.HandleFunc("POST /v1/notes", serveOperation(s, true, nativeMaxSmallBody, s.handleNote))
	mux.HandleFunc("POST /v1/documents", serveOperation(s, true, nativeMaxDocumentBody, s.handleDocument))
	mux.HandleFunc("POST /v1/moves", serveOperation(s, true, nativeMaxSmallBody, s.handleMove))
	mux.HandleFunc("GET /v1/items", s.directoryItems)
	mux.HandleFunc("GET /v1/stats", s.stats)
	mux.HandleFunc("GET /v1/changes", s.changes)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !loopbackHost(r.Host) {
			_ = s.writeReply(w, http.StatusForbidden, nil, &nativeFailure{code: "forbidden"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.IsLoopback()
}

// authenticate resolves the bearer credential to a configured principal. Every
// credential failure is the same unauthorized reply.
func (s *nativeService) authenticate(r *http.Request) (*nativePrincipal, *nativeFailure) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return nil, &nativeFailure{status: http.StatusUnauthorized, code: "unauthorized"}
	}
	token, ok := strings.CutPrefix(headers[0], "Bearer ")
	if !ok || token == "" || len(token) > nativeMaxTokenBytes || !utf8.ValidString(token) {
		return nil, &nativeFailure{status: http.StatusUnauthorized, code: "unauthorized"}
	}
	sum := sha256.Sum256([]byte(token))
	matched := -1
	for i := range s.principals {
		if subtle.ConstantTimeCompare(sum[:], s.principals[i].verifier[:]) == 1 {
			matched = i
		}
	}
	if matched < 0 {
		return nil, &nativeFailure{status: http.StatusUnauthorized, code: "unauthorized"}
	}
	return &s.principals[matched], nil
}

// nativeFailure is the scrubbed error a handler reports: an HTTP status and a
// stable code, never wrapped internals.
type nativeFailure struct {
	status int
	code   string
}

func (f *nativeFailure) Error() string { return f.code }

type nativeReply struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *nativeError    `json:"error,omitempty"`
}

type nativeError struct {
	Code string `json:"code"`
}

// nativeLabels carries the optional caller-reported client metadata block.
// The labels are accepted for client compatibility and are not stored.
type nativeLabels struct {
	Client mousa.ClientMetadata `json:"client,omitzero"`
	Why    string               `json:"why,omitempty"`
}

func (labels nativeLabels) clientLabels() mousa.ClientMetadata { return labels.Client }

type nativeRequest interface {
	clientLabels() mousa.ClientMetadata
}

func serveOperation[T nativeRequest](s *nativeService, write bool, bodyLimit int64, handle func(context.Context, string, *sqlite.Store, T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fail := func(status int, code string) { _ = s.writeReply(w, status, nil, &nativeFailure{code: code}) }
		principal, failure := s.authenticate(r)
		if failure != nil {
			fail(failure.status, failure.code)
			return
		}
		if write {
			if !enterWithin(r.Context(), s.bodies, nativeWriteWait) {
				fail(http.StatusServiceUnavailable, "busy")
				return
			}
			defer func() { <-s.bodies }()
		} else {
			if !s.enterQuery() {
				fail(http.StatusServiceUnavailable, "busy")
				return
			}
			defer func() { <-s.slots }()
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			switch {
			case r.Context().Err() != nil:
				fail(http.StatusRequestTimeout, "canceled")
			case errors.As(err, &tooLarge):
				fail(http.StatusRequestEntityTooLarge, "too_large")
			default:
				fail(http.StatusBadRequest, "invalid_request")
			}
			return
		}
		var request T
		if err := decodeNative(body, &request); err != nil {
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if err := request.clientLabels().Validate(); err != nil {
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if r.Context().Err() != nil {
			fail(http.StatusRequestTimeout, "canceled")
			return
		}
		if write {
			if !enterWithin(r.Context(), s.writes, nativeWriteWait) {
				fail(http.StatusServiceUnavailable, "busy")
				return
			}
			defer func() { <-s.writes }()
		}
		ctx, cancel := context.WithTimeout(r.Context(), nativeHandlerBound)
		defer cancel()
		result, err := handle(ctx, principal.id, s.store, request)
		if err != nil {
			fail(classifyServeError(err))
			return
		}
		_ = s.writeReply(w, http.StatusOK, result, nil)
	}
}

// enterQuery takes a query slot, or reports that none is free.
func (s *nativeService) enterQuery() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// enterWithin takes a place in the gate, or reports that none came free in time.
func enterWithin(ctx context.Context, gate chan struct{}, limit time.Duration) bool {
	wait := time.NewTimer(limit)
	defer wait.Stop()
	select {
	case gate <- struct{}{}:
		return true
	case <-wait.C:
	case <-ctx.Done():
	}
	return false
}

// classifyServeError maps an operation error to its public reply.
func classifyServeError(err error) (int, string) {
	var typed *nativeFailure
	if errors.As(err, &typed) {
		return typed.status, typed.code
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusRequestTimeout, "canceled"
	case sqlite.IsCode(err, sqlite.CodeAccessDenied), sqlite.IsCode(err, sqlite.CodeNotFound):
		return http.StatusForbidden, "source_denied"
	case sqlite.IsCode(err, sqlite.CodeInvalidQuery), sqlite.IsCode(err, sqlite.CodeInvalidRecord):
		return http.StatusBadRequest, "invalid_request"
	case sqlite.IsCode(err, sqlite.CodeResourceLimit):
		return http.StatusRequestEntityTooLarge, "too_large"
	case sqlite.IsCode(err, sqlite.CodeConflict):
		return http.StatusConflict, "conflict"
	case sqlite.IsCode(err, sqlite.CodeBusy):
		return http.StatusServiceUnavailable, "busy"
	default:
		return http.StatusInternalServerError, "internal"
	}
}

func (s *nativeService) writeReply(w http.ResponseWriter, status int, result any, failure *nativeFailure) error {
	reply := nativeReply{}
	if failure != nil {
		reply.Error = &nativeError{Code: failure.code}
	} else if result != nil {
		data, err := json.Marshal(result)
		if err != nil {
			status, reply.Error = http.StatusInternalServerError, &nativeError{Code: "internal"}
		} else {
			reply.Result = data
		}
	}
	data, err := json.Marshal(reply)
	if err != nil {
		data = []byte(`{"error":{"code":"internal"}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(data)
	return err
}

func (s *nativeService) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func validServedDirectory(directory string) bool {
	return filepath.IsAbs(directory) && filepath.Clean(directory) == directory
}

// directoryItems lists the active item IDs a writer can delete from one
// directory source.
func (s *nativeService) directoryItems(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code string) {
		_ = s.writeReply(w, status, nil, &nativeFailure{code: code})
	}
	principal, failure := s.authenticate(r)
	if failure != nil {
		fail(failure.status, failure.code)
		return
	}
	directory := r.URL.Query().Get("directory")
	if !validServedDirectory(directory) {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	source, _, err := directorySource(directory)
	if err != nil {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), nativeHandlerBound)
	defer cancel()
	items, err := s.store.WritableLocalItemIDs(ctx, principal.id, source.ID)
	if err != nil {
		if sqlite.IsCode(err, sqlite.CodeAccessDenied) || sqlite.IsCode(err, sqlite.CodeNotFound) {
			fail(http.StatusForbidden, "source_denied")
			return
		}
		fail(http.StatusInternalServerError, "internal")
		return
	}
	if items == nil {
		items = []string{}
	}
	_ = s.writeReply(w, http.StatusOK, struct {
		SourceID mousa.SourceID `json:"source_id"`
		Items    []string       `json:"items"`
	}{SourceID: source.ID, Items: items}, nil)
}

// changes returns the write activity after ?since=SEQ as plain lines.
func (s *nativeService) changes(w http.ResponseWriter, r *http.Request) {
	if _, failure := s.authenticate(r); failure != nil {
		_ = s.writeReply(w, failure.status, nil, &nativeFailure{code: failure.code})
		return
	}
	if !s.enterQuery() { // a whole-log read takes a query slot
		_ = s.writeReply(w, http.StatusServiceUnavailable, nil, &nativeFailure{code: "busy"})
		return
	}
	defer func() { <-s.slots }()
	since, err := strconv.ParseUint(r.URL.Query().Get("since"), 10, 53)
	if err != nil {
		_ = s.writeReply(w, http.StatusBadRequest, nil, &nativeFailure{code: "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), nativeHandlerBound)
	defer cancel()
	var lines strings.Builder
	read := func(since uint64) (sqlite.ChangePage, error) { return s.store.Activity(ctx, since) }
	if err := writeChanges(since, read, &lines); err != nil {
		_ = s.writeReply(w, http.StatusInternalServerError, nil, &nativeFailure{code: "internal"})
		return
	}
	writeLines(s, w, lines.String())
}

// stats returns the stats lines of the served store to any agent.
func (s *nativeService) stats(w http.ResponseWriter, r *http.Request) {
	if _, failure := s.authenticate(r); failure != nil {
		_ = s.writeReply(w, failure.status, nil, &nativeFailure{code: failure.code})
		return
	}
	if !s.enterQuery() { // a whole-log read takes a query slot
		_ = s.writeReply(w, http.StatusServiceUnavailable, nil, &nativeFailure{code: "busy"})
		return
	}
	defer func() { <-s.slots }()
	ctx, cancel := context.WithTimeout(r.Context(), nativeHandlerBound)
	defer cancel()
	var lines strings.Builder
	if err := writeStats(ctx, s.store, &lines); err != nil {
		_ = s.writeReply(w, http.StatusInternalServerError, nil, &nativeFailure{code: "internal"})
		return
	}
	writeLines(s, w, lines.String())
}

func writeLines(s *nativeService, w http.ResponseWriter, text string) {
	reply := struct {
		Lines []string `json:"lines"`
	}{[]string{}}
	if text != "" {
		reply.Lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	_ = s.writeReply(w, http.StatusOK, reply, nil)
}

// Request bodies are typed at the boundary. There is deliberately no caller,
// request_id, or grant field a client can spoof.
type nativeScope struct {
	Source     string   `json:"source,omitempty"`
	Sources    []string `json:"sources,omitempty"`
	Collection string   `json:"collection,omitempty"`
}

type nativeQuery struct {
	nativeLabels
	Scope             nativeScope `json:"scope"`
	Text              string      `json:"text"`
	BudgetBytes       uint64      `json:"budget_bytes,omitzero"`
	Limit             int         `json:"limit,omitzero"`
	IncludeSuperseded bool        `json:"include_superseded,omitempty"`
	IncludeHidden     bool        `json:"include_hidden,omitempty"`
}

type nativeNote struct {
	nativeLabels
	Scope      nativeScope    `json:"scope"`
	Text       string         `json:"text"`
	Citations  []string       `json:"citations,omitempty"`
	Path       *string        `json:"path,omitempty"`
	Supersedes []mousa.SHA256 `json:"supersedes,omitempty"`
}

type nativeMove struct {
	nativeLabels
	Source string `json:"source"`
	Note   string `json:"note,omitempty"`
	Item   string `json:"item,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	To     string `json:"to"`
	Hide   bool   `json:"hide,omitempty"`
}

type nativeMoveResult struct {
	SourceID mousa.SourceID        `json:"source_id"`
	Moved    []mousa.PathMoveEntry `json:"moved"`
}

type nativeDocument struct {
	nativeLabels
	Source        string          `json:"source,omitempty"`
	Directory     string          `json:"directory,omitempty"`
	Record        json.RawMessage `json:"record"`
	SegmentPolicy string          `json:"segment_policy,omitempty"`
}

type nativeDocumentResult struct {
	SourceID         mousa.SourceID          `json:"source_id"`
	ItemID           string                  `json:"item_id"`
	Action           string                  `json:"action"`
	RepresentationID *mousa.RepresentationID `json:"representation_id,omitempty"`
	StoreBytes       int64                   `json:"store_bytes"`
}

// scopeIDs translates external scope identifiers once at the boundary into
// typed store source IDs.
func scopeIDs(scope nativeScope) (mousa.Scope, error) {
	kinds := 0
	if scope.Source != "" {
		kinds++
	}
	if len(scope.Sources) != 0 {
		kinds++
	}
	if scope.Collection != "" {
		kinds++
	}
	if kinds != 1 {
		return mousa.Scope{}, errors.New("scope needs exactly one of source, sources, or collection")
	}
	translated := mousa.Scope{Collection: scope.Collection}
	resolve := func(external string) (mousa.SourceID, error) {
		source, err := streamSource(external)
		if err != nil {
			return mousa.SourceID{}, errors.New("scope source is not a valid identifier")
		}
		return source.ID, nil
	}
	switch {
	case scope.Source != "":
		id, err := resolve(scope.Source)
		if err != nil {
			return mousa.Scope{}, err
		}
		translated.Source = id
	case len(scope.Sources) != 0:
		if len(scope.Sources) > mousa.MaxScopeSources {
			return mousa.Scope{}, errors.New("scope lists too many sources")
		}
		seen := make(map[mousa.SourceID]bool, len(scope.Sources))
		for _, external := range scope.Sources {
			id, err := resolve(external)
			if err != nil {
				return mousa.Scope{}, err
			}
			if seen[id] {
				return mousa.Scope{}, errors.New("scope repeats a source")
			}
			seen[id] = true
			translated.Sources = append(translated.Sources, id)
		}
	case scope.Collection != "":
		if !mousa.ValidCollectionName(scope.Collection) {
			return mousa.Scope{}, errors.New("scope collection is not a valid name")
		}
	}
	return translated, nil
}

func (s *nativeService) handleQuery(ctx context.Context, principal string, store *sqlite.Store, request nativeQuery) (any, error) {
	scope, err := scopeIDs(request.Scope)
	if err != nil {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	if request.Text == "" || len(request.Text) > nativeMaxQueryBytes {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	budget := request.BudgetBytes
	if budget == 0 {
		budget = 8 << 10
	}
	if budget > nativeMaxQueryBudget {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	queried, err := store.QueryForPrincipal(ctx, mousa.QueryRequest{
		Scope:             scope,
		Texts:             []string{request.Text},
		Mode:              mousa.QueryLexical,
		Budget:            mousa.Budget{Unit: mousa.BudgetBytes, Limit: budget},
		Limit:             request.Limit,
		IncludeSuperseded: request.IncludeSuperseded,
		IncludeHidden:     request.IncludeHidden,
	}, principal)
	if err != nil {
		return nil, err
	}
	logReads(store.Path(), principal, request.Why, passageReadItems(queried.Passages))
	return queried, nil
}

func (s *nativeService) handleNote(ctx context.Context, principal string, store *sqlite.Store, request nativeNote) (any, error) {
	if request.Scope.Source == "" || len(request.Scope.Sources) != 0 || request.Scope.Collection != "" {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	if len(request.Text) == 0 || len(request.Text) > mousa.MaxUTF8TextSegmentBytes {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	if len(request.Citations) > nativeCitationsBound {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	source, err := streamSource(request.Scope.Source)
	if err != nil {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	if request.Path != nil && !mousa.ValidPath(*request.Path) {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	text := []byte(request.Text)
	store = store.WithActivity(sqlite.Activity{Agent: principal, Why: request.Why})
	note, err := store.RememberForPrincipal(ctx, source.ID, principal, text, request.Citations, request.Supersedes, request.Path,
		func(scoped *sqlite.Store, itemID string, _ int64) error {
			_, err := applyItem(ctx, scoped, source, itemInput{ID: itemID, Content: text, Path: request.Path, Actor: principal}, mousa.TextSegmentNoteV1)
			return err
		})
	if err != nil {
		return nil, err
	}
	return note, nil
}

func (s *nativeService) handleDocument(ctx context.Context, principal string, store *sqlite.Store, request nativeDocument) (any, error) {
	if (request.Source == "") == (request.Directory == "") || len(request.Record) == 0 {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	if len(request.Record) > maxItemRecordBytes {
		return nil, &nativeFailure{status: http.StatusRequestEntityTooLarge, code: "too_large"}
	}
	policy := request.SegmentPolicy
	if policy == "" {
		policy = mousa.TextSegmentFixedV1
	}
	if policy != mousa.TextSegmentFixedV1 && policy != mousa.TextSegmentPassageV1 {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	var source mousa.Source
	var err error
	if request.Directory != "" {
		if !validServedDirectory(request.Directory) {
			return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
		}
		source, _, err = directorySource(request.Directory)
	} else {
		source, err = streamSource(request.Source)
	}
	if err != nil {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	record, err := decodeItemRecord(request.Record)
	if err != nil || (request.Directory != "" && (record.Path != nil || record.Origin != nil)) {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	item := itemInput{ID: record.ID, Deleted: record.Deleted, Path: record.Path, Actor: principal}
	item.Origin = record.Origin
	if record.Text != nil {
		item.Content = []byte(*record.Text)
	}
	result := nativeDocumentResult{SourceID: source.ID, ItemID: record.ID}
	store = store.WithActivity(sqlite.Activity{Agent: principal, Why: request.Why})
	err = store.ApplyServedDocument(ctx, principal, source.ID, record.ID, record.Path, func(scoped *sqlite.Store) error {
		action, err := applyItem(ctx, scoped, source, item, policy)
		if err != nil {
			return err
		}
		result.Action = action
		current, err := scoped.GetLocalItem(ctx, source.ID, record.ID)
		switch {
		case err == nil:
			result.RepresentationID = &current.RepresentationID
		case sqlite.IsCode(err, sqlite.CodeNotFound):
		default:
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result.StoreBytes = store.MainFileBytes()
	return result, nil
}

// handleMove relocates one note, one document item, or a whole path prefix.
func (s *nativeService) handleMove(ctx context.Context, principal string, store *sqlite.Store, request nativeMove) (any, error) {
	if request.Source == "" {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	source, err := streamSource(request.Source)
	if err != nil {
		return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
	}
	selector := mousa.MoveSelector{ItemID: request.Item, Prefix: request.Prefix, To: request.To, Hide: request.Hide}
	if request.Note != "" {
		id, err := mousa.ParseSHA256(request.Note)
		if err != nil {
			return nil, &nativeFailure{status: http.StatusBadRequest, code: "invalid_request"}
		}
		selector.NoteID = id
	}
	store = store.WithActivity(sqlite.Activity{Agent: principal, Why: request.Why})
	entries, err := store.Move(ctx, source.ID, selector, principal, true)
	if err != nil {
		return nil, err
	}
	return nativeMoveResult{SourceID: source.ID, Moved: entries}, nil
}

// serveCommand owns one existing store and serves it on a loopback listener
// until the process is interrupted.
func serveCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("serve")
	listen := flags.String("listen", "127.0.0.1:8787", "loopback host:port to bind; 0 selects a port")
	configPath := flags.String("config", "", "principal configuration file (required)")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if *configPath == "" || len(flags.Args()) != 0 {
		return usageError{"serve requires --config <file> and no positional arguments"}
	}
	listenAddr, err := loopbackListenAddr(*listen)
	if err != nil {
		return usageError{err.Error()}
	}
	principals, err := loadNativeConfig(*configPath)
	if err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(storePath)
	if err != nil {
		return fmt.Errorf("serve requires an existing store: %w", err)
	}
	lock, err := lockStoreFile(canonical)
	if err != nil {
		return err
	}
	defer lock.Close()
	store, err := sqlite.Open(ctx, canonical)
	if err != nil {
		return err
	}
	for _, principal := range principals {
		if principal.legacyGrants {
			fmt.Fprintln(os.Stderr, "mousa: read_sources and write_sources in the principal file are ignored")
			break
		}
	}
	service := newNativeService(store, principals)
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return errors.Join(err, store.Close())
	}
	server := &http.Server{
		Handler: service.routes(),
		// Cancel pending request contexts on shutdown so handlers abort.
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	// The bound address is announced only after the store is owned and open.
	fmt.Println("http://" + listener.Addr().String())
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	var serveErr error
	select {
	case serveErr = <-finished:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), nativeShutdownBound)
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		cancel()
		serveErr = <-finished
	}
	closeErr := store.Close()
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, closeErr)
}

// loopbackListenAddr validates a numeric loopback host:port; the port may be 0
// so tests bind an ephemeral address.
func loopbackListenAddr(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", errors.New("listen must be host:port")
	}
	address, err := netip.ParseAddr(host)
	if err != nil || !address.IsLoopback() {
		return "", errors.New("listen host must be a loopback IP literal")
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", errors.New("listen port must be numeric")
	}
	return net.JoinHostPort(host, strconv.FormatUint(portNumber, 10)), nil
}
