// HariKube: fork-only SQLite schema extensions.
//
// This file carries the DDL the HariKube fork layers on top of upstream kine:
// the uid column and kine_uid_index, the kine_labels/kine_fields/kine_owners
// metadata tables, and the optional separate history table and archive
// trigger. sqlite.go is kept byte-identical to upstream except for marked
// hunks that call into this file.
package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"net/url"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/k3s-io/kine/pkg/query"
)

const separateHistoryFlag = "_kine_separate_history"

var (
	forkSchema = []string{
		`CREATE TABLE IF NOT EXISTS kine
			(
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT,
				uid INTEGER,
				created INTEGER,
				deleted INTEGER,
				create_revision INTEGER,
				prev_revision INTEGER,
				lease INTEGER,
				value BLOB,
				old_value BLOB
			)`,
		`CREATE INDEX IF NOT EXISTS kine_name_index ON kine (name)`,
		`CREATE INDEX IF NOT EXISTS kine_uid_index ON kine (uid)`,
		`CREATE INDEX IF NOT EXISTS kine_name_id_index ON kine (name,id)`,
		`CREATE INDEX IF NOT EXISTS kine_id_deleted_index ON kine (id,deleted)`,
		`CREATE INDEX IF NOT EXISTS kine_prev_revision_index ON kine (prev_revision)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS kine_name_prev_revision_uindex ON kine (name, prev_revision)`,
		`CREATE INDEX IF NOT EXISTS kine_id_compact_rev_key_with_prev_revision_index ON kine(id, name, prev_revision) WHERE name != 'compact_rev_key' AND prev_revision != 0`,
		`CREATE TABLE IF NOT EXISTS kine_labels
			(
				kine_id INTEGER,
				kine_name INTEGER,
				name TEXT,
				value TEXT,
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS kine_labels_name_index ON kine_labels (kine_name, name, value)`,
		`CREATE INDEX IF NOT EXISTS kine_labels_id_index ON kine_labels (kine_id, name, value)`,
		`CREATE TABLE IF NOT EXISTS kine_fields
			(
				kine_id INTEGER,
				kine_name INTEGER,
				value JSON,
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS kine_fields_name_index ON kine_fields (kine_name)`,
		`CREATE TABLE IF NOT EXISTS kine_owners
			(
				kine_id INTEGER,
				owner INTEGER,
				block_owner_deletion INTEGER DEFAULT 0,
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS kine_owners_owner_index ON kine_owners (owner)`,
	}
	historySchema = []string{
		`CREATE TABLE IF NOT EXISTS kine_history
			(
				id INTEGER PRIMARY KEY,
				name TEXT,
				uid INTEGER,
				created INTEGER,
				deleted INTEGER,
				create_revision INTEGER,
				prev_revision INTEGER,
				lease INTEGER,
				value BLOB,
				old_value BLOB
			)`,
		`CREATE TRIGGER IF NOT EXISTS kine_archive_delete BEFORE DELETE ON kine
			BEGIN
				INSERT OR IGNORE INTO kine_history (id, name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value)
				VALUES (OLD.id, OLD.name, OLD.uid, OLD.created, OLD.deleted, OLD.create_revision, OLD.prev_revision, OLD.lease, OLD.value, OLD.old_value);
			END`,
	}
)

// applyForkSchema replaces the upstream schema with the fork variant. It is
// idempotent (plain assignment) and must run before setup.
func applyForkSchema() {
	schema = forkSchema
}

// newForkConnector wraps upstream newConnector and strips the fork-only
// _kine_separate_history DSN parameter, reporting whether it was set.
func newForkConnector(driverName, dataSourceName string) (driver.Connector, bool, error) {
	separateHistory := hasQueryFlag(dataSourceName, separateHistoryFlag)
	connector, err := newConnector(driverName, stripQueryFlag(dataSourceName, separateHistoryFlag))
	if err != nil {
		return nil, false, err
	}
	return connector, separateHistory, nil
}

// setupForkHistory creates the separate history table and archive trigger when
// enabled, or drops the trigger otherwise.
func setupForkHistory(db *sql.DB, separateHistory bool) error {
	if separateHistory {
		return setupHistory(db)
	}
	return disableHistory(db)
}

func setupHistory(db *sql.DB) error {
	for _, stmt := range historySchema {
		logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}

	return nil
}

func disableHistory(db *sql.DB) error {
	stmt := `DROP TRIGGER IF EXISTS kine_archive_delete`
	logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
	_, err := db.Exec(stmt)
	return err
}

func hasQueryFlag(dsn, flag string) bool {
	_, params, _ := strings.Cut(dsn, "?")
	query, err := url.ParseQuery(params)
	if err != nil {
		return strings.Contains(dsn, flag)
	}
	_, ok := query[flag]
	return ok
}

func stripQueryFlag(dsn, flag string) string {
	path, params, found := strings.Cut(dsn, "?")
	if !found {
		return dsn
	}
	query, err := url.ParseQuery(params)
	if err != nil {
		return dsn
	}
	if _, ok := query[flag]; !ok {
		return dsn
	}
	delete(query, flag)
	encoded := query.Encode()
	if encoded == "" {
		return path
	}
	return path + "?" + encoded
}
