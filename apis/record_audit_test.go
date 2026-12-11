package apis_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/types"
)

type recordAuditPage struct {
	Items      []core.RecordAuditLog `json:"items"`
	Page       int                   `json:"page"`
	PerPage    int                   `json:"perPage"`
	TotalItems int                   `json:"totalItems"`
	TotalPages int                   `json:"totalPages"`
}

func TestRecordAuditTrailLifecycle(t *testing.T) {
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
	superuserToken, err := superuser.NewAuthToken()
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

	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		} else {
			reader = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Guest access to audit traces is denied.
	rec := request(http.MethodGet, "/api/record-audit-logs", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected guest audit query status 401, got %d: %s", rec.Code, rec.Body.String())
	}

	collection := core.NewBaseCollection("audit_trail_lifecycle")
	collection.Fields.Add(&core.TextField{Name: "title"})
	collection.Fields.Add(&core.NumberField{Name: "score"})
	collection.RecordAudit = &core.RecordAuditPolicy{
		Enabled:        true,
		RetentionDays:  30,
		DeleteStrategy: core.RecordAuditDeleteStrategyKeep,
	}
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}

	record := core.NewRecord(collection)
	record.Set("title", "before")
	record.Set("score", 1)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	patchBody := `{"title":"after","score":2}`
	rec = request(http.MethodPatch, "/api/collections/audit_trail_lifecycle/records/"+record.Id, patchBody, superuserToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected update status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	auditPath := "/api/collections/audit_trail_lifecycle/records/" + record.Id + "/audit-logs?perPage=100"
	rec = request(http.MethodGet, auditPath, "", superuserToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected audit list status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var page recordAuditPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}

	var updateLog *core.RecordAuditLog
	for i := range page.Items {
		if page.Items[i].Action == core.RecordAuditActionUpdate {
			updateLog = &page.Items[i]
			break
		}
	}
	if updateLog == nil {
		t.Fatalf("expected an update trace in %d items: %s", len(page.Items), rec.Body.String())
	}

	if updateLog.CollectionID != collection.Id || updateLog.RecordID != record.Id {
		t.Fatalf("unexpected trace refs: %+v", updateLog)
	}
	if updateLog.ActorType != core.RecordAuditActorTypeSuperuser || updateLog.ActorID != superuser.Id {
		t.Fatalf("unexpected actor: %+v", updateLog.Actor())
	}
	if updateLog.ActorEmail != "test@example.com" {
		t.Fatalf("expected actor email, got %q", updateLog.ActorEmail)
	}

	var titleChange *core.RecordAuditChange
	for i := range updateLog.Changes {
		if updateLog.Changes[i].Field == "title" {
			titleChange = &updateLog.Changes[i]
			break
		}
	}
	if titleChange == nil {
		t.Fatalf("expected title change in %#v", updateLog.Changes)
	}
	if titleChange.Old != "before" || titleChange.New != "after" {
		t.Fatalf("unexpected title values: old=%v new=%v", titleChange.Old, titleChange.New)
	}

	var scoreChange *core.RecordAuditChange
	for i := range updateLog.Changes {
		if updateLog.Changes[i].Field == "score" {
			scoreChange = &updateLog.Changes[i]
			break
		}
	}
	if scoreChange == nil || scoreChange.Old != float64(1) || scoreChange.New != float64(2) {
		t.Fatalf("unexpected score change: %#v", scoreChange)
	}

	// The global endpoint supports recordId filtering and common route aliases.
	for _, path := range []string{
		"/api/record-change-logs?recordId=" + record.Id,
		"/api/record-history?recordId=" + record.Id,
		"/api/record_audit_logs?recordId=" + record.Id,
		"/api/audit?recordId=" + record.Id,
		"/api/collections/audit_trail_lifecycle/records/" + record.Id + "/history",
		"/api/collections/audit_trail_lifecycle/records/" + record.Id + "/audit",
		"/api/collections/audit_trail_lifecycle/records/" + record.Id + "/logs",
	} {
		rec = request(http.MethodGet, path, "", superuserToken)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected %s status 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
		var aliasPage recordAuditPage
		if err := json.Unmarshal(rec.Body.Bytes(), &aliasPage); err != nil {
			t.Fatal(err)
		}
		if aliasPage.TotalItems == 0 {
			t.Fatalf("expected traces at %s", path)
		}
	}

	// An old trace is removed by retention cleanup while recent traces remain.
	oldLog := &core.RecordAuditLog{
		BaseModel:      core.BaseModel{Id: "oldauditlog00001"},
		CollectionID:   collection.Id,
		CollectionName: collection.Name,
		RecordID:       record.Id,
		Action:         core.RecordAuditActionUpdate,
		RetentionDays:  30,
		Created:        mustAuditDateTime(t, time.Now().AddDate(0, 0, -31)),
		Changes:        core.RecordAuditChanges{},
		Before:         types.JSONMap[any]{},
		After:          types.JSONMap[any]{},
	}
	if err := core.InsertRecordAuditLog(app, oldLog); err != nil {
		t.Fatal(err)
	}
	if _, err := app.CleanupExpiredRecordAuditLogs(time.Now()); err != nil {
		t.Fatal(err)
	}
	var oldCount int
	if err := app.NonconcurrentDB().Select("count(*)").From(core.RecordAuditLogsTableName).
		AndWhere(dbx.HashExp{"id": oldLog.Id}).Row(&oldCount); err != nil {
		t.Fatal(err)
	}
	if oldCount != 0 {
		t.Fatal("expired audit trace was not deleted")
	}

	// keep policy: deleting the record retains and adds a delete trace.
	keepRecord := core.NewRecord(collection)
	keepRecord.Set("title", "keep me")
	if err := app.Save(keepRecord); err != nil {
		t.Fatal(err)
	}
	rec = request(http.MethodDelete, "/api/collections/audit_trail_lifecycle/records/"+keepRecord.Id, "", superuserToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected delete status 204, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodGet, "/api/collections/audit_trail_lifecycle/records/"+keepRecord.Id+"/audit-logs?perPage=100", "", superuserToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected retained traces status 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	var foundDelete bool
	for _, item := range page.Items {
		if item.Action == core.RecordAuditActionDelete && item.RecordID == keepRecord.Id {
			foundDelete = true
			if item.Before["title"] != "keep me" {
				t.Fatalf("delete trace missing before title: %#v", item.Before)
			}
		}
	}
	if !foundDelete {
		t.Fatalf("expected delete trace under keep policy, items: %s", rec.Body.String())
	}

	// cascade policy: deleting the record removes all of its traces.
	cascadeCollection := core.NewBaseCollection("audit_trail_cascade")
	cascadeCollection.Fields.Add(&core.TextField{Name: "title"})
	cascadeCollection.RecordAudit = &core.RecordAuditPolicy{
		Enabled:        true,
		RetentionDays:  30,
		DeleteStrategy: core.RecordAuditDeleteStrategyCascade,
	}
	if err := app.Save(cascadeCollection); err != nil {
		t.Fatal(err)
	}
	cascadeRecord := core.NewRecord(cascadeCollection)
	cascadeRecord.Set("title", "cascade me")
	if err := app.Save(cascadeRecord); err != nil {
		t.Fatal(err)
	}
	cascadeRecord.Set("title", "cascade changed")
	if err := app.Save(cascadeRecord); err != nil {
		t.Fatal(err)
	}
	rec = request(http.MethodDelete, "/api/collections/audit_trail_cascade/records/"+cascadeRecord.Id, "", superuserToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected cascade delete status 204, got %d: %s", rec.Code, rec.Body.String())
	}
	var cascadeCount int
	if err := app.NonconcurrentDB().Select("count(*)").From(core.RecordAuditLogsTableName).
		AndWhere(dbx.HashExp{"recordId": cascadeRecord.Id}).Row(&cascadeCount); err != nil {
		t.Fatal(err)
	}
	if cascadeCount != 0 {
		t.Fatalf("expected cascade policy to remove all traces, got %d", cascadeCount)
	}
}

func mustAuditDateTime(t *testing.T, when time.Time) types.DateTime {
	t.Helper()
	parsed, err := types.ParseDateTime(when)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
