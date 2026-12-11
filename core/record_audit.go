package core

import (
	"context"
	"database/sql/driver"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/types"
)

const (
	// RecordAuditLogsTableName is the dedicated main-DB table for record change traces.
	RecordAuditLogsTableName = "_record_audit_logs"

	RecordAuditActionCreate = "create"
	RecordAuditActionUpdate = "update"
	RecordAuditActionDelete = "delete"

	RecordAuditActorTypeSystem    = "system"
	RecordAuditActorTypeGuest     = "guest"
	RecordAuditActorTypeAuth      = "auth"
	RecordAuditActorTypeSuperuser = "superuser"

	// RecordAuditDeleteStrategyKeep keeps traces after their record is deleted.
	RecordAuditDeleteStrategyKeep = "keep"
	// RecordAuditDeleteStrategyCascade deletes traces together with their record.
	RecordAuditDeleteStrategyCascade = "cascade"

	// DefaultRecordAuditRetentionDays is used by newly created collections.
	// A zero retention means that traces are kept until explicitly deleted.
	DefaultRecordAuditRetentionDays = 90

	recordAuditCleanupCronID = "__pbRecordAuditCleanup__"
	recordAuditHookIDPrefix  = "__pbRecordAudit_"
)

// RecordAuditPolicy is the per-collection trace configuration stored in
// Collection.options under the "recordAudit" key.
type RecordAuditPolicy struct {
	Enabled        bool   `json:"enabled" form:"enabled"`
	RetentionDays  int    `json:"retentionDays" form:"retentionDays"`
	DeleteStrategy string `json:"deleteStrategy" form:"deleteStrategy"`
}

// DefaultRecordAuditPolicy returns the policy used for new collections.
func DefaultRecordAuditPolicy() *RecordAuditPolicy {
	return &RecordAuditPolicy{
		Enabled:        true,
		RetentionDays:  DefaultRecordAuditRetentionDays,
		DeleteStrategy: RecordAuditDeleteStrategyKeep,
	}
}

// EnsureRecordAuditPolicy fills missing policy values and returns it.
func (c *Collection) EnsureRecordAuditPolicy() *RecordAuditPolicy {
	if c.RecordAudit == nil {
		c.RecordAudit = DefaultRecordAuditPolicy()
	}
	if c.RecordAudit.DeleteStrategy == "" {
		c.RecordAudit.DeleteStrategy = RecordAuditDeleteStrategyKeep
	}
	if c.RecordAudit.RetentionDays < 0 {
		c.RecordAudit.RetentionDays = 0
	}
	c.syncRecordAuditPolicyToAliases()
	return c.RecordAudit
}

func (c *Collection) syncRecordAuditPolicyToAliases() {
	if c.RecordAudit == nil {
		return
	}
	c.AuditEnabled = c.RecordAudit.Enabled
	c.AuditRetentionDays = c.RecordAudit.RetentionDays
	c.AuditDeleteStrategy = c.RecordAudit.DeleteStrategy
}

// applyRecordAuditAliasesFromJSON accepts common alternative policy shapes
// used by callers that did not know the canonical recordAudit object.
func (c *Collection) applyRecordAuditAliasesFromJSON(raw map[string]jsontext.Value) {
	if c.RecordAudit == nil {
		c.RecordAudit = &RecordAuditPolicy{}
	}

	lower := make(map[string][]byte, len(raw))
	for key, value := range raw {
		lower[strings.ToLower(key)] = []byte(value)
	}

	if value, ok := lower["auditenabled"]; ok {
		_ = json.Unmarshal(value, &c.AuditEnabled)
		c.RecordAudit.Enabled = c.AuditEnabled
	}
	if value, ok := lower["auditretentiondays"]; ok {
		_ = json.Unmarshal(value, &c.AuditRetentionDays)
		c.RecordAudit.RetentionDays = c.AuditRetentionDays
	}
	if value, ok := lower["auditdeletestrategy"]; ok {
		_ = json.Unmarshal(value, &c.AuditDeleteStrategy)
		c.RecordAudit.DeleteStrategy = c.AuditDeleteStrategy
	}
	if value, ok := lower["auditcascadedelete"]; ok {
		var cascade bool
		_ = json.Unmarshal(value, &cascade)
		if cascade {
			c.RecordAudit.DeleteStrategy = RecordAuditDeleteStrategyCascade
		} else {
			c.RecordAudit.DeleteStrategy = RecordAuditDeleteStrategyKeep
		}
	}
	if value, ok := lower["auditretainafterdelete"]; ok {
		var retain bool
		_ = json.Unmarshal(value, &retain)
		if retain {
			c.RecordAudit.DeleteStrategy = RecordAuditDeleteStrategyKeep
		} else {
			c.RecordAudit.DeleteStrategy = RecordAuditDeleteStrategyCascade
		}
	}

	for _, key := range []string{"audit", "auditpolicy", "recordauditpolicy"} {
		value, ok := lower[key]
		if !ok {
			continue
		}
		_ = json.Unmarshal(value, c.RecordAudit)
	}
}

type recordAuditActorContextKey struct{}

// RecordAuditActor describes the principal associated with a record change.
type RecordAuditActor struct {
	ID             string `json:"id"`
	CollectionID   string `json:"collectionId"`
	CollectionName string `json:"collectionName"`
	CollectionType string `json:"collectionType"`
	Type           string `json:"type"`
	Name           string `json:"name,omitempty"`
	Email          string `json:"email,omitempty"`
	IP             string `json:"ip,omitempty"`
	UserAgent      string `json:"userAgent,omitempty"`
	IsSuperuser    bool   `json:"isSuperuser"`
}

// RecordAuditChange describes one changed field and its values.
type RecordAuditChange struct {
	Field     string `json:"field"`
	FieldType string `json:"fieldType,omitempty"`
	Old       any    `json:"old"`
	New       any    `json:"new"`
	Sensitive bool   `json:"sensitive,omitempty"`
}

// RecordAuditChanges is the persisted ordered list of field changes.
type RecordAuditChanges []RecordAuditChange

// Scan implements [sql.Scanner].
func (changes *RecordAuditChanges) Scan(value any) error {
	if changes == nil {
		return nil
	}

	switch v := value.(type) {
	case nil:
		*changes = RecordAuditChanges{}
		return nil
	case []byte:
		if len(v) == 0 {
			*changes = RecordAuditChanges{}
			return nil
		}
		return json.Unmarshal(v, changes)
	case string:
		if v == "" {
			*changes = RecordAuditChanges{}
			return nil
		}
		return json.Unmarshal([]byte(v), changes)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, changes)
	}
}

// Value implements [driver.Valuer].
func (changes RecordAuditChanges) Value() (driver.Value, error) {
	if changes == nil {
		return "[]", nil
	}
	raw, err := json.Marshal(changes, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// RecordAuditLog is one immutable (except retention/delete strategy cleanup)
// record change trace.
type RecordAuditLog struct {
	BaseModel

	CollectionID        string             `db:"collectionId" json:"collectionId"`
	CollectionName      string             `db:"collectionName" json:"collectionName"`
	RecordID            string             `db:"recordId" json:"recordId"`
	Action              string             `db:"action" json:"action"`
	ActorID             string             `db:"actorId" json:"actorId"`
	ActorCollectionID   string             `db:"actorCollectionId" json:"actorCollectionId"`
	ActorCollectionName string             `db:"actorCollectionName" json:"actorCollectionName"`
	ActorType           string             `db:"actorType" json:"actorType"`
	ActorName           string             `db:"actorName" json:"actorName"`
	ActorEmail          string             `db:"actorEmail" json:"actorEmail"`
	IP                  string             `db:"ip" json:"ip"`
	UserAgent           string             `db:"userAgent" json:"userAgent"`
	Changes             RecordAuditChanges `db:"changes" json:"changes"`
	Before              types.JSONMap[any] `db:"before" json:"before"`
	After               types.JSONMap[any] `db:"after" json:"after"`
	RetentionDays       int                `db:"retentionDays" json:"retentionDays"`
	Created             types.DateTime     `db:"created" json:"created"`
}

// TableName returns the audit traces table name.
func (l *RecordAuditLog) TableName() string {
	return RecordAuditLogsTableName
}

// Actor returns the structured actor snapshot.
func (l *RecordAuditLog) Actor() RecordAuditActor {
	return RecordAuditActor{
		ID:             l.ActorID,
		CollectionID:   l.ActorCollectionID,
		CollectionName: l.ActorCollectionName,
		Type:           l.ActorType,
		Name:           l.ActorName,
		Email:          l.ActorEmail,
		IP:             l.IP,
		UserAgent:      l.UserAgent,
		IsSuperuser:    l.ActorType == RecordAuditActorTypeSuperuser,
	}
}

// MarshalJSON adds the nested actor object while keeping the flat columns.
func (l RecordAuditLog) MarshalJSON() ([]byte, error) {
	type alias RecordAuditLog
	return json.Marshal(struct {
		alias
		Actor RecordAuditActor `json:"actor"`
	}{
		alias: alias(l),
		Actor: l.Actor(),
	}, json.Deterministic(true))
}

// ContextWithRecordAuditActor stores the actor in a context.
func ContextWithRecordAuditActor(ctx context.Context, actor *RecordAuditActor) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, recordAuditActorContextKey{}, actor)
}

// RecordAuditActorFromContext returns the actor stored by a request hook, if any.
func RecordAuditActorFromContext(ctx context.Context) *RecordAuditActor {
	if ctx == nil {
		return nil
	}
	actor, _ := ctx.Value(recordAuditActorContextKey{}).(*RecordAuditActor)
	return actor
}

// NewRecordAuditActorFromRequestEvent builds an actor snapshot from an HTTP event.
func NewRecordAuditActorFromRequestEvent(e *RequestEvent) *RecordAuditActor {
	actor := &RecordAuditActor{Type: RecordAuditActorTypeGuest}
	if e == nil {
		return actor
	}

	actor.IP = e.RemoteIP()
	if e.Request != nil {
		actor.UserAgent = truncateAuditText(e.Request.UserAgent(), 500)
	}

	if e.Auth != nil {
		auth := e.Auth
		actor.ID = auth.Id
		actor.Email = auth.Email()
		actor.Name = auth.GetString("name")
		if actor.Name == "" {
			actor.Name = auth.GetString("username")
		}
		if auth.Collection() != nil {
			actor.CollectionID = auth.Collection().Id
			actor.CollectionName = auth.Collection().Name
			actor.CollectionType = auth.Collection().Type
		}
		if auth.IsSuperuser() {
			actor.Type = RecordAuditActorTypeSuperuser
			actor.IsSuperuser = true
		} else if auth.Collection() != nil && auth.Collection().IsAuth() {
			actor.Type = RecordAuditActorTypeAuth
		} else {
			actor.Type = "record"
		}
	}

	return actor
}

func (c *Collection) normalizeRecordAuditPolicy() {
	c.EnsureRecordAuditPolicy()
}

func (c *Collection) recordAuditDeleteCascades() bool {
	return c.EnsureRecordAuditPolicy().DeleteStrategy == RecordAuditDeleteStrategyCascade
}

func (app *BaseApp) registerRecordAuditHooks() {
	// Preserve the request principal on the model save context. The CRUD
	// handlers propagate e.Request.Context() into RecordUpsert and Delete.
	bindAuditRequestActor := func(hookName string, h *hook.Hook[*RecordRequestEvent]) {
		h.Bind(&hook.Handler[*RecordRequestEvent]{
			Id:       recordAuditHookIDPrefix + "RequestActor_" + hookName,
			Priority: -100000,
			Func: func(e *RecordRequestEvent) error {
				actor := NewRecordAuditActorFromRequestEvent(e.RequestEvent)
				ctx := ContextWithRecordAuditActor(e.Request.Context(), actor)
				e.Request = e.Request.WithContext(ctx)
				return e.Next()
			},
		})
	}
	bindAuditRequestActor("Create", app.onRecordCreateRequest)
	bindAuditRequestActor("Update", app.onRecordUpdateRequest)
	bindAuditRequestActor("Delete", app.onRecordDeleteRequest)

	app.OnRecordAfterCreateSuccess().Bind(&hook.Handler[*RecordEvent]{
		Id:       recordAuditHookIDPrefix + "Create",
		Priority: 100,
		Func: func(e *RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			return app.recordAuditAfterWrite(e, RecordAuditActionCreate)
		},
	})

	app.OnRecordAfterUpdateSuccess().Bind(&hook.Handler[*RecordEvent]{
		Id:       recordAuditHookIDPrefix + "Update",
		Priority: 100,
		Func: func(e *RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			return app.recordAuditAfterWrite(e, RecordAuditActionUpdate)
		},
	})

	app.OnRecordAfterDeleteSuccess().Bind(&hook.Handler[*RecordEvent]{
		Id:       recordAuditHookIDPrefix + "Delete",
		Priority: 100,
		Func: func(e *RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			return app.recordAuditAfterDelete(e)
		},
	})

	app.OnCollectionAfterDeleteSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id:       recordAuditHookIDPrefix + "CollectionDelete",
		Priority: 100,
		Func: func(e *CollectionEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			if e.Collection != nil && e.Collection.recordAuditDeleteCascades() {
				if _, err := DeleteRecordAuditLogsByCollection(e.App, e.Collection.Id); err != nil {
					app.Logger().Warn("Failed to delete record audit traces for deleted collection",
						"collectionId", e.Collection.Id,
						"error", err.Error(),
					)
				}
			}
			return nil
		},
	})

	if err := app.Cron().Add(recordAuditCleanupCronID, "17 * * * *", func() {
		if _, err := app.CleanupExpiredRecordAuditLogs(time.Now()); err != nil {
			app.Logger().Warn("Failed to cleanup expired record audit traces", "error", err.Error())
		}
	}); err != nil {
		app.Logger().Warn("Failed to register record audit cleanup cron", "error", err.Error())
	}
}

func (app *BaseApp) recordAuditAfterWrite(e *RecordEvent, action string) error {
	if e == nil || e.Record == nil || e.Record.Collection() == nil {
		return nil
	}
	collection := e.Record.Collection()
	policy := collection.EnsureRecordAuditPolicy()
	if !policy.Enabled {
		return nil
	}

	actor := RecordAuditActorFromContext(e.Context)
	log, err := BuildRecordAuditLog(e.App, e.Record, action, actor)
	if err != nil {
		app.Logger().Warn("Failed to build record audit trace", "recordId", e.Record.Id, "error", err.Error())
		return nil
	}
	if log == nil {
		return nil // no field changes
	}

	if err := InsertRecordAuditLog(e.App, log); err != nil {
		// Audit storage must not turn an otherwise successful business write
		// into a failed request when the trace table is temporarily unavailable.
		app.Logger().Warn("Failed to persist record audit trace", "recordId", e.Record.Id, "error", err.Error())
	}
	return nil
}

func (app *BaseApp) recordAuditAfterDelete(e *RecordEvent) error {
	if e == nil || e.Record == nil || e.Record.Collection() == nil {
		return nil
	}
	collection := e.Record.Collection()
	policy := collection.EnsureRecordAuditPolicy()

	// The collection policy decides whether traces outlive the record.
	if policy.DeleteStrategy == RecordAuditDeleteStrategyCascade {
		if _, err := DeleteRecordAuditLogsByRecord(e.App, collection.Id, e.Record.Id); err != nil {
			app.Logger().Warn("Failed to cascade delete record audit traces", "recordId", e.Record.Id, "error", err.Error())
		}
		return nil
	}

	if !policy.Enabled {
		return nil
	}

	actor := RecordAuditActorFromContext(e.Context)
	log, err := BuildRecordAuditLog(e.App, e.Record, RecordAuditActionDelete, actor)
	if err != nil {
		app.Logger().Warn("Failed to build delete record audit trace", "recordId", e.Record.Id, "error", err.Error())
		return nil
	}
	if log != nil {
		if err := InsertRecordAuditLog(e.App, log); err != nil {
			app.Logger().Warn("Failed to persist delete record audit trace", "recordId", e.Record.Id, "error", err.Error())
		}
	}
	return nil
}

// BuildRecordAuditLog compares the record's original and current canonical
// values and builds a trace. It returns nil for an unchanged update.
func BuildRecordAuditLog(app App, record *Record, action string, actor *RecordAuditActor) (*RecordAuditLog, error) {
	if record == nil || record.Collection() == nil {
		return nil, nil
	}
	collection := record.Collection()
	policy := collection.EnsureRecordAuditPolicy()

	log := &RecordAuditLog{
		BaseModel:      BaseModel{Id: GenerateDefaultRandomId()},
		CollectionID:   collection.Id,
		CollectionName: collection.Name,
		RecordID:       record.Id,
		Action:         action,
		RetentionDays:  policy.RetentionDays,
		Created:        types.NowDateTime(),
		Changes:        RecordAuditChanges{},
		Before:         types.JSONMap[any]{},
		After:          types.JSONMap[any]{},
	}
	applyRecordAuditActor(log, actor)

	switch action {
	case RecordAuditActionCreate:
		oldValues, err := auditCanonicalValues(app, record.Original())
		if err != nil {
			return nil, err
		}
		newValues, err := auditCanonicalValues(app, record)
		if err != nil {
			return nil, err
		}
		log.Changes = buildRecordAuditChanges(collection, oldValues, newValues)
		for _, change := range log.Changes {
			if change.Sensitive {
				continue
			}
			log.After[change.Field] = change.New
			if change.Old != nil {
				log.Before[change.Field] = change.Old
			}
		}
		if len(log.Changes) == 0 {
			return nil, nil
		}
	case RecordAuditActionUpdate:
		oldValues, err := auditCanonicalValues(app, record.Original())
		if err != nil {
			return nil, err
		}
		newValues, err := auditCanonicalValues(app, record)
		if err != nil {
			return nil, err
		}
		log.Changes = buildRecordAuditChanges(collection, oldValues, newValues)
		if len(log.Changes) == 0 {
			return nil, nil
		}
		for _, change := range log.Changes {
			if change.Sensitive {
				// Do not persist password hashes or token secrets.
				log.Before[change.Field] = "***"
				log.After[change.Field] = "***"
				continue
			}
			log.Before[change.Field] = change.Old
			log.After[change.Field] = change.New
		}
	case RecordAuditActionDelete:
		values, err := auditCanonicalValues(app, record)
		if err != nil {
			return nil, err
		}
		for fieldName, value := range values {
			field := collection.Fields.GetByName(fieldName)
			if auditSensitiveField(field, fieldName) {
				log.Before[fieldName] = "***"
				continue
			}
			log.Before[fieldName] = value
		}
	default:
		return nil, nil
	}

	return log, nil
}

func applyRecordAuditActor(log *RecordAuditLog, actor *RecordAuditActor) {
	if actor == nil {
		log.ActorType = RecordAuditActorTypeSystem
		return
	}
	log.ActorID = actor.ID
	log.ActorCollectionID = actor.CollectionID
	log.ActorCollectionName = actor.CollectionName
	log.ActorType = actor.Type
	log.ActorName = truncateAuditText(actor.Name, 200)
	log.ActorEmail = truncateAuditText(actor.Email, 255)
	log.IP = truncateAuditText(actor.IP, 64)
	log.UserAgent = truncateAuditText(actor.UserAgent, 500)
	if log.ActorType == "" {
		log.ActorType = RecordAuditActorTypeSystem
	}
}

func auditCanonicalValues(app App, record *Record) (map[string]any, error) {
	if record == nil {
		return map[string]any{}, nil
	}
	values, err := record.DBExport(app)
	if err != nil {
		return nil, err
	}

	// Round-trip through JSON so dates, driver values and typed slices are
	// represented consistently in the stored trace and query responses.
	raw, err := json.Marshal(values, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func buildRecordAuditChanges(collection *Collection, oldValues, newValues map[string]any) RecordAuditChanges {
	changes := RecordAuditChanges{}
	for _, field := range collection.Fields {
		name := field.GetName()
		if name == FieldNameId || field.Type() == FieldTypeAutodate {
			continue
		}

		oldValue, oldOK := oldValues[name]
		newValue, newOK := newValues[name]
		if !oldOK {
			oldValue = nil
		}
		if !newOK {
			newValue = nil
		}
		if auditValuesEqual(oldValue, newValue) {
			continue
		}

		sensitive := auditSensitiveField(field, name)
		change := RecordAuditChange{
			Field:     name,
			FieldType: field.Type(),
			Old:       oldValue,
			New:       newValue,
			Sensitive: sensitive,
		}
		if sensitive {
			change.Old = "***"
			change.New = "***"
		}
		changes = append(changes, change)
	}
	return changes
}

func auditSensitiveField(field Field, name string) bool {
	if field != nil && field.Type() == FieldTypePassword {
		return true
	}
	lower := strings.ToLower(name)
	return lower == FieldNameTokenKey ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "passwd") ||
		strings.Contains(lower, "secret")
}

func auditValuesEqual(a, b any) bool {
	// The repository already has canonical comparison semantics for record
	// exports; reuse it through a small local wrapper to avoid duplicate logic.
	return areValuesEqual(a, b)
}

func truncateAuditText(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}

// InsertRecordAuditLog writes a trace using plain SQL so it does not trigger
// record/model hooks or recursively create audit entries.
func InsertRecordAuditLog(app App, log *RecordAuditLog) error {
	if log == nil {
		return nil
	}
	_, err := app.NonconcurrentDB().Insert(RecordAuditLogsTableName, dbx.Params{
		"id":                  log.Id,
		"collectionId":        log.CollectionID,
		"collectionName":      log.CollectionName,
		"recordId":            log.RecordID,
		"action":              log.Action,
		"actorId":             log.ActorID,
		"actorCollectionId":   log.ActorCollectionID,
		"actorCollectionName": log.ActorCollectionName,
		"actorType":           log.ActorType,
		"actorName":           log.ActorName,
		"actorEmail":          log.ActorEmail,
		"ip":                  log.IP,
		"userAgent":           log.UserAgent,
		"changes":             log.Changes,
		"before":              log.Before,
		"after":               log.After,
		"retentionDays":       log.RetentionDays,
		"created":             log.Created,
	}).Execute()
	return err
}

// DeleteRecordAuditLogsByRecord removes all traces for one record.
func DeleteRecordAuditLogsByRecord(app App, collectionID, recordID string) (int64, error) {
	result, err := app.NonconcurrentDB().Delete(RecordAuditLogsTableName, dbx.HashExp{
		"collectionId": collectionID,
		"recordId":     recordID,
	}).Execute()
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// DeleteRecordAuditLogsByCollection removes all traces for one collection.
func DeleteRecordAuditLogsByCollection(app App, collectionID string) (int64, error) {
	result, err := app.NonconcurrentDB().Delete(RecordAuditLogsTableName, dbx.HashExp{
		"collectionId": collectionID,
	}).Execute()
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CleanupExpiredRecordAuditLogs deletes traces according to each active
// collection's retention days. Traces whose collection no longer exists use
// the retention snapshot stored on the trace row.
func (app *BaseApp) CleanupExpiredRecordAuditLogs(now time.Time) (int64, error) {
	var deleted int64

	collections, err := app.FindAllCollections()
	if err != nil {
		return 0, err
	}

	for _, collection := range collections {
		policy := collection.EnsureRecordAuditPolicy()
		days := policy.RetentionDays
		if days <= 0 {
			continue
		}
		cutoff := now.UTC().AddDate(0, 0, -days).Format(types.DefaultDateLayout)
		expr := dbx.And(
			dbx.HashExp{"collectionId": collection.Id},
			dbx.NewExp("[[created]] <= {:cutoff}", dbx.Params{"cutoff": cutoff}),
		)
		result, deleteErr := app.NonconcurrentDB().Delete(RecordAuditLogsTableName, expr).Execute()
		if deleteErr != nil {
			return deleted, deleteErr
		}
		n, _ := result.RowsAffected()
		deleted += n
	}

	// Orphaned traces and any rows carrying a positive retention snapshot.
	result, err := app.NonconcurrentDB().NewQuery(`
		DELETE FROM {{_record_audit_logs}}
		WHERE [[retentionDays]] > 0
		  AND [[created]] <= strftime('%Y-%m-%d %H:%M:%fZ', 'now', '-' || [[retentionDays]] || ' days')
	`).Execute()
	if err != nil {
		return deleted, err
	}
	n, _ := result.RowsAffected()
	return deleted + n, nil
}

// RecordChangeLog is a compatibility alias for RecordAuditLog.
type RecordChangeLog = RecordAuditLog

// RecordChangeEntry is a compatibility alias for RecordAuditChange.
type RecordChangeEntry = RecordAuditChange

// RecordChangePolicy is a compatibility alias for RecordAuditPolicy.
type RecordChangePolicy = RecordAuditPolicy

// RecordAuditLogQuery returns a preconfigured query for audit traces.
func (app *BaseApp) RecordAuditLogQuery() *dbx.SelectQuery {
	return app.ModelQuery(&RecordAuditLog{})
}

// FindRecordAuditLogById finds a single audit trace by id.
func (app *BaseApp) FindRecordAuditLogById(id string) (*RecordAuditLog, error) {
	log := &RecordAuditLog{}
	err := app.RecordAuditLogQuery().
		AndWhere(dbx.HashExp{"id": id}).
		Limit(1).
		One(log)
	if err != nil {
		return nil, err
	}
	return log, nil
}

// FindRecordAuditLogsByRecord returns traces for one collection record,
// ordered newest first.
func (app *BaseApp) FindRecordAuditLogsByRecord(collectionID, recordID string) ([]*RecordAuditLog, error) {
	logs := []*RecordAuditLog{}
	err := app.RecordAuditLogQuery().
		AndWhere(dbx.HashExp{
			"collectionId": collectionID,
			"recordId":     recordID,
		}).
		OrderBy("created DESC").
		AndOrderBy("id DESC").
		All(&logs)
	if err != nil {
		return nil, err
	}
	return logs, nil
}

// DeleteExpiredRecordAuditLogs is an alias for CleanupExpiredRecordAuditLogs.
func (app *BaseApp) DeleteExpiredRecordAuditLogs(now time.Time) (int64, error) {
	return app.CleanupExpiredRecordAuditLogs(now)
}
