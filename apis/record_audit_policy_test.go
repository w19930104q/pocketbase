package apis_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

func TestRecordAuditPolicyCollectionAPI(t *testing.T) {
	t.Parallel()

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	token, err := superuser.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}

	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	collection := core.NewBaseCollection("audit_policy_api")
	collection.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}

	body := `{"recordAudit":{"enabled":true,"retentionDays":7,"deleteStrategy":"cascade"}}`
	rec := request(http.MethodPatch, "/api/collections/"+collection.Id, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected policy update 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var updated core.Collection
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.RecordAudit == nil ||
		!updated.RecordAudit.Enabled ||
		updated.RecordAudit.RetentionDays != 7 ||
		updated.RecordAudit.DeleteStrategy != core.RecordAuditDeleteStrategyCascade {
		t.Fatalf("unexpected canonical policy response: %+v", updated.RecordAudit)
	}

	rec = request(http.MethodGet, "/api/collections/"+collection.Id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected collection view 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var viewed core.Collection
	if err := json.Unmarshal(rec.Body.Bytes(), &viewed); err != nil {
		t.Fatal(err)
	}
	if viewed.RecordAudit == nil || viewed.RecordAudit.RetentionDays != 7 ||
		viewed.RecordAudit.DeleteStrategy != core.RecordAuditDeleteStrategyCascade {
		t.Fatalf("policy was not persisted: %+v", viewed.RecordAudit)
	}

	flatBody := `{"auditEnabled":false,"auditRetentionDays":3,"auditDeleteStrategy":"keep"}`
	rec = request(http.MethodPatch, "/api/collections/"+collection.Id, flatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected flat policy update 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var flatUpdated core.Collection
	if err := json.Unmarshal(rec.Body.Bytes(), &flatUpdated); err != nil {
		t.Fatal(err)
	}
	if flatUpdated.RecordAudit == nil ||
		flatUpdated.RecordAudit.Enabled ||
		flatUpdated.RecordAudit.RetentionDays != 3 ||
		flatUpdated.RecordAudit.DeleteStrategy != core.RecordAuditDeleteStrategyKeep {
		t.Fatalf("flat aliases were not merged: %+v", flatUpdated.RecordAudit)
	}

	invalidBody := `{"recordAudit":{"retentionDays":-1,"deleteStrategy":"unknown"}}`
	rec = request(http.MethodPatch, "/api/collections/"+collection.Id, invalidBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected invalid policy 400, got %d: %s", rec.Code, rec.Body.String())
	}
}
