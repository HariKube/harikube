package generic

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"

	_ "modernc.org/sqlite"
)

func boolPtr(b bool) *bool { return &b }

// TestDecodeObject establishes golden parity for decodeObject metadata
// extraction. It records the ACTUAL current behavior of the typed-decode
// implementation so a follow-up refactor (jsoniter map decode) can be
// validated to produce identical outputs. Only metadata outputs are
// asserted; the concrete obj type is intentionally NOT asserted.
func TestDecodeObject(t *testing.T) {
	stdOwners := []metav1.OwnerReference{{
		APIVersion:         "apps/v1",
		Kind:               "ReplicaSet",
		Name:               "rs-owner",
		UID:                "owner-uid-1",
		Controller:         boolPtr(true),
		BlockOwnerDeletion: boolPtr(true),
	}}

	tests := []struct {
		name           string
		key            string
		value          string
		wantUID        string
		wantLabels     map[string]string
		wantFields     fields.Set
		wantOwners     []metav1.OwnerReference
		wantFinalizers []string
	}{
		{
			name: "pod",
			key:  "/registry/pods/default/mypod",
			value: `{
				"apiVersion": "v1",
				"kind": "Pod",
				"metadata": {
					"name": "mypod",
					"namespace": "default",
					"uid": "pod-uid-123",
					"labels": {"app": "web", "tier": "frontend"},
					"ownerReferences": [{
						"apiVersion": "apps/v1",
						"kind": "ReplicaSet",
						"name": "rs-owner",
						"uid": "owner-uid-1",
						"controller": true,
						"blockOwnerDeletion": true
					}],
					"finalizers": ["example.com/pod-protect"]
				},
				"spec": {
					"nodeName": "node-1",
					"restartPolicy": "Always",
					"schedulerName": "default-scheduler",
					"serviceAccountName": "mysa",
					"hostNetwork": true,
					"containers": [{"name": "c", "image": "nginx"}]
				},
				"status": {
					"phase": "Running",
					"podIP": "10.0.0.5",
					"nominatedNodeName": "node-2"
				}
			}`,
			wantUID:    "pod-uid-123",
			wantLabels: map[string]string{"app": "web", "tier": "frontend"},
			wantFields: fields.Set{
				"metadata.name":            "mypod",
				"metadata.namespace":       "default",
				"spec.nodeName":            "node-1",
				"spec.restartPolicy":       "Always",
				"spec.schedulerName":       "default-scheduler",
				"spec.serviceAccountName":  "mysa",
				"spec.hostNetwork":         "true",
				"status.phase":             "Running",
				"status.podIP":             "10.0.0.5",
				"status.nominatedNodeName": "node-2",
			},
			wantOwners:     stdOwners,
			wantFinalizers: []string{"example.com/pod-protect"},
		},
		{
			name: "secret",
			key:  "/registry/secrets/kube-system/mysecret",
			value: `{
				"apiVersion": "v1",
				"kind": "Secret",
				"metadata": {
					"name": "mysecret",
					"namespace": "kube-system",
					"uid": "secret-uid-456",
					"labels": {"managed-by": "operator"},
					"ownerReferences": [{
						"apiVersion": "apps/v1",
						"kind": "ReplicaSet",
						"name": "rs-owner",
						"uid": "owner-uid-1",
						"controller": true,
						"blockOwnerDeletion": true
					}],
					"finalizers": ["kubernetes.io/secret-finalizer"]
				},
				"type": "Opaque",
				"data": {"key": "dmFsdWU="}
			}`,
			wantUID:    "secret-uid-456",
			wantLabels: map[string]string{"managed-by": "operator"},
			wantFields: fields.Set{
				"metadata.name":      "mysecret",
				"metadata.namespace": "kube-system",
				"type":               "Opaque",
			},
			wantOwners:     stdOwners,
			wantFinalizers: []string{"kubernetes.io/secret-finalizer"},
		},
		{
			name: "namespace",
			key:  "/registry/namespaces/myns",
			value: `{
				"apiVersion": "v1",
				"kind": "Namespace",
				"metadata": {
					"name": "myns",
					"uid": "ns-uid-789",
					"labels": {"env": "prod"},
					"finalizers": ["kubernetes"]
				},
				"status": {"phase": "Active"}
			}`,
			wantUID:    "ns-uid-789",
			wantLabels: map[string]string{"env": "prod"},
			wantFields: fields.Set{
				"metadata.name":      "myns",
				"metadata.namespace": "",
				"status.phase":       "Active",
			},
			wantOwners:     nil,
			wantFinalizers: []string{"kubernetes"},
		},
		{
			name: "replicaset",
			key:  "/registry/replicasets/default/myrs",
			value: `{
				"apiVersion": "apps/v1",
				"kind": "ReplicaSet",
				"metadata": {
					"name": "myrs",
					"namespace": "default",
					"uid": "rs-uid-101",
					"labels": {"app": "web"},
					"ownerReferences": [{
						"apiVersion": "apps/v1",
						"kind": "ReplicaSet",
						"name": "rs-owner",
						"uid": "owner-uid-1",
						"controller": true,
						"blockOwnerDeletion": true
					}],
					"finalizers": ["example.com/rs-finalizer"]
				},
				"spec": {"replicas": 3},
				"status": {"replicas": 3}
			}`,
			wantUID:    "rs-uid-101",
			wantLabels: map[string]string{"app": "web"},
			wantFields: fields.Set{
				"metadata.name":      "myrs",
				"metadata.namespace": "default",
				"status.replicas":    "3",
			},
			wantOwners:     stdOwners,
			wantFinalizers: []string{"example.com/rs-finalizer"},
		},
		{
			name: "job",
			key:  "/registry/jobs/batchns/myjob",
			value: `{
				"apiVersion": "batch/v1",
				"kind": "Job",
				"metadata": {
					"name": "myjob",
					"namespace": "batchns",
					"uid": "job-uid-202",
					"labels": {"job-group": "etl"},
					"ownerReferences": [{
						"apiVersion": "apps/v1",
						"kind": "ReplicaSet",
						"name": "rs-owner",
						"uid": "owner-uid-1",
						"controller": true,
						"blockOwnerDeletion": true
					}],
					"finalizers": ["batch.kubernetes.io/job-tracking"]
				},
				"status": {"succeeded": 2}
			}`,
			wantUID:    "job-uid-202",
			wantLabels: map[string]string{"job-group": "etl"},
			wantFields: fields.Set{
				"metadata.name":      "myjob",
				"metadata.namespace": "batchns",
				"status.successful":  "2",
			},
			wantOwners:     stdOwners,
			wantFinalizers: []string{"batch.kubernetes.io/job-tracking"},
		},
		{
			// Deployments are not special-cased by GetObjectByKey and
			// take the default PartialObjectMetadata path.
			name: "deployment (PartialObjectMetadata default path)",
			key:  "/registry/deployments/default/mydeploy",
			value: `{
				"apiVersion": "apps/v1",
				"kind": "Deployment",
				"metadata": {
					"name": "mydeploy",
					"namespace": "default",
					"uid": "deploy-uid-303",
					"labels": {"app": "api"},
					"ownerReferences": [{
						"apiVersion": "apps/v1",
						"kind": "ReplicaSet",
						"name": "rs-owner",
						"uid": "owner-uid-1",
						"controller": true,
						"blockOwnerDeletion": true
					}],
					"finalizers": ["example.com/deploy-finalizer"]
				},
				"spec": {"replicas": 2},
				"status": {"replicas": 2}
			}`,
			wantUID:    "deploy-uid-303",
			wantLabels: map[string]string{"app": "api"},
			wantFields: fields.Set{
				"metadata.name":      "mydeploy",
				"metadata.namespace": "default",
			},
			wantOwners:     stdOwners,
			wantFinalizers: []string{"example.com/deploy-finalizer"},
		},
		{
			// ClusterRole decodes into *rbacv1.ClusterRole, which the
			// util.Get*ByObject family does not special-case: it falls
			// through to zero/default values for all metadata outputs.
			name: "clusterrole",
			key:  "/registry/clusterroles/admin",
			value: `{
				"apiVersion": "rbac.authorization.k8s.io/v1",
				"kind": "ClusterRole",
				"metadata": {
					"name": "admin",
					"uid": "cr-uid-404",
					"labels": {"rbac": "true"},
					"finalizers": ["example.com/cr-finalizer"]
				},
				"rules": [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]}]
			}`,
			wantUID:        "",
			wantLabels:     map[string]string{},
			wantFields:     fields.Set{},
			wantOwners:     []metav1.OwnerReference{},
			wantFinalizers: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj, uid, lbls, fieldsSet, owners, finalizers, err := decodeObject(tt.key, []byte(tt.value))
			if err != nil {
				t.Fatalf("decodeObject(%q) unexpected error: %v", tt.key, err)
			}
			if obj == nil {
				t.Fatalf("decodeObject(%q) returned nil obj", tt.key)
			}
			if string(uid) != tt.wantUID {
				t.Errorf("uid = %q, want %q", uid, tt.wantUID)
			}
			if !reflect.DeepEqual(map[string]string(lbls), tt.wantLabels) {
				t.Errorf("labels = %#v, want %#v", lbls, tt.wantLabels)
			}
			if !reflect.DeepEqual(fieldsSet, tt.wantFields) {
				t.Errorf("fields = %#v, want %#v", fieldsSet, tt.wantFields)
			}
			if !reflect.DeepEqual(owners, tt.wantOwners) {
				t.Errorf("owners = %#v, want %#v", owners, tt.wantOwners)
			}
			if !reflect.DeepEqual(finalizers, tt.wantFinalizers) {
				t.Errorf("finalizers = %#v, want %#v", finalizers, tt.wantFinalizers)
			}
		})
	}
}

func TestDecodeObjectMalformedJSON(t *testing.T) {
	malformed := [][]byte{
		[]byte(`{not json`),
		[]byte(`"just a string"`),
	}

	// NOTE: an empty value does NOT error in the current implementation;
	// golden parity only asserts the genuinely malformed inputs above.

	for _, value := range malformed {
		obj, uid, lbls, fieldsSet, owners, finalizers, err := decodeObject("/registry/pods/default/broken", value)
		if err == nil {
			t.Errorf("decodeObject with malformed value %q: expected error, got nil", value)
		}
		if obj != nil || uid != "" || lbls != nil || fieldsSet != nil || owners != nil || finalizers != nil {
			t.Errorf("decodeObject with malformed value %q: expected zero outputs on error", value)
		}
	}
}

func TestRenderLabelSelectorWhere(t *testing.T) {
	tests := []struct {
		name        string
		selector    string
		mustContain []string
		mustNot     []string
		wantArgs    []any
	}{
		{
			name:        "eq=one",
			selector:    "eq=one",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "eq", "one"},
		},
		{
			name:        "double==two",
			selector:    "double==two",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "double", "two"},
		},
		{
			name:        "in-key in (a,b)",
			selector:    "in-key in (a,b)",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?", "IN (?,?)"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "in-key", "a", "b"},
		},
		{
			name:        "not-equal!=x",
			selector:    "not-equal!=x",
			mustContain: []string{"NOT EXISTS", "kine_id = kv.id", "name = ?"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "not-equal", "x"},
		},
		{
			name:        "not-in notin (c,d)",
			selector:    "not-in notin (c,d)",
			mustContain: []string{"NOT EXISTS", "kine_id = kv.id", "name = ?", "IN (?,?)"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "not-in", "c", "d"},
		},
		{
			name:        "present",
			selector:    "present",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "present"},
		},
		{
			name:        "!missing",
			selector:    "!missing",
			mustContain: []string{"NOT EXISTS", "kine_id = kv.id", "name = ?"},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "missing"},
		},
		{
			name:        "gt>10",
			selector:    "gt>10",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?", "> ?", "LENGTH(", "REPLACE("},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "gt", 2, 2, "10"},
		},
		{
			name:        "lt<20",
			selector:    "lt<20",
			mustContain: []string{"EXISTS", "kine_id = kv.id", "name = ?", "< ?", "LENGTH(", "REPLACE("},
			mustNot:     []string{"HAVING COUNT(kine_id)", "kine_id NOT IN", "CAST(", "kine_name"},
			wantArgs:    []any{"existing", "lt", 2, 2, "20"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			where, args, err := renderLabelSelectorWhere("kv.id", "/registry/pods/%", tt.selector, []any{"existing"}, false)
			if err != nil {
				t.Fatalf("renderLabelSelectorWhere(%q) error: %v", tt.selector, err)
			}

			for _, want := range tt.mustContain {
				if !strings.Contains(where, want) {
					t.Fatalf("where %q does not contain %q", where, want)
				}
			}
			for _, ban := range tt.mustNot {
				if strings.Contains(where, ban) {
					t.Fatalf("where %q unexpectedly contains %q", where, ban)
				}
			}

			if !reflect.DeepEqual(args, tt.wantArgs) {
				t.Fatalf("args = %#v, want %#v", args, tt.wantArgs)
			}
		})
	}
}

func TestRenderLabelSelectorWhereEmptyInvalidAndNumbered(t *testing.T) {
	t.Run("empty selector is no-op", func(t *testing.T) {
		where, args, err := renderLabelSelectorWhere("id", "/registry/pods/%", "", []any{"existing"}, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if where != "" {
			t.Fatalf("where = %q, want empty", where)
		}
		if !reflect.DeepEqual(args, []any{"existing"}) {
			t.Fatalf("args = %#v, want %#v", args, []any{"existing"})
		}
	})

	t.Run("invalid selector returns error", func(t *testing.T) {
		_, _, err := renderLabelSelectorWhere("id", "/registry/pods/%", "broken in (", nil, false)
		if err == nil {
			t.Fatal("expected error for invalid selector")
		}
	})

	t.Run("numbered placeholders for multi-requirement selector", func(t *testing.T) {
		where, args, err := renderLabelSelectorWhere("id", "/registry/pods/%", "a=b,b=c", []any{"seed"}, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Contains(where, "?") {
			t.Fatalf("where still contains ? placeholders: %q", where)
		}
		for _, want := range []string{"$2", "$3", "$4", "$5"} {
			if !strings.Contains(where, want) {
				t.Fatalf("where %q does not contain %s", where, want)
			}
		}
		if strings.Contains(where, "$6") {
			t.Fatalf("where %q unexpectedly contains $6", where)
		}
		if len(args) != 5 {
			t.Fatalf("args len = %d, want 5; args = %#v", len(args), args)
		}
	})

	t.Run("LessThan <= 0 does not mutate caller spare capacity", func(t *testing.T) {
		buf := make([]any, 2, 8)
		buf[0] = "seed"
		buf[1] = "untouched"
		callerArgs := buf[:1]

		where, gotArgs, err := renderLabelSelectorWhere("id", "/registry/pods/%", "a=b,lt<0", callerArgs, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if where != " AND 1 = 0" {
			t.Fatalf("where = %q, want %q", where, " AND 1 = 0")
		}
		if buf[1] != "untouched" {
			t.Fatalf("caller spare capacity mutated: buf[1] = %#v, want %#v", buf[1], "untouched")
		}
		if !reflect.DeepEqual(gotArgs, []any{"seed"}) {
			t.Fatalf("args = %#v, want %#v", gotArgs, []any{"seed"})
		}
	})
}

func TestRenderFieldSelectorWhere(t *testing.T) {
	selectorLookupSQL := "kine_id = kv.id AND kine_name LIKE ? AND name = ? AND value = ?"
	where, args, err := renderFieldSelectorWhere("kv.id", "/registry/pods/%", "metadata.name=pod-a,spec.nodeName!=node-a", []any{"existing"}, false, selectorLookupSQL)
	if err != nil {
		t.Fatalf("renderFieldSelectorWhere error: %v", err)
	}

	for _, want := range []string{"kine_id = kv.id", "kine_name LIKE ?", "name = ?", "value = ?", "NOT"} {
		if !strings.Contains(where, want) {
			t.Fatalf("where %q does not contain %q", where, want)
		}
	}

	wantArgs := []any{"existing", "/registry/pods/%", "metadata_name", "pod-a", "spec_nodeName", "node-a"}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("args = %#v, want %#v", args, wantArgs)
	}
}

func TestRenderFieldSelectorWhereEmptyAndInvalid(t *testing.T) {
	selectorLookupSQL := "kine_id = id AND kine_name LIKE ? AND name = ? AND value = ?"

	t.Run("empty selector is no-op", func(t *testing.T) {
		where, args, err := renderFieldSelectorWhere("id", "/registry/pods/%", "", []any{"existing"}, false, selectorLookupSQL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if where != "" {
			t.Fatalf("where = %q, want empty", where)
		}
		if !reflect.DeepEqual(args, []any{"existing"}) {
			t.Fatalf("args = %#v, want %#v", args, []any{"existing"})
		}
	})

	t.Run("invalid selector returns error", func(t *testing.T) {
		_, _, err := renderFieldSelectorWhere("id", "/registry/pods/%", "broken", nil, false, selectorLookupSQL)
		if err == nil {
			t.Fatal("expected error for invalid field selector")
		}
	})
}

func TestRenderSelectorsWhereErrors(t *testing.T) {
	selectorLookupSQL := "kine_id = id AND kine_name LIKE ? AND name = ? AND value = ?"

	t.Run("label parse error", func(t *testing.T) {
		_, _, err := renderSelectorsWhere("SELECT id FROM kine", "/registry/pods/", "broken in (", "metadata.name=pod", []any{"x"}, selectorLookupSQL)
		if err == nil {
			t.Fatal("expected label selector parse error")
		}
	})

	t.Run("field parse error", func(t *testing.T) {
		_, _, err := renderSelectorsWhere("SELECT id FROM kine", "/registry/pods/", "a=b", "broken", []any{"x"}, selectorLookupSQL)
		if err == nil {
			t.Fatal("expected field selector parse error")
		}
	})
}

func TestRenderLabelSelectorWhereNumericComparisonsSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE kine (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE kine_labels (kine_id INTEGER, kine_name TEXT, name TEXT, value TEXT)`,
		`INSERT INTO kine (id, name) VALUES (1, '/registry/pods/default/p1')`,
		`INSERT INTO kine (id, name) VALUES (2, '/registry/pods/default/p2')`,
		`INSERT INTO kine (id, name) VALUES (3, '/registry/pods/default/p3')`,
		`INSERT INTO kine (id, name) VALUES (4, '/registry/pods/default/p4')`,
		`INSERT INTO kine (id, name) VALUES (5, '/registry/pods/default/p5')`,
		`INSERT INTO kine (id, name) VALUES (6, '/registry/pods/default/p6')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (1, '/registry/pods/default/p1', 'gt', '9')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (2, '/registry/pods/default/p2', 'gt', '10')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (3, '/registry/pods/default/p3', 'gt', '11')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (4, '/registry/pods/default/p4', 'gt', '0011')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (5, '/registry/pods/default/p5', 'gt', 'abc')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (1, '/registry/pods/default/p1', 'lt', '0')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (2, '/registry/pods/default/p2', 'lt', '1')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (3, '/registry/pods/default/p3', 'lt', '2')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (4, '/registry/pods/default/p4', 'lt', '001')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (5, '/registry/pods/default/p5', 'lt', 'abc')`,
		`INSERT INTO kine_labels (kine_id, kine_name, name, value) VALUES (6, '/registry/pods/default/p6', 'lt', '000')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	run := func(selector string) []int64 {
		t.Helper()
		where, args, err := renderLabelSelectorWhere("k.id", "/registry/pods/%", selector, nil, false)
		if err != nil {
			t.Fatalf("renderLabelSelectorWhere(%q): %v", selector, err)
		}

		q := "SELECT k.id FROM kine k WHERE 1=1 " + where + " ORDER BY k.id"
		rows, err := db.Query(q, args...)
		if err != nil {
			t.Fatalf("query %q with args %#v: %v", q, args, err)
		}
		defer rows.Close()

		ids := []int64{}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan id: %v", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows err: %v", err)
		}
		return ids
	}

	if got := run("gt>10"); !reflect.DeepEqual(got, []int64{3, 4}) {
		t.Fatalf("gt>10 ids = %v, want %v", got, []int64{3, 4})
	}
	if got := run("lt<2"); !reflect.DeepEqual(got, []int64{1, 2, 4, 6}) {
		t.Fatalf("lt<2 ids = %v, want %v", got, []int64{1, 2, 4, 6})
	}
	if got := run("lt<0"); !reflect.DeepEqual(got, []int64{}) {
		t.Fatalf("lt<0 ids = %v, want %v", got, []int64{})
	}

	t.Run("GreaterThan negative threshold handling", func(t *testing.T) {
		if _, err := labels.NewRequirement("gt", selection.GreaterThan, []string{"-1"}); err == nil {
			t.Fatal("expected labels.NewRequirement to reject negative GreaterThan value")
		}

		if _, _, err := renderLabelSelectorWhere("k.id", "/registry/pods/%", "gt>-1", nil, false); err == nil {
			t.Fatal("expected renderLabelSelectorWhere to reject gt>-1 when labels.NewRequirement rejects it")
		}
	})
}

func TestReplaceParamsToNumbers(t *testing.T) {
	if got := replaceParamsToNumbers("a = ? AND b = ? OR c = ?", 0); got != "a = $1 AND b = $2 OR c = $3" {
		t.Fatalf("got %q", got)
	}
	if got := replaceParamsToNumbers("kine_name LIKE ? AND name = ?", 7); got != "kine_name LIKE $8 AND name = $9" {
		t.Fatalf("got %q", got)
	}
	if got := replaceParamsToNumbers("no placeholders", 12); got != "no placeholders" {
		t.Fatalf("got %q", got)
	}
}
