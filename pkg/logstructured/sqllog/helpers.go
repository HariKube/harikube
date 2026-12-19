package sqllog

import (
	gojson "encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	cache "github.com/Code-Hex/go-generics-cache"
	jsoniter "github.com/json-iterator/go"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
)

var (
	labelSelectorCache = cache.New(cache.AsFIFO[string, labels.Selector]())
	fieldSelectorCache = cache.New(cache.AsFIFO[string, fields.Selector]())
	jsoniterUseNumber  = jsoniter.Config{UseNumber: true}.Froze()
)

func mapGet(m map[string]interface{}, path ...string) (interface{}, bool) {
	var cur interface{} = m
	for _, seg := range path {
		node, ok := cur.(map[string]interface{})
		if !ok {
			return nil, false
		}
		cur, ok = node[seg]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func mapGetString(m map[string]interface{}, path ...string) string {
	if v, ok := mapGet(m, path...); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func mapGetBool(m map[string]interface{}, path ...string) string {
	if v, ok := mapGet(m, path...); ok {
		if b, ok := v.(bool); ok {
			return fmt.Sprintf("%v", b)
		}
	}
	return "false"
}

func mapGetInt(m map[string]interface{}, path ...string) string {
	if v, ok := mapGet(m, path...); ok {
		if n, ok := v.(gojson.Number); ok {
			if i, err := n.Int64(); err == nil {
				return strconv.FormatInt(i, 10)
			}
			if f, err := n.Float64(); err == nil {
				return strconv.FormatInt(int64(f), 10)
			}
		}
	}
	return "0"
}

func mapGetMap(m map[string]interface{}, path ...string) map[string]interface{} {
	if v, ok := mapGet(m, path...); ok {
		if mm, ok := v.(map[string]interface{}); ok {
			return mm
		}
	}
	return nil
}

func labelsSetFromMap(m map[string]interface{}) labels.Set {
	set := labels.Set{}
	if lm := mapGetMap(m, "metadata", "labels"); lm != nil {
		set = make(labels.Set, len(lm))
		for k, v := range lm {
			if s, ok := v.(string); ok {
				set[k] = s
			}
		}
	}
	return set
}

func fieldsSetFromMap(key string, m map[string]interface{}, raw []byte) fields.Set {
	apiVersion := mapGetString(m, "apiVersion")
	kind := mapGetString(m, "kind")
	name := mapGetString(m, "metadata", "name")
	namespace := mapGetString(m, "metadata", "namespace")
	uid := types.UID(mapGetString(m, "metadata", "uid"))
	resourceVersion := mapGetString(m, "metadata", "resourceVersion")

	switch {
	case strings.HasPrefix(key, "/registry/pods/"):
		return fields.Set{
			"metadata.name":            name,
			"metadata.namespace":       namespace,
			"spec.nodeName":            mapGetString(m, "spec", "nodeName"),
			"spec.restartPolicy":       mapGetString(m, "spec", "restartPolicy"),
			"spec.schedulerName":       mapGetString(m, "spec", "schedulerName"),
			"spec.serviceAccountName":  mapGetString(m, "spec", "serviceAccountName"),
			"spec.hostNetwork":         mapGetBool(m, "spec", "hostNetwork"),
			"status.phase":             mapGetString(m, "status", "phase"),
			"status.podIP":             mapGetString(m, "status", "podIP"),
			"status.nominatedNodeName": mapGetString(m, "status", "nominatedNodeName"),
		}
	case strings.HasPrefix(key, "/registry/events/"):
		return fields.Set{
			"metadata.name":                  name,
			"metadata.namespace":             namespace,
			"involvedObject.kind":            mapGetString(m, "involvedObject", "kind"),
			"involvedObject.namespace":       mapGetString(m, "involvedObject", "namespace"),
			"involvedObject.name":            mapGetString(m, "involvedObject", "name"),
			"involvedObject.uid":             mapGetString(m, "involvedObject", "uid"),
			"involvedObject.apiVersion":      mapGetString(m, "involvedObject", "apiVersion"),
			"involvedObject.resourceVersion": mapGetString(m, "involvedObject", "resourceVersion"),
			"involvedObject.fieldPath":       mapGetString(m, "involvedObject", "fieldPath"),
			"reason":                         mapGetString(m, "reason"),
			"reportingComponent":             mapGetString(m, "reportingComponent"),
			"source":                         mapGetString(m, "reportingComponent"),
			"type":                           mapGetString(m, "type"),
		}
	case strings.HasPrefix(key, "/registry/secrets/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"type":               mapGetString(m, "type"),
		}
	case strings.HasPrefix(key, "/registry/namespaces/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.phase":       mapGetString(m, "status", "phase"),
		}
	case strings.HasPrefix(key, "/registry/replicasets/"), strings.HasPrefix(key, "/registry/replicationcontrollers/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.replicas":    mapGetInt(m, "status", "replicas"),
		}
	case strings.HasPrefix(key, "/registry/jobs/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.successful":  mapGetInt(m, "status", "succeeded"),
		}
	case strings.HasPrefix(key, "/registry/minions/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"spec.unschedulable": mapGetBool(m, "spec", "unschedulable"),
		}
	case strings.HasPrefix(key, "/registry/certificatesigningrequests/"):
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"spec.signerName":    mapGetString(m, "spec", "signerName"),
		}
	case strings.HasPrefix(key, "/registry/clusterroles/"), strings.HasPrefix(key, "/registry/clusterrolebindings/"):
		return fields.Set{}
	default:
		if name != "" && strings.Contains(apiVersion, "/") {
			obj := &metav1.PartialObjectMetadata{
				TypeMeta: metav1.TypeMeta{
					APIVersion: apiVersion,
					Kind:       kind,
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					Namespace:       namespace,
					UID:             uid,
					ResourceVersion: resourceVersion,
				},
			}
			return util.GetFieldsSetByObject(obj, raw)
		}
		return fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
		}
	}
}

func filterEventBySelectors(kv *server.KeyValue, labelSelector, fieldSelector string) bool {
	if kv == nil || len(kv.Value) == 0 || (labelSelector == "" && fieldSelector == "") {
		return true
	}

	m := map[string]interface{}{}
	if err := jsoniterUseNumber.Unmarshal(kv.Value, &m); err != nil {
		return true
	}

	labelsMatch := true
	if labelSelector != "" {
		ls, ok := labelSelectorCache.Get(labelSelector)
		if !ok {
			parsed, err := labels.Parse(labelSelector)
			if err != nil {
				ls = labels.Everything()
			} else {
				ls = parsed
			}
			labelSelectorCache.Set(labelSelector, ls, cache.WithExpiration(time.Hour))
		}

		if ls != nil && !ls.Empty() {
			labelsMatch = ls.Matches(labelsSetFromMap(m))
		}
	}
	if !labelsMatch {
		return false
	}

	fieldsMatch := true
	if fieldSelector != "" {
		fs, ok := fieldSelectorCache.Get(fieldSelector)
		if !ok {
			parsed, err := fields.ParseSelector(fieldSelector)
			if err != nil {
				fs = fields.Everything()
			} else {
				fs = parsed
			}
			fieldSelectorCache.Set(fieldSelector, fs, cache.WithExpiration(time.Hour))
		}

		if fs != nil && !fs.Empty() {
			fields := fieldsSetFromMap(kv.Key, m, kv.Value)
			reqs := fs.Requirements()

			matches := 0
			for _, req := range reqs {
				value := fields[req.Field]
				switch req.Operator {
				case selection.DoubleEquals, selection.Equals:
					if strings.Contains(value, req.Value) {
						matches++
					}
				case selection.NotEquals:
					if !strings.Contains(value, req.Value) {
						matches++
					}
				}
			}

			fieldsMatch = len(reqs) == matches
		}
	}

	return fieldsMatch
}
