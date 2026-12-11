package migrations

import (
	"github.com/pocketbase/pocketbase/core"
)

// Registers the "_scheduledTasks" system collection that allows admins to
// define their own cron scheduled tasks invoking existing app API endpoints.
func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		col := core.NewBaseCollection(core.CollectionNameScheduledTasks)
		col.System = true

		// only superusers can manage the scheduled tasks
		col.Fields.Add(
			&core.TextField{
				Name:     "name",
				Required: true,
				Max:      100,
			},
			&core.TextField{
				Name:     "cron",
				Required: true,
				Max:      100,
			},
			&core.SelectField{
				Name:      "method",
				Required:  true,
				MaxSelect: 1,
				Values:    core.ScheduledTaskMethods,
			},
			&core.TextField{
				Name:     "path",
				Required: true,
				Max:      500,
			},
			&core.JSONField{
				Name: "body",
			},
			&core.BoolField{
				Name: "enabled",
			},
			&core.AutodateField{
				Name:     "created",
				System:   true,
				OnCreate: true,
			},
			&core.AutodateField{
				Name:     "updated",
				System:   true,
				OnCreate: true,
				OnUpdate: true,
			},
		)

		return txApp.Save(col)
	}, func(txApp core.App) error {
		col, err := txApp.FindCollectionByNameOrId(core.CollectionNameScheduledTasks)
		if err != nil || col == nil {
			return err
		}

		return txApp.Delete(col)
	})
}
