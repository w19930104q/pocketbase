package core_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/archive"
	"github.com/pocketbase/pocketbase/tools/security"
)

const (
	encryptedTestKey        = "0123456789abcdef0123456789abcdef" // exactly 32 bytes for AES-256
	encryptedTestCollection = "enc_favorites_80159"
	encryptedReportPlain    = "体检报告：血常规正常，空腹血糖 5.2 mmol/L（样本 UID 80159）"
	encryptedSalaryPlain    = "工资信息：税前 28888.00 元，税后 23100.50 元（样本 UID 80159）"
)

func newEncryptedTestApp(t *testing.T, envName string) *tests.TestApp {
	t.Helper()

	if envName == "" {
		envName = "pb_test_env"
		t.Setenv(envName, encryptedTestKey)
	}

	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{
		EncryptionEnv: envName,
	})
	if err != nil {
		t.Fatalf("Failed to create test app: %v", err)
	}

	t.Cleanup(app.Cleanup)
	return app
}

func createEncryptedTestCollection(t *testing.T, app *tests.TestApp) *core.Collection {
	t.Helper()

	collection := core.NewBaseCollection(encryptedTestCollection)
	collection.Fields.Add(
		&core.EncryptedField{
			Name:     "medical_report",
			Required: true,
			Max:      10000,
			Help:     "体检报告明文只允许在受信任的应用进程内出现",
		},
		&core.EncryptedField{
			Name:     "salary",
			Required: true,
			Max:      100,
		},
		&core.TextField{
			Name: "title",
		},
	)

	if err := app.Save(collection); err != nil {
		t.Fatalf("Failed to save encrypted collection: %v", err)
	}

	return collection
}

func TestEncryptedFieldPersistenceAndRead(t *testing.T) {
	app := newEncryptedTestApp(t, "")
	collection := createEncryptedTestCollection(t, app)

	record := core.NewRecord(collection)
	record.Set("title", "体检与工资收藏")
	record.Set("medical_report", encryptedReportPlain)
	record.Set("salary", encryptedSalaryPlain)
	if err := app.Save(record); err != nil {
		t.Fatalf("Failed to save encrypted record: %v", err)
	}

	secondRecord := core.NewRecord(collection)
	secondRecord.Set("title", "相同明文的第二条")
	secondRecord.Set("medical_report", encryptedReportPlain)
	secondRecord.Set("salary", encryptedSalaryPlain)
	if err := app.Save(secondRecord); err != nil {
		t.Fatalf("Failed to save second encrypted record: %v", err)
	}

	var storedReport, storedSalary, storedTitle string
	err := app.DB().NewQuery(`SELECT medical_report, salary, title FROM `+encryptedTestCollection+` WHERE id = {:id}`).
		Bind(dbx.Params{"id": record.Id}).
		Row(&storedReport, &storedSalary, &storedTitle)
	if err != nil {
		t.Fatalf("Failed to read raw encrypted row: %v", err)
	}

	if !strings.HasPrefix(storedReport, "pbenc1:") {
		t.Fatalf("Expected report to use the encrypted envelope, got %q", storedReport)
	}
	if !strings.HasPrefix(storedSalary, "pbenc1:") {
		t.Fatalf("Expected salary to use the encrypted envelope, got %q", storedSalary)
	}
	if strings.Contains(storedReport, encryptedReportPlain) {
		t.Fatalf("Raw database report contains plaintext:\n%s", storedReport)
	}
	if strings.Contains(storedSalary, encryptedSalaryPlain) {
		t.Fatalf("Raw database salary contains plaintext:\n%s", storedSalary)
	}
	if storedTitle != "体检与工资收藏" {
		t.Fatalf("Expected ordinary text field to remain plaintext, got %q", storedTitle)
	}

	var secondStoredReport string
	err = app.DB().NewQuery(`SELECT medical_report FROM ` + encryptedTestCollection + ` WHERE id = {:id}`).
		Bind(dbx.Params{"id": secondRecord.Id}).
		Row(&secondStoredReport)
	if err != nil {
		t.Fatalf("Failed to read second raw report: %v", err)
	}
	if storedReport == secondStoredReport {
		t.Fatal("Expected random GCM nonces to produce different ciphertext for identical plaintext")
	}

	fetched, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatalf("Failed to fetch encrypted record: %v", err)
	}
	if fetched.GetString("medical_report") != encryptedReportPlain {
		t.Fatalf("Report was not decrypted correctly:\nwant %q\ngot  %q", encryptedReportPlain, fetched.GetString("medical_report"))
	}
	if fetched.GetString("salary") != encryptedSalaryPlain {
		t.Fatalf("Salary was not decrypted correctly:\nwant %q\ngot  %q", encryptedSalaryPlain, fetched.GetString("salary"))
	}

	publicExport := fetched.PublicExport()
	if publicExport["medical_report"] != encryptedReportPlain || publicExport["salary"] != encryptedSalaryPlain {
		t.Fatalf("Public export did not contain decrypted values: %#v", publicExport)
	}

	recordJSON, err := json.Marshal(fetched)
	if err != nil {
		t.Fatalf("Failed to marshal record: %v", err)
	}
	jsonString := string(recordJSON)
	if strings.Contains(jsonString, "pbenc1:") {
		t.Fatalf("API JSON exposed ciphertext envelope:\n%s", jsonString)
	}
	if !strings.Contains(jsonString, encryptedReportPlain) || !strings.Contains(jsonString, encryptedSalaryPlain) {
		t.Fatalf("API JSON did not contain decrypted sensitive values:\n%s", jsonString)
	}

	// Force WAL contents into the main database file before inspecting the disk.
	if _, err := app.NonconcurrentDB().NewQuery("PRAGMA wal_checkpoint(TRUNCATE)").Execute(); err != nil {
		t.Fatalf("Failed to checkpoint SQLite WAL: %v", err)
	}

	for _, filename := range []string{"data.db", "data.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(app.DataDir(), filename))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("Failed to read %s: %v", filename, err)
		}
		if bytes.Contains(raw, []byte(encryptedReportPlain)) {
			t.Fatalf("%s contains the plaintext medical report", filename)
		}
		if bytes.Contains(raw, []byte(encryptedSalaryPlain)) {
			t.Fatalf("%s contains the plaintext salary", filename)
		}
	}

	// A PocketBase backup is a zip containing a VACUUM INTO copy of data.db.
	backupName := "encrypted-favorites-backup.zip"
	if err := app.CreateBackup(context.Background(), backupName); err != nil {
		t.Fatalf("Failed to create backup: %v", err)
	}

	backupZipPath := filepath.Join(app.DataDir(), core.LocalBackupsDirName, backupName)
	backupDir := t.TempDir()
	if err := archive.Extract(backupZipPath, backupDir); err != nil {
		t.Fatalf("Failed to extract backup: %v", err)
	}

	backupDBPath := filepath.Join(backupDir, "data.db")
	backupDBBytes, err := os.ReadFile(backupDBPath)
	if err != nil {
		t.Fatalf("Failed to read backup data.db: %v", err)
	}
	if bytes.Contains(backupDBBytes, []byte(encryptedReportPlain)) {
		t.Fatal("Backup data.db contains the plaintext medical report")
	}
	if bytes.Contains(backupDBBytes, []byte(encryptedSalaryPlain)) {
		t.Fatal("Backup data.db contains the plaintext salary")
	}
	if !bytes.Contains(backupDBBytes, []byte("pbenc1:")) {
		t.Fatal("Backup data.db does not contain the encrypted field envelope")
	}

	backupSQLDB, err := sql.Open("sqlite", backupDBPath)
	if err != nil {
		t.Fatalf("Failed to open backup database: %v", err)
	}
	defer backupSQLDB.Close()

	var backupCipher string
	err = backupSQLDB.QueryRow(
		`SELECT medical_report FROM `+encryptedTestCollection+` WHERE id = ?`,
		record.Id,
	).Scan(&backupCipher)
	if err != nil {
		t.Fatalf("Failed to query backup encrypted row: %v", err)
	}

	decryptedBackup, err := security.DecryptWithKey(
		strings.TrimPrefix(backupCipher, "pbenc1:"),
		[]byte(encryptedTestKey),
	)
	if err != nil {
		t.Fatalf("Backup ciphertext is not decryptable with the configured key: %v", err)
	}
	if string(decryptedBackup) != encryptedReportPlain {
		t.Fatalf("Backup decryption mismatch:\nwant %q\ngot  %q", encryptedReportPlain, string(decryptedBackup))
	}

	// The collection schema itself must round-trip through the registered field type.
	schemaJSON, err := json.Marshal(collection)
	if err != nil {
		t.Fatalf("Failed to marshal collection schema: %v", err)
	}
	var decodedCollection core.Collection
	if err := json.Unmarshal(schemaJSON, &decodedCollection); err != nil {
		t.Fatalf("Failed to unmarshal collection schema: %v", err)
	}
	if _, ok := decodedCollection.Fields.GetByName("medical_report").(*core.EncryptedField); !ok {
		t.Fatalf("Encrypted field type was not registered after schema JSON round-trip: %#v", decodedCollection.Fields.GetByName("medical_report"))
	}
}

func TestEncryptedFieldUpdateReencryptsNewValue(t *testing.T) {
	app := newEncryptedTestApp(t, "")
	collection := createEncryptedTestCollection(t, app)

	record := core.NewRecord(collection)
	record.Set("title", "update sample")
	record.Set("medical_report", encryptedReportPlain)
	record.Set("salary", encryptedSalaryPlain)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	fetched, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}

	newSalary := "更新后的工资：30000.00 元（UID 80159）"
	fetched.Set("salary", newSalary)
	if err := app.Save(fetched); err != nil {
		t.Fatalf("Failed to update encrypted record: %v", err)
	}

	updated, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.GetString("salary") != newSalary {
		t.Fatalf("Updated salary was not decrypted correctly: %q", updated.GetString("salary"))
	}

	var storedSalary string
	if err := app.DB().NewQuery(`SELECT salary FROM ` + encryptedTestCollection + ` WHERE id = {:id}`).
		Bind(dbx.Params{"id": record.Id}).
		Row(&storedSalary); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedSalary, newSalary) {
		t.Fatalf("Updated salary was persisted as plaintext: %q", storedSalary)
	}
	if !strings.HasPrefix(storedSalary, "pbenc1:") {
		t.Fatalf("Updated salary was not encrypted: %q", storedSalary)
	}
}

func TestEncryptedFieldSearchAndSortDisabled(t *testing.T) {
	app := newEncryptedTestApp(t, "")
	collection := createEncryptedTestCollection(t, app)

	record := core.NewRecord(collection)
	record.Set("title", "可搜索的普通标题 80159")
	record.Set("medical_report", "包含模糊关键词 HEALTH_REPORT_TOKEN_80159 的体检报告")
	record.Set("salary", "SALARY_TOKEN_80159")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	filters := []string{
		`medical_report ~ "HEALTH_REPORT_TOKEN_80159"`,
		`medical_report !~ "HEALTH_REPORT_TOKEN_80159"`,
		`salary = "SALARY_TOKEN_80159"`,
		`salary > "1000"`,
	}
	for _, filter := range filters {
		_, err := app.FindRecordsByFilter(collection.Name, filter, "", 10, 0)
		if err == nil {
			t.Fatalf("Expected encrypted filter %q to be rejected", filter)
		}
		if !strings.Contains(err.Error(), "not filterable") {
			t.Fatalf("Expected non-filterable error for %q, got %v", filter, err)
		}
	}

	for _, sort := range []string{"medical_report", "-salary"} {
		_, err := app.FindRecordsByFilter(collection.Name, "", sort, 10, 0)
		if err == nil || !strings.Contains(err.Error(), "not filterable") {
			t.Fatalf("Expected encrypted sort %q to be rejected, got error: %v", sort, err)
		}
	}

	records, err := app.FindRecordsByFilter(collection.Name, `title ~ "普通标题"`, "", 10, 0)
	if err != nil {
		t.Fatalf("Ordinary text fuzzy search should still work: %v", err)
	}
	if len(records) != 1 || records[0].Id != record.Id {
		t.Fatalf("Expected ordinary title search to return the record, got %d records", len(records))
	}
}

func TestEncryptedFieldRequiresConfiguredKey(t *testing.T) {
	t.Setenv("PB_ENCRYPTION_KEY", "")
	t.Setenv("MISSING_ENCRYPTION_ENV_80159", "")

	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{
		EncryptionEnv: "MISSING_ENCRYPTION_ENV_80159",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	collection := core.NewBaseCollection("enc_missing_key_80159")
	collection.Fields.Add(&core.EncryptedField{Name: "secret"})
	if err := app.Save(collection); err != nil {
		t.Fatalf("Collection creation should not require a field key: %v", err)
	}

	record := core.NewRecord(collection)
	record.Set("secret", "cannot encrypt without a key")
	err = app.Save(record)
	if err == nil {
		t.Fatal("Expected save to fail when no encryption key is configured")
	}
	if !strings.Contains(err.Error(), "requires an encryption key") {
		t.Fatalf("Expected missing-key error, got %v", err)
	}
}

func TestEncryptedFieldTypeAliases(t *testing.T) {
	var fields core.FieldsList
	if err := fields.AddMarshaledJSON([]byte(`[{"type":"secret","name":"secret_alias"}]`)); err != nil {
		t.Fatalf("Failed to parse secret type alias: %v", err)
	}
	aliasField := fields.GetByName("secret_alias")
	if _, ok := aliasField.(*core.EncryptedField); !ok {
		t.Fatalf("Expected secret alias to resolve to EncryptedField, got %T", aliasField)
	}
	if aliasField.Type() != core.FieldTypeEncrypted {
		t.Fatalf("Expected canonical type %q, got %q", core.FieldTypeEncrypted, aliasField.Type())
	}

	for _, fieldType := range []string{core.FieldTypeEncrypted, "encryptedText", "ciphertext"} {
		var aliasFields core.FieldsList
		if err := aliasFields.AddMarshaledJSON([]byte(`[{"type":"` + fieldType + `","name":"alias_field"}]`)); err != nil {
			t.Fatalf("Failed to parse %s alias: %v", fieldType, err)
		}
		if aliasFields.GetByName("alias_field").Type() != core.FieldTypeEncrypted {
			t.Fatalf("Alias %s did not canonicalize to %s", fieldType, core.FieldTypeEncrypted)
		}
	}
}

func TestEncryptedFieldTestHelperProvidesDefaultKey(t *testing.T) {
	// The shared tests.NewTestApp helper provides a stable PB_ENCRYPTION_KEY
	// for tests that exercise encrypted fields without custom environment setup.
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	collection := core.NewBaseCollection("enc_test_helper_key_80159")
	collection.Fields.Add(&core.EncryptedField{Name: "secret"})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}

	record := core.NewRecord(collection)
	record.Set("secret", "test helper default key")
	if err := app.Save(record); err != nil {
		t.Fatalf("Expected shared test helper default key to allow encryption: %v", err)
	}

	fetched, err := app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}
	if fetched.GetString("secret") != "test helper default key" {
		t.Fatalf("Unexpected decrypted value: %q", fetched.GetString("secret"))
	}
}
