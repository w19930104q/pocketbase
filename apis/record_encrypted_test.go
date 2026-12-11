package apis_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

const (
	encryptedAPISuperuserToken   = "eyJhbGciOiJIUzI1NiJ9.eyJpZCI6InN5d2JoZWNuaDQ2cmhtMCIsInR5cGUiOiJhdXRoIiwiY29sbGVjdGlvbklkIjoicGJjXzMxNDI2MzU4MjMiLCJleHAiOjI1MjQ2MDQ0NjEsInJlZnJlc2hhYmxlIjp0cnVlfQ.UXgO3j-0BumcugrFjbd7j0M4MQvbrLggLlcu_YNGjoY"
	encryptedAPIRegularUserToken = "eyJhbGciOiJIUzI1NiJ9.eyJpZCI6IjRxMXhsY2xtZmxva3UzMyIsInR5cGUiOiJhdXRoIiwiY29sbGVjdGlvbklkIjoiX3BiX3VzZXJzX2F1dGhfIiwiZXhwIjoyNTI0NjA0NDYxLCJyZWZyZXNoYWJsZSI6dHJ1ZX0.ZT3F0Z3iM-xbGgSG3LEKiEzHrPHr8t8IuHLZGGNuxLo"
	encryptedAPICollectionName   = "favorites_encrypted_api_80159"
	encryptedAPIReportMarker     = "HEALTH_REPORT_API_80159"
	encryptedAPISalaryMarker     = "SALARY_API_80159"
)

func newEncryptedAPITestApp(t testing.TB) *tests.TestApp {
	t.Helper()

	t.Setenv("pb_test_env", strings.Repeat("a", 32))

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("Failed to create test app: %v", err)
	}

	collection := core.NewBaseCollection(encryptedAPICollectionName)
	// Nil rules mean only superusers can access the collection through the API.
	collection.Fields.Add(
		&core.EncryptedField{Name: "medical_report", Required: true, Max: 10000},
		&core.EncryptedField{Name: "salary", Required: true, Max: 100},
		&core.TextField{Name: "title"},
	)

	if err := app.Save(collection); err != nil {
		t.Fatalf("Failed to save encrypted collection: %v", err)
	}

	record := core.NewRecord(collection)
	record.Set("title", "收藏的体检报告和工资")
	record.Set("medical_report", "体检结论正常 "+encryptedAPIReportMarker+"，请妥善保管")
	record.Set("salary", "税后工资 "+encryptedAPISalaryMarker+" 18650.50 元")
	if err := app.Save(record); err != nil {
		t.Fatalf("Failed to save encrypted record: %v", err)
	}

	return app
}

func TestEncryptedFieldAPI(t *testing.T) {
	recordURL := "/api/collections/" + encryptedAPICollectionName + "/records?perPage=10"

	scenarios := []tests.ApiScenario{
		{
			Name:   "superuser reads decrypted record fields",
			Method: http.MethodGet,
			URL:    recordURL,
			Headers: map[string]string{
				"Authorization": encryptedAPISuperuserToken,
			},
			TestAppFactory: func(t testing.TB) *tests.TestApp {
				return newEncryptedAPITestApp(t)
			},
			ExpectedStatus: 200,
			ExpectedContent: []string{
				`"totalItems":1`,
				`"title":"收藏的体检报告和工资"`,
				encryptedAPIReportMarker,
				encryptedAPISalaryMarker,
				`"medical_report":`,
				`"salary":`,
			},
			NotExpectedContent: []string{
				"pbenc1:",
			},
		},
		{
			Name:   "anonymous user is forbidden and does not receive sensitive content",
			Method: http.MethodGet,
			URL:    recordURL,
			TestAppFactory: func(t testing.TB) *tests.TestApp {
				return newEncryptedAPITestApp(t)
			},
			ExpectedStatus: 403,
			ExpectedContent: []string{
				`"data":{}`,
			},
			NotExpectedContent: []string{
				encryptedAPIReportMarker,
				encryptedAPISalaryMarker,
				"pbenc1:",
			},
		},
		{
			Name:   "regular authenticated user is forbidden and does not receive sensitive content",
			Method: http.MethodGet,
			URL:    recordURL,
			Headers: map[string]string{
				"Authorization": encryptedAPIRegularUserToken,
			},
			TestAppFactory: func(t testing.TB) *tests.TestApp {
				return newEncryptedAPITestApp(t)
			},
			ExpectedStatus: 403,
			ExpectedContent: []string{
				`"data":{}`,
			},
			NotExpectedContent: []string{
				encryptedAPIReportMarker,
				encryptedAPISalaryMarker,
				"pbenc1:",
			},
		},
		{
			Name:   "encrypted field fuzzy filter is rejected",
			Method: http.MethodGet,
			URL:    recordURL + `&filter=medical_report~%22` + encryptedAPIReportMarker + `%22`,
			Headers: map[string]string{
				"Authorization": encryptedAPISuperuserToken,
			},
			TestAppFactory: func(t testing.TB) *tests.TestApp {
				return newEncryptedAPITestApp(t)
			},
			ExpectedStatus:  400,
			ExpectedContent: []string{`"data":{}`},
			NotExpectedContent: []string{
				encryptedAPIReportMarker,
			},
		},
		{
			Name:   "encrypted field sort is rejected",
			Method: http.MethodGet,
			URL:    recordURL + `&sort=-salary`,
			Headers: map[string]string{
				"Authorization": encryptedAPISuperuserToken,
			},
			TestAppFactory: func(t testing.TB) *tests.TestApp {
				return newEncryptedAPITestApp(t)
			},
			ExpectedStatus:  400,
			ExpectedContent: []string{`"data":{}`},
		},
		{
			Name:   "superuser can create a collection with encrypted field type",
			Method: http.MethodPost,
			URL:    "/api/collections",
			Body: strings.NewReader(`{
				"name":"encrypted_schema_api_80159",
				"type":"base",
				"fields":[
					{"type":"encrypted","name":"medical_report","required":true,"max":10000},
					{"type":"encrypted","name":"salary","required":true,"max":100}
				]
			}`),
			Headers: map[string]string{
				"Authorization": encryptedAPISuperuserToken,
			},
			ExpectedStatus: 200,
			ExpectedContent: []string{
				`"name":"encrypted_schema_api_80159"`,
				`"type":"encrypted"`,
				`"name":"medical_report"`,
				`"name":"salary"`,
			},
		},
	}

	for _, scenario := range scenarios {
		scenario.Test(t)
	}
}
