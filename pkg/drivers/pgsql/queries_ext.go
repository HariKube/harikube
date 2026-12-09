// HariKube: fork-only PostgreSQL SQL templates.
package pgsql

import (
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/query"
)

// selectorLookupSQL is the PostgreSQL trigram-backed predicate used by the
// generic selector push-down (generic.SelectorQueries.SelectorLookupSQL) to
// match field selector values against kine_fields.value.
const selectorLookupSQL = "(value::text) LIKE CONCAT('%%', ?::TEXT, '%%')"

// getOwnedSQL is the PostgreSQL DISTINCT ON variant of GetOwned.
const getOwnedSQL = `
		SELECT s.id, s.name, s.create_revision, s.value FROM (
			SELECT DISTINCT ON (k.name)
				k.id, k.name, k.create_revision, k.value, k.deleted
			FROM kine_owners AS ko
			LEFT JOIN kine AS k ON k.id = ko.kine_id
			WHERE ko.owner = $1
			ORDER BY k.name, k.id DESC
		) AS s WHERE s.deleted = 0`

// applyForkQueries installs the PostgreSQL-specific fork queries on dialect.
func applyForkQueries(dialect *generic.Generic) {
	dialect.SelectorLookupSQL = selectorLookupSQL
	dialect.GetOwnedSQL = query.New(getOwnedSQL, "$", true, "GetOwned")
}
