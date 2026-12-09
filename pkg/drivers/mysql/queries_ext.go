// HariKube: fork-only MySQL SQL templates.
package mysql

// selectorLookupSQL is the MySQL FULLTEXT predicate used by the generic
// selector push-down (generic.SelectorQueries.SelectorLookupSQL) to match
// field selector values against kine_fields.value_text.
const selectorLookupSQL = "MATCH(value_text) AGAINST(? IN BOOLEAN MODE)"
