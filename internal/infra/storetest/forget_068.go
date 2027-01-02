// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"database/sql"
	"strings"
)

// forget068 lists the statements that undo migration 068. Run them through
// UndoSQL: SQLite names no table when it drops a trigger.
var forget068 = []string{
	`DROP TRIGGER prov_merge_delete ON instance_merge_policies`,
	`DROP TRIGGER prov_merge_update ON instance_merge_policies`,
	`DROP TRIGGER prov_merge_insert ON instance_merge_policies`,
	`DROP TRIGGER prov_publication_delete ON instance_publication_policies`,
	`DROP TRIGGER prov_publication_update ON instance_publication_policies`,
	`DROP TRIGGER prov_publication_insert ON instance_publication_policies`,
	`DROP TRIGGER prov_config_delete ON integration_configs`,
	`DROP TRIGGER prov_config_update ON integration_configs`,
	`DROP TRIGGER prov_config_insert ON integration_configs`,
	`DROP TRIGGER prov_item_move ON work_items`,
	`DROP TRIGGER prov_item_insert ON work_items`,
	`DROP TRIGGER prov_instance_delete ON workflow_instances`,
	`DROP TRIGGER prov_instance_move ON workflow_instances`,
	`DROP TRIGGER prov_instance_update ON workflow_instances`,
	`DROP TRIGGER prov_instance_insert ON workflow_instances`,
	`DROP TRIGGER prov_bot_insert ON bots`,
	`DROP TRIGGER prov_project_delete ON projects`,
	`DROP TRIGGER prov_project_update ON projects`,
	`DROP TABLE provisioning_operations`,
	`DROP TABLE provisioned_resources`,
}

// UndoSQL returns statement q, written for Postgres, as the database of db
// takes it.
func UndoSQL(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, q string) string {
	if !strings.HasPrefix(q, "DROP TRIGGER ") {
		return q
	}
	var version string
	if db.QueryRow(`SELECT sqlite_version()`).Scan(&version) != nil {
		return q
	}
	q, _, _ = strings.Cut(q, " ON ")
	return q
}

// undoAll joins the statements of list for the database of db.
func undoAll(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, list []string) string {
	var b strings.Builder
	for _, q := range list {
		b.WriteString(UndoSQL(db, q) + ";")
	}
	return b.String()
}
