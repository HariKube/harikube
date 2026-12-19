package sqllog

import (
	"testing"

	"github.com/k3s-io/kine/pkg/server"
)

func TestFilterSelectorsSingleEvent(t *testing.T) {
	const (
		key           = "/registry/pods/default/mypod"
		labelSelector = "app=web"
	)

	tests := []struct {
		name   string
		event  *server.Event
		key    string
		end    string
		ok     bool
		length int
	}{
		{
			name: "single create with non-matching label is dropped",
			event: &server.Event{
				Create: true,
				KV: &server.KeyValue{
					Key:   key,
					Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`),
				},
			},
			key:    key,
			ok:     false,
			length: 0,
		},
		{
			name: "single create with matching label is kept",
			event: &server.Event{
				Create: true,
				KV: &server.KeyValue{
					Key:   key,
					Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`),
				},
			},
			key:    key,
			ok:     true,
			length: 1,
		},
		{
			name: "single update with non-matching label is dropped",
			event: &server.Event{
				KV: &server.KeyValue{
					Key:   key,
					Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`),
				},
				PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
			},
			key:    key,
			ok:     false,
			length: 0,
		},
		{
			name: "single update with matching label is kept",
			event: &server.Event{
				KV: &server.KeyValue{
					Key:   key,
					Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`),
				},
				PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
			},
			key:    key,
			ok:     true,
			length: 1,
		},
		{
			name: "single event out of range is dropped",
			event: &server.Event{
				KV: &server.KeyValue{
					Key:   key,
					Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`),
				},
			},
			key:    "/registry/pods/default/other",
			ok:     false,
			length: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := filterSelectors(server.Events{tt.event}, tt.key, tt.end, labelSelector, "")
			if ok != tt.ok {
				t.Fatalf("filterSelectors() ok = %v, want %v", ok, tt.ok)
			}
			if len(got) != tt.length {
				t.Fatalf("filterSelectors() len = %d, want %d", len(got), tt.length)
			}
		})
	}
}

func TestFilterSelectorsDeleteTombstonePrevKVSingleAndMulti(t *testing.T) {
	const (
		key           = "/registry/pods/default/mypod"
		labelSelector = "app=web"
	)

	nonMatchingDelete := &server.Event{
		Delete: true,
		KV:     &server.KeyValue{Key: key, Value: nil},
		PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
	}
	matchingDelete := &server.Event{
		Delete: true,
		KV:     &server.KeyValue{Key: key, Value: nil},
		PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`)},
	}

	t.Run("single delete with non-matching PrevKV is dropped", func(t *testing.T) {
		got, ok := filterSelectors(server.Events{nonMatchingDelete}, key, "", labelSelector, "")
		if ok {
			t.Fatalf("filterSelectors() ok = %v, want false", ok)
		}
		if len(got) != 0 {
			t.Fatalf("filterSelectors() len = %d, want 0", len(got))
		}
	})

	t.Run("single delete with matching PrevKV is kept", func(t *testing.T) {
		got, ok := filterSelectors(server.Events{matchingDelete}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 1 {
			t.Fatalf("filterSelectors() len = %d, want 1", len(got))
		}
	})

	t.Run("multi-event delete batch keeps only matching PrevKV", func(t *testing.T) {
		got, ok := filterSelectors(server.Events{nonMatchingDelete, matchingDelete}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 1 {
			t.Fatalf("filterSelectors() len = %d, want 1", len(got))
		}
		if got[0] != matchingDelete {
			t.Fatal("filterSelectors() first event mismatch")
		}
	})
}

func TestFilterSelectorsDeleteWithoutPrevKVFallbackAndKVNilSafety(t *testing.T) {
	const (
		key           = "/registry/pods/default/mypod"
		labelSelector = "app=web"
	)

	t.Run("non-delete event with nil KV is safely dropped", func(t *testing.T) {
		events := server.Events{
			{Delete: false, KV: nil, PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`)}},
			{KV: &server.KeyValue{Key: "/registry/pods/default/other", Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)}},
		}
		got, ok := filterSelectors(events, key, "", labelSelector, "")
		if ok {
			t.Fatalf("filterSelectors() ok = %v, want false", ok)
		}
		if len(got) != 0 {
			t.Fatalf("filterSelectors() len = %d, want 0", len(got))
		}
	})

	t.Run("delete without PrevKV uses permissive fallback when in range", func(t *testing.T) {
		noPrevKV := &server.Event{Delete: true, KV: &server.KeyValue{Key: key, Value: nil}}
		emptyPrevValue := &server.Event{Delete: true, KV: &server.KeyValue{Key: key, Value: nil}, PrevKV: &server.KeyValue{Key: key, Value: nil}}
		got, ok := filterSelectors(server.Events{noPrevKV, emptyPrevValue}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 2 {
			t.Fatalf("filterSelectors() len = %d, want 2", len(got))
		}
	})
}

func TestFilterSelectorsUpdatePrevKVBehavior(t *testing.T) {
	const (
		key           = "/registry/pods/default/mypod"
		labelSelector = "app=web"
	)

	t.Run("non-delete update with non-matching KV and empty non-nil PrevKV is dropped", func(t *testing.T) {
		target := &server.Event{
			KV:     &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
			PrevKV: &server.KeyValue{Key: key},
		}
		outOfRange := &server.Event{KV: &server.KeyValue{Key: "/registry/pods/default/other", Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`)}}

		got, ok := filterSelectors(server.Events{target, outOfRange}, key, "", labelSelector, "")
		if ok {
			t.Fatalf("filterSelectors() ok = %v, want false", ok)
		}
		if len(got) != 0 {
			t.Fatalf("filterSelectors() len = %d, want 0", len(got))
		}
	})

	t.Run("non-delete empty KV.Value does not enter tombstone branch", func(t *testing.T) {
		target := &server.Event{
			Delete: false,
			KV:     &server.KeyValue{Key: key, Value: nil},
			PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
		}
		outOfRange := &server.Event{KV: &server.KeyValue{Key: "/registry/pods/default/other", Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`)}}

		got, ok := filterSelectors(server.Events{target}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("single event filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 1 {
			t.Fatalf("single event filterSelectors() len = %d, want 1", len(got))
		}
		if got[0] != target {
			t.Fatal("single event filterSelectors() first event mismatch")
		}

		got, ok = filterSelectors(server.Events{target, outOfRange}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("multi event filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 1 {
			t.Fatalf("multi event filterSelectors() len = %d, want 1", len(got))
		}
		if got[0] != target {
			t.Fatal("multi event filterSelectors() first event mismatch")
		}
	})

	t.Run("non-delete update transitioning out of selector is kept", func(t *testing.T) {
		target := &server.Event{
			KV:     &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)},
			PrevKV: &server.KeyValue{Key: key, Value: []byte(`{"metadata":{"labels":{"app":"web"}}}`)},
		}
		outOfRange := &server.Event{KV: &server.KeyValue{Key: "/registry/pods/default/other", Value: []byte(`{"metadata":{"labels":{"app":"api"}}}`)}}

		got, ok := filterSelectors(server.Events{target, outOfRange}, key, "", labelSelector, "")
		if !ok {
			t.Fatalf("filterSelectors() ok = %v, want true", ok)
		}
		if len(got) != 1 {
			t.Fatalf("filterSelectors() len = %d, want 1", len(got))
		}
		if got[0] != target {
			t.Fatal("filterSelectors() first event mismatch")
		}
	})
}
