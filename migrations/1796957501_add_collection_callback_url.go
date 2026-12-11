package migrations

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		type collectionColumn struct {
			Name string `db:"name"`
		}

		var columns []collectionColumn
		if err := txApp.DB().NewQuery("PRAGMA table_info(_collections)").All(&columns); err != nil {
			return err
		}

		for _, column := range columns {
			if strings.EqualFold(column.Name, "callbackUrl") {
				return nil
			}
		}

		_, err := txApp.DB().NewQuery(`
			ALTER TABLE {{_collections}}
				ADD COLUMN [[callbackUrl]] TEXT DEFAULT '' NOT NULL
		`).Execute()
		return err
	}, nil)
}
