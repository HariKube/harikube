// HariKube: fork-only MySQL schema extensions.
//
// This file carries the DDL the HariKube fork layers on top of upstream kine:
// the uid column and kine_uid_index, the kine_labels/kine_fields/kine_owners
// metadata tables (FULLTEXT value_text on kine_fields), the kine_fields
// FK/fulltext schema migration, and the optional separate history table and
// archive trigger. mysql.go is kept byte-identical to upstream except for
// marked hunks that call into this file.
package mysql

import (
	cryptotls "crypto/tls"
	"database/sql"
	"errors"

	"github.com/go-sql-driver/mysql"
	"github.com/sirupsen/logrus"

	"github.com/k3s-io/kine/pkg/query"
)

const (
	separateHistoryFlag = "_kine_separate_history"
	historyTriggerName  = "kine_archive_delete"
)

var (
	forkSchema = []string{
		`CREATE TABLE IF NOT EXISTS kine
			(
				id BIGINT UNSIGNED AUTO_INCREMENT,
				name VARCHAR(630) CHARACTER SET ascii,
				uid VARCHAR(36) CHARACTER SET ascii,
				created INTEGER,
				deleted INTEGER,
				create_revision BIGINT UNSIGNED,
				prev_revision BIGINT UNSIGNED,
				lease INTEGER,
				value MEDIUMBLOB,
				old_value MEDIUMBLOB,
				PRIMARY KEY (id)
			) ENGINE=InnoDB;`,
		`CREATE INDEX kine_name_index ON kine (name)`,
		`CREATE INDEX kine_uid_index ON kine (uid)`,
		`CREATE INDEX kine_name_id_index ON kine (name,id)`,
		`CREATE INDEX kine_id_deleted_index ON kine (id,deleted)`,
		`CREATE INDEX kine_prev_revision_index ON kine (prev_revision)`,
		`CREATE UNIQUE INDEX kine_name_prev_revision_uindex ON kine (name, prev_revision)`,
		`CREATE TABLE IF NOT EXISTS kine_labels
			(
				kine_id BIGINT UNSIGNED,
				kine_name VARCHAR(253) CHARACTER SET ascii,
				name VARCHAR(63),
				value VARCHAR(63),
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			) ENGINE=InnoDB;`,
		`CREATE INDEX kine_labels_name_index ON kine_labels (kine_name, name, value)`,
		`CREATE INDEX kine_labels_id_index ON kine_labels (kine_id, name, value)`,
		`CREATE TABLE IF NOT EXISTS kine_fields
			(
				kine_id BIGINT UNSIGNED NOT NULL,
				kine_name VARCHAR(253) CHARACTER SET ascii,
				kind_group_version VARCHAR(256),
				value JSON NOT NULL,
				value_text TEXT GENERATED ALWAYS AS (
					CAST(value AS CHAR(65535))
				) STORED,
				CONSTRAINT fk_kine_fields_kine 
					FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE,
				FULLTEXT INDEX idx_kine_fields_value_ft (value_text)
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;`,
		`CREATE TABLE IF NOT EXISTS kine_owners
			(
				kine_id BIGINT UNSIGNED,
				owner VARCHAR(36),
				block_owner_deletion INTEGER DEFAULT 0,
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			) ENGINE=InnoDB;`,
		`CREATE INDEX IF NOT EXISTS kine_owners_owner_index ON kine_owners (owner)`,
	}
	forkSchemaMigrations = []string{
		`ALTER TABLE kine MODIFY COLUMN id BIGINT UNSIGNED AUTO_INCREMENT, MODIFY COLUMN create_revision BIGINT UNSIGNED, MODIFY COLUMN prev_revision BIGINT UNSIGNED`,
		// Creating an empty migration to ensure that postgresql and mysql migrations match up
		// with each other for a give value of KINE_SCHEMA_MIGRATION env var
		`ALTER TABLE kine_fields
			MODIFY COLUMN kine_id BIGINT UNSIGNED NOT NULL,
			MODIFY COLUMN value JSON NOT NULL,
			ADD COLUMN value_text TEXT GENERATED ALWAYS AS (CAST(value AS CHAR(65535))) STORED,
			DROP FOREIGN KEY kine_fields_ibfk_1,
			ADD CONSTRAINT fk_kine_fields_kine FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE,
			ADD FULLTEXT INDEX idx_kine_fields_value_ft (value_text),
			CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;`,
		`CREATE INDEX kine_labels_id_index ON kine_labels (kine_id, name, value)`,
	}
	historySchema = []string{
		`CREATE TABLE IF NOT EXISTS kine_history
			(
				id BIGINT UNSIGNED,
				name VARCHAR(630) CHARACTER SET ascii,
				uid VARCHAR(36) CHARACTER SET ascii,
				created INTEGER,
				deleted INTEGER,
				create_revision BIGINT UNSIGNED,
				prev_revision BIGINT UNSIGNED,
				lease INTEGER,
				value MEDIUMBLOB,
				old_value MEDIUMBLOB,
				PRIMARY KEY (id)
			) ENGINE=InnoDB;`,
	}
)

// applyForkSchema replaces the upstream schema and schemaMigrations with the
// fork variants. It is idempotent (plain assignment) and must run before setup.
func applyForkSchema() {
	schema = forkSchema
	schemaMigrations = forkSchemaMigrations
}

// prepareForkConfig wraps upstream prepareConfig and strips the fork-only
// _kine_separate_history DSN parameter, reporting whether it was set.
func prepareForkConfig(dataSourceName string, tlsConfig *cryptotls.Config) (*mysql.Config, bool, error) {
	config, err := prepareConfig(dataSourceName, tlsConfig)
	if err != nil {
		return nil, false, err
	}
	separateHistory := false
	if _, ok := config.Params[separateHistoryFlag]; ok {
		separateHistory = true
		delete(config.Params, separateHistoryFlag)
	}
	return config, separateHistory, nil
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func ensureForkIndexes(db sqlExecer) error {
	stmt := "CREATE INDEX kine_labels_id_index ON kine_labels (kine_id, name, value)"
	logrus.Tracef("SETUP EXEC : %v", query.Strip(stmt))
	if _, err := db.Exec(stmt); err != nil {
		var mysqlError *mysql.MySQLError
		if errors.As(err, &mysqlError) && mysqlError.Number == 1061 {
			return nil
		}
		return err
	}
	return nil
}

// setupForkHistory creates the separate history table and archive trigger when
// enabled, or drops the trigger otherwise.
func setupForkHistory(db *sql.DB, separateHistory bool) error {
	if err := ensureForkIndexes(db); err != nil {
		return err
	}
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

	var exists bool
	err := db.QueryRow("SELECT 1 FROM information_schema.TRIGGERS WHERE trigger_schema = DATABASE() AND trigger_name = ?", historyTriggerName).Scan(&exists)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if !exists {
		stmt := `CREATE TRIGGER kine_archive_delete BEFORE DELETE ON kine FOR EACH ROW INSERT IGNORE INTO kine_history (id, name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value) VALUES (OLD.id, OLD.name, OLD.uid, OLD.created, OLD.deleted, OLD.create_revision, OLD.prev_revision, OLD.lease, OLD.value, OLD.old_value)`
		logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}

	return nil
}

func disableHistory(db *sql.DB) error {
	stmt := "DROP TRIGGER IF EXISTS kine_archive_delete"
	logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
	_, err := db.Exec(stmt)
	return err
}
