package sqllog

import (
	"os"
	"testing"

	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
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

func TestFilterEventBySelectorsCacheReuse(t *testing.T) {
	registerCRDSelectableFieldForTest(t)

	const parsedLabelSelector = "cache-parsed-key=expected"
	const parsedFieldSelector = "metadata.name=mypod-cache-parsed"
	const seededLabelSelector = "cache-test-key=expected"
	const seededFieldSelector = "metadata.name=mypod-seeded"

	for _, key := range []string{parsedLabelSelector, seededLabelSelector} {
		labelSelectorCache.Delete(key)
		t.Cleanup(func() {
			labelSelectorCache.Delete(key)
		})
	}
	for _, key := range []string{parsedFieldSelector, seededFieldSelector} {
		fieldSelectorCache.Delete(key)
		t.Cleanup(func() {
			fieldSelectorCache.Delete(key)
		})
	}

	parsedKV := &server.KeyValue{
		Key:   "/registry/pods/default/mypod-cache-parsed",
		Value: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"mypod-cache-parsed","namespace":"default","labels":{"cache-parsed-key":"expected"}}}`),
	}
	if got := filterEventBySelectors(parsedKV, parsedLabelSelector, parsedFieldSelector); !got {
		t.Fatalf("filterEventBySelectors() = %v, want true", got)
	}
	if _, ok := labelSelectorCache.Get(parsedLabelSelector); !ok {
		t.Fatalf("labelSelectorCache.Get(%q) = %v, want true", parsedLabelSelector, ok)
	}
	if _, ok := fieldSelectorCache.Get(parsedFieldSelector); !ok {
		t.Fatalf("fieldSelectorCache.Get(%q) = %v, want true", parsedFieldSelector, ok)
	}

	labelSeededKV := &server.KeyValue{
		Key:   "/registry/pods/default/mypod-seeded-label",
		Value: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"mypod-seeded-label","namespace":"default","labels":{"cache-test-key":"expected"}}}`),
	}
	labelSelectorCache.Set(seededLabelSelector, labels.Nothing())
	if got := filterEventBySelectors(labelSeededKV, seededLabelSelector, ""); got {
		t.Fatalf("filterEventBySelectors() with cached labels.Nothing() = %v, want false", got)
	}

	fieldSeededKV := &server.KeyValue{
		Key:   "/registry/pods/default/mypod-seeded",
		Value: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"mypod-seeded","namespace":"default","labels":{"app":"web"}}}`),
	}
	fieldSelectorCache.Set(seededFieldSelector, fields.OneTermEqualSelector("metadata.name", "definitely-not-mypod-seeded"))
	if got := filterEventBySelectors(fieldSeededKV, "", seededFieldSelector); got {
		t.Fatalf("filterEventBySelectors() with cached field selector override = %v, want false", got)
	}
}
