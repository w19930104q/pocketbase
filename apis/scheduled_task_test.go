package apis_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

// the same superuser token as the one from the crons api tests
const scheduledTaskTestSuperuserToken = "eyJhbGciOiJIUzI1NiJ9.eyJpZCI6InN5d2JoZWNuaDQ2cmhtMCIsInR5cGUiOiJhdXRoIiwiY29sbGVjdGlvbklkIjoicGJjXzMxNDI2MzU4MjMiLCJleHAiOjI1MjQ2MDQ0NjEsInJlZnJlc2hhYmxlIjp0cnVlfQ.UXgO3j-0BumcugrFjbd7j0M4MQvbrLggLlcu_YNGjoY"

func hasCronJob(app *tests.TestApp, jobId string) bool {
	for _, j := range app.Cron().Jobs() {
		if j.Id() == jobId {
			return true
		}
	}
	return false
}

func TestScheduledTasksRecordsApi(t *testing.T) {
	t.Parallel()

	scenarios := []tests.ApiScenario{
		{
			Name:            "unauthorized",
			Method:          http.MethodGet,
			URL:             "/api/collections/" + core.CollectionNameScheduledTasks + "/records",
			ExpectedStatus:  403,
			ExpectedContent: []string{`"data":{}`},
		},
		{
			Name:   "authorized as regular user",
			Method: http.MethodGet,
			URL:    "/api/collections/" + core.CollectionNameScheduledTasks + "/records",
			Headers: map[string]string{
				"Authorization": "eyJhbGciOiJIUzI1NiJ9.eyJpZCI6IjRxMXhsY2xtZmxva3UzMyIsInR5cGUiOiJhdXRoIiwiY29sbGVjdGlvbklkIjoiX3BiX3VzZXJzX2F1dGhfIiwiZXhwIjoyNTI0NjA0NDYxLCJyZWZyZXNoYWJsZSI6dHJ1ZX0.ZT3F0Z3iM-xbGgSG3LEKiEzHrPHr8t8IuHLZGGNuxLo",
			},
			ExpectedStatus:  403,
			ExpectedContent: []string{`"data":{}`},
		},
		{
			Name:   "create with invalid cron expression as superuser",
			Method: http.MethodPost,
			URL:    "/api/collections/" + core.CollectionNameScheduledTasks + "/records",
			Body: strings.NewReader(
				`{"name":"test","cron":"invalid","method":"GET","path":"/api/health","enabled":true}`,
			),
			Headers: map[string]string{
				"Authorization": scheduledTaskTestSuperuserToken,
			},
			ExpectedStatus:  400,
			ExpectedContent: []string{`"cron"`, `"data"`},
		},
		{
			Name:   "create with non-api path as superuser",
			Method: http.MethodPost,
			URL:    "/api/collections/" + core.CollectionNameScheduledTasks + "/records",
			Body: strings.NewReader(
				`{"name":"test","cron":"0 0 * * *","method":"GET","path":"/invalid","enabled":true}`,
			),
			Headers: map[string]string{
				"Authorization": scheduledTaskTestSuperuserToken,
			},
			ExpectedStatus:  400,
			ExpectedContent: []string{`"path"`, `"data"`},
		},
		{
			Name:   "create, update and delete as superuser",
			Method: http.MethodPost,
			URL:    "/api/collections/" + core.CollectionNameScheduledTasks + "/records",
			Body: strings.NewReader(
				`{"name":"test","cron":"0 0 * * *","method":"GET","path":"/api/health","enabled":true}`,
			),
			Headers: map[string]string{
				"Authorization": scheduledTaskTestSuperuserToken,
			},
			ExpectedStatus: 200,
			ExpectedContent: []string{
				`"name":"test"`,
				`"cron":"0 0 * * *"`,
				`"method":"GET"`,
				`"path":"/api/health"`,
				`"enabled":true`,
			},
			AfterTestFunc: func(t testing.TB, app *tests.TestApp, res *http.Response) {
				record, err := app.FindFirstRecordByFilter(core.CollectionNameScheduledTasks, "name = 'test'")
				if err != nil {
					t.Fatalf("Failed to find the created task record: %v", err)
				}

				jobId := core.ScheduledTaskJobId(record.Id)
				if !hasCronJob(app, jobId) {
					t.Fatal("Expected the task cron job to be registered after create")
				}

				// disable the task
				record.Set("enabled", false)
				if err := app.Save(record); err != nil {
					t.Fatal(err)
				}
				if hasCronJob(app, jobId) {
					t.Fatal("Expected the task cron job to be removed after disabling the task")
				}

				// delete the task
				if err := app.Delete(record); err != nil {
					t.Fatal(err)
				}
				if hasCronJob(app, jobId) {
					t.Fatal("Expected the task cron job to be removed after delete")
				}
			},
		},
	}

	for _, scenario := range scenarios {
		scenario.Test(t)
	}
}

func TestScheduledTaskRunViaCronApi(t *testing.T) {
	t.Parallel()

	const taskRecordId = "schedtasktest01"

	scenario := tests.ApiScenario{
		Name:   "trigger a scheduled task via the crons api",
		Method: http.MethodPost,
		URL:    "/api/crons/" + core.ScheduledTaskJobId(taskRecordId),
		Headers: map[string]string{
			"Authorization": scheduledTaskTestSuperuserToken,
		},
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			col, err := app.FindCollectionByNameOrId(core.CollectionNameScheduledTasks)
			if err != nil {
				t.Fatal(err)
			}

			record := core.NewRecord(col)
			record.Set("id", taskRecordId)
			record.Set("name", "test_run")
			record.Set("cron", "0 0 * * *")
			record.Set("method", "POST")
			record.Set("path", "/api/collections/demo1/records")
			record.Set("body", `{"text":"scheduled_task_cron_api_test"}`)
			record.Set("enabled", true)
			if err := app.Save(record); err != nil {
				t.Fatal(err)
			}
		},
		Delay:          2 * time.Second,
		ExpectedStatus: 204,
		AfterTestFunc: func(t testing.TB, app *tests.TestApp, res *http.Response) {
			records, err := app.FindAllRecords("demo1")
			if err != nil {
				t.Fatal(err)
			}

			found := false
			for _, r := range records {
				if r.GetString("text") == "scheduled_task_cron_api_test" {
					found = true
					break
				}
			}

			if !found {
				t.Fatal("Expected the scheduled task to have created a demo1 record")
			}
		},
	}

	scenario.Test(t)
}
