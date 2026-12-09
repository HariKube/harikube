// HariKube: fork-only SQLite SQL templates.
package sqlite

// selectorLookupSQL is the SQLite json_extract predicate used by the generic
// selector push-down (generic.SelectorQueries.SelectorLookupSQL) to match
// field selector values against kine_fields.value.
const selectorLookupSQL = "json_extract(value, '$.%s') LIKE CONCAT('%%', ?, '%%')"
