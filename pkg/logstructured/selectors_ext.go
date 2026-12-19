// HariKube: label/field selector and transaction extensions of LogStructured.
// The upstream List/Count/Watch methods of logstructured.go stay untouched;
// ListSelector/CountSelector/WatchSelector implement server.SelectorBackend.
package logstructured

import (
	"context"
	"errors"

	"github.com/k3s-io/kine/pkg/selectors"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/sirupsen/logrus"
)

// selectorLog is implemented by Log backends able to push label/field
// selectors down to the storage layer (e.g. sqllog.SQLLog).
type selectorLog interface {
	ListSelector(ctx context.Context, key, end string, limit, revision int64, includeDeletes, keysOnly bool, labelSelector, fieldSelector string) (int64, server.Events, error)
	CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error)
	WatchSelector(ctx context.Context, key, end string, labelSelector, fieldSelector string) <-chan server.Events
}

// txLog is implemented by Log backends supporting explicit transactions.
type txLog interface {
	Transaction(ctx context.Context) (server.Transaction, error)
}

func (l *LogStructured) listEvents(ctx context.Context, key, end string, limit, revision int64, includeDeletes, keysOnly bool, labelSelector, fieldSelector string) (int64, server.Events, error) {
	if sl, ok := l.log.(selectorLog); ok {
		return sl.ListSelector(ctx, key, end, limit, revision, includeDeletes, keysOnly, labelSelector, fieldSelector)
	}
	rev, events, err := l.log.List(ctx, key, end, limit, revision, includeDeletes, keysOnly)
	return rev, selectors.FilterEvents(events, labelSelector, fieldSelector), err
}

func (l *LogStructured) ListSelector(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (revRet int64, kvRet []*server.KeyValue, errRet error) {
	defer func() {
		logrus.Tracef("LIST %s, end=%s, limit=%d, rev=%d => rev=%d, kvs=%d, err=%v", key, end, limit, revision, revRet, len(kvRet), errRet)
	}()

	rev, events, err := l.listEvents(ctx, key, end, limit, revision, false, keysOnly, labelSelector, fieldSelector)
	kvs := make([]*server.KeyValue, 0, len(events))
	for _, event := range events {
		kvs = append(kvs, event.KV)
	}
	return rev, kvs, err
}

func (l *LogStructured) CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (revRet int64, count int64, err error) {
	defer func() {
		logrus.Tracef("COUNT %s, end=%s, rev=%d => rev=%d, count=%d, err=%v", key, end, revision, revRet, count, err)
	}()
	if sl, ok := l.log.(selectorLog); ok {
		return sl.CountSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	}
	if labelSelector == "" && fieldSelector == "" {
		return l.log.Count(ctx, key, end, revision)
	}
	rev, events, err := l.listEvents(ctx, key, end, 0, revision, false, false, labelSelector, fieldSelector)
	return rev, int64(len(events)), err
}

func (l *LogStructured) watchEvents(ctx context.Context, key, end string, labelSelector, fieldSelector string) <-chan server.Events {
	if labelSelector == "" && fieldSelector == "" {
		return l.log.Watch(ctx, key, end)
	}
	if sl, ok := l.log.(selectorLog); ok {
		return sl.WatchSelector(ctx, key, end, labelSelector, fieldSelector)
	}
	in := l.log.Watch(ctx, key, end)
	out := make(chan server.Events, 100)
	go func() {
		defer close(out)
		for events := range in {
			if filtered := selectors.FilterEvents(events, labelSelector, fieldSelector); len(filtered) > 0 {
				out <- filtered
			}
		}
	}()
	return out
}

func (l *LogStructured) WatchSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) server.WatchResult {
	logrus.Tracef("WATCH %s, end=%s, revision=%d", key, end, revision)

	// starting watching right away so we don't miss anything
	ctx, cancel := context.WithCancel(ctx)
	readChan := l.watchEvents(ctx, key, end, labelSelector, fieldSelector)

	result := make(chan []*server.Event, 100)
	errc := make(chan error, 1)
	wr := server.WatchResult{Events: result, Errorc: errc}

	// include the current revision in list
	if revision > 1 {
		revision--
	}

	rev, kvs, err := l.log.After(ctx, key, end, revision, 0)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logrus.Errorf("Failed to list %s for revision %d: %v", key, revision, err)
			if err == server.ErrCompacted {
				compact, _ := l.log.CompactRevision(ctx)
				wr.CompactRevision = compact
				wr.CurrentRevision = rev
			} else {
				errc <- server.ErrGRPCUnhealthy
			}
		}
		cancel()
	}

	filteredKVs := selectors.FilterEvents(kvs, labelSelector, fieldSelector)
	logrus.Tracef("WATCH LIST key=%s rev=%d => rev=%d kvs=%d filtered=%d", key, revision, rev, len(kvs), len(filteredKVs))

	go func() {
		lastRevision := revision
		if len(kvs) > 0 {
			lastRevision = rev
		}

		if len(filteredKVs) > 0 {
			result <- filteredKVs
		}

		// always ensure we fully read the channel
		for i := range readChan {
			if events := filter(i, lastRevision); len(events) > 0 {
				result <- events
			}
		}
		close(result)
		cancel()
	}()

	return wr
}

func (l *LogStructured) Transaction(ctx context.Context) (server.Transaction, error) {
	if tl, ok := l.log.(txLog); ok {
		return tl.Transaction(ctx)
	}
	return nil, server.ErrNotSupported
}

var (
	_ server.Backend         = (*LogStructured)(nil)
	_ server.SelectorBackend = (*LogStructured)(nil)
	_ selectors.TxBackend    = (*LogStructured)(nil)
)
