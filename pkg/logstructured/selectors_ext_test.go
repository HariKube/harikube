package logstructured

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/server"
)

type fakeWatchLog struct {
	afterRev        int64
	afterEvents     server.Events
	afterErr        error
	compactRevision int64
	watchCh         chan server.Events
}

func (f *fakeWatchLog) Start(context.Context) error { return nil }

func (f *fakeWatchLog) CompactRevision(context.Context) (int64, error) { return f.compactRevision, nil }

func (f *fakeWatchLog) CurrentRevision(context.Context) (int64, error) { return f.afterRev, nil }

func (f *fakeWatchLog) List(context.Context, string, string, int64, int64, bool, bool) (int64, server.Events, error) {
	return 0, nil, nil
}

func (f *fakeWatchLog) Count(context.Context, string, string, int64) (int64, int64, error) {
	return 0, 0, nil
}

func (f *fakeWatchLog) After(context.Context, string, string, int64, int64) (int64, server.Events, error) {
	return f.afterRev, f.afterEvents, f.afterErr
}

func (f *fakeWatchLog) Watch(context.Context, string, string) <-chan server.Events { return f.watchCh }

func (f *fakeWatchLog) Append(context.Context, *server.Event) (int64, error) { return 0, nil }

func (f *fakeWatchLog) DbSize(context.Context) (int64, error) { return 0, nil }

func (f *fakeWatchLog) Compact(context.Context, int64) (int64, error) { return 0, nil }

func (f *fakeWatchLog) WaitForSyncTo(int64) {}

func (f *fakeWatchLog) ListSelector(context.Context, string, string, int64, int64, bool, bool, string, string) (int64, server.Events, error) {
	return 0, nil, nil
}

func (f *fakeWatchLog) CountSelector(context.Context, string, string, int64, string, string) (int64, int64, error) {
	return 0, 0, nil
}

func (f *fakeWatchLog) WatchSelector(context.Context, string, string, string, string) <-chan server.Events {
	return f.watchCh
}

func TestWatchSelectorFiltersCatchupAndPreservesWatermark(t *testing.T) {
	watchCh := make(chan server.Events, 2)
	watchCh <- server.Events{
		podEvent(18, "pod-match", "match"),
		podEvent(20, "pod-match", "match"),
	}
	watchCh <- server.Events{podEvent(21, "pod-match", "match")}
	close(watchCh)

	l := New(&fakeWatchLog{
		afterRev: 20,
		afterEvents: server.Events{
			podEvent(12, "pod-other", "other"),
			podEvent(18, "pod-match", "match"),
		},
		watchCh: watchCh,
	})

	wr := l.WatchSelector(context.Background(), "/registry/pods/default/", "/registry/pods/default0", 1, "app=match", "metadata.name=pod-match")

	first := recvBatch(t, wr.Events)
	if len(first) != 1 || first[0].KV.ModRevision != 18 {
		t.Fatalf("first batch = %+v, want only rev 18", revisions(first))
	}

	second := recvBatch(t, wr.Events)
	if len(second) != 1 || second[0].KV.ModRevision != 21 {
		t.Fatalf("second batch = %+v, want only rev 21", revisions(second))
	}
}

func TestWatchSelectorAllCatchupFilteredOutStillAdvancesWatermark(t *testing.T) {
	watchCh := make(chan server.Events, 2)
	watchCh <- server.Events{podEvent(30, "pod-match", "match")}
	watchCh <- server.Events{podEvent(31, "pod-match", "match")}
	close(watchCh)

	l := New(&fakeWatchLog{
		afterRev: 30,
		afterEvents: server.Events{
			podEvent(25, "pod-other", "other"),
		},
		watchCh: watchCh,
	})

	wr := l.WatchSelector(context.Background(), "/registry/pods/default/", "/registry/pods/default0", 1, "app=match", "metadata.name=pod-match")

	first := recvBatch(t, wr.Events)
	if len(first) != 1 || first[0].KV.ModRevision != 31 {
		t.Fatalf("first batch = %+v, want only rev 31", revisions(first))
	}
}

func TestWatchSelectorDropsCatchupDeleteEventWithNonMatchingPrevKV(t *testing.T) {
	watchCh := make(chan server.Events)
	close(watchCh)

	l := New(&fakeWatchLog{
		afterRev: 15,
		afterEvents: server.Events{
			deleteEventWithPrev(12, "pod-other", "other"),
			deleteEventWithPrev(15, "pod-match", "match"),
		},
		watchCh: watchCh,
	})

	wr := l.WatchSelector(context.Background(), "/registry/pods/default/", "/registry/pods/default0", 1, "app=match", "metadata.name=pod-match")

	first := recvBatch(t, wr.Events)
	if len(first) != 1 || first[0].KV.ModRevision != 15 {
		t.Fatalf("catch-up batch = %+v, want only rev 15", revisions(first))
	}
}

func TestWatchSelectorCompactedErrorSetsRevisions(t *testing.T) {
	watchCh := make(chan server.Events)
	close(watchCh)

	l := New(&fakeWatchLog{
		afterRev:        55,
		afterErr:        server.ErrCompacted,
		compactRevision: 44,
		watchCh:         watchCh,
	})

	wr := l.WatchSelector(context.Background(), "/registry/pods/default/", "/registry/pods/default0", 1, "app=match", "metadata.name=pod-match")

	if wr.CurrentRevision != 55 {
		t.Fatalf("CurrentRevision = %d, want 55", wr.CurrentRevision)
	}
	if wr.CompactRevision != 44 {
		t.Fatalf("CompactRevision = %d, want 44", wr.CompactRevision)
	}
}

func TestWatchSelectorGenericErrorPushesGRPCUnhealthy(t *testing.T) {
	watchCh := make(chan server.Events)
	close(watchCh)

	l := New(&fakeWatchLog{
		afterRev: 10,
		afterErr: errors.New("boom"),
		watchCh:  watchCh,
	})

	wr := l.WatchSelector(context.Background(), "/registry/pods/default/", "/registry/pods/default0", 1, "app=match", "metadata.name=pod-match")

	select {
	case err := <-wr.Errorc:
		if !errors.Is(err, server.ErrGRPCUnhealthy) {
			t.Fatalf("error = %v, want %v", err, server.ErrGRPCUnhealthy)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for error")
	}
}

func podEvent(rev int64, name, app string) *server.Event {
	return &server.Event{
		KV: &server.KeyValue{
			Key:         "/registry/pods/default/" + name,
			ModRevision: rev,
			Value:       podJSON(name, app),
		},
		PrevKV: &server.KeyValue{},
	}
}

func deleteEventWithPrev(rev int64, name, app string) *server.Event {
	return &server.Event{
		Delete: true,
		KV: &server.KeyValue{
			Key:         "/registry/pods/default/" + name,
			ModRevision: rev,
		},
		PrevKV: &server.KeyValue{
			Key:         "/registry/pods/default/" + name,
			ModRevision: rev - 1,
			Value:       podJSON(name, app),
		},
	}
}

func podJSON(name, app string) []byte {
	return []byte(fmt.Sprintf(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"%s","namespace":"default","labels":{"app":"%s"}}}`,
		name,
		app,
	))
}

func recvBatch(t *testing.T, events <-chan []*server.Event) []*server.Event {
	t.Helper()
	select {
	case batch, ok := <-events:
		if !ok {
			t.Fatal("events channel closed unexpectedly")
		}
		return batch
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch batch")
		return nil
	}
}

func revisions(events []*server.Event) []int64 {
	revs := make([]int64, 0, len(events))
	for _, e := range events {
		revs = append(revs, e.KV.ModRevision)
	}
	return revs
}
