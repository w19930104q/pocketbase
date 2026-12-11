package migrations

import (
	"github.com/pocketbase/pocketbase/core"
)

func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		// The per-collection policy is stored in _collections.options as
		// {"recordAudit": {...}}. This migration only creates the dedicated,
		// indexed trace table so normal record tables and reads stay unchanged.
		if _, err := txApp.DB().NewQuery(`
			CREATE TABLE IF NOT EXISTS _record_audit_logs (
				[[id]]                    TEXT PRIMARY KEY DEFAULT ('r'||lower(hex(randomblob(7)))) NOT NULL,
				[[collectionId]]         TEXT NOT NULL,
				[[collectionName]]       TEXT NOT NULL DEFAULT '',
				[[recordId]]             TEXT NOT NULL,
				[[action]]                TEXT NOT NULL,
				[[actorId]]              TEXT NOT NULL DEFAULT '',
				[[actorCollectionId]]   TEXT NOT NULL DEFAULT '',
				[[actorCollectionName]] TEXT NOT NULL DEFAULT '',
				[[actorType]]            TEXT NOT NULL DEFAULT 'system',
				[[actorName]]            TEXT NOT NULL DEFAULT '',
				[[actorEmail]]           TEXT NOT NULL DEFAULT '',
				[[ip]]                    TEXT NOT NULL DEFAULT '',
				[[userAgent]]            TEXT NOT NULL DEFAULT '',
				[[changes]]               JSON NOT NULL DEFAULT '[]',
				[[before]]                JSON DEFAULT NULL,
				[[after]]                 JSON DEFAULT NULL,
				[[retentionDays]]        INTEGER NOT NULL DEFAULT 0,
				[[created]]               TEXT DEFAULT (strftime('%Y-%m-%d %H:%M:%fZ')) NOT NULL
			);

			CREATE INDEX IF NOT EXISTS idx_record_audit_logs_record
				ON _record_audit_logs ([[collectionId]], [[recordId]], [[created]]);

			CREATE INDEX IF NOT EXISTS idx_record_audit_logs_collection_created
				ON _record_audit_logs ([[collectionId]], [[created]]);

			CREATE INDEX IF NOT EXISTS idx_record_audit_logs_created
				ON _record_audit_logs ([[created]]);

			CREATE INDEX IF NOT EXISTS idx_record_audit_logs_actor
				ON _record_audit_logs ([[actorId]], [[created]]);
		`).Execute(); err != nil {
			return err
		}

		return nil
	}, func(txApp core.App) error {
		if _, err := txApp.DB().NewQuery(`
			DROP TABLE IF EXISTS _record_audit_logs;
		`).Execute(); err != nil {
			return err
		}
		return nil
	})
}
