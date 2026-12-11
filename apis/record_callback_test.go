package apis_test

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

func TestRecordCallbackAPICreate(t *testing.T) {
	var mu sync.Mutex
	var payloads []map[string]any

	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		var payload map[string]any
		_ = json.Unmarshal(body, &payload)

		mu.Lock()
		payloads = append(payloads, payload)
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer callbackServer.Close()

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("NewTestApp() error: %v", err)
	}
	defer app.Cleanup()

	app.CallbackDispatcher().ConfigureRetry(1, time.Millisecond)

	superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	if err != nil {
		t.Fatalf("FindRecordById(superuser) error: %v", err)
	}
	authToken, err := superuser.NewStaticAuthToken(time.Hour)
	if err != nil {
		t.Fatalf("NewStaticAuthToken() error: %v", err)
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatalf("NewRouter() error: %v", err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatalf("BuildMux() error: %v", err)
	}

	collectionBody := map[string]any{
		"name":        "api_callback_collection",
		"type":        core.CollectionTypeBase,
		"callbackUrl": callbackServer.URL + "/hooks",
		"fields": []map[string]any{
			{
				"name":     "title",
				"type":     core.FieldTypeText,
				"required": true,
			},
		},
	}
	collectionReq := newCallbackAPIRequest(t, http.MethodPost, "/api/collections", authToken, collectionBody)
	collectionRec := httptest.NewRecorder()
	mux.ServeHTTP(collectionRec, collectionReq)

	if collectionRec.Code != http.StatusOK {
		t.Fatalf("create collection status = %d, body: %s", collectionRec.Code, collectionRec.Body.String())
	}

	var collection core.Collection
	if err := json.Unmarshal(collectionRec.Body.Bytes(), &collection); err != nil {
		t.Fatalf("Unmarshal collection response: %v", err)
	}
	if collection.CallbackURL != callbackServer.URL+"/hooks" {
		t.Fatalf("collection callbackUrl = %q", collection.CallbackURL)
	}

	recordBody := map[string]any{"title": "api callback title"}
	recordReq := newCallbackAPIRequest(t, http.MethodPost, "/api/collections/api_callback_collection/records", authToken, recordBody)
	recordRec := httptest.NewRecorder()
	mux.ServeHTTP(recordRec, recordReq)

	if recordRec.Code != http.StatusOK {
		t.Fatalf("create record status = %d, body: %s", recordRec.Code, recordRec.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := len(payloads)
		mu.Unlock()
		if count >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 1 {
		t.Fatalf("expected exactly 1 callback, got %d: %#v", len(payloads), payloads)
	}

	payload := payloads[0]
	if payload["action"] != "create" || payload["event"] != "record.create" {
		t.Fatalf("unexpected callback action/event: %#v", payload)
	}
	if payload["collectionName"] != "api_callback_collection" {
		t.Fatalf("unexpected collectionName: %#v", payload["collectionName"])
	}

	after, _ := payload["after"].(map[string]any)
	if after["title"] != "api callback title" {
		t.Fatalf("unexpected after fields: %#v", payload["after"])
	}
}

func newCallbackAPIRequest(t *testing.T, method, path, token string, body any) *http.Request {
	t.Helper()

	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("Marshal request body: %v", err)
	}

	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}
