// HariKube: fork-only PostgreSQL schema extensions.
//
// This file carries the DDL the HariKube fork layers on top of upstream kine:
// the uid column and kine_uid_index, the kine_labels/kine_fields/kine_owners
// metadata tables (pg_trgm GIN index on kine_fields.value), the kine_fields
// FK/trigram schema migrations, and the optional separate history table and
// archive trigger. pgsql.go is kept byte-identical to upstream except for
// marked hunks that call into this file.
package pgsql

import (
	"database/sql"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sirupsen/logrus"

	"github.com/k3s-io/kine/pkg/query"
	"github.com/k3s-io/kine/pkg/tls"
)

const (
	separateHistoryFlag = "_kine_separate_history"
)

var (
	forkSchema = []string{
		`CREATE TABLE IF NOT EXISTS kine
 			(
				id BIGSERIAL PRIMARY KEY,
				name text COLLATE "C",
				uid VARCHAR(36),
				created INTEGER,
				deleted INTEGER,
				create_revision BIGINT,
				prev_revision BIGINT,
 				lease INTEGER,
 				value bytea,
 				old_value bytea
 			);`,

		`CREATE INDEX IF NOT EXISTS kine_name_index ON kine (name)`,
		`CREATE INDEX IF NOT EXISTS kine_uid_index ON kine (uid)`,
		`CREATE INDEX IF NOT EXISTS kine_name_id_index ON kine (name,id)`,
		`CREATE INDEX IF NOT EXISTS kine_id_deleted_index ON kine (id,deleted)`,
		`CREATE INDEX IF NOT EXISTS kine_prev_revision_index ON kine (prev_revision)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS kine_name_prev_revision_uindex ON kine (name, prev_revision)`,
		`CREATE INDEX IF NOT EXISTS kine_list_query_index on kine(name, id DESC, deleted)`,
		`CREATE TABLE IF NOT EXISTS kine_labels
			(
				kine_id BIGINT,
				kine_name VARCHAR(253),
				name VARCHAR(63),
				value VARCHAR(63),
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS kine_labels_name_index ON kine_labels (kine_name, name, value)`,
		`CREATE INDEX IF NOT EXISTS kine_labels_id_index ON kine_labels (kine_id, name, value)`,
		`CREATE TABLE IF NOT EXISTS kine_fields
			(
				kine_id BIGINT NOT NULL,
				kine_name VARCHAR(253),
				kind_group_version VARCHAR(256),
				value JSONB NOT NULL,
				CONSTRAINT fk_kine_fields_kine FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			);`,
		`CREATE INDEX IF NOT EXISTS kine_fields_name_index ON kine_fields (kine_name)`,
		`CREATE EXTENSION IF NOT EXISTS pg_trgm`,
		`CREATE INDEX IF NOT EXISTS idx_kine_fields_value_trgm ON kine_fields USING GIN ((value::text) gin_trgm_ops)`,
		`CREATE TABLE IF NOT EXISTS kine_owners
			(
				kine_id BIGINT,
				owner VARCHAR(36),
				block_owner_deletion INTEGER DEFAULT 0,
				FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS kine_owners_owner_index ON kine_owners (owner)`,
	}
	forkSchemaMigrations = []string{
		`ALTER TABLE kine ALTER COLUMN id SET DATA TYPE BIGINT, ALTER COLUMN create_revision SET DATA TYPE BIGINT, ALTER COLUMN prev_revision SET DATA TYPE BIGINT; ALTER SEQUENCE kine_id_seq AS BIGINT`,
		// It is important to set the collation to "C" to ensure that LIKE and COMPARISON
		// queries use the index.
		`ALTER TABLE kine ALTER COLUMN name SET DATA TYPE TEXT COLLATE "C" USING name::TEXT COLLATE "C"`,
		`UPDATE kine_fields SET kine_id = 0 WHERE kine_id IS NULL`,
		`UPDATE kine_fields SET value = '{}'::jsonb WHERE value IS NULL`,
		`ALTER TABLE kine_fields 
				ALTER COLUMN kine_id SET NOT NULL,
				ALTER COLUMN value SET NOT NULL`,
		`ALTER TABLE kine_fields DROP CONSTRAINT IF EXISTS kine_fields_kine_id_fkey`,
		`ALTER TABLE kine_fields DROP CONSTRAINT IF EXISTS fk_kine_fields_kine`,
		`ALTER TABLE kine_fields ADD CONSTRAINT fk_kine_fields_kine FOREIGN KEY (kine_id) REFERENCES kine(id) ON DELETE CASCADE`,
		`DROP INDEX IF EXISTS kine_fields_value_index`,
		`CREATE EXTENSION IF NOT EXISTS pg_trgm`,
		`CREATE INDEX IF NOT EXISTS idx_kine_fields_value_trgm ON kine_fields USING GIN ((value::text) gin_trgm_ops)`,
	}
	historySchema = []string{
		`CREATE TABLE IF NOT EXISTS kine_history
 			(
				id BIGINT PRIMARY KEY,
				name text COLLATE "C",
				uid VARCHAR(36),
				created INTEGER,
				deleted INTEGER,
				create_revision BIGINT,
				prev_revision BIGINT,
 				lease INTEGER,
 				value bytea,
 				old_value bytea
 			);`,
		`CREATE OR REPLACE FUNCTION kine_archive_delete() RETURNS TRIGGER AS $$
			BEGIN
				INSERT INTO kine_history (id, name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value)
				VALUES (OLD.id, OLD.name, OLD.uid, OLD.created, OLD.deleted, OLD.create_revision, OLD.prev_revision, OLD.lease, OLD.value, OLD.old_value)
				ON CONFLICT (id) DO NOTHING;
				RETURN OLD;
			END;
		$$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS kine_archive_delete ON kine`,
		`CREATE TRIGGER kine_archive_delete BEFORE DELETE ON kine FOR EACH ROW EXECUTE FUNCTION kine_archive_delete()`,
	}
)

// applyForkSchema replaces the upstream schema and schemaMigrations with the
// fork variants. It is idempotent (plain assignment) and must run before setup.
func applyForkSchema() {
	schema = forkSchema
	schemaMigrations = forkSchemaMigrations
}

// prepareForkConfig wraps upstream prepareConfig and strips the fork-only
// _kine_separate_history DSN parameter (surfaced by pgx as a runtime param),
// reporting whether it was set.
func prepareForkConfig(dataSourceName string, tlsInfo tls.Config) (*pgx.ConnConfig, bool, error) {
	config, err := prepareConfig(dataSourceName, tlsInfo)
	if err != nil {
		return nil, false, err
	}
	separateHistory := false
	if _, ok := config.RuntimeParams[separateHistoryFlag]; ok {
		separateHistory = true
		delete(config.RuntimeParams, separateHistoryFlag)
	}
	return config, separateHistory, nil
}

// setupForkHistory creates the separate history table and archive trigger when
// enabled, or drops the trigger otherwise.
func setupForkHistory(db *sql.DB, separateHistory bool) error {
	if separateHistory {
		return setupHistory(db, collationSupported(db))
	}
	return disableHistory(db)
}

// collationSupported mirrors the CockroachDB detection in upstream setup.
func collationSupported(db *sql.DB) bool {
	var version string
	if err := db.QueryRow("select version()").Scan(&version); err == nil && strings.Contains(strings.ToLower(version), "cockroachdb") {
		return false
	}
	return true
}

func setupHistory(db *sql.DB, collationSupported bool) error {
	for _, stmt := range historySchema {
		if !collationSupported {
			stmt = strings.ReplaceAll(stmt, ` COLLATE "C"`, "")
		}
		logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}

	return nil
}

func disableHistory(db *sql.DB) error {
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS kine_archive_delete ON kine`,
		`DROP FUNCTION IF EXISTS kine_archive_delete()`,
	} {
		logrus.Tracef("SETUP EXEC HISTORY : %v", query.Strip(stmt))
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
