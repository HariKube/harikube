// Package selectors hosts the HariKube label/field selector extension on top
// of the upstream kine server.Backend contract. Backends that can push
// selectors down implement SelectorBackend; all others are served by Wrapper,
// which falls back to in-memory filtering of the plain upstream results.
package selectors

import (
	"context"
	gojson "encoding/json"
	"errors"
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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
)

// CRDKeyPrefix is the etcd key prefix of CustomResourceDefinition objects.
const CRDKeyPrefix = "/registry/apiextensions.k8s.io/customresourcedefinitions/"

// SelectorBackend is implemented by backends able to evaluate label and field
// selectors natively.
type SelectorBackend interface {
	ListSelector(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*server.KeyValue, error)
	CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error)
	WatchSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) server.WatchResult
}

// TxBackend is implemented by backends supporting explicit transactions.
type TxBackend interface {
	Transaction(ctx context.Context) (server.Transaction, error)
}

// SelectorTx is a transaction able to persist selector metadata.
type SelectorTx interface {
	server.Transaction
	InsertMetadata(ctx context.Context, id int64, key string, createRevision int64, value, prevValue []byte, obj runtime.Object, uid types.UID, labels map[string]string, fieldsSet fields.Set, owners []metav1.OwnerReference, finalizers []string, del bool) (err error)
}

var (
	labelSelectorCache = cache.New(cache.AsFIFO[string, labels.Selector]())
	fieldSelectorCache = cache.New(cache.AsFIFO[string, fields.Selector]())
	jsoniterUseNumber  = jsoniter.Config{UseNumber: true}.Froze()
)

func emptySelectors(labelSelector, fieldSelector string) bool {
	return labelSelector == "" && fieldSelector == ""
}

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

// matches reports whether kv satisfies the selectors. Undecodable or empty
// values match (mirrors sqllog filterEventBySelectors).
func matches(kv *server.KeyValue, labelSelector, fieldSelector string) bool {
	if kv == nil || len(kv.Value) == 0 || emptySelectors(labelSelector, fieldSelector) {
		return true
	}

	m := map[string]interface{}{}
	if err := jsoniterUseNumber.Unmarshal(kv.Value, &m); err != nil {
		return true
	}

	if labelSelector != "" {
		ls, ok := labelSelectorCache.Get(labelSelector)
		if !ok {
			parsed, err := labels.Parse(labelSelector)
			if err != nil {
				parsed = labels.Everything()
			}
			ls = parsed
			labelSelectorCache.Set(labelSelector, ls, cache.WithExpiration(time.Hour))
		}

		if ls != nil && !ls.Empty() && !ls.Matches(labelsSetFromMap(m)) {
			return false
		}
	}

	if fieldSelector != "" {
		fs, ok := fieldSelectorCache.Get(fieldSelector)
		if !ok {
			parsed, err := fields.ParseSelector(fieldSelector)
			if err != nil {
				parsed = fields.Everything()
			}
			fs = parsed
			fieldSelectorCache.Set(fieldSelector, fs, cache.WithExpiration(time.Hour))
		}

		if fs != nil && !fs.Empty() {
			set := fieldsSetFromMap(kv.Key, m, kv.Value)
			reqs := fs.Requirements()
			matched := 0
			for _, req := range reqs {
				value := set[req.Field]
				switch req.Operator {
				case selection.DoubleEquals, selection.Equals:
					if strings.Contains(value, req.Value) {
						matched++
					}
				case selection.NotEquals:
					if !strings.Contains(value, req.Value) {
						matched++
					}
				}
			}
			return len(reqs) == matched
		}
	}

	return true
}

// FilterKeyValues returns the key-values matching the selectors.
func FilterKeyValues(kvs []*server.KeyValue, labelSelector, fieldSelector string) []*server.KeyValue {
	if emptySelectors(labelSelector, fieldSelector) {
		return kvs
	}
	out := make([]*server.KeyValue, 0, len(kvs))
	for _, kv := range kvs {
		if matches(kv, labelSelector, fieldSelector) {
			out = append(out, kv)
		}
	}
	return out
}

func eventMatches(e *server.Event, labelSelector, fieldSelector string) bool {
	if e == nil {
		return false
	}
	// True tombstones (delete or missing KV) should be evaluated via PrevKV when present.
	if e.PrevKV != nil && (e.Delete || e.KV == nil) {
		return matches(e.PrevKV, labelSelector, fieldSelector)
	}
	// Non-delete events evaluate KV (keeping empty/non-JSON values permissive for raw keys),
	// and only fall back to a non-empty PrevKV to avoid vacuous matches from placeholders.
	return matches(e.KV, labelSelector, fieldSelector) || (e.PrevKV != nil && len(e.PrevKV.Value) > 0 && matches(e.PrevKV, labelSelector, fieldSelector))
}

// FilterEvents returns the events whose KV or PrevKV matches the selectors.
func FilterEvents(events server.Events, labelSelector, fieldSelector string) server.Events {
	if emptySelectors(labelSelector, fieldSelector) {
		return events
	}
	if len(events) == 1 {
		if eventMatches(events[0], labelSelector, fieldSelector) {
			return events
		}
		return nil
	}
	out := make(server.Events, 0, len(events))
	for _, e := range events {
		if eventMatches(e, labelSelector, fieldSelector) {
			out = append(out, e)
		}
	}
	return out
}

// Plain upstream method shapes (no selector params).
type plainLister interface {
	List(ctx context.Context, key, end string, limit, revision int64, keysOnly bool) (int64, []*server.KeyValue, error)
}
type plainCounter interface {
	Count(ctx context.Context, key, end string, revision int64) (int64, int64, error)
}
type plainWatcher interface {
	Watch(ctx context.Context, key, end string, revision int64) server.WatchResult
}

// Legacy fork method shapes (selector params inside server.Backend), kept so
// the fallback compiles before and after the interface is slimmed down.
type legacyLister interface {
	List(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*server.KeyValue, error)
}
type legacyCounter interface {
	Count(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error)
}
type legacyWatcher interface {
	Watch(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) server.WatchResult
}

var errUnsupportedBackend = errors.New("selectors: backend implements neither selector nor plain List/Count/Watch")

// Wrapper adds selector support and CRD registration hooks to any backend.
type Wrapper struct {
	server.Backend
}

// Wrap wraps b; an existing *Wrapper is returned as is.
func Wrap(b server.Backend) *Wrapper {
	if w, ok := b.(*Wrapper); ok {
		return w
	}
	return &Wrapper{Backend: b}
}

// ListSelector delegates to a SelectorBackend or lists unfiltered and filters
// in memory. In the fallback, limit is applied after filtering; callers that
// need a "more results" sentinel must pass limit already incremented by one.
func (w *Wrapper) ListSelector(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*server.KeyValue, error) {
	if inner, ok := w.Backend.(SelectorBackend); ok {
		return inner.ListSelector(ctx, key, end, limit, revision, keysOnly, labelSelector, fieldSelector)
	}

	filtering := !emptySelectors(labelSelector, fieldSelector)
	innerLimit := limit
	innerKeysOnly := keysOnly
	if filtering {
		// Need all candidates with values to evaluate selectors.
		innerLimit = 0
		innerKeysOnly = false
	}

	var (
		rev int64
		kvs []*server.KeyValue
		err error
	)
	switch b := any(w.Backend).(type) {
	case plainLister:
		rev, kvs, err = b.List(ctx, key, end, innerLimit, revision, innerKeysOnly)
	case legacyLister:
		rev, kvs, err = b.List(ctx, key, end, innerLimit, revision, innerKeysOnly, "", "")
	default:
		return 0, nil, errUnsupportedBackend
	}
	if err != nil || !filtering {
		return rev, kvs, err
	}

	kvs = FilterKeyValues(kvs, labelSelector, fieldSelector)
	if limit > 0 && int64(len(kvs)) > limit {
		kvs = kvs[:limit]
	}
	if keysOnly {
		stripped := make([]*server.KeyValue, len(kvs))
		for i, kv := range kvs {
			c := *kv
			c.Value = nil
			stripped[i] = &c
		}
		kvs = stripped
	}
	return rev, kvs, nil
}

// CountSelector delegates to a SelectorBackend or counts filtered results.
func (w *Wrapper) CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error) {
	if inner, ok := w.Backend.(SelectorBackend); ok {
		return inner.CountSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	}

	if emptySelectors(labelSelector, fieldSelector) {
		switch b := any(w.Backend).(type) {
		case plainCounter:
			return b.Count(ctx, key, end, revision)
		case legacyCounter:
			return b.Count(ctx, key, end, revision, "", "")
		default:
			return 0, 0, errUnsupportedBackend
		}
	}

	rev, kvs, err := w.ListSelector(ctx, key, end, 0, revision, false, labelSelector, fieldSelector)
	if err != nil {
		return 0, 0, err
	}
	return rev, int64(len(kvs)), nil
}

// WatchSelector delegates to a SelectorBackend or filters every event batch.
func (w *Wrapper) WatchSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) server.WatchResult {
	if inner, ok := w.Backend.(SelectorBackend); ok {
		return inner.WatchSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	}

	var wr server.WatchResult
	switch b := any(w.Backend).(type) {
	case plainWatcher:
		wr = b.Watch(ctx, key, end, revision)
	case legacyWatcher:
		wr = b.Watch(ctx, key, end, revision, "", "")
	default:
		errc := make(chan error, 1)
		errc <- errUnsupportedBackend
		close(errc)
		events := make(chan []*server.Event)
		close(events)
		return server.WatchResult{Events: events, Errorc: errc}
	}

	if emptySelectors(labelSelector, fieldSelector) || wr.Events == nil {
		return wr
	}

	out := make(chan []*server.Event, 100)
	src := wr.Events
	go func() {
		defer close(out)
		for batch := range src {
			filtered := FilterEvents(batch, labelSelector, fieldSelector)
			if len(filtered) == 0 {
				continue
			}
			select {
			case out <- filtered:
			case <-ctx.Done():
				// Drain so the producer is never blocked.
				for batch = range src {
					_ = batch
				}
				return
			}
		}
	}()
	wr.Events = out
	return wr
}

// Create registers CRDs after a successful create; on registration failure
// the created key is deleted again.
func (w *Wrapper) Create(ctx context.Context, key string, value []byte, lease int64) (int64, error) {
	rev, err := w.Backend.Create(ctx, key, value, lease)
	if err != nil || !strings.HasPrefix(key, CRDKeyPrefix) {
		return rev, err
	}

	if regErr := util.RegisterCustomResourceDefinition(value); regErr != nil {
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		delRev, _, _, delErr := w.Backend.Delete(cctx, key, 0)
		if delErr == nil {
			rev = delRev
		}
		return rev, errors.Join(fmt.Errorf("register CRD %s: %w", key, regErr), delErr)
	}
	return rev, nil
}

// Update registers CRDs after a successful update; on registration failure
// the previous value is written back.
func (w *Wrapper) Update(ctx context.Context, key string, value []byte, revision, lease int64) (int64, *server.KeyValue, bool, error) {
	rev, kv, ok, err := w.Backend.Update(ctx, key, value, revision, lease)
	if err != nil || !ok || !strings.HasPrefix(key, CRDKeyPrefix) {
		return rev, kv, ok, err
	}

	if regErr := util.RegisterCustomResourceDefinition(value); regErr != nil {
		revErr := func() error {
			cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			_, prev, err := w.Backend.Get(cctx, key, revision, false)
			if err != nil {
				return err
			}
			if prev == nil {
				return fmt.Errorf("previous value of %s at revision %d not found", key, revision)
			}

			newRev, newKV, restored, err := w.Backend.Update(cctx, key, prev.Value, rev, lease)
			if err != nil {
				return err
			}
			if !restored {
				return fmt.Errorf("failed to restore previous value of %s", key)
			}
			rev, kv = newRev, newKV
			return nil
		}()
		return rev, kv, ok, errors.Join(fmt.Errorf("register CRD %s: %w", key, regErr), revErr)
	}
	return rev, kv, ok, nil
}

var (
	_ SelectorBackend = (*Wrapper)(nil)
	_ server.Backend  = (*Wrapper)(nil)
)
