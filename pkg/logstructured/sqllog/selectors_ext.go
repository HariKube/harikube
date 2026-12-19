// HariKube: label/field selector push-down, transaction support and fork
// variants of upstream SQLLog functions (poll/Append) moved out of sql.go so
// that it stays close to upstream.
package sqllog

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/k3s-io/kine/pkg/server"
	streams "github.com/k3s-io/kine/pkg/streams/drivers"
	"github.com/sirupsen/logrus"
)

// selectorDialect is implemented by dialects able to push label/field
// selectors down (generic.Generic) and to record the previous value on insert.
type selectorDialect interface {
	ListCurrentSelector(ctx context.Context, key, end string, limit int64, includeDeleted, keysOnly bool, labelSelector, fieldSelector string) (*sql.Rows, error)
	ListSelector(ctx context.Context, key, end string, limit, revision int64, includeDeleted, keysOnly bool, labelSelector, fieldSelector string) (*sql.Rows, error)
	CountCurrentSelector(ctx context.Context, key, end string, labelSelector, fieldSelector string) (int64, int64, error)
	CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, int64, error)
}

type prevValueDialect interface {
	InsertWithPrev(ctx context.Context, key string, create, del bool, createRevision, previousRevision int64, ttl int64, value, prevValue []byte) (int64, error)
}

func (s *SQLLog) ListSelector(ctx context.Context, key, end string, limit, revision int64, includeDeleted, keysOnly bool, labelSelector, fieldSelector string) (int64, server.Events, error) {
	var (
		rows *sql.Rows
		err  error
	)

	sd, ok := s.d.(selectorDialect)
	if !ok {
		if labelSelector != "" || fieldSelector != "" {
			return 0, nil, server.ErrNotSupported
		}
		return s.List(ctx, key, end, limit, revision, includeDeleted, keysOnly)
	}

	key = s.d.TranslateStartKey(key)

	if revision == 0 {
		rows, err = sd.ListCurrentSelector(ctx, key, end, limit, includeDeleted, keysOnly, labelSelector, fieldSelector)
	} else {
		rows, err = sd.ListSelector(ctx, key, end, limit, revision, includeDeleted, keysOnly, labelSelector, fieldSelector)
	}
	if err != nil {
		return 0, nil, err
	}

	rev, compact, result, err := RowsToEvents(rows, !keysOnly, false)
	if err != nil {
		return 0, nil, err
	}

	if len(result) == 0 {
		// a zero length result won't have the compact or current revisions so get them manually
		rev, err = s.CurrentRevision(ctx)
		if err != nil {
			return 0, nil, err
		}
		compact, err = s.d.GetCompactRevision(ctx)
		if err != nil {
			return 0, nil, err
		}
	}

	if revision > rev {
		return rev, nil, server.ErrFutureRev
	}

	if revision > 0 && revision < compact {
		return rev, nil, server.ErrCompacted
	}

	select {
	case s.notify <- rev:
	default:
	}

	return rev, result, err
}

func (s *SQLLog) CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error) {
	sd, ok := s.d.(selectorDialect)
	if !ok {
		if labelSelector != "" || fieldSelector != "" {
			return 0, 0, server.ErrNotSupported
		}
		return s.Count(ctx, key, end, revision)
	}

	key = s.d.TranslateStartKey(key)

	if revision == 0 {
		return sd.CountCurrentSelector(ctx, key, end, labelSelector, fieldSelector)
	}

	rev, compact, rows, err := sd.CountSelector(ctx, key, end, revision, labelSelector, fieldSelector)
	if err != nil {
		return 0, 0, err
	}
	if revision > rev {
		return rev, 0, server.ErrFutureRev
	}
	if revision < compact {
		return rev, 0, server.ErrCompacted
	}
	return rev, rows, nil
}

func (s *SQLLog) WatchSelector(ctx context.Context, key, end string, labelSelector, fieldSelector string) <-chan server.Events {
	res := make(chan server.Events, 100)
	values, err := s.broadcaster.Subscribe(ctx, s.startWatch)
	if err != nil {
		return nil
	}

	go func() {
		defer close(res)
		for i := range values {
			if events, ok := filterSelectors(i, key, end, labelSelector, fieldSelector); ok {
				res <- events
			}
		}
	}()

	return res
}

func selectorMatches(event *server.Event, labelSelector, fieldSelector string) bool {
	if event == nil {
		return false
	}
	// Tombstones (delete or missing KV) should be matched against PrevKV when present.
	// Non-delete events still evaluate KV (including empty/non-JSON values for raw keys),
	// and only fall back to PrevKV when it has a non-empty value to avoid vacuous scan placeholders.
	if event.PrevKV != nil && (event.Delete || event.KV == nil) {
		return filterEventBySelectors(event.PrevKV, labelSelector, fieldSelector)
	}
	return filterEventBySelectors(event.KV, labelSelector, fieldSelector) ||
		(event.PrevKV != nil && len(event.PrevKV.Value) > 0 && filterEventBySelectors(event.PrevKV, labelSelector, fieldSelector))
}

func filterSelectors(events server.Events, key, end string, labelSelector, fieldSelector string) (server.Events, bool) {
	// optimization: do not allocate a new Events slice to filter into if there is only a single entry
	if len(events) == 1 {
		if events[0].InRange(key, end) && selectorMatches(events[0], labelSelector, fieldSelector) {
			return events, true
		}
		return nil, false
	}

	filteredEvents := make(server.Events, 0, len(events))
	for _, event := range events {
		if event.InRange(key, end) && selectorMatches(event, labelSelector, fieldSelector) {
			filteredEvents = append(filteredEvents, event)
		}
	}

	return filteredEvents, len(filteredEvents) > 0
}

func (s *SQLLog) poll(result chan server.Events, pollStart int64) {
	var (
		skip         int64
		skipTime     time.Time
		waitForMore  = true
		pollRevision = pollStart
		trace        = logrus.IsLevelEnabled(logrus.TraceLevel)
	)

	wait := time.NewTicker(time.Second)
	defer wait.Stop()
	defer close(result)

	for {
		if waitForMore {
			select {
			case <-s.ctx.Done():
				return
			case check := <-s.notify:
				if check <= pollRevision {
					continue
				}
			case <-wait.C:
			}
		}
		waitForMore = true

		//  update polled revision to reflect what rows have already been seen
		s.Lock()
		s.polledRev.Store(pollRevision)
		s.polled.Broadcast()
		s.Unlock()

		rows, err := s.d.After(s.ctx, "", "", pollRevision, s.pollBatchSize)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				logrus.Errorf("Failed to list latest changes: %v", err)
			}
			continue
		}

		_, _, events, err := RowsToEvents(rows, true, true)
		if err != nil {
			logrus.Errorf("fail to convert rows changes: %v", err)
			continue
		}

		if trace {
			logrus.Tracef("POLL AFTER %d, limit=%d, events=%d", pollRevision, s.pollBatchSize, len(events))
		}

		if len(events) == 0 {
			continue
		}

		waitForMore = len(events) < 100

		var (
			rev        = pollRevision
			saveLast   = false
			sequential = make(server.Events, len(events))
		)

		for i, event := range events {
			next := rev + 1
			// Ensure that we are notifying events in a sequential fashion. For example if we find row 4 before 3
			// we don't want to notify row 4 because 3 is essentially dropped forever.
			if event.KV.ModRevision != next {
				if trace {
					logrus.Tracef("MODREVISION GAP: expected %v, got %v", next, event.KV.ModRevision)
				}
				if canSkipRevision(next, skip, skipTime) {
					// This situation should never happen, but we have it here as a fallback just for unknown reasons
					// we don't want to pause all watches forever
					logrus.Errorf("GAP %s, revision=%d, delete=%v, next=%d", event.KV.Key, event.KV.ModRevision, event.Delete, next)
				} else if skip != next {
					// This is the first time we have encountered this missing revision, so record time start
					// and trigger a quick retry for simple out of order events
					skip = next
					skipTime = time.Now()
					select {
					case s.notify <- next:
					default:
					}
					// Some drivers increment the revision sequence at the start of the insert
					// transaction, but the row does not become visible to us until the transaction
					// completes. This looks like a skip, but creating a fill record too quickly
					// will cause the insert to fail and the transaction to roll back. Allow the
					// driver to inject an extra delay into the retry before filling.
					s.d.FillRetryDelay(s.ctx)
					break
				} else {
					if err := s.d.Fill(s.ctx, next); err == nil {
						if trace {
							logrus.Tracef("FILL, revision=%d, err=%v", next, err)
						}
						select {
						case s.notify <- next:
						default:
						}
					} else {
						if trace {
							logrus.Tracef("FILL FAILED, revision=%d, err=%v", next, err)
						}
					}
					break
				}
			}

			// we have done something now that we should save the last revision.  We don't save here now because
			// the next loop could fail leading to saving the reported revision without reporting it.  In practice this
			// loop right now has no error exit so the next loop shouldn't fail, but if we for some reason add a method
			// that returns error, that would be a tricky bug to find.  So instead we only save the last revision at
			// the same time we write to the channel.
			saveLast = true
			rev = event.KV.ModRevision
			if s.d.IsFill(event.KV.Key) {
				if trace {
					logrus.Tracef("BROADCAST SKIPPED FOR FILL %s, revision=%d, delete=%v", event.KV.Key, event.KV.ModRevision, event.Delete)
				}
			} else {
				sequential[i] = event
				if trace {
					logrus.Tracef("BROADCAST %s, revision=%d, delete=%v", event.KV.Key, event.KV.ModRevision, event.Delete)
				}
			}
		}

		if saveLast {
			s.currentRev.CompareAndSwap(pollRevision, rev)
			pollRevision = rev
			result <- sequential

			streams.SendMessage("all", sequential)
		}
	}
}

func (s *SQLLog) Append(ctx context.Context, event *server.Event) (int64, error) {
	e := *event
	if e.KV == nil {
		e.KV = &server.KeyValue{}
	}
	if e.PrevKV == nil {
		e.PrevKV = &server.KeyValue{}
	}

	currentRev := s.currentRev.Load()
	var (
		rev int64
		err error
	)
	if pd, ok := s.d.(prevValueDialect); ok {
		rev, err = pd.InsertWithPrev(ctx, e.KV.Key,
			e.Create,
			e.Delete,
			e.KV.CreateRevision,
			e.PrevKV.ModRevision,
			e.KV.Lease,
			e.KV.Value,
			e.PrevKV.Value,
		)
	} else {
		rev, err = s.d.Insert(ctx, e.KV.Key,
			e.Create,
			e.Delete,
			e.KV.CreateRevision,
			e.PrevKV.ModRevision,
			e.KV.Lease,
			e.KV.Value,
		)
	}
	if err != nil {
		return 0, err
	}

	// notify the polling loop of the new revision.
	select {
	case s.notify <- rev:
	default:
	}

	// currentRev may have moved ahead due to other inserts between when Insert returned
	// and now; ensure that we don't roll it back if it has changed elsewhere.
	s.currentRev.CompareAndSwap(currentRev, rev)

	return rev, nil
}

func (s *SQLLog) Transaction(ctx context.Context) (server.Transaction, error) {
	return s.d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
}
