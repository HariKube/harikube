package generic

import (
	"fmt"
	"strconv"
	"strings"

	gojson "encoding/json"

	jsoniter "github.com/json-iterator/go"

	"github.com/k3s-io/kine/pkg/util"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured/unstructuredscheme"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/json"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
)

const (
	labelNormalizedValueExpr = "CASE WHEN REPLACE(LTRIM(REPLACE(value, '0', ' ')), ' ', '0') = '' THEN '0' ELSE REPLACE(LTRIM(REPLACE(value, '0', ' ')), ' ', '0') END"
	labelNumericValidGuard   = " AND value <> '' AND REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(value, '0', ''), '1', ''), '2', ''), '3', ''), '4', ''), '5', ''), '6', ''), '7', ''), '8', ''), '9', '') = '' AND (LENGTH(" + labelNormalizedValueExpr + ") < 19 OR (LENGTH(" + labelNormalizedValueExpr + ") = 19 AND " + labelNormalizedValueExpr + " <= '9223372036854775807'))"
	labelGreaterThanPredSQL  = labelNumericValidGuard + " AND (LENGTH(" + labelNormalizedValueExpr + ") > ? OR (LENGTH(" + labelNormalizedValueExpr + ") = ? AND " + labelNormalizedValueExpr + " > ?))"
	labelLessThanPredSQL     = labelNumericValidGuard + " AND (LENGTH(" + labelNormalizedValueExpr + ") < ? OR (LENGTH(" + labelNormalizedValueExpr + ") = ? AND " + labelNormalizedValueExpr + " < ?))"
)

var (
	jsoniterUseNumber   = jsoniter.Config{UseNumber: true}.Froze()
	unstructuredDecoder = json.NewSerializerWithOptions(
		json.DefaultMetaFactory,
		unstructuredscheme.NewUnstructuredCreator(),
		unstructuredscheme.NewUnstructuredObjectTyper(),
		json.SerializerOptions{Yaml: true, Pretty: false, Strict: false},
	)

	fieldsSelect = ` AND %s IN (
		SELECT kine_id
		FROM kine_fields
		WHERE kine_name LIKE ? AND (%s)
		GROUP BY kine_id
	)
	`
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

func decodeObject(key string, value []byte) (runtime.Object, types.UID, map[string]string, fields.Set, []metav1.OwnerReference, []string, error) {
	m := map[string]interface{}{}
	if len(value) > 0 {
		if err := jsoniterUseNumber.Unmarshal(value, &m); err != nil {
			return nil, "", nil, nil, nil, nil, err
		}
	}

	apiVersion := mapGetString(m, "apiVersion")
	kind := mapGetString(m, "kind")
	name := mapGetString(m, "metadata", "name")
	namespace := mapGetString(m, "metadata", "namespace")
	uid := types.UID(mapGetString(m, "metadata", "uid"))
	resourceVersion := mapGetString(m, "metadata", "resourceVersion")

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

	// ClusterRole/ClusterRoleBinding decode into rbacv1 types that the
	// util.Get*ByObject family does not special-case: golden parity
	// requires zero/default outputs for these prefixes.
	if strings.HasPrefix(key, "/registry/clusterroles/") || strings.HasPrefix(key, "/registry/clusterrolebindings/") {
		return obj, "", labels.Set{}, fields.Set{}, []metav1.OwnerReference{}, nil, nil
	}

	var lbls map[string]string
	if lm := mapGetMap(m, "metadata", "labels"); lm != nil {
		lbls = make(map[string]string, len(lm))
		for k, v := range lm {
			if s, ok := v.(string); ok {
				lbls[k] = s
			}
		}
	}

	var owners []metav1.OwnerReference
	if ors, ok := mapGet(m, "metadata", "ownerReferences"); ok {
		if list, ok := ors.([]interface{}); ok {
			for _, o := range list {
				om, ok := o.(map[string]interface{})
				if !ok {
					continue
				}
				ref := metav1.OwnerReference{
					APIVersion: mapGetString(om, "apiVersion"),
					Kind:       mapGetString(om, "kind"),
					Name:       mapGetString(om, "name"),
					UID:        types.UID(mapGetString(om, "uid")),
				}
				if v, ok := om["controller"].(bool); ok {
					ref.Controller = &v
				}
				if v, ok := om["blockOwnerDeletion"].(bool); ok {
					ref.BlockOwnerDeletion = &v
				}
				owners = append(owners, ref)
			}
		}
	}

	var finalizers []string
	if fin, ok := mapGet(m, "metadata", "finalizers"); ok {
		if list, ok := fin.([]interface{}); ok {
			for _, f := range list {
				if s, ok := f.(string); ok {
					finalizers = append(finalizers, s)
				}
			}
		}
	}

	var fs fields.Set
	switch {
	case strings.HasPrefix(key, "/registry/pods/"):
		fs = fields.Set{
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
		fs = fields.Set{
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
			// Parity quirk: both reportingComponent and source map from
			// the typed ReportingController field (JSON: reportingComponent).
			"reportingComponent": mapGetString(m, "reportingComponent"),
			"source":             mapGetString(m, "reportingComponent"),
			"type":               mapGetString(m, "type"),
		}
	case strings.HasPrefix(key, "/registry/secrets/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"type":               mapGetString(m, "type"),
		}
	case strings.HasPrefix(key, "/registry/namespaces/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.phase":       mapGetString(m, "status", "phase"),
		}
	case strings.HasPrefix(key, "/registry/replicasets/"), strings.HasPrefix(key, "/registry/replicationcontrollers/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.replicas":    mapGetInt(m, "status", "replicas"),
		}
	case strings.HasPrefix(key, "/registry/jobs/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"status.successful":  mapGetInt(m, "status", "succeeded"),
		}
	case strings.HasPrefix(key, "/registry/minions/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"spec.unschedulable": mapGetBool(m, "spec", "unschedulable"),
		}
	case strings.HasPrefix(key, "/registry/certificatesigningrequests/"):
		fs = fields.Set{
			"metadata.name":      name,
			"metadata.namespace": namespace,
			"spec.signerName":    mapGetString(m, "spec", "signerName"),
		}
	default:
		if name != "" && strings.Contains(apiVersion, "/") {
			// CRD custom-fields path: util.getCustomResourceDefs is
			// unexported, so delegate this single non-hot path to
			// util.GetFieldsSetByObject for exact parity.
			fs = util.GetFieldsSetByObject(obj, value)
		} else {
			fs = fields.Set{
				"metadata.name":      name,
				"metadata.namespace": namespace,
			}
		}
	}

	return obj, uid, lbls, fs, owners, finalizers, nil
}

func renderSelectorsWhere(sql, prefix, labelSelector, fieldSelector string, args []any, selectorLookupSQL string) (string, []any, error) {
	id := "id"

	numbered := strings.Contains(sql, "$")

	if !strings.HasSuffix(prefix, "%") {
		prefix += "%"
	}

	labelsWhere, args, err := renderLabelSelectorWhere(id, prefix, labelSelector, args, numbered)
	if err != nil {
		return "", args, err
	}

	fieldsWhere, args, err := renderFieldSelectorWhere(id, prefix, fieldSelector, args, numbered, selectorLookupSQL)
	if err != nil {
		return "", args, err
	}

	return labelsWhere + fieldsWhere, args, nil
}

func renderLabelSelectorWhere(id, _ string, labelSelector string, args []any, numbered bool) (string, []any, error) {
	if labelSelector == "" {
		return "", args, nil
	}

	selector, err := labels.Parse(labelSelector)
	if err != nil {
		return "", args, err
	}

	reqs, selectable := selector.Requirements()
	if !selectable {
		return "", args, nil
	}

	inPlaceholders := func(n int) string {
		if n <= 1 {
			return "?"
		}
		return strings.Repeat("?,", n-1) + "?"
	}

	origArgs := args
	argsN := len(args)
	args = args[:argsN:argsN]
	wheres := make([]string, 0, len(reqs))

	for _, req := range reqs {
		vals := req.Values().List()
		negated := false
		predicate := ""

		switch req.Operator() {
		case selection.DoubleEquals, selection.Equals:
			predicate = " AND value = ?"
			args = append(args, req.Key(), vals[0])
		case selection.NotEquals:
			negated = true
			predicate = " AND value = ?"
			args = append(args, req.Key(), vals[0])
		case selection.In:
			predicate = " AND value IN (" + inPlaceholders(len(vals)) + ")"
			args = append(args, req.Key())
			for _, v := range vals {
				args = append(args, v)
			}
		case selection.NotIn:
			negated = true
			predicate = " AND value IN (" + inPlaceholders(len(vals)) + ")"
			args = append(args, req.Key())
			for _, v := range vals {
				args = append(args, v)
			}
		case selection.Exists:
			args = append(args, req.Key())
		case selection.DoesNotExist:
			negated = true
			args = append(args, req.Key())
		case selection.GreaterThan:
			threshold, err := strconv.ParseInt(vals[0], 10, 64)
			if err != nil {
				return "", origArgs, err
			}
			if threshold < 0 {
				predicate = labelNumericValidGuard
				args = append(args, req.Key())
			} else {
				normalized := strconv.FormatInt(threshold, 10)
				predicate = labelGreaterThanPredSQL
				args = append(args, req.Key(), len(normalized), len(normalized), normalized)
			}
		case selection.LessThan:
			threshold, err := strconv.ParseInt(vals[0], 10, 64)
			if err != nil {
				return "", origArgs, err
			}
			if threshold <= 0 {
				return " AND 1 = 0", origArgs, nil
			}
			normalized := strconv.FormatInt(threshold, 10)
			predicate = labelLessThanPredSQL
			args = append(args, req.Key(), len(normalized), len(normalized), normalized)
		}

		exists := "EXISTS"
		if negated {
			exists = "NOT EXISTS"
		}
		wheres = append(wheres, exists+" (SELECT 1 FROM kine_labels WHERE kine_id = "+id+" AND name = ?"+predicate+")")
	}

	where := " AND " + strings.Join(wheres, " AND ")
	if numbered {
		where = replaceParamsToNumbers(where, argsN)
	}

	return where, args, nil
}

func renderFieldSelectorWhere(id, prefix, fieldSelector string, args []any, numbered bool, selectorLookupSQL string) (string, []any, error) {
	if fieldSelector == "" {
		return "", args, nil
	}

	selector, err := fields.ParseSelector(fieldSelector)
	if err != nil {
		return "", args, err
	}

	argsN := len(args)

	args = append(args, prefix)

	fieldReplace := strings.Contains(selectorLookupSQL, "%s")
	fieldApend := strings.Count(selectorLookupSQL, "?") > 1
	reqs := selector.Requirements()

	wheres := make([]string, 0, len(reqs))
	for _, req := range reqs {
		req.Field = strings.ReplaceAll(req.Field, ".", "_")

		sl := selectorLookupSQL
		if fieldReplace {
			sl = fmt.Sprintf(sl, req.Field)
		} else if fieldApend {
			args = append(args, req.Field)
		}

		args = append(args, req.Value)

		switch req.Operator {
		case selection.DoubleEquals, selection.Equals:
			wheres = append(wheres, "("+sl+")")
		case selection.NotEquals:
			wheres = append(wheres, "(NOT "+sl+")")
		}
	}

	where := fmt.Sprintf(fieldsSelect, id, strings.Join(wheres, " AND "))
	if numbered {
		where = replaceParamsToNumbers(where, argsN)
	}

	return where, args, nil
}

func replaceParamsToNumbers(where string, args int) string {
	if strings.IndexByte(where, '?') == -1 {
		return where
	}

	var b strings.Builder
	b.Grow(len(where) + 16)
	for i := 0; i < len(where); i++ {
		if where[i] != '?' {
			b.WriteByte(where[i])
			continue
		}
		args++
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(args))
	}

	return b.String()
}
