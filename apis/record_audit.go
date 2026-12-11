package apis

import (
	"net/http"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/search"
)

var recordAuditSearchFields = []string{
	"id",
	"created",
	"action",
	"collectionId",
	"collectionName",
	"recordId",
	"actorId",
	"actorCollectionId",
	"actorCollectionName",
	"actorType",
	"actorName",
	"actorEmail",
	"ip",
	"userAgent",
	"retentionDays",
	"changes",
	`^changes\.[A-Za-z_][A-Za-z0-9_]*$`,
}

// bindRecordAuditApi registers the superuser-only record change trace endpoints.
//
// The traces are stored in a dedicated indexed table and these endpoints only
// query that table; normal record reads and writes never join it.
func bindRecordAuditApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	globalPaths := []string{
		"/record-audit-logs",
		"/record-change-logs",
		"/record-change-history",
		"/record-history",
		"/record-changes",
		"/record_audit_logs",
		"/record_change_logs",
		"/audit-logs",
		"/audit",
	}
	for _, path := range globalPaths {
		group := rg.Group(path).Bind(RequireSuperuserAuth(), SkipSuccessActivityLog())
		group.GET("", recordAuditLogsList)
		group.GET("/{id}", recordAuditLogView)
	}

	nestedSuffixes := []string{
		"/audit-logs",
		"/change-logs",
		"/changes",
		"/audit",
		"/logs",
		"/history",
		"/revisions",
		"/change-history",
		"/modifications",
	}
	for _, suffix := range nestedSuffixes {
		group := rg.Group("/collections/{collection}/records/{id}").
			Bind(RequireSuperuserAuth(), SkipSuccessActivityLog())
		group.GET(suffix, recordAuditLogsByRecord)
	}
}

func recordAuditLogsList(e *core.RequestEvent) error {
	query := e.App.ModelQuery(&core.RecordAuditLog{})
	applyRecordAuditQueryParams(e, query)
	return execRecordAuditSearch(e, query)
}

func recordAuditLogsByRecord(e *core.RequestEvent) error {
	collection, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || collection == nil {
		return e.NotFoundError("Missing collection context.", err)
	}

	recordID := e.Request.PathValue("id")
	if recordID == "" {
		return e.NotFoundError("Missing record context.", nil)
	}

	query := e.App.ModelQuery(&core.RecordAuditLog{}).AndWhere(dbx.HashExp{
		"collectionId": collection.Id,
		"recordId":     recordID,
	})
	applyRecordAuditQueryParams(e, query)
	return execRecordAuditSearch(e, query)
}

func recordAuditLogView(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	if id == "" {
		return e.NotFoundError("", nil)
	}

	log := &core.RecordAuditLog{}
	err := e.App.ModelQuery(log).
		AndWhere(dbx.HashExp{"id": id}).
		Limit(1).
		One(log)
	if err != nil || log == nil || log.Id == "" {
		return e.NotFoundError("Missing record audit trace.", err)
	}

	return e.JSON(http.StatusOK, log)
}

func applyRecordAuditQueryParams(e *core.RequestEvent, query *dbx.SelectQuery) {
	q := e.Request.URL.Query()
	filters := dbx.HashExp{}

	if value := q.Get("recordId"); value != "" {
		filters["recordId"] = value
	}
	if value := q.Get("record"); value != "" {
		filters["recordId"] = value
	}
	if value := q.Get("collectionId"); value != "" {
		filters["collectionId"] = value
	}
	if value := q.Get("collection"); value != "" {
		if collection, err := e.App.FindCachedCollectionByNameOrId(value); err == nil && collection != nil {
			filters["collectionId"] = collection.Id
		}
	}

	if len(filters) > 0 {
		query.AndWhere(filters)
	}
}

func execRecordAuditSearch(e *core.RequestEvent, query *dbx.SelectQuery) error {
	queryValues := e.Request.URL.Query()
	if queryValues.Get(search.SortQueryParam) == "" {
		queryValues.Set(search.SortQueryParam, "-created")
	}
	encodedQuery := queryValues.Encode()

	logs := []*core.RecordAuditLog{}
	result, err := search.NewProvider(search.NewSimpleFieldResolver(recordAuditSearchFields...)).
		Query(query).
		ParseAndExec(encodedQuery, &logs)
	if err != nil {
		return e.BadRequestError("Failed to query record audit traces.", err)
	}

	return e.JSON(http.StatusOK, result)
}
