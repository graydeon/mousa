package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// liveConfig writes a native config with an operator and a plain principal and
// returns their tokens.
func liveConfig(t *testing.T) (configPath, operatorToken, memberToken string) {
	t.Helper()
	operatorToken = rand.Text()
	memberToken = rand.Text()
	config := fmt.Sprintf(`{"principals":[
		{"id":"op","token_sha256":%q,"read_sources":["docs","memory"],"write_sources":["docs","memory"],"operator":true},
		{"id":"member","token_sha256":%q,"read_sources":["docs"],"write_sources":[]}
	]}`, tokenHash(operatorToken), tokenHash(memberToken))
	configPath = filepath.Join(t.TempDir(), "live.json")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return configPath, operatorToken, memberToken
}

// startLiveService runs one in-process service on a real loopback listener.
func startLiveService(t *testing.T, service *nativeService, addr string) (*http.Server, net.Listener) {
	t.Helper()
	var listener net.Listener
	var err error
	for range 40 {
		listener, err = net.Listen("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	server := &http.Server{Handler: service.routes()}
	go func() { _ = server.Serve(listener) }()
	return server, listener
}

func stopLiveService(t *testing.T, server *http.Server, listener net.Listener) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	_ = server.Close()
	_ = listener.Close()
}

// busyClient starts a served store whose every query slot is held and
// returns the service and a client for the operator.
func busyClient(t *testing.T) (*nativeService, *nativeClient) {
	t.Helper()
	run, _ := setup(t)
	configPath, operatorToken, _ := liveConfig(t)
	principals, err := loadNativeConfig(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	store, err := sqlite.Open(t.Context(), run.store)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	service := newNativeService(store, principals)
	server, listener := startLiveService(t, service, "127.0.0.1:0")
	t.Cleanup(func() { stopLiveService(t, server, listener) })
	for range nativeMaxInFlight {
		service.slots <- struct{}{}
	}
	client := &nativeClient{base: "http://" + listener.Addr().String(), token: operatorToken, http: &http.Client{Timeout: 10 * time.Second}}
	return service, client
}

// noBusyRetry makes the client report the first busy reply, so a test sees
// the service's own admission decision.
func noBusyRetry(t *testing.T) {
	saved := busyRetryDelays
	busyRetryDelays = nil
	t.Cleanup(func() { busyRetryDelays = saved })
}

func activityIndex(t *testing.T, store *sqlite.Store) uint64 {
	t.Helper()
	page, err := store.Activity(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return page.NextIndex
}

func noteVisible(t *testing.T, store *sqlite.Store, text string) bool {
	t.Helper()
	source, err := streamSource("memory")
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.Query(t.Context(), mousa.QueryRequest{
		Scope:  mousa.Scope{Source: source.ID},
		Texts:  []string{"walruses"},
		Budget: mousa.Budget{Limit: 8192, Unit: mousa.BudgetBytes},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, passage := range result.Passages {
		if passage.Text == text {
			return true
		}
	}
	return false
}

func TestServedWriteIsAdmittedWhileQuerySlotsAreFull(t *testing.T) {
	noBusyRetry(t)
	_, client := busyClient(t)
	_, err := client.post(t.Context(), "/v1/query", nativeQuery{Scope: nativeScope{Source: "memory"}, Text: "walruses", BudgetBytes: 4096, Limit: 10})
	var failure *nativeRequestError
	if !errors.As(err, &failure) || failure.code != "busy" {
		t.Fatalf("query with every query slot held: %v, want busy at once", err)
	}
	if _, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses write past the queries."}); err != nil {
		t.Fatalf("remember with every query slot held: %v", err)
	}
}

func TestServedWriteWaitsForTheWriteGate(t *testing.T) {
	noBusyRetry(t)
	service, client := busyClient(t)
	service.writes <- struct{}{}
	time.AfterFunc(150*time.Millisecond, func() { <-service.writes })
	if _, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses wait their turn."}); err != nil {
		t.Fatalf("remember while another write held the gate: %v", err)
	}
}

func TestServedWriteIsRefusedBusyPastTheWaitBound(t *testing.T) {
	noBusyRetry(t)
	saved := nativeWriteWait
	nativeWriteWait = 100 * time.Millisecond
	t.Cleanup(func() { nativeWriteWait = saved })
	service, client := busyClient(t)
	service.writes <- struct{}{}
	before := activityIndex(t, service.store)
	started := time.Now()
	_, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses give up waiting."})
	waited := time.Since(started)
	var failure *nativeRequestError
	if !errors.As(err, &failure) || failure.code != "busy" {
		t.Fatalf("remember with the write gate held: %v, want busy", err)
	}
	if waited < nativeWriteWait || waited > nativeWriteWait+2*time.Second {
		t.Fatalf("refused after %v, want about %v", waited, nativeWriteWait)
	}
	if after := activityIndex(t, service.store); after != before {
		t.Fatalf("busy refusal committed activity: cursor %d -> %d", before, after)
	}
	if noteVisible(t, service.store, "Walruses give up waiting.") {
		t.Fatal("busy refusal committed the note")
	}
}

func TestServedWriteWithBadTokenIsRefusedBeforeTheGate(t *testing.T) {
	for _, test := range []struct {
		name  string
		token string
	}{
		{name: "bad token", token: "token no principal has"},
		{name: "missing token", token: ""},
	} {
		service, client := busyClient(t)
		service.writes <- struct{}{}
		before := activityIndex(t, service.store)
		unauthorizedClient := *client
		unauthorizedClient.token = test.token
		started := time.Now()
		_, err := unauthorizedClient.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses are refused before waiting."})
		waited := time.Since(started)
		var failure *nativeRequestError
		if !errors.As(err, &failure) || failure.code != "unauthorized" {
			t.Fatalf("%s: remember with the write gate held: %v, want unauthorized", test.name, err)
		}
		if waited >= time.Second {
			t.Fatalf("%s: refused after %v, want under 1s", test.name, waited)
		}
		if after := activityIndex(t, service.store); after != before {
			t.Fatalf("%s: unauthorized refusal committed activity: cursor %d -> %d", test.name, before, after)
		}
		if noteVisible(t, service.store, "Walruses are refused before waiting.") {
			t.Fatalf("%s: unauthorized refusal committed the note", test.name)
		}
	}
}

func TestServedWriteRetriesBusyUntilTheGateFrees(t *testing.T) {
	saved := nativeWriteWait
	nativeWriteWait = 10 * time.Millisecond
	t.Cleanup(func() { nativeWriteWait = saved })
	service, client := busyClient(t)
	service.writes <- struct{}{}
	time.AfterFunc(150*time.Millisecond, func() { <-service.writes })
	result, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses wait for a free slot."})
	if err != nil {
		t.Fatalf("remember while the write gate was held: %v", err)
	}
	var note struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(result, &note); err != nil || note.ID == "" {
		t.Fatalf("remember result %s: %v", result, err)
	}
	if !noteVisible(t, service.store, "Walruses wait for a free slot.") {
		t.Fatal("successful write is not visible in the store")
	}
}

func TestServedWriteGivesUpBusyAfterBoundedRetries(t *testing.T) {
	saved := busyRetryDelays
	busyRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { busyRetryDelays = saved })
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":{"code":"busy"}}`))
	}))
	defer server.Close()
	client := &nativeClient{base: server.URL, http: server.Client()}
	_, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses give up."})
	var failure *nativeRequestError
	if !errors.As(err, &failure) || failure.code != "busy" || attempts != 3 {
		t.Fatalf("always-busy service: err %v after %d attempts, want busy after 3", err, attempts)
	}
}

// A client that stops in the middle of its request body holds up no other write.
func TestStalledWriteBodyDoesNotBlockOtherWrites(t *testing.T) {
	noBusyRetry(t)
	_, client := busyClient(t)
	address := strings.TrimPrefix(client.base, "http://")
	stalled, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	// The server answers 100 Continue when it starts to read the body.
	fmt.Fprintf(stalled, "POST /v1/notes HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n", address, client.token)
	if line, err := bufio.NewReader(stalled).ReadString('\n'); err != nil || !strings.Contains(line, " 100 ") {
		t.Fatalf("stalled request got %q, %v", line, err)
	}
	if _, err := client.post(t.Context(), "/v1/notes", nativeNote{Scope: nativeScope{Source: "memory"}, Text: "Walruses do not queue behind a stalled client."}); err != nil {
		t.Fatalf("remember beside a stalled client: %v", err)
	}
}
