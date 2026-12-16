package util

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/alphadose/haxmap"
	goplural "github.com/gertd/go-pluralize"
	jsoniter "github.com/json-iterator/go"
	"github.com/sirupsen/logrus"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

var (
	customResourceDefsFile  = "./db/crds.json"
	customResourceDefsMutex = sync.Mutex{}
	customResourceDefs      = haxmap.New[string, []string]()
	customResourceKinds     = atomic.Pointer[[]string]{}
	customResourceDefsOnce  sync.Once
	pluralize               = goplural.NewClient()
	jsoniterUseNumber       = jsoniter.Config{UseNumber: true}.Froze()
)

func init() {
	if crfd := os.Getenv("CUSTOM_RESOURCE_DEFINITION_METADATA_FILE"); crfd != "" {
		customResourceDefsFile = crfd
	}
}

func getCustomResourceDefs() *haxmap.Map[string, []string] {
	customResourceDefsOnce.Do(func() {
		if err := os.MkdirAll(filepath.Dir(customResourceDefsFile), 0700); err != nil {
			logrus.Fatalf("Directory creation failed: %v", err)
		}

		jsonData, err := os.ReadFile(customResourceDefsFile)
		if err != nil {
			if os.IsNotExist(err) {
				return
			}

			logrus.Fatalf("Custom resource definition file read failed: %v", err)
		}

		crds := map[string][]string{}
		if err := json.Unmarshal(jsonData, &crds); err != nil {
			logrus.Fatalf("Custom resource definition file unmarshal failed: %v", err)
		}

		for k, v := range crds {
			customResourceDefs.Set(k, v)
		}
	})

	return customResourceDefs
}

func GetCustomResourceDefinitions() []string {
	kinds := customResourceKinds.Load()
	if kinds == nil {
		kinds = &[]string{}
		for k := range getCustomResourceDefs().Keys() {
			n := append(*kinds, k)
			kinds = &n
		}

		customResourceKinds.CompareAndSwap(nil, kinds)
	}

	return *kinds
}

//nolint:revive
func RegisterCustomResourceDefinition(rawDef []byte) error {
	def := map[string]any{}
	err := jsoniter.Unmarshal(rawDef, &def)
	if err != nil {
		return err
	}

	cm := func(a any) map[string]any {
		if a == nil {
			return map[string]any{}
		}
		return a.(map[string]any)
	}
	cs := func(a any) []any {
		if a == nil {
			return []any{}
		}
		return a.([]any)
	}

	group := cm(def["spec"])["group"]
	plural := cm(cm(def["spec"])["names"])["plural"]
	selectableFields := []string{}
	for _, f := range cs(cm(def["spec"])["selectableFields"]) {
		selectableFields = append(selectableFields, strings.TrimPrefix(cm(f)["jsonPath"].(string), "."))
	}

	lockOnce := sync.Once{}

	stored := false
	for _, v := range cs(cm(def["spec"])["versions"]) {
		versionSelectableFields := make([]string, len(selectableFields))
		copy(versionSelectableFields, selectableFields)

		for _, f := range cs(cm(v)["selectableFields"]) {
			versionSelectableFields = append(versionSelectableFields, strings.TrimPrefix(cm(f)["jsonPath"].(string), "."))
		}

		if len(versionSelectableFields) == 0 {
			continue
		}

		unlock := false
		lockOnce.Do(func() {
			unlock = true
			customResourceDefsMutex.Lock()
		})
		if unlock {
			defer customResourceDefsMutex.Unlock()
		}

		getCustomResourceDefs().Set(fmt.Sprintf("%s.%s/%s", cm(v)["name"].(string), group, plural.(string)), versionSelectableFields)
		stored = true
	}
	if !stored {
		return nil
	}

	kinds := []string{}
	crds := map[string][]string{}
	for k, v := range getCustomResourceDefs().Iterator() {
		kinds = append(kinds, k)
		crds[k] = v
	}

	customResourceKinds.Store(&kinds)

	var jsonData []byte
	if jsonData, err = jsoniter.Marshal(crds); err != nil {
		return err
	}

	if err := os.WriteFile(customResourceDefsFile, jsonData, 0600); err != nil {
		return err
	}

	return nil
}

func GetObjectByKey(key string) runtime.Object {
	switch {
	case strings.HasPrefix(key, "/registry/pods/"):
		return &corev1.Pod{}
	case strings.HasPrefix(key, "/registry/events/"):
		return &corev1.Event{}
	case strings.HasPrefix(key, "/registry/secrets/"):
		return &corev1.Secret{}
	case strings.HasPrefix(key, "/registry/namespaces/"):
		return &corev1.Namespace{}
	case strings.HasPrefix(key, "/registry/replicasets/"):
		return &appsv1.ReplicaSet{}
	case strings.HasPrefix(key, "/registry/replicationcontrollers/"):
		return &corev1.ReplicationController{}
	case strings.HasPrefix(key, "/registry/jobs/"):
		return &batchv1.Job{}
	case strings.HasPrefix(key, "/registry/minions/"):
		return &corev1.Node{}
	case strings.HasPrefix(key, "/registry/certificatesigningrequests/"):
		return &certv1.CertificateSigningRequest{}
	case strings.HasPrefix(key, "/registry/clusterroles/"):
		return &rbacv1.ClusterRole{}
	case strings.HasPrefix(key, "/registry/clusterrolebindings/"):
		return &rbacv1.ClusterRoleBinding{}
	default:
		return &metav1.PartialObjectMetadata{}
	}
}

func GetResourceMappingByGVK(gvk schema.GroupVersionKind) (registryPrefix, apiBasePath string, namespaced bool) {
	switch {
	case gvk.Group == "" && gvk.Kind == "Pod":
		return "/registry/pods/", "/api/v1/namespaces/{namespace}/pods", true
	case gvk.Group == "" && gvk.Kind == "Event":
		return "/registry/events/", "/api/v1/namespaces/{namespace}/events", true
	case gvk.Group == "" && gvk.Kind == "Secret":
		return "/registry/secrets/", "/api/v1/namespaces/{namespace}/secrets", true
	case gvk.Group == "" && gvk.Kind == "Namespace":
		return "/registry/namespaces/", "/api/v1/namespaces", false
	case gvk.Group == "apps" && gvk.Kind == "ReplicaSet":
		return "/registry/replicasets/", "/apis/apps/v1/namespaces/{namespace}/replicasets", true
	case gvk.Group == "" && gvk.Kind == "ReplicationController":
		return "/registry/replicationcontrollers/", "/api/v1/namespaces/{namespace}/replicationcontrollers", true
	case gvk.Group == "batch" && gvk.Kind == "Job":
		return "/registry/jobs/", "/apis/batch/v1/namespaces/{namespace}/jobs", true
	case gvk.Group == "" && gvk.Kind == "Node":
		// historically referred to as "minions" in the etcd registry
		return "/registry/minions/", "/api/v1/nodes", false
	case gvk.Group == "certificates.k8s.io" && gvk.Kind == "CertificateSigningRequest":
		return "/registry/certificatesigningrequests/", "/apis/certificates.k8s.io/v1/certificatesigningrequests", false
	// grouped cluster-scoped exceptions (e.g., RBAC cluster-scoped kinds)
	case gvk.Group == "rbac.authorization.k8s.io" && gvk.Kind == "ClusterRole":
		// ClusterRoles are stored under the ungrouped registry prefix
		return "/registry/clusterroles/", "/apis/rbac.authorization.k8s.io/v1/clusterroles", false
	case gvk.Group == "rbac.authorization.k8s.io" && gvk.Kind == "ClusterRoleBinding":
		// ClusterRoleBindings are stored under the ungrouped registry prefix
		return "/registry/clusterrolebindings/", "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings", false
	default:
		// best-effort fallback to handle other kinds (CRDs, etc.)
		plural := pluralize.Plural(strings.ToLower(gvk.Kind))
		if gvk.Group == "" {
			return "/registry/" + plural + "/", "/api/" + gvk.Version + "/namespaces/{namespace}/" + plural, true
		}
		// default for grouped resources is namespaced unless explicitly handled above
		return "/registry/" + gvk.Group + "/" + plural + "/", "/apis/" + gvk.Group + "/" + gvk.Version + "/namespaces/{namespace}/" + plural, true
	}
}

func etcdKeyForGroupVersionKind(gvk schema.GroupVersionKind, namespace string, mapping *meta.RESTMapping) (string, error) {
	if mapping == nil {
		return "", errors.New("nil mapping")
	}

	resource := mapping.Resource.Resource
	if resource == "" {
		return "", errors.New("mapping missing resource")
	}

	key := "/registry/"
	if mapping.Resource.Group != "" {
		// non-core resources include the group segment
		key += mapping.Resource.Group + "/" + resource + "/"
	} else {
		// core resources omit the group segment
		key += resource + "/"
	}

	// include namespace for namespaced resources
	if mapping.Scope == meta.RESTScopeNamespace {
		if namespace != "" {
			key += namespace + "/"
		}
	}

	return key, nil
}

func GetUIDByObject(obj runtime.Object) (uid types.UID) {
	switch obj := obj.(type) {
	case *corev1.Pod:
		uid = obj.UID
	case *corev1.Event:
		uid = obj.UID
	case *corev1.Secret:
		uid = obj.UID
	case *corev1.Namespace:
		uid = obj.UID
	case *appsv1.ReplicaSet:
		uid = obj.UID
	case *corev1.ReplicationController:
		uid = obj.UID
	case *batchv1.Job:
		uid = obj.UID
	case *corev1.Node:
		uid = obj.UID
	case *certv1.CertificateSigningRequest:
		uid = obj.UID
	case *metav1.PartialObjectMetadata:
		uid = obj.UID
	}

	return uid
}

func GetResourceVersionByObject(obj runtime.Object) (rv string) {
	switch obj := obj.(type) {
	case *corev1.Pod:
		rv = obj.ResourceVersion
	case *corev1.Event:
		rv = obj.ResourceVersion
	case *corev1.Secret:
		rv = obj.ResourceVersion
	case *corev1.Namespace:
		rv = obj.ResourceVersion
	case *appsv1.ReplicaSet:
		rv = obj.ResourceVersion
	case *corev1.ReplicationController:
		rv = obj.ResourceVersion
	case *batchv1.Job:
		rv = obj.ResourceVersion
	case *corev1.Node:
		rv = obj.ResourceVersion
	case *certv1.CertificateSigningRequest:
		rv = obj.ResourceVersion
	case *metav1.PartialObjectMetadata:
		rv = obj.ResourceVersion
	}

	return rv
}

func GetFinalizersByObject(obj runtime.Object) (finalizers []string) {
	switch obj := obj.(type) {
	case *corev1.Pod:
		finalizers = obj.Finalizers
	case *corev1.Event:
		finalizers = obj.Finalizers
	case *corev1.Secret:
		finalizers = obj.Finalizers
	case *corev1.Namespace:
		finalizers = obj.Finalizers
	case *appsv1.ReplicaSet:
		finalizers = obj.Finalizers
	case *corev1.ReplicationController:
		finalizers = obj.Finalizers
	case *batchv1.Job:
		finalizers = obj.Finalizers
	case *corev1.Node:
		finalizers = obj.Finalizers
	case *certv1.CertificateSigningRequest:
		finalizers = obj.Finalizers
	case *metav1.PartialObjectMetadata:
		finalizers = obj.Finalizers
	default:
		finalizers = nil
	}

	return finalizers
}

func GetOwnersByObject(obj runtime.Object) []metav1.OwnerReference {
	switch obj := obj.(type) {
	case *corev1.Pod:
		return obj.OwnerReferences
	case *corev1.Event:
		return obj.OwnerReferences
	case *corev1.Secret:
		return obj.OwnerReferences
	case *corev1.Namespace:
		return obj.OwnerReferences
	case *appsv1.ReplicaSet:
		return obj.OwnerReferences
	case *corev1.ReplicationController:
		return obj.OwnerReferences
	case *batchv1.Job:
		return obj.OwnerReferences
	case *corev1.Node:
		return obj.OwnerReferences
	case *certv1.CertificateSigningRequest:
		return obj.OwnerReferences
	case *metav1.PartialObjectMetadata:
		return obj.OwnerReferences
	default:
		return []metav1.OwnerReference{}
	}
}

func GetLabelsSetByObject(obj runtime.Object) (ls labels.Set) {
	switch obj := obj.(type) {
	case *corev1.Pod:
		ls = labels.Set(obj.Labels)
	case *corev1.Event:
		ls = labels.Set(obj.Labels)
	case *corev1.Secret:
		ls = labels.Set(obj.Labels)
	case *corev1.Namespace:
		ls = labels.Set(obj.Labels)
	case *appsv1.ReplicaSet:
		ls = labels.Set(obj.Labels)
	case *corev1.ReplicationController:
		ls = labels.Set(obj.Labels)
	case *batchv1.Job:
		ls = labels.Set(obj.Labels)
	case *corev1.Node:
		ls = labels.Set(obj.Labels)
	case *certv1.CertificateSigningRequest:
		ls = labels.Set(obj.Labels)
	case *metav1.PartialObjectMetadata:
		ls = labels.Set(obj.Labels)
	default:
		ls = labels.Set{}
	}

	return ls
}

func GetFieldsSetByObject(obj runtime.Object, value []byte) (fs fields.Set) {
	switch obj := obj.(type) {
	case *corev1.Pod:
		fs = fields.Set{
			"metadata.name":            obj.Name,
			"metadata.namespace":       obj.Namespace,
			"spec.nodeName":            obj.Spec.NodeName,
			"spec.restartPolicy":       string(obj.Spec.RestartPolicy),
			"spec.schedulerName":       obj.Spec.SchedulerName,
			"spec.serviceAccountName":  obj.Spec.ServiceAccountName,
			"spec.hostNetwork":         fmt.Sprintf("%v", obj.Spec.HostNetwork),
			"status.phase":             string(obj.Status.Phase),
			"status.podIP":             obj.Status.PodIP,
			"status.nominatedNodeName": obj.Status.NominatedNodeName,
		}
	case *corev1.Event:
		fs = fields.Set{
			"metadata.name":                  obj.Name,
			"metadata.namespace":             obj.Namespace,
			"involvedObject.kind":            obj.InvolvedObject.Kind,
			"involvedObject.namespace":       obj.InvolvedObject.Namespace,
			"involvedObject.name":            obj.InvolvedObject.Name,
			"involvedObject.uid":             string(obj.InvolvedObject.UID),
			"involvedObject.apiVersion":      obj.InvolvedObject.APIVersion,
			"involvedObject.resourceVersion": obj.InvolvedObject.ResourceVersion,
			"involvedObject.fieldPath":       obj.InvolvedObject.FieldPath,
			"reason":                         obj.Reason,
			"reportingComponent":             obj.ReportingController,
			"source":                         obj.ReportingController,
			"type":                           obj.Type,
		}
	case *corev1.Secret:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"type":               string(obj.Type),
		}
	case *corev1.Namespace:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"status.phase":       string(obj.Status.Phase),
		}
	case *appsv1.ReplicaSet:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"status.replicas":    fmt.Sprintf("%d", obj.Status.Replicas),
		}
	case *corev1.ReplicationController:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"status.replicas":    fmt.Sprintf("%d", obj.Status.Replicas),
		}
	case *batchv1.Job:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"status.successful":  fmt.Sprintf("%d", obj.Status.Succeeded),
		}
	case *corev1.Node:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"spec.unschedulable": fmt.Sprintf("%v", obj.Spec.Unschedulable),
		}
	case *certv1.CertificateSigningRequest:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
			"spec.signerName":    obj.Spec.SignerName,
		}
	case *metav1.PartialObjectMetadata:
		fs = fields.Set{
			"metadata.name":      obj.Name,
			"metadata.namespace": obj.Namespace,
		}

		if obj.Name != "" && strings.Contains(obj.APIVersion, "/") {
			apiVer := strings.Split(obj.APIVersion, "/")
			if customFields, ok := getCustomResourceDefs().Get(fmt.Sprintf("%s.%s/%s", apiVer[1], apiVer[0], pluralize.Plural(strings.ToLower(obj.Kind)))); ok {
				var m map[string]interface{}
				if err := jsoniterUseNumber.Unmarshal(value, &m); err != nil {
					return fs
				}

				for _, field := range customFields {
					var cur interface{} = m
					found := true
					for _, seg := range strings.Split(field, ".") {
						node, ok := cur.(map[string]interface{})
						if !ok {
							found = false
							break
						}
						cur, ok = node[seg]
						if !ok {
							found = false
							break
						}
					}
					if found {
						fs[field] = fmt.Sprintf("%v", cur)
					}
				}
			}
		}
	default:
		fs = fields.Set{}
	}

	return fs
}
