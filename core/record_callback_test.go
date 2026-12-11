package core

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type callbackTestRequest struct {
	action string
	body   []byte
	at     time.Time
}

func newCallbackTestApp(t *testing.T) *BaseApp {
	t.Helper()

	app := NewBaseApp(BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "pb_callback_test",
	})

	if err := app.Bootstrap(); err != nil {
		t.Fatalf("Bootstrap() error: %v", err)
	}

	t.Cleanup(func() {
		app.CallbackDispatcher().Close()
		_ = app.ClearBootstrap()
	})

	return app
}

func waitForCallbackRequests(t *testing.T, requests *[]callbackTestRequest, mu *sync.Mutex, count int) []callbackTestRequest {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := len(*requests)
		mu.Unlock()
		if got >= count {
			mu.Lock()
			result := append([]callbackTestRequest(nil), (*requests)...)
			mu.Unlock()
			return result
		}

		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("timed out waiting for %d callback requests, got %d", count, len(*requests))
	return nil
}

func newCallbackCollection(t *testing.T, app *BaseApp, name, endpoint string) *Collection {
	t.Helper()

	collection := NewBaseCollection(name)
	collection.Fields.Add(&TextField{Name: "title", Required: true})
	collection.CallbackURL = endpoint

	if err := app.Save(collection); err != nil {
		t.Fatalf("Save(collection) error: %v", err)
	}

	return collection
}

func TestRecordCallbackLifecycleOrderAndPayload(t *testing.T) {
	app := newCallbackTestApp(t)
	app.CallbackDispatcher().ConfigureRetry(1, time.Millisecond)

	var mu sync.Mutex
	var requests []callbackTestRequest

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		mu.Lock()
		requests = append(requests, callbackTestRequest{
			action: r.Header.Get("X-PocketBase-Action"),
			body:   append([]byte(nil), body...),
			at:     time.Now(),
		})
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	collection := newCallbackCollection(t, app, "cb_lifecycle", server.URL+"/hooks")

	record := NewRecord(collection)
	record.Set("title", "one")
	if err := app.Save(record); err != nil {
		t.Fatalf("Save(create record) error: %v", err)
	}

	updated, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatalf("FindRecordById(update) error: %v", err)
	}
	updated.Set("title", "two")
	if err := app.Save(updated); err != nil {
		t.Fatalf("Save(update record) error: %v", err)
	}

	deleted, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatalf("FindRecordById(delete) error: %v", err)
	}
	if err := app.Delete(deleted); err != nil {
		t.Fatalf("Delete(record) error: %v", err)
	}

	received := waitForCallbackRequests(t, &requests, &mu, 3)

	actions := make([]string, 0, len(received))
	payloads := make([]CallbackPayload, 0, len(received))
	for _, request := range received {
		actions = append(actions, request.action)

		var payload CallbackPayload
		if err := json.Unmarshal(request.body, &payload); err != nil {
			t.Fatalf("Unmarshal callback payload: %v\nbody: %s", err, request.body)
		}
		payloads = append(payloads, payload)
	}

	expectedActions := []string{ModelEventTypeCreate, ModelEventTypeUpdate, ModelEventTypeDelete}
	for i, expected := range expectedActions {
		if actions[i] != expected {
			t.Fatalf("request %d action = %q, want %q (all actions: %v)", i, actions[i], expected, actions)
		}
		if payloads[i].Action != expected || payloads[i].Event != "record."+expected {
			t.Fatalf("payload %d action/event = %q/%q", i, payloads[i].Action, payloads[i].Event)
		}
		if payloads[i].RecordID != record.Id || payloads[i].ID != record.Id {
			t.Fatalf("payload %d record id = %q/%q, want %q", i, payloads[i].RecordID, payloads[i].ID, record.Id)
		}
		if payloads[i].CollectionID != collection.Id || payloads[i].CollectionName != collection.Name {
			t.Fatalf("payload %d collection = %q/%q, want %q/%q", i, payloads[i].CollectionID, payloads[i].CollectionName, collection.Id, collection.Name)
		}
	}

	if title := payloads[0].After["title"]; title != "one" {
		t.Fatalf("create after title = %#v, want one", title)
	}
	if len(payloads[0].Before) != 0 {
		t.Fatalf("create before should be empty, got %#v", payloads[0].Before)
	}

	if title := payloads[1].Before["title"]; title != "one" {
		t.Fatalf("update before title = %#v, want one", title)
	}
	if title := payloads[1].After["title"]; title != "two" {
		t.Fatalf("update after title = %#v, want two", title)
	}
	if title := payloads[1].Old["title"]; title != "one" {
		t.Fatalf("update old alias title = %#v, want one", title)
	}
	if title := payloads[1].New["title"]; title != "two" {
		t.Fatalf("update new alias title = %#v, want two", title)
	}
	if title := payloads[1].Changed["title"]; title != "two" {
		t.Fatalf("update changed title = %#v, want two", title)
	}

	if title := payloads[2].Before["title"]; title != "two" {
		t.Fatalf("delete before title = %#v, want two", title)
	}
	var deleteRaw map[string]any
	if err := json.Unmarshal(received[2].body, &deleteRaw); err != nil {
		t.Fatalf("Unmarshal delete raw payload: %v", err)
	}
	deleteAfter, _ := deleteRaw["after"].(map[string]any)
	if len(deleteAfter) != 0 {
		t.Fatalf("delete after should be empty, got %#v", deleteRaw["after"])
	}
	if title := payloads[2].Record["title"]; title != "two" {
		t.Fatalf("delete record alias title = %#v, want two", title)
	}

	for i := 1; i < len(received); i++ {
		if received[i-1].at.After(received[i].at) {
			t.Fatalf("callback requests were not delivered in enqueue order: %+v", received)
		}
	}
}

func TestRecordCallbackRetriesWithIncreasingBackoff(t *testing.T) {
	app := newCallbackTestApp(t)
	dispatcher := app.CallbackDispatcher()
	dispatcher.ConfigureRetry(3, 10*time.Millisecond, 30*time.Millisecond, 80*time.Millisecond)

	var mu sync.Mutex
	var times []time.Time
	var attempts atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)

		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()

		if attempt <= 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	collection := newCallbackCollection(t, app, "cb_retry", server.URL+"/retry")
	record := NewRecord(collection)
	record.Set("title", "retry")
	if err := app.Save(record); err != nil {
		t.Fatalf("Save(record) error: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for attempts.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	if got := attempts.Load(); got != 4 {
		t.Fatalf("expected 4 HTTP attempts (initial + 3 retries), got %d", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(times) != 4 {
		t.Fatalf("expected 4 request timestamps, got %d", len(times))
	}

	firstDelay := times[1].Sub(times[0])
	secondDelay := times[2].Sub(times[1])
	thirdDelay := times[3].Sub(times[2])

	if firstDelay < 8*time.Millisecond {
		t.Fatalf("first retry delay = %s, want at least ~10ms", firstDelay)
	}
	if secondDelay < 25*time.Millisecond {
		t.Fatalf("second retry delay = %s, want at least ~30ms", secondDelay)
	}
	if thirdDelay < 70*time.Millisecond {
		t.Fatalf("third retry delay = %s, want at least ~80ms", thirdDelay)
	}
	if !(firstDelay < secondDelay && secondDelay < thirdDelay) {
		t.Fatalf("backoff delays should increase: %s, %s, %s", firstDelay, secondDelay, thirdDelay)
	}
}

func TestRecordCallbackDisableClearsBacklogAndCancelsActiveDelivery(t *testing.T) {
	app := newCallbackTestApp(t)
	app.CallbackDispatcher().ConfigureRetry(3, time.Second)

	entered := make(chan struct{}, 1)
	done := make(chan struct{})
	var doneOnce sync.Once
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)

		// Consume the request body so cancellation closes the active
		// server-side request promptly in the local test server.
		_, _ = io.Copy(io.Discard, r.Body)

		select {
		case entered <- struct{}{}:
		default:
		}

		<-r.Context().Done()
		doneOnce.Do(func() { close(done) })
	}))
	defer server.Close()

	collection := newCallbackCollection(t, app, "cb_disable", server.URL+"/block")

	for i := 0; i < 5; i++ {
		record := NewRecord(collection)
		record.Set("title", fmt.Sprintf("queued-%d", i))
		if err := app.Save(record); err != nil {
			t.Fatalf("Save(record %d) error: %v", i, err)
		}
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active callback request")
	}

	deadline := time.Now().Add(2 * time.Second)
	for app.CallbackDispatcher().PendingCount(collection.Id) != 5 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pending := app.CallbackDispatcher().PendingCount(collection.Id); pending != 5 {
		t.Fatalf("expected 5 pending deliveries while endpoint is blocked, got %d", pending)
	}

	collection.CallbackURL = ""
	if err := app.Save(collection); err != nil {
		t.Fatalf("disable callback Save(collection) error: %v", err)
	}

	if pending := app.CallbackDispatcher().PendingCount(collection.Id); pending != 0 {
		t.Fatalf("expected queue to be cleared after disabling, got %d pending", pending)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("active callback request was not canceled after disabling")
	}

	beforeRequests := requests.Load()
	time.Sleep(100 * time.Millisecond)
	if afterRequests := requests.Load(); afterRequests != beforeRequests {
		t.Fatalf("disabled callback produced additional requests: before=%d after=%d", beforeRequests, afterRequests)
	}
}

func TestCollectionCallbackURLValidationAndPersistence(t *testing.T) {
	app := newCallbackTestApp(t)

	invalid := NewBaseCollection("cb_invalid_url")
	invalid.CallbackURL = "not-a-http-url"
	if err := app.Save(invalid); err == nil {
		t.Fatal("expected invalid callback URL to be rejected")
	}

	collection := NewBaseCollection("cb_persist")
	collection.CallbackURL = " https://example.com/hooks?x=1 "
	if err := app.Save(collection); err != nil {
		t.Fatalf("Save(collection) error: %v", err)
	}

	reloaded, err := app.FindCollectionByNameOrId(collection.Name)
	if err != nil {
		t.Fatalf("FindCollectionByNameOrId() error: %v", err)
	}
	if reloaded.CallbackURL != "https://example.com/hooks?x=1" {
		t.Fatalf("persisted CallbackURL = %q", reloaded.CallbackURL)
	}

	raw, err := json.Marshal(reloaded)
	if err != nil {
		t.Fatalf("Marshal(collection) error: %v", err)
	}
	if !strings.Contains(string(raw), `"callbackUrl":"https://example.com/hooks?x=1"`) {
		t.Fatalf("collection JSON does not contain callbackUrl: %s", raw)
	}
}

func TestCollectionCallbackURLJSONAliases(t *testing.T) {
	scenarios := []struct {
		body     string
		expected string
	}{
		{`{"callbackUrl":"https://canonical.example/hook"}`, "https://canonical.example/hook"},
		{`{"callback_url":"https://snake.example/hook"}`, "https://snake.example/hook"},
		{`{"webhookUrl":"https://webhook.example/hook"}`, "https://webhook.example/hook"},
		{`{"notify_url":"https://notify.example/hook"}`, "https://notify.example/hook"},
	}

	for _, scenario := range scenarios {
		collection := NewBaseCollection("json_alias")
		if err := json.Unmarshal([]byte(scenario.body), collection); err != nil {
			t.Fatalf("Unmarshal(%s) error: %v", scenario.body, err)
		}
		if collection.CallbackURL != scenario.expected {
			t.Fatalf("CallbackURL for %s = %q, want %q", scenario.body, collection.CallbackURL, scenario.expected)
		}
	}
}
