package sqllog

import (
	"os"
	"testing"

	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
)

func TestFilterEventBySelectors(t *testing.T) {
	registerCRDSelectableFieldForTest(t)

	podWithMatchingLabel := []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"mypod","namespace":"default","labels":{"app":"web"}}}`)
	podWithNonMatchingLabel := []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"mypod","namespace":"default","labels":{"app":"api"}}}`)
	crdWithMatchingCustomField := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w1","namespace":"default"},"spec":{"mode":"fast"}}`)
	crdWithNonMatchingCustomField := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w1","namespace":"default"},"spec":{"mode":"slow"}}`)

	tests := []struct {
		name          string
		kv            *server.KeyValue
		labelSelector string
		fieldSelector string
		want          bool
	}{
		{
			name:          "empty value and empty selectors returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: nil},
			labelSelector: "",
			fieldSelector: "",
			want:          true,
		},
		{
			name:          "matching label selector returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "app=web",
			fieldSelector: "",
			want:          true,
		},
		{
			name:          "non matching label selector returns false",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "app=api",
			fieldSelector: "",
			want:          false,
		},
		{
			name:          "label mismatch returns false before field selector evaluation",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithNonMatchingLabel},
			labelSelector: "app=web",
			fieldSelector: "metadata.name=mypod",
			want:          false,
		},
		{
			name:          "field selector equals match returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "",
			fieldSelector: "metadata.name=mypod",
			want:          true,
		},
		{
			name:          "field selector equals mismatch returns false",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "",
			fieldSelector: "metadata.name=other",
			want:          false,
		},
		{
			name:          "field selector not equals pass returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "",
			fieldSelector: "metadata.name!=other",
			want:          true,
		},
		{
			name:          "field selector not equals fail returns false",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "",
			fieldSelector: "metadata.name!=pod",
			want:          false,
		},
		{
			name:          "substring equality quirk returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: podWithMatchingLabel},
			labelSelector: "",
			fieldSelector: "metadata.name=pod",
			want:          true,
		},
		{
			name:          "undecodable value with selector returns true",
			kv:            &server.KeyValue{Key: "/registry/pods/default/mypod", Value: []byte("not-json")},
			labelSelector: "",
			fieldSelector: "metadata.name=mypod",
			want:          true,
		},
		{
			name:          "crd custom field selector match returns true",
			kv:            &server.KeyValue{Key: "/registry/example.com/widgets/default/w1", Value: crdWithMatchingCustomField},
			labelSelector: "",
			fieldSelector: "spec.mode=fast",
			want:          true,
		},
		{
			name:          "crd custom field selector mismatch returns false",
			kv:            &server.KeyValue{Key: "/registry/example.com/widgets/default/w1", Value: crdWithNonMatchingCustomField},
			labelSelector: "",
			fieldSelector: "spec.mode=fast",
			want:          false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterEventBySelectors(tt.kv, tt.labelSelector, tt.fieldSelector)
			if got != tt.want {
				t.Fatalf("filterEventBySelectors() = %v, want %v", got, tt.want)
			}
		})
	}
}

func registerCRDSelectableFieldForTest(t *testing.T) {
	t.Helper()

	const crdMetadataFile = "./db/crds.json"
	originalCRDFile, err := os.ReadFile(crdMetadataFile)
	hadOriginalCRDFile := err == nil
	t.Cleanup(func() {
		if hadOriginalCRDFile {
			_ = os.WriteFile(crdMetadataFile, originalCRDFile, 0o600)
			return
		}
		_ = os.Remove(crdMetadataFile)
	})

	rawCRD := []byte(`{
		"spec": {
			"group": "example.com",
			"names": {
				"plural": "widgets"
			},
			"versions": [
				{
					"name": "v1",
					"selectableFields": [
						{"jsonPath": ".spec.mode"}
					]
				}
			]
		}
	}`)

	if err := util.RegisterCustomResourceDefinition(rawCRD); err != nil {
		t.Fatalf("RegisterCustomResourceDefinition() error = %v", err)
	}
}
