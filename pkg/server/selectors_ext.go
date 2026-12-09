// HariKube: label/field selector and transaction extensions of the kine
// server package. pkg/selectors imports pkg/server, so the selector backend
// contract is declared here structurally (selectors.Wrapper satisfies it).
package server

import (
	"context"

	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

type contextKey string

// TransactionKey carries an outer server.Transaction in a context.
const TransactionKey contextKey = "HARIKUBE_TRANSACTION"

// MetadataTransaction is a Transaction able to persist object metadata
// (labels, fields, owners) used for selector push-down and GC.
type MetadataTransaction interface {
	Transaction
	InsertMetadata(ctx context.Context, id int64, key string, createRevision int64, value, prevValue []byte, obj runtime.Object, uid types.UID, labels map[string]string, fieldsSet fields.Set, owners []metav1.OwnerReference, finalizers []string, del bool) (err error)
}

// SelectorBackend is implemented by backends able to evaluate label and field
// selectors (mirrors selectors.SelectorBackend).
type SelectorBackend interface {
	ListSelector(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*KeyValue, error)
	CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error)
	WatchSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) WatchResult
}

// Backends not implementing SelectorBackend ignore selectors on List/Count.
func listSelector(ctx context.Context, b Backend, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*KeyValue, error) {
	if sb, ok := b.(SelectorBackend); ok {
		return sb.ListSelector(ctx, key, end, limit, revision, keysOnly, labelSelector, fieldSelector)
	}
	return b.List(ctx, key, end, limit, revision, keysOnly)
}

func countSelector(ctx context.Context, b Backend, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error) {
	if sb, ok := b.(SelectorBackend); ok {
		return sb.CountSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	}
	return b.Count(ctx, key, end, revision)
}

// Backends not implementing SelectorBackend ignore selectors on Watch; a
// warning is logged once per watch when selectors were requested.
func watchSelector(ctx context.Context, b Backend, key, end string, revision int64, labelSelector, fieldSelector string) WatchResult {
	if sb, ok := b.(SelectorBackend); ok {
		return sb.WatchSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	}
	if labelSelector != "" || fieldSelector != "" {
		logrus.Warnf("WATCH key=%s: label/field selectors (labelSelector=%q, fieldSelector=%q) are not supported by backend %T and are ignored", key, labelSelector, fieldSelector, b)
	}
	return b.Watch(ctx, key, end, revision)
}
