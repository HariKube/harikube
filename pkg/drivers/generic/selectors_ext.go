// HariKube: fork-only extensions to the generic SQL driver.
//
// This file carries the label/field selector SQL push-down and the
// object metadata (labels, fields, owners, uid) bookkeeping that the
// HariKube fork layers on top of upstream kine. generic.go is kept as
// close as possible to upstream; the methods whose signatures or bodies
// differ from upstream are defined here: the selector-aware variants
// (ListCurrentSelector, ListSelector, CountCurrentSelector, CountSelector,
// InsertWithPrev), the upstream-signature server.Dialect wrappers delegating
// to them (ListCurrent, List, CountCurrent, Count, Insert) and Fill.
package generic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Rican7/retry/backoff"
	"github.com/Rican7/retry/strategy"
	"github.com/k3s-io/kine/pkg/metrics"
	"github.com/k3s-io/kine/pkg/query"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SelectorQueries holds the fork-only queries used for selector push-down
// and metadata tracking. It is embedded in Generic so the fields are
// promoted (e.g. dialect.SelectorLookupSQL, t.d.GetOwnedSQL).
type SelectorQueries struct {
	InsertLabelSQL    *query.Named
	InsertFieldsSQL   *query.Named
	InsertOwnerSQL    *query.Named
	GetOwnedSQL       *query.Named
	GetUIDSQL         *query.Named
	SelectorLookupSQL string
}

var (
	// selectorListFmt is ListFmt with an extra %%s slot after the deleted
	// filter, rendered with the selector WHERE clause at query time.
	selectorListFmt = `
		SELECT current_rev, compact_rev, %s
		FROM (%s) AS current, (%s) AS compact, kine
		INNER JOIN (%s) AS mkv USING (id)
		WHERE (deleted = 0 OR ?) %%%%s
		ORDER BY name ASC
		`

	selectorListSQL    = fmt.Sprintf(selectorListFmt, Columns, CurrentRevSQL, CompactRevSQL, BetweenNameSQL)
	selectorListValSQL = fmt.Sprintf(selectorListFmt, WithVal, CurrentRevSQL, CompactRevSQL, BetweenNameSQL)
	selectorGetSQL     = fmt.Sprintf(selectorListFmt, Columns, CurrentRevSQL, CompactRevSQL, EqualsNameSQL)
	selectorGetValSQL  = fmt.Sprintf(selectorListFmt, WithVal, CurrentRevSQL, CompactRevSQL, EqualsNameSQL)
)

// withSelectorQueries installs the fork selector/metadata queries on d and
// replaces the upstream list/count/insert/fill queries with their fork
// variants (selector slots and uid column).
func withSelectorQueries(d *Generic, paramCharacter string, numbered bool) *Generic {
	d.SelectorQueries = SelectorQueries{
		InsertLabelSQL: query.New(`INSERT INTO kine_labels(kine_id, kine_name, name, value)
			values(?, ?, ?, ?)`, paramCharacter, numbered, "InsertLabel"),
		InsertFieldsSQL: query.New(`INSERT INTO kine_fields(kine_id, kine_name, value)
			values(?, ?, ?)`, paramCharacter, numbered, "InsertFields"),
		InsertOwnerSQL: query.New(`INSERT INTO kine_owners(kine_id, owner, block_owner_deletion)
			values(?, ?, ?)`, paramCharacter, numbered, "InsertOwner"),
		GetOwnedSQL: query.New(`
			SELECT s.id, s.name, s.uid, s.create_revision, s.value, COALESCE(s.block_owner_deletion, 0) FROM (
				SELECT MAX(k.id) AS id, k.name, k.uid, k.create_revision, k.value, k.deleted, ko.block_owner_deletion
				FROM kine_owners AS ko
				INNER JOIN kine AS k ON k.id = ko.kine_id
				WHERE ko.owner = ?
				GROUP BY k.name
				HAVING k.deleted = 0
			) AS s`, paramCharacter, numbered, "GetOwned"),
		GetUIDSQL: query.New(`SELECT id, name, deleted, create_revision, value FROM kine WHERE uid = ? ORDER BY id DESC LIMIT 1`, paramCharacter, numbered, "GetUID"),
	}

	d.ListCurrentSQL = query.New(fmt.Sprintf(selectorListSQL, ""), paramCharacter, numbered, "ListCurrent")
	d.ListCurrentValSQL = query.New(fmt.Sprintf(selectorListValSQL, ""), paramCharacter, numbered, "ListCurrentVal")
	d.ListRevisionStartSQL = query.New(fmt.Sprintf(selectorGetSQL, "AND id <= ?"), paramCharacter, numbered, "ListRevisionStart")
	d.ListRevisionStartValSQL = query.New(fmt.Sprintf(selectorGetValSQL, "AND id <= ?"), paramCharacter, numbered, "ListRevisionStartVal")
	d.GetRevisionAfterSQL = query.New(fmt.Sprintf(selectorListSQL, "AND id <= ?"), paramCharacter, numbered, "GetRevisionAfter")
	d.GetRevisionAfterValSQL = query.New(fmt.Sprintf(selectorListValSQL, "AND id <= ?"), paramCharacter, numbered, "GetRevisionAfterVal")

	d.CountCurrentSQL = query.New(fmt.Sprintf(`
			SELECT (%s), COUNT(id)
			FROM kine
			INNER JOIN (%s) AS mkv USING (id)
			WHERE (deleted = 0 OR ?) %%s`,
		CurrentRevSQL, fmt.Sprintf(BetweenNameSQL, "")), paramCharacter, numbered, "CountCurrent")

	d.CountRevisionSQL = query.New(fmt.Sprintf(`
			SELECT (%s), (%s), COUNT(id)
			FROM kine
			INNER JOIN (%s) AS mkv USING (id)
			WHERE (deleted = 0 OR ?) %%s`,
		CurrentRevSQL, CompactRevSQL, fmt.Sprintf(BetweenNameSQL, "AND id <= ?")), paramCharacter, numbered, "CountRevision")

	d.InsertLastInsertIDSQL = query.New(`
			INSERT INTO kine(name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, (SELECT value FROM kine WHERE id = ?) AS old_value`,
		paramCharacter, numbered, "InsertLastInsertID")

	d.InsertSQL = query.New(`
			INSERT INTO kine(name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, (SELECT value FROM kine WHERE id = ?) AS old_value RETURNING id`,
		paramCharacter, numbered, "Insert")

	d.FillSQL = query.New(`
			INSERT INTO kine(id, name, uid, created, deleted, create_revision, prev_revision, lease, value, old_value)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		paramCharacter, numbered, "Fill")

	return d
}

func (d *Generic) ListCurrentSelector(ctx context.Context, key, end string, limit int64, includeDeleted, keysOnly bool, labelSelector, fieldSelector string) (*sql.Rows, error) {
	var sql *query.Named
	if end == "" {
		if keysOnly {
			sql = d.GetSingleSQL
		} else {
			sql = d.GetSingleValSQL
		}
		return d.query(ctx, sql, key, includeDeleted)
	}

	args := []any{
		key,
		end,
		includeDeleted,
	}

	var selectors string
	if labelSelector != "" || fieldSelector != "" {
		sql := d.ListCurrentSQL
		if !keysOnly {
			sql = d.ListCurrentValSQL
		}
		var err error
		selectors, args, err = renderSelectorsWhere(sql.String(), key, labelSelector, fieldSelector, args, d.SelectorLookupSQL)
		if err != nil {
			return nil, err
		}
	}

	if keysOnly {
		sql = &query.Named{Query: fmt.Sprintf(d.ListCurrentSQL.String(), selectors)}
	} else {
		sql = &query.Named{Query: fmt.Sprintf(d.ListCurrentValSQL.String(), selectors)}
	}
	if limit > 0 {
		sql = sql.Appendf("LIMIT %d", limit)
	}
	return d.query(ctx, sql, args...)
}

func (d *Generic) ListSelector(ctx context.Context, key, end string, limit, revision int64, includeDeleted, keysOnly bool, labelSelector, fieldSelector string) (*sql.Rows, error) {
	var sql *query.Named
	if end == "" {
		args := []any{
			key,
			revision,
			includeDeleted,
		}

		var selectors string
		if labelSelector != "" || fieldSelector != "" {
			sql := d.ListRevisionStartSQL
			if !keysOnly {
				sql = d.ListRevisionStartValSQL
			}
			var err error
			selectors, args, err = renderSelectorsWhere(sql.String(), key, labelSelector, fieldSelector, args, d.SelectorLookupSQL)
			if err != nil {
				return nil, err
			}
		}
		if keysOnly {
			sql = &query.Named{Query: fmt.Sprintf(d.ListRevisionStartSQL.String(), selectors)}
		} else {
			sql = &query.Named{Query: fmt.Sprintf(d.ListRevisionStartValSQL.String(), selectors)}
		}
		if limit > 0 {
			sql = sql.Appendf("LIMIT %d", limit)
		}

		return d.query(ctx, sql, args...)
	}

	args := []any{
		key,
		end,
		revision,
		includeDeleted,
	}

	var selectors string
	if labelSelector != "" || fieldSelector != "" {
		sql := d.GetRevisionAfterSQL
		if !keysOnly {
			sql = d.GetRevisionAfterValSQL
		}
		var err error
		selectors, args, err = renderSelectorsWhere(sql.String(), key, labelSelector, fieldSelector, args, d.SelectorLookupSQL)
		if err != nil {
			return nil, err
		}
	}
	if keysOnly {
		sql = &query.Named{Query: fmt.Sprintf(d.GetRevisionAfterSQL.String(), selectors)}
	} else {
		sql = &query.Named{Query: fmt.Sprintf(d.GetRevisionAfterValSQL.String(), selectors)}
	}
	if limit > 0 {
		sql = sql.Appendf("LIMIT %d", limit)
	}
	return d.query(ctx, sql, args...)
}

func (d *Generic) CountCurrentSelector(ctx context.Context, key, end string, labelSelector, fieldSelector string) (int64, int64, error) {
	var (
		rev sql.NullInt64
		id  int64
	)

	args := []any{
		key,
		end,
		false,
	}

	var selectors string
	if labelSelector != "" || fieldSelector != "" {
		var err error
		selectors, args, err = renderSelectorsWhere(d.CountCurrentSQL.String(), key, labelSelector, fieldSelector, args, d.SelectorLookupSQL)
		if err != nil {
			return 0, 0, err
		}
	}

	sql := &query.Named{Query: fmt.Sprintf(d.CountCurrentSQL.String(), selectors)}

	row := d.queryRow(ctx, sql, args...)
	err := row.Scan(&rev, &id)
	return rev.Int64, id, err
}

func (d *Generic) CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, int64, error) {
	var (
		rev     sql.NullInt64
		compact sql.NullInt64
		id      int64
	)

	args := []any{
		key,
		end,
		revision,
		false,
	}

	var selectors string
	if labelSelector != "" || fieldSelector != "" {
		var err error
		selectors, args, err = renderSelectorsWhere(d.CountRevisionSQL.String(), key, labelSelector, fieldSelector, args, d.SelectorLookupSQL)
		if err != nil {
			return 0, 0, 0, err
		}
	}

	sql := &query.Named{Query: fmt.Sprintf(d.CountRevisionSQL.String(), selectors)}

	row := d.queryRow(ctx, sql, args...)
	err := row.Scan(&rev, &compact, &id)
	return rev.Int64, compact.Int64, id, err
}

func (d *Generic) Fill(ctx context.Context, revision int64) error {
	_, err := d.execute(ctx, d.FillSQL, revision, fmt.Sprintf("gap-%d", revision), "", 0, 1, 0, 0, 0, nil, nil)
	return err
}

//nolint:revive
func (d *Generic) InsertWithPrev(ctx context.Context, key string, create, del bool, createRevision, previousRevision int64, ttl int64, value, prevValue []byte) (id int64, err error) {
	if d.TranslateErr != nil {
		defer func() {
			if err != nil {
				err = d.TranslateErr(err)
			}
		}()
	}

	var g generic = d
	obj, uid, labels, fieldsSet, owners, finalizers, dErr := decodeObject(key, value)
	if dErr != nil {
		err = dErr

		return
	}

	if _, ok := labels["skip-controller-manager-metadata-caching"]; ok && !create && len(finalizers) == 1 && finalizers[0] == metav1.FinalizerOrphanDependents {
		del = true
	}

	if len(value) > 0 && (len(labels) > 0 || !fieldsSet.AsSelector().Empty() || len(owners) > 0 || del) {
		var t server.MetadataTransaction
		if at := ctx.Value(txKey); at != nil {
			t = at.(server.MetadataTransaction)
		} else {
			bt, tbErr := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if tbErr != nil {
				err = tbErr

				return
			}
			mt, ok := bt.(server.MetadataTransaction)
			if !ok {
				err = fmt.Errorf("transaction %T does not support metadata", bt)
				_ = bt.Rollback()

				return
			}
			t = mt
		}

		g = t.(generic)
		defer func() {
			if ctx.Value(txKey) == nil && err != nil {
				if rbErr := t.Rollback(); rbErr != nil {
					err = errors.Join(err, rbErr)
				}

				return
			}

			if err = t.InsertMetadata(ctx, id, key, createRevision, value, prevValue, obj, uid, labels, fieldsSet, owners, finalizers, del); err != nil {
				id = 0

				return
			}

			if ctx.Value(txKey) == nil {
				if err = t.Commit(); err != nil {
					id = 0
				}
			}
		}()
	}

	cVal := 0
	dVal := 0
	if create {
		cVal = 1
	}
	if del {
		dVal = 1
	}

	if d.LastInsertID {
		row, err := g.execute(ctx, d.InsertLastInsertIDSQL, key, uid, cVal, dVal, createRevision, previousRevision, ttl, value, previousRevision)
		if err != nil {
			return 0, err
		}
		return row.LastInsertId()
	}

	// Drivers without LastInsertID support may conflict on the serial id key when inserting rows,
	// as the ID is reserved at the beginning of the implicit transaction, but does not become
	// visible until the transaction completes, at which point we may have already created a gap fill record.
	// Retry the insert if the driver indicates a retriable insert error, to avoid presenting a spurious
	// duplicate key error to the client.
	wait := strategy.Backoff(backoff.Linear(100 + time.Millisecond))
	for i := uint(0); i < 20; i++ {
		row := g.queryRow(ctx, d.InsertSQL, key, uid, cVal, dVal, createRevision, previousRevision, ttl, value, previousRevision)
		err = row.Scan(&id)

		if err != nil && d.InsertRetry != nil && d.InsertRetry(err) {
			logrus.Warnf("Retriable insert error for key %v: %v", key, err)
			metrics.InsertErrorsTotal.WithLabelValues("true").Inc()
			wait(i)
			continue
		}

		if err != nil && (d.TranslateErr == nil || d.TranslateErr(err) != server.ErrKeyExists) {
			metrics.InsertErrorsTotal.WithLabelValues("false").Inc()
			logrus.WithField("key", key).WithField("createRevision", createRevision).WithField("previousRevision", previousRevision).Errorf("Insert error for key %v: %v", key, err)
		}

		return id, err
	}
	return
}

// Upstream server.Dialect signatures, delegating to the selector-aware
// variants without selectors.

func (d *Generic) ListCurrent(ctx context.Context, key, end string, limit int64, includeDeleted, keysOnly bool) (*sql.Rows, error) {
	return d.ListCurrentSelector(ctx, key, end, limit, includeDeleted, keysOnly, "", "")
}

func (d *Generic) List(ctx context.Context, key, end string, limit, revision int64, includeDeleted, keysOnly bool) (*sql.Rows, error) {
	return d.ListSelector(ctx, key, end, limit, revision, includeDeleted, keysOnly, "", "")
}

func (d *Generic) CountCurrent(ctx context.Context, key, end string) (int64, int64, error) {
	return d.CountCurrentSelector(ctx, key, end, "", "")
}

func (d *Generic) Count(ctx context.Context, key, end string, revision int64) (int64, int64, int64, error) {
	return d.CountSelector(ctx, key, end, revision, "", "")
}

//nolint:revive
func (d *Generic) Insert(ctx context.Context, key string, create, delete bool, createRevision, previousRevision int64, ttl int64, value []byte) (int64, error) {
	return d.InsertWithPrev(ctx, key, create, delete, createRevision, previousRevision, ttl, value, nil)
}

var _ server.Dialect = (*Generic)(nil)
