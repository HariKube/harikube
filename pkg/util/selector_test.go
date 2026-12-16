package util

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestEtcdKeyForGroupVersionKind_NilMappingReturnsError(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"}
	if _, err := etcdKeyForGroupVersionKind(gvk, "default", nil); err == nil {
		t.Fatal("expected error for nil mapping, got nil")
	}
}

func TestEtcdKeyForGroupVersionKind_CorePodNamespacedKey(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"}
	mapping := &meta.RESTMapping{
		Resource: schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"},
		Scope:    meta.RESTScopeNamespace,
	}
	key, err := etcdKeyForGroupVersionKind(gvk, "my-ns", mapping)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(key, "/registry/pods/") {
		t.Fatalf("expected key to contain registry pods prefix, got %q", key)
	}
	if !strings.Contains(key, "my-ns") {
		t.Fatalf("expected namespaced key to include namespace, got %q", key)
	}
}

func TestEtcdKeyForGroupVersionKind_AppsReplicaSetNamespacedKeyIncludesGroup(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "ReplicaSet"}
	mapping := &meta.RESTMapping{
		Resource: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"},
		Scope:    meta.RESTScopeNamespace,
	}
	key, err := etcdKeyForGroupVersionKind(gvk, "foo", mapping)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(key, "/registry/apps/") {
		t.Fatalf("expected key to include group segment '/registry/apps/', got %q", key)
	}
	if !strings.Contains(key, "foo") {
		t.Fatalf("expected namespaced key to include namespace, got %q", key)
	}
}

func TestEtcdKeyForGroupVersionKind_NamespaceIsRootScoped_NoNamespaceInKey(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Namespace"}
	mapping := &meta.RESTMapping{
		Resource: schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"},
		Scope:    meta.RESTScopeRoot,
	}
	key, err := etcdKeyForGroupVersionKind(gvk, "should-be-ignored", mapping)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(key, "/registry/namespaces/") {
		t.Fatalf("expected registry namespaces prefix in key, got %q", key)
	}
	if strings.Contains(key, "should-be-ignored") {
		t.Fatalf("expected root-scoped resource key to not include namespace, but it did: %q", key)
	}
}

// New tests to lock the desired RBAC etcd registry convention and object lookup
func TestGetResourceMappingByGVK_RBACClusterRole_UngroupedKey(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}
	registryPrefix, apiBase, namespaced := GetResourceMappingByGVK(gvk)
	if registryPrefix != "/registry/clusterroles/" {
		t.Fatalf("expected ungrouped registry prefix '/registry/clusterroles/', got %q (apiBase=%q)", registryPrefix, apiBase)
	}
	if namespaced {
		t.Fatalf("expected ClusterRole to be cluster-scoped (namespaced=false), got namespaced=%v", namespaced)
	}
}

func TestGetResourceMappingByGVK_RBACClusterRoleBinding_UngroupedKey(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}
	registryPrefix, apiBase, namespaced := GetResourceMappingByGVK(gvk)
	if registryPrefix != "/registry/clusterrolebindings/" {
		t.Fatalf("expected ungrouped registry prefix '/registry/clusterrolebindings/', got %q (apiBase=%q)", registryPrefix, apiBase)
	}
	if namespaced {
		t.Fatalf("expected ClusterRoleBinding to be cluster-scoped (namespaced=false), got namespaced=%v", namespaced)
	}
}

func TestGetObjectByKey_ClusterRoleAndBindingKeysResolveToRBACObjects(t *testing.T) {
	obj := GetObjectByKey("/registry/clusterroles/foo")
	if _, ok := obj.(*rbacv1.ClusterRole); !ok {
		t.Fatalf("expected GetObjectByKey to return *rbacv1.ClusterRole for /registry/clusterroles/ key, got %T", obj)
	}

	obj = GetObjectByKey("/registry/clusterrolebindings/bar")
	if _, ok := obj.(*rbacv1.ClusterRoleBinding); !ok {
		t.Fatalf("expected GetObjectByKey to return *rbacv1.ClusterRoleBinding for /registry/clusterrolebindings/ key, got %T", obj)
	}
}

func TestGetFieldsSetByObject_CRDCustomFieldsExtracted(t *testing.T) {
	key := "v1.example.com/widgets"
	getCustomResourceDefs().Set(key, []string{"spec.replicas", "spec.config.mode"})
	t.Cleanup(func() { getCustomResourceDefs().Del(key) })

	obj := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "example.com/v1", Kind: "Widget"},
		ObjectMeta: metav1.ObjectMeta{Name: "w1", Namespace: "ns1"},
	}
	value := []byte(`{"spec":{"replicas":3,"config":{"mode":"fast"}}}`)

	fs := GetFieldsSetByObject(obj, value)

	expected := map[string]string{
		"metadata.name":      "w1",
		"metadata.namespace": "ns1",
		"spec.replicas":      "3",
		"spec.config.mode":   "fast",
	}
	if len(fs) != len(expected) {
		t.Fatalf("expected %d fields, got %d: %v", len(expected), len(fs), fs)
	}
	for k, v := range expected {
		if fs[k] != v {
			t.Fatalf("expected fs[%q]=%q, got %q (full set: %v)", k, v, fs[k], fs)
		}
	}
}

func TestGetFieldsSetByObject_CRDMissingCustomFieldOmitted(t *testing.T) {
	key := "v1.example.com/widgets"
	getCustomResourceDefs().Set(key, []string{"spec.replicas", "spec.missing.path"})
	t.Cleanup(func() { getCustomResourceDefs().Del(key) })

	obj := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "example.com/v1", Kind: "Widget"},
		ObjectMeta: metav1.ObjectMeta{Name: "w1", Namespace: "ns1"},
	}
	value := []byte(`{"spec":{"replicas":5}}`)

	fs := GetFieldsSetByObject(obj, value)

	if _, ok := fs["spec.missing.path"]; ok {
		t.Fatalf("expected spec.missing.path to be absent, got %q", fs["spec.missing.path"])
	}
	if fs["spec.replicas"] != "5" {
		t.Fatalf("expected spec.replicas=5, got %q", fs["spec.replicas"])
	}
	if fs["metadata.name"] != "w1" || fs["metadata.namespace"] != "ns1" {
		t.Fatalf("expected metadata fields present, got %v", fs)
	}
}

func TestGetFieldsSetByObject_CRDNoRegisteredCustomFields(t *testing.T) {
	obj := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "example.com/v1", Kind: "Unregistered"},
		ObjectMeta: metav1.ObjectMeta{Name: "u1", Namespace: "ns1"},
	}

	fs := GetFieldsSetByObject(obj, []byte(`{"spec":{"foo":"bar"}}`))

	if len(fs) != 2 {
		t.Fatalf("expected only 2 metadata fields, got %v", fs)
	}
	if fs["metadata.name"] != "u1" || fs["metadata.namespace"] != "ns1" {
		t.Fatalf("expected metadata fields, got %v", fs)
	}
}

func TestGetFieldsSetByObject_TypedPodUnaffected(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "ns1"},
		Spec:       corev1.PodSpec{NodeName: "node-a"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	fs := GetFieldsSetByObject(pod, nil)

	expected := map[string]string{
		"metadata.name":            "p1",
		"metadata.namespace":       "ns1",
		"spec.nodeName":            "node-a",
		"spec.restartPolicy":       "",
		"spec.schedulerName":       "",
		"spec.serviceAccountName":  "",
		"spec.hostNetwork":         "false",
		"status.phase":             "Running",
		"status.podIP":             "",
		"status.nominatedNodeName": "",
	}
	if len(fs) != len(expected) {
		t.Fatalf("expected %d fields, got %d: %v", len(expected), len(fs), fs)
	}
	for k, v := range expected {
		if fs[k] != v {
			t.Fatalf("expected fs[%q]=%q, got %q", k, v, fs[k])
		}
	}
}

func TestGetFieldsSetByObject_PartialObjectMetadataCoreAPIVersion(t *testing.T) {
	obj := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "ns1"},
	}

	fs := GetFieldsSetByObject(obj, []byte(`{"data":{"a":"b"}}`))

	if len(fs) != 2 {
		t.Fatalf("expected only metadata fields, got %v", fs)
	}
	if fs["metadata.name"] != "c1" || fs["metadata.namespace"] != "ns1" {
		t.Fatalf("expected metadata fields, got %v", fs)
	}
}
