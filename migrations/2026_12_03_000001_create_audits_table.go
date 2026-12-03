package migrations

import (
	"context"

	"go.laravel.com/schema"
)

// createAuditsTable creates the audits table with the schema of the Laravel
// package's migration. The PHP package names its migration after the day it
// was published, so a database that a PHP application already migrated
// keeps its table, and both applications can share it.
func createAuditsTable(ctx context.Context) error {
	exists, err := schema.HasTable(ctx, "audits")
	if err != nil || exists {
		return err
	}

	return schema.Create(ctx, "audits", func(table *schema.Blueprint) {
		table.ID()
		table.String("user_type").Nullable()
		table.BigInteger("user_id").Unsigned().Nullable()
		table.String("event")
		table.Morphs("auditable")
		table.Text("old_values").Nullable()
		table.Text("new_values").Nullable()
		table.Text("url").Nullable()
		table.IPAddress("ip_address").Nullable()
		table.String("user_agent").Length(1023).Nullable()
		table.String("tags").Nullable()
		table.Timestamps()

		table.Index("user_id", "user_type")
	})
}
