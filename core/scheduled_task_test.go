package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/cron"
)

func newScheduledTaskTestApp(t testing.TB, serve bool) *tests.TestApp {
	t.Helper()

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	// enable the logs persistence so that the task run logs are stored
	app.Settings().Logs.MaxDays = 7
	if err := app.Save(app.Settings()); err != nil {
		t.Fatal(err)
	}

	if serve {
		r, err := apis.NewRouter(app)
		if err != nil {
			t.Fatal(err)
		}

		serveEvent := &core.ServeEvent{App: app, Router: r}
		if err := app.OnServe().Trigger(serveEvent); err != nil {
			t.Fatal(err)
		}
	}

	return app
}

func newScheduledTask(t testing.TB, app *tests.TestApp) *core.Record {
	t.Helper()

	col, err := app.FindCollectionByNameOrId(core.CollectionNameScheduledTasks)
	if err != nil {
		t.Fatal(err)
	}

	record := core.NewRecord(col)
	record.Set("name", "test_task")
	record.Set("cron", "0 0 * * *")
	record.Set("method", "GET")
	record.Set("path", "/api/health")

	return record
}

func findCronJob(app *tests.TestApp, jobId string) *cron.Job {
	for _, j := range app.Cron().Jobs() {
		if j.Id() == jobId {
			return j
		}
	}
	return nil
}

func TestScheduledTasksCollection(t *testing.T) {
	t.Parallel()

	app := newScheduledTaskTestApp(t, false)

	col, err := app.FindCollectionByNameOrId(core.CollectionNameScheduledTasks)
	if err != nil {
		t.Fatalf("Expected the %q collection to exist, got %v", core.CollectionNameScheduledTasks, err)
	}

	if !col.System {
		t.Fatal("Expected the collection to be system")
	}

	expectedFields := []string{"name", "cron", "method", "path", "body", "enabled", "created", "updated"}
	for _, name := range expectedFields {
		if f := col.Fields.GetByName(name); f == nil {
			t.Errorf("Missing collection field %q", name)
		}
	}

	// only superusers should be able to manage the tasks
	if col.ListRule != nil || col.ViewRule != nil || col.CreateRule != nil || col.UpdateRule != nil || col.DeleteRule != nil {
		t.Error("Expected all collection rules to be nil (aka. superuser only)")
	}
}

func TestScheduledTaskValidation(t *testing.T) {
	t.Parallel()

	app := newScheduledTaskTestApp(t, false)

	scenarios := []struct {
		name        string
		mutate      func(r *core.Record)
		expectError string
	}{
		{
			"invalid cron expression",
			func(r *core.Record) { r.Set("cron", "invalid") },
			"cron",
		},
		{
			"invalid method",
			func(r *core.Record) { r.Set("method", "INVALID") },
			"method",
		},
		{
			"non-api path",
			func(r *core.Record) { r.Set("path", "/invalid") },
			"path",
		},
		{
			"valid task",
			func(r *core.Record) {},
			"",
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			record := newScheduledTask(t, app)
			s.mutate(record)

			err := app.Save(record)
			if s.expectError == "" && err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if s.expectError != "" {
				if err == nil {
					t.Fatalf("Expected error containing %q, got nil", s.expectError)
				}
				if !strings.Contains(err.Error(), s.expectError) {
					t.Fatalf("Expected error containing %q, got %v", s.expectError, err)
				}
			}
		})
	}
}

func TestScheduledTaskJobSync(t *testing.T) {
	t.Parallel()

	app := newScheduledTaskTestApp(t, false)

	record := newScheduledTask(t, app)
	record.Set("enabled", true)

	// create
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	jobId := core.ScheduledTaskJobId(record.Id)

	if job := findCronJob(app, jobId); job == nil {
		t.Fatal("Expected cron job to be registered after task create")
	}

	// update the cron expression
	record.Set("cron", "30 1 * * *")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if job := findCronJob(app, jobId); job == nil || job.Expression() != "30 1 * * *" {
		t.Fatalf("Expected cron job expression to be updated, got %v", job)
	}

	// disable
	record.Set("enabled", false)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if job := findCronJob(app, jobId); job != nil {
		t.Fatal("Expected cron job to be removed after disabling the task")
	}

	// re-enable
	record.Set("enabled", true)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if job := findCronJob(app, jobId); job == nil {
		t.Fatal("Expected cron job to be re-registered after enabling the task")
	}

	// delete
	if err := app.Delete(record); err != nil {
		t.Fatal(err)
	}
	if job := findCronJob(app, jobId); job != nil {
		t.Fatal("Expected cron job to be removed after task delete")
	}
}

func TestSyncScheduledTaskJobs(t *testing.T) {
	t.Parallel()

	app := newScheduledTaskTestApp(t, false)

	enabled := newScheduledTask(t, app)
	enabled.Set("enabled", true)
	if err := app.Save(enabled); err != nil {
		t.Fatal(err)
	}

	disabled := newScheduledTask(t, app)
	disabled.Set("enabled", false)
	if err := app.Save(disabled); err != nil {
		t.Fatal(err)
	}

	// simulate a stale job from a previously deleted task
	staleJobId := core.ScheduledTaskJobIdPrefix + "stale"
	if err := app.Cron().Add(staleJobId, "0 0 * * *", func() {}); err != nil {
		t.Fatal(err)
	}

	if err := core.SyncScheduledTaskJobs(app); err != nil {
		t.Fatal(err)
	}

	if job := findCronJob(app, staleJobId); job != nil {
		t.Error("Expected the stale cron job to be removed")
	}
	if job := findCronJob(app, core.ScheduledTaskJobId(enabled.Id)); job == nil {
		t.Error("Expected the enabled task cron job to be registered")
	}
	if job := findCronJob(app, core.ScheduledTaskJobId(disabled.Id)); job != nil {
		t.Error("Expected the disabled task cron job to not be registered")
	}
}

func TestRunScheduledTask(t *testing.T) {
	t.Parallel()

	app := newScheduledTaskTestApp(t, true)

	record := newScheduledTask(t, app)
	record.Set("method", "POST")
	record.Set("path", "/api/collections/demo1/records")
	record.Set("body", `{"text":"scheduled_task_test"}`)
	record.Set("enabled", true)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	// wait for the task run log to be written in the logs db
	done := make(chan struct{}, 1)
	logsHook := app.OnModelAfterCreateSuccess("_logs")
	hookId := logsHook.BindFunc(func(e *core.ModelEvent) error {
		done <- struct{}{}
		return e.Next()
	})
	defer logsHook.Unbind(hookId)

	core.RunScheduledTask(app, record.Id)

	// the task should have created a new demo1 record
	total, err := app.CountRecords("demo1", dbx.HashExp{"text": "scheduled_task_test"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("Expected the task to create 1 demo1 record, got %d", total)
	}

	// wait for the logs batch write
	select {
	case <-time.After(5 * time.Second):
		t.Fatal("Timeout waiting for the task run log")
	case <-done:
	}

	var logs []*core.Log
	err = app.LogQuery().
		AndWhere(dbx.HashExp{"message": "Scheduled task run completed"}).
		All(&logs)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) == 0 {
		t.Fatal("Expected a successful task run log to be persisted")
	}
}

func TestRunScheduledTaskFailures(t *testing.T) {
	t.Parallel()

	t.Run("missing or disabled task", func(t *testing.T) {
		app := newScheduledTaskTestApp(t, true)

		// shouldn't panic or block on missing task
		core.RunScheduledTask(app, "missing")

		record := newScheduledTask(t, app)
		record.Set("enabled", false)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}

		// shouldn't do anything for a disabled task
		core.RunScheduledTask(app, record.Id)
	})

	t.Run("missing active router", func(t *testing.T) {
		app := newScheduledTaskTestApp(t, false)

		record := newScheduledTask(t, app)
		record.Set("enabled", true)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}

		// wait for the task run log to be written in the logs db
		done := make(chan struct{}, 1)
		logsHook := app.OnModelAfterCreateSuccess("_logs")
		hookId := logsHook.BindFunc(func(e *core.ModelEvent) error {
			done <- struct{}{}
			return e.Next()
		})
		defer logsHook.Unbind(hookId)

		// shouldn't panic even if the app router is not available
		core.RunScheduledTask(app, record.Id)

		select {
		case <-time.After(5 * time.Second):
			t.Fatal("Timeout waiting for the task run log")
		case <-done:
		}

		var logs []*core.Log
		err := app.LogQuery().
			AndWhere(dbx.HashExp{"message": "Scheduled task run failed"}).
			All(&logs)
		if err != nil {
			t.Fatal(err)
		}
		if len(logs) == 0 {
			t.Fatal("Expected a failed task run log to be persisted")
		}
	})

	t.Run("error response and subsequent runs", func(t *testing.T) {
		app := newScheduledTaskTestApp(t, true)

		record := newScheduledTask(t, app)
		record.Set("path", "/api/missing-endpoint")
		record.Set("enabled", true)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{}, 1)
		logsHook := app.OnModelAfterCreateSuccess("_logs")
		hookId := logsHook.BindFunc(func(e *core.ModelEvent) error {
			done <- struct{}{}
			return e.Next()
		})
		defer logsHook.Unbind(hookId)

		// run twice to ensure that a failed run doesn't affect the next one
		core.RunScheduledTask(app, record.Id)
		core.RunScheduledTask(app, record.Id)

		select {
		case <-time.After(5 * time.Second):
			t.Fatal("Timeout waiting for the task run log")
		case <-done:
		}

		var logs []*core.Log
		err := app.LogQuery().
			AndWhere(dbx.HashExp{"message": "Scheduled task run received an error response"}).
			All(&logs)
		if err != nil {
			t.Fatal(err)
		}
		if len(logs) == 0 {
			t.Fatal("Expected an error response task run log to be persisted")
		}
	})
}
