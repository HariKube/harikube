package generic

import (
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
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
