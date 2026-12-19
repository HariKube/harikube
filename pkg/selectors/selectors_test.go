package selectors

import (
	"fmt"
	"testing"

	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
)

func TestMatches_GoldenParity(t *testing.T) {
	mustRegisterCRDForTest(t)

	podKV := &server.KeyValue{
		Key: "/registry/pods/default/mypod",
		Value: []byte(`{
			"apiVersion":"v1",
			"kind":"Pod",
			"metadata":{"name":"mypod","namespace":"default","labels":{"app":"demo","tier":"web"}},
			"spec":{"nodeName":"node-1","restartPolicy":"Always","schedulerName":"default-scheduler","serviceAccountName":"default","hostNetwork":false},
			"status":{"phase":"Running","podIP":"10.0.0.1"}
		}`),
	}

	crdKVMatch := &server.KeyValue{
		Key: "/registry/example.com/widgets/default/w1",
		Value: []byte(`{
			"apiVersion":"example.com/v1",
			"kind":"Widget",
			"metadata":{"name":"w1","namespace":"default","labels":{"app":"demo"}},
			"spec":{"foo":"bar"}
		}`),
	}

	crdKVMiss := &server.KeyValue{
		Key: "/registry/example.com/widgets/default/w2",
		Value: []byte(`{
			"apiVersion":"example.com/v1",
			"kind":"Widget",
			"metadata":{"name":"w2","namespace":"default","labels":{"app":"demo"}},
			"spec":{"foo":"baz"}
		}`),
	}

	tests := []struct {
		name          string
		kv            *server.KeyValue
		labelSelector string
		fieldSelector string
		want          bool
	}{
		{
			name:          "nil kv matches",
			kv:            nil,
			labelSelector: "app=demo",
			fieldSelector: "metadata.name=mypod",
			want:          true,
		},
		{
			name:          "empty value with both selectors empty matches",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: nil},
			labelSelector: "",
			fieldSelector: "",
			want:          true,
		},
		{
			name:          "pod label selector matching",
			kv:            podKV,
			labelSelector: "app=demo",
			fieldSelector: "",
			want:          true,
		},
		{
			name:          "pod label selector non matching",
			kv:            podKV,
			labelSelector: "app=other",
			fieldSelector: "",
			want:          false,
		},
		{
			name:          "field metadata name equals matching",
			kv:            podKV,
			labelSelector: "",
			fieldSelector: "metadata.name=mypod",
			want:          true,
		},
		{
			name:          "field metadata name equals non matching",
			kv:            podKV,
			labelSelector: "",
			fieldSelector: "metadata.name=other",
			want:          false,
		},
		{
			name:          "field not equals passes",
			kv:            podKV,
			labelSelector: "",
			fieldSelector: "metadata.name!=other",
			want:          true,
		},
		{
			name:          "field not equals fails",
			kv:            podKV,
			labelSelector: "",
			fieldSelector: "metadata.name!=mypod",
			want:          false,
		},
		{
			name:          "substring equality quirk contains",
			kv:            podKV,
			labelSelector: "",
			fieldSelector: "metadata.name=pod",
			want:          true,
		},
		{
			name:          "undecodable value with selector matches",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: []byte("not-json")},
			labelSelector: "app=demo",
			fieldSelector: "",
			want:          true,
		},
		{
			name:          "combined label and field both match",
			kv:            podKV,
			labelSelector: "app=demo",
			fieldSelector: "metadata.name=mypod",
			want:          true,
		},
		{
			name:          "combined label and field require both",
			kv:            podKV,
			labelSelector: "app=demo",
			fieldSelector: "metadata.name=other",
			want:          false,
		},
		{
			name:          "crd custom field selector matches",
			kv:            crdKVMatch,
			labelSelector: "",
			fieldSelector: "spec.foo=bar",
			want:          true,
		},
		{
			name:          "crd custom field selector non matching",
			kv:            crdKVMiss,
			labelSelector: "",
			fieldSelector: "spec.foo=bar",
			want:          false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matches(tt.kv, tt.labelSelector, tt.fieldSelector); got != tt.want {
				t.Fatalf("matches(%q, %q, %q) = %v, want %v", kvKey(tt.kv), tt.labelSelector, tt.fieldSelector, got, tt.want)
			}
		})
	}
}

func mustRegisterCRDForTest(t *testing.T) {
	t.Helper()

	err := util.RegisterCustomResourceDefinition([]byte(`{
		"spec": {
			"group": "example.com",
			"names": {"plural": "widgets"},
			"versions": [
				{
					"name": "v1",
					"selectableFields": [{"jsonPath": ".spec.foo"}]
				}
			]
		}
	}`))
	if err != nil {
		t.Fatalf("register custom resource definition: %v", err)
	}
}

func kvKey(kv *server.KeyValue) string {
	if kv == nil {
		return "<nil>"
	}
	return kv.Key
}

func TestFilterEvents_DeleteTombstoneSemantics(t *testing.T) {
	labelSelector := "app=match,env=prod"
	fieldSelector := "metadata.name=pod-a"

	podKV := func(name, app, env string) *server.KeyValue {
		return &server.KeyValue{
			Key: fmt.Sprintf("/registry/pods/default/%s", name),
			Value: []byte(fmt.Sprintf(`{
				"apiVersion":"v1",
				"kind":"Pod",
				"metadata":{"name":"%s","namespace":"default","labels":{"app":"%s","env":"%s"}}
			}`, name, app, env)),
		}
	}

	t.Run("non-matching delete event is dropped", func(t *testing.T) {
		e := &server.Event{
			Delete: true,
			KV:     &server.KeyValue{Key: "/registry/pods/default/pod-a", Value: nil},
			PrevKV: podKV("pod-a", "other", "prod"),
		}
		got := FilterEvents(server.Events{e}, labelSelector, fieldSelector)
		if len(got) != 0 {
			t.Fatalf("expected event to be dropped, got %d event(s)", len(got))
		}
	})

	t.Run("matching delete event is kept", func(t *testing.T) {
		e := &server.Event{
			Delete: true,
			KV:     &server.KeyValue{Key: "/registry/pods/default/pod-a", Value: nil},
			PrevKV: podKV("pod-a", "match", "prod"),
		}
		got := FilterEvents(server.Events{e}, labelSelector, fieldSelector)
		if len(got) != 1 || got[0] != e {
			t.Fatal("expected matching delete event to be kept")
		}
	})

	t.Run("nil KV tombstone still uses PrevKV", func(t *testing.T) {
		nonMatch := &server.Event{
			Delete: false,
			KV:     nil,
			PrevKV: podKV("pod-a", "other", "prod"),
		}
		if got := FilterEvents(server.Events{nonMatch}, labelSelector, fieldSelector); len(got) != 0 {
			t.Fatalf("expected nil-KV tombstone with non-matching PrevKV to be dropped, got %d event(s)", len(got))
		}

		match := &server.Event{
			Delete: false,
			KV:     nil,
			PrevKV: podKV("pod-a", "match", "prod"),
		}
		if got := FilterEvents(server.Events{match}, labelSelector, fieldSelector); len(got) != 1 || got[0] != match {
			t.Fatal("expected nil-KV tombstone with matching PrevKV to be kept")
		}
	})

	t.Run("delete without PrevKV keeps permissive fallback", func(t *testing.T) {
		e := &server.Event{
			Delete: true,
			KV:     &server.KeyValue{Key: "/registry/pods/default/pod-a", Value: nil},
			PrevKV: nil,
		}
		got := FilterEvents(server.Events{e}, labelSelector, fieldSelector)
		if len(got) != 1 || got[0] != e {
			t.Fatal("expected delete event without PrevKV to be kept by permissive fallback")
		}
	})

	t.Run("non-delete empty KV.Value does not enter tombstone branch", func(t *testing.T) {
		e := &server.Event{
			Delete: false,
			KV:     &server.KeyValue{Key: "/registry/pods/default/pod-a", Value: nil},
			PrevKV: podKV("pod-a", "other", "prod"),
		}

		if got := FilterEvents(server.Events{e}, labelSelector, fieldSelector); len(got) != 1 || got[0] != e {
			t.Fatal("expected single non-delete event with empty KV.Value to be kept via KV permissive fallback")
		}

		e2 := &server.Event{
			Delete: false,
			KV:     &server.KeyValue{Key: "/registry/pods/default/pod-a", Value: nil},
			PrevKV: podKV("pod-a", "other", "prod"),
		}
		events := server.Events{e, e2}
		if got := FilterEvents(events, labelSelector, fieldSelector); len(got) != 2 || got[0] != e || got[1] != e2 {
			t.Fatalf("expected multi non-delete events with empty KV.Value to be kept via KV permissive fallback, got %d event(s)", len(got))
		}
	})

	t.Run("non-delete transitions still match when either KV or PrevKV matches", func(t *testing.T) {
		transitionIntoMatch := &server.Event{
			Delete: false,
			KV:     podKV("pod-a", "match", "prod"),
			PrevKV: podKV("pod-a", "other", "prod"),
		}
		transitionOutOfMatch := &server.Event{
			Delete: false,
			KV:     podKV("pod-a", "other", "prod"),
			PrevKV: podKV("pod-a", "match", "prod"),
		}

		got := FilterEvents(server.Events{transitionIntoMatch, transitionOutOfMatch}, labelSelector, fieldSelector)
		if len(got) != 2 || got[0] != transitionIntoMatch || got[1] != transitionOutOfMatch {
			t.Fatalf("expected both transition events to be kept, got %d event(s)", len(got))
		}
	})

	t.Run("non-delete event with empty PrevKV does not vacuous-match", func(t *testing.T) {
		e := &server.Event{
			Delete: false,
			KV:     podKV("pod-a", "other", "prod"),
			PrevKV: &server.KeyValue{Key: "/registry/pods/default/pod-a", ModRevision: 9, Value: nil},
		}

		if got := FilterEvents(server.Events{e}, "app=match,env=prod", "metadata.name=pod-a"); len(got) != 0 {
			t.Fatalf("expected single non-delete event with empty PrevKV to be dropped, got %d event(s)", len(got))
		}

		e2 := &server.Event{
			Delete: false,
			KV:     podKV("pod-a", "other", "prod"),
			PrevKV: &server.KeyValue{Key: "/registry/pods/default/pod-a", ModRevision: 9, Value: nil},
		}
		events := server.Events{e, e2}
		if got := FilterEvents(events, "app=match,env=prod", "metadata.name=pod-a"); len(got) != 0 {
			t.Fatalf("expected multi non-delete events with empty PrevKV to be dropped, got %d event(s)", len(got))
		}
	})
}

func TestSelectorCacheReuse(t *testing.T) {
	kv := &server.KeyValue{
		Key: "/registry/pods/default/mypod",
		Value: []byte(`{
			"apiVersion":"v1",
			"kind":"Pod",
			"metadata":{"name":"mypod","namespace":"default","labels":{"app":"demo","env":"prod"}}
		}`),
	}

	ls := "app=demo"
	fs := "metadata.name=mypod"

	labelSelectorCache.Delete(ls)
	fieldSelectorCache.Delete(fs)

	if !matches(kv, ls, fs) {
		t.Fatal("expected initial match to succeed")
	}

	if _, ok := labelSelectorCache.Get(ls); !ok {
		t.Fatalf("expected label selector cache to be populated for %q", ls)
	}
	if _, ok := fieldSelectorCache.Get(fs); !ok {
		t.Fatalf("expected field selector cache to be populated for %q", fs)
	}

	sentinelLabel, err := labels.Parse("app=other")
	if err != nil {
		t.Fatalf("parse sentinel label selector: %v", err)
	}
	sentinelField, err := fields.ParseSelector("metadata.name=other")
	if err != nil {
		t.Fatalf("parse sentinel field selector: %v", err)
	}

	labelSelectorCache.Set(ls, sentinelLabel)
	fieldSelectorCache.Set(fs, sentinelField)

	if matches(kv, ls, "") {
		t.Fatal("expected seeded label selector cache entry to be reused, not overwritten")
	}
	if matches(kv, "", fs) {
		t.Fatal("expected seeded field selector cache entry to be reused, not overwritten")
	}

	cachedLabel, ok := labelSelectorCache.Get(ls)
	if !ok {
		t.Fatal("expected cached label selector after reuse check")
	}
	if !cachedLabel.Matches(labels.Set{"app": "other"}) || cachedLabel.Matches(labels.Set{"app": "demo"}) {
		t.Fatal("expected pre-seeded label selector entry to remain unchanged")
	}

	cachedField, ok := fieldSelectorCache.Get(fs)
	if !ok {
		t.Fatal("expected cached field selector after reuse check")
	}
	if !cachedField.Matches(fields.Set{"metadata.name": "other"}) || cachedField.Matches(fields.Set{"metadata.name": "mypod"}) {
		t.Fatal("expected pre-seeded field selector entry to remain unchanged")
	}
}
