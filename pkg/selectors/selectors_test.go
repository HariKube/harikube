package selectors

import (
	"testing"

	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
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
