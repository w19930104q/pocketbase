package core_test

import (
	"encoding/json"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

func TestRecordAuditPolicyJSONCompatibility(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"type":"base",
		"name":"audit_compat_flat",
		"auditEnabled":false,
		"auditRetentionDays":7,
		"auditDeleteStrategy":"cascade"
	}`)

	var flat core.Collection
	if err := json.Unmarshal(raw, &flat); err != nil {
		t.Fatal(err)
	}
	if flat.RecordAudit == nil {
		t.Fatal("expected canonical policy to be populated from flat aliases")
	}
	if flat.RecordAudit.Enabled || flat.RecordAudit.RetentionDays != 7 ||
		flat.RecordAudit.DeleteStrategy != core.RecordAuditDeleteStrategyCascade {
		t.Fatalf("unexpected flat policy: %+v", flat.RecordAudit)
	}
	if !flat.AuditEnabled == false || flat.AuditRetentionDays != 7 ||
		flat.AuditDeleteStrategy != core.RecordAuditDeleteStrategyCascade {
		t.Fatalf("flat alias fields were not synchronized: %+v", flat)
	}

	canonicalRaw := []byte(`{
		"type":"base",
		"name":"audit_compat_canonical",
		"recordAudit":{
			"enabled":true,
			"retentionDays":12,
			"deleteStrategy":"keep"
		}
	}`)
	var canonical core.Collection
	if err := json.Unmarshal(canonicalRaw, &canonical); err != nil {
		t.Fatal(err)
	}
	if canonical.RecordAudit == nil || !canonical.RecordAudit.Enabled ||
		canonical.RecordAudit.RetentionDays != 12 ||
		canonical.RecordAudit.DeleteStrategy != core.RecordAuditDeleteStrategyKeep {
		t.Fatalf("unexpected canonical policy: %+v", canonical.RecordAudit)
	}
	if canonical.AuditRetentionDays != 12 || canonical.AuditDeleteStrategy != "keep" {
		t.Fatalf("canonical policy did not sync flat aliases: %+v", canonical)
	}

	collection := core.NewBaseCollection("audit_compat_export")
	collection.RecordAudit.RetentionDays = 21
	export, err := collection.DBExport(nil)
	if err != nil {
		t.Fatal(err)
	}
	options, ok := export["options"].(types.JSONRaw)
	if !ok {
		t.Fatalf("expected JSONRaw options, got %T", export["options"])
	}

	var payload struct {
		RecordAudit *core.RecordAuditPolicy `json:"recordAudit"`
	}
	if err := json.Unmarshal(options, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RecordAudit == nil || payload.RecordAudit.RetentionDays != 21 {
		t.Fatalf("policy was not persisted in options: %s", string(options))
	}
}
