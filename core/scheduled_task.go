package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/tools/cron"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"
)

// CollectionNameScheduledTasks is the name of the system collection that
// stores the admin-defined scheduled tasks.
const CollectionNameScheduledTasks = "_scheduledTasks"

// StoreKeyActiveRouter is the name of the app.Store() key that holds
// the currently active app HTTP router (it is set on each serve).
const StoreKeyActiveRouter = "activeRouter"

// ScheduledTaskJobIdPrefix is the prefix of the cron job ids that are
// generated from the scheduled task records.
const ScheduledTaskJobIdPrefix = "scheduledTask_"

// ScheduledTaskRequestTimeout is the max allowed execution time of a
// single scheduled task run.
const ScheduledTaskRequestTimeout = 5 * time.Minute

// storeKeyScheduledTasksRunning is the name of the app.Store() key that
// holds the set of the currently running scheduled task ids.
const storeKeyScheduledTasksRunning = "scheduledTasksRunning"

// ScheduledTaskMethods lists the HTTP methods that a scheduled task
// could use to invoke an existing app API endpoint.
var ScheduledTaskMethods = []string{
	http.MethodGet,
	http.MethodPost,
	http.MethodPut,
	http.MethodPatch,
	http.MethodDelete,
}

// ScheduledTaskJobId returns the cron job id corresponding to the
// specified scheduled task record id.
func ScheduledTaskJobId(taskId string) string {
	return ScheduledTaskJobIdPrefix + taskId
}

// registerScheduledTaskHooks registers the hooks that keep the cron jobs
// of the scheduled task records in sync and load them on serve.
//
// NB: The cron job callbacks always use the root app instance (the hooks
// receiver) and reload the task record on each run, so it is safe for the
// hooks to be triggered with a transactional app instance.
func (app *BaseApp) registerScheduledTaskHooks() {
	// validate the task configuration before save
	app.OnRecordValidate(CollectionNameScheduledTasks).Bind(&hook.Handler[*RecordEvent]{
		Id: "__pbScheduledTaskValidate__",
		Func: func(e *RecordEvent) error {
			errs := validation.Errors{}

			if _, err := cron.NewSchedule(e.Record.GetString("cron")); err != nil {
				errs["cron"] = validation.NewError(
					"validation_invalid_cron_expression",
					`Must be a valid cron expression (eg. "0 0 * * *").`,
				)
			}

			if method := e.Record.GetString("method"); !slices.Contains(ScheduledTaskMethods, method) {
				errs["method"] = validation.NewError(
					"validation_invalid_method",
					"Must be one of: "+strings.Join(ScheduledTaskMethods, ", ")+".",
				)
			}

			if path := e.Record.GetString("path"); !strings.HasPrefix(path, "/api/") {
				errs["path"] = validation.NewError(
					"validation_invalid_path",
					`Must be an existing app API endpoint path (eg. "/api/backups").`,
				)
			}

			if len(errs) > 0 {
				return errs
			}

			return e.Next()
		},
		Priority: 99,
	})

	// register or update the related cron job on task save
	syncOnSave := func(e *RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}

		syncScheduledTaskJob(app, e.Record)

		return nil
	}

	app.OnRecordCreate(CollectionNameScheduledTasks).Bind(&hook.Handler[*RecordEvent]{
		Id:   "__pbScheduledTaskCreateSync__",
		Func: syncOnSave,
	})

	app.OnRecordUpdate(CollectionNameScheduledTasks).Bind(&hook.Handler[*RecordEvent]{
		Id:   "__pbScheduledTaskUpdateSync__",
		Func: syncOnSave,
	})

	// remove the related cron job on task delete
	app.OnRecordDelete(CollectionNameScheduledTasks).Bind(&hook.Handler[*RecordEvent]{
		Id: "__pbScheduledTaskDeleteSync__",
		Func: func(e *RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}

			app.Cron().Remove(ScheduledTaskJobId(e.Record.Id))

			return nil
		},
	})

	// load all enabled tasks on serve
	app.OnServe().Bind(&hook.Handler[*ServeEvent]{
		Id: "__pbScheduledTasksLoad__",
		Func: func(e *ServeEvent) error {
			app.Store().Set(StoreKeyActiveRouter, e.Router)

			if err := SyncScheduledTaskJobs(app); err != nil {
				app.Logger().Error(
					"Failed to load the scheduled tasks",
					slog.String("error", err.Error()),
				)
			}

			return e.Next()
		},
		// run before the cron ticker start hook (__pbCronStart__)
		Priority: 998,
	})
}

// SyncScheduledTaskJobs removes all previously registered scheduled task
// cron jobs and re-registers them based on the task records in the db.
func SyncScheduledTaskJobs(app App) error {
	for _, j := range app.Cron().Jobs() {
		if strings.HasPrefix(j.Id(), ScheduledTaskJobIdPrefix) {
			app.Cron().Remove(j.Id())
		}
	}

	tasks, err := app.FindAllRecords(CollectionNameScheduledTasks)
	if err != nil {
		return err
	}

	for _, task := range tasks {
		syncScheduledTaskJob(app, task)
	}

	return nil
}

// syncScheduledTaskJob registers, updates or removes the cron job that
// corresponds to the provided scheduled task record.
func syncScheduledTaskJob(app App, task *Record) {
	jobId := ScheduledTaskJobId(task.Id)

	if !task.GetBool("enabled") {
		app.Cron().Remove(jobId)
		return
	}

	taskId := task.Id
	err := app.Cron().Add(jobId, task.GetString("cron"), func() {
		RunScheduledTask(app, taskId)
	})
	if err != nil {
		app.Logger().Error(
			"Failed to register scheduled task cron job",
			slog.String("job", jobId),
			slog.String("error", err.Error()),
		)
	}
}

// RunScheduledTask executes the scheduled task with the specified id.
//
// The execution is performed in a safe manner so that a failing task
// doesn't affect the scheduler, the future task runs or the regular app
// requests:
//   - the task record is reloaded on each run and missing or disabled
//     tasks are skipped;
//   - overlapping runs of the same task are skipped;
//   - panics are recovered and reported as regular run errors;
//   - the task request execution is time bound by [ScheduledTaskRequestTimeout].
//
// The result of each run is persisted in the app logs for later inspection.
func RunScheduledTask(app App, taskId string) {
	logger := app.Logger().With(slog.String("taskId", taskId))

	// reload the task to ensure that it is up-to-date
	task, err := app.FindRecordById(CollectionNameScheduledTasks, taskId)
	if err != nil || !task.GetBool("enabled") {
		return // skip missing or disabled tasks
	}

	logger = logger.With(slog.String("task", task.GetString("name")))

	// skip if the previous run of the same task hasn't finished yet
	running := scheduledTasksRunning(app)
	if _, loaded := running.LoadOrStore(taskId, true); loaded {
		logger.Warn("Skipping scheduled task run because the previous one hasn't finished yet")
		return
	}
	defer running.Delete(taskId)

	start := time.Now()

	status, runErr := executeScheduledTask(app, task)

	attrs := []any{
		slog.String("method", task.GetString("method")),
		slog.String("path", task.GetString("path")),
		slog.Int("status", status),
		slog.Float64("duration", time.Since(start).Seconds()),
	}

	switch {
	case runErr != nil:
		attrs = append(attrs, slog.String("error", runErr.Error()))
		logger.Error("Scheduled task run failed", attrs...)
	case status >= http.StatusBadRequest:
		logger.Error("Scheduled task run received an error response", attrs...)
	default:
		logger.Info("Scheduled task run completed", attrs...)
	}
}

// executeScheduledTask performs an internal request to the API endpoint
// configured in the provided task record and returns the response status code.
func executeScheduledTask(app App, task *Record) (status int, err error) {
	// recover panics so that a failing task doesn't propagate to the scheduler
	defer func() {
		if rec := recover(); rec != nil {
			status = 0
			err = fmt.Errorf("panic: %v", rec)
		}
	}()

	r, _ := app.Store().Get(StoreKeyActiveRouter).(*router.Router[*RequestEvent])
	if r == nil {
		return 0, errors.New("missing active app router (the web server may not be started yet)")
	}

	// generate a superuser auth token to authorize the internal request
	superuser, err := app.FindFirstRecordByFilter(CollectionNameSuperusers, "id != ''")
	if err != nil {
		return 0, fmt.Errorf("failed to find a superuser to authorize the task request: %w", err)
	}

	token, err := superuser.NewAuthToken()
	if err != nil {
		return 0, fmt.Errorf("failed to generate a superuser auth token: %w", err)
	}

	var body io.Reader
	if raw := strings.TrimSpace(task.GetString("body")); raw != "" && raw != "null" {
		body = strings.NewReader(raw)
	}

	ctx, cancel := context.WithTimeout(context.Background(), ScheduledTaskRequestTimeout)
	defer cancel()

	req := httptest.NewRequest(task.GetString("method"), task.GetString("path"), body)
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	mux, err := r.BuildMux()
	if err != nil {
		return 0, err
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)

	return recorder.Code, nil
}

// scheduledTasksRunning returns the set with the ids of the currently
// running scheduled tasks.
func scheduledTasksRunning(app App) *sync.Map {
	return app.Store().GetOrSet(storeKeyScheduledTasksRunning, func() any {
		return &sync.Map{}
	}).(*sync.Map)
}
