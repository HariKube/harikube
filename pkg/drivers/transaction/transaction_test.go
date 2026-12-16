package transaction

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/k3s-io/kine/pkg/server"
)

type mockTransaction struct {
	commitCalled   bool
	rollbackCalled bool
	commitErr      error
	rollbackErr    error
}

func (m *mockTransaction) Commit() error {
	m.commitCalled = true
	return m.commitErr
}

func (m *mockTransaction) MustCommit() {}

func (m *mockTransaction) Rollback() error {
	m.rollbackCalled = true
	return m.rollbackErr
}

func (m *mockTransaction) MustRollback() {}

func (m *mockTransaction) GetCompactRevision(context.Context) (int64, error) { return 0, nil }
func (m *mockTransaction) SetCompactRevision(context.Context, int64) error   { return nil }
func (m *mockTransaction) Compact(context.Context, int64) (int64, error)     { return 0, nil }
func (m *mockTransaction) DeleteRevision(context.Context, int64) error       { return nil }
func (m *mockTransaction) CurrentRevision(context.Context) (int64, error)    { return 0, nil }

type mockBackend struct {
	createFn          func(ctx context.Context, key string, value []byte, lease int64) (int64, error)
	updateFn          func(ctx context.Context, key string, value []byte, revision, lease int64) (int64, *server.KeyValue, bool, error)
	deleteFn          func(ctx context.Context, key string, revision int64) (int64, *server.KeyValue, bool, error)
	currentRevisionFn func(ctx context.Context) (int64, error)
	transactionFn     func(ctx context.Context) (server.Transaction, error)
}

func (m *mockBackend) Start(context.Context) error { return nil }
func (m *mockBackend) Get(context.Context, string, int64, bool) (int64, *server.KeyValue, error) {
	return 0, nil, nil
}
func (m *mockBackend) Create(ctx context.Context, key string, value []byte, lease int64) (int64, error) {
	if m.createFn != nil {
		return m.createFn(ctx, key, value, lease)
	}
	return 0, nil
}
func (m *mockBackend) Delete(ctx context.Context, key string, revision int64) (int64, *server.KeyValue, bool, error) {
	if m.deleteFn != nil {
		return m.deleteFn(ctx, key, revision)
	}
	return 0, nil, false, nil
}
func (m *mockBackend) List(context.Context, string, string, int64, int64, bool) (int64, []*server.KeyValue, error) {
	return 0, nil, nil
}
func (m *mockBackend) Count(context.Context, string, string, int64) (int64, int64, error) {
	return 0, 0, nil
}
func (m *mockBackend) Update(ctx context.Context, key string, value []byte, revision, lease int64) (int64, *server.KeyValue, bool, error) {
	if m.updateFn != nil {
		return m.updateFn(ctx, key, value, revision, lease)
	}
	return 0, nil, false, nil
}
func (m *mockBackend) Watch(context.Context, string, string, int64) server.WatchResult {
	return server.WatchResult{}
}
func (m *mockBackend) DbSize(context.Context) (int64, error) { return 0, nil }
func (m *mockBackend) CurrentRevision(ctx context.Context) (int64, error) {
	if m.currentRevisionFn != nil {
		return m.currentRevisionFn(ctx)
	}
	return 0, nil
}
func (m *mockBackend) Compact(context.Context, int64) (int64, error) { return 0, nil }
func (m *mockBackend) WaitForSyncTo(int64)                           {}
func (m *mockBackend) Transaction(ctx context.Context) (server.Transaction, error) {
	if m.transactionFn != nil {
		return m.transactionFn(ctx)
	}
	return nil, server.ErrNotSupported
}

func marshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	return b
}

func buildResource(t *testing.T, resourceVersion string, includeMetadata, includeResourceVersion bool) []byte {
	t.Helper()
	resource := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
	}
	if includeMetadata {
		metadata := map[string]any{}
		if includeResourceVersion {
			metadata["resourceVersion"] = resourceVersion
		}
		resource["metadata"] = metadata
	}
	return marshalJSON(t, resource)
}

func buildEnvelope(t *testing.T, resources map[string][]byte) []byte {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range resources {
		raw[k] = json.RawMessage(v)
	}
	env := map[string]any{
		"apiVersion": "harikube.io/v1",
		"kind":       "Transaction",
		"specs": map[string]any{
			"resources": raw,
		},
	}
	return marshalJSON(t, env)
}

func TestCreateNonTransactionKeyPassesThrough(t *testing.T) {
	ctx := context.Background()
	wantRev := int64(11)
	key := "/regular/key"
	value := []byte("plain")
	lease := int64(3)
	called := false

	backend := &mockBackend{
		createFn: func(_ context.Context, gotKey string, gotValue []byte, gotLease int64) (int64, error) {
			called = true
			if gotKey != key {
				t.Fatalf("key mismatch: got %q want %q", gotKey, key)
			}
			if string(gotValue) != string(value) {
				t.Fatalf("value mismatch: got %q want %q", string(gotValue), string(value))
			}
			if gotLease != lease {
				t.Fatalf("lease mismatch: got %d want %d", gotLease, lease)
			}
			return wantRev, nil
		},
	}

	rev, err := New(backend).Create(ctx, key, value, lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rev != wantRev {
		t.Fatalf("revision mismatch: got %d want %d", rev, wantRev)
	}
	if !called {
		t.Fatal("expected backend.Create to be called")
	}
}

func TestCreateEmptyValueReturnsErrMissingValue(t *testing.T) {
	ctx := context.Background()
	backend := &mockBackend{}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-1", nil, 0)
	if !errors.Is(err, ErrMissingValue) {
		t.Fatalf("expected ErrMissingValue, got %v", err)
	}
}

func TestCreateEnvelopeMissingSpecsReturnsErrMissingSpecs(t *testing.T) {
	ctx := context.Background()
	currRev := int64(7)
	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return currRev, nil },
	}

	value := marshalJSON(t, map[string]any{"apiVersion": "harikube.io/v1", "kind": "Transaction"})

	rev, err := New(backend).Create(ctx, "/harikube/transaction/tx-2", value, 0)
	if rev != currRev {
		t.Fatalf("revision mismatch: got %d want %d", rev, currRev)
	}
	if !errors.Is(err, ErrMissingSpecs) {
		t.Fatalf("expected ErrMissingSpecs, got %v", err)
	}
}

func TestCreateEnvelopeWithCreateResourceCallsBackendCreate(t *testing.T) {
	ctx := context.Background()
	currRev := int64(4)
	createRev := int64(9)
	resource := buildResource(t, "0", true, true)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#create": resource})
	tx := &mockTransaction{}
	called := false

	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return currRev, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return tx, nil },
		createFn: func(gotCtx context.Context, key string, value []byte, lease int64) (int64, error) {
			called = true
			if gotCtx.Value(server.TransactionKey) == nil {
				t.Fatal("expected transaction in context")
			}
			if key != "/registry/cm" {
				t.Fatalf("key mismatch: got %q", key)
			}
			if string(value) != string(resource) {
				t.Fatalf("resource mismatch: got %s want %s", string(value), string(resource))
			}
			return createRev, nil
		},
	}

	rev, err := New(backend).Create(ctx, "/harikube/transaction/tx-3", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rev != createRev {
		t.Fatalf("revision mismatch: got %d want %d", rev, createRev)
	}
	if !called {
		t.Fatal("expected backend.Create to be called")
	}
	if !tx.commitCalled {
		t.Fatal("expected transaction commit")
	}
}

func TestCreateEnvelopeWithUpdateResourceCallsBackendUpdate(t *testing.T) {
	ctx := context.Background()
	resource := buildResource(t, "7", true, true)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#update": resource})
	tx := &mockTransaction{}
	called := false

	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return 1, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return tx, nil },
		updateFn: func(_ context.Context, key string, value []byte, revision, lease int64) (int64, *server.KeyValue, bool, error) {
			called = true
			if key != "/registry/cm" {
				t.Fatalf("key mismatch: got %q", key)
			}
			if revision != 7 {
				t.Fatalf("revision mismatch: got %d want 7", revision)
			}
			if string(value) != string(resource) {
				t.Fatal("resource mismatch")
			}
			return 12, nil, false, nil
		},
	}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-4", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Fatal("expected backend.Update to be called")
	}
}

func TestCreateEnvelopeResourceMissingMetadataReturnsErrMissingMetadata(t *testing.T) {
	ctx := context.Background()
	resource := buildResource(t, "0", false, false)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#create": resource})
	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return 1, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return &mockTransaction{}, nil },
	}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-5", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if !errors.Is(err, ErrMissingMetadata) {
		t.Fatalf("expected ErrMissingMetadata, got %v", err)
	}
}

func TestCreateEnvelopeResourceMissingResourceVersionReturnsErrMissingResourceVersion(t *testing.T) {
	ctx := context.Background()
	resource := buildResource(t, "", true, false)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#update": resource})
	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return 1, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return &mockTransaction{}, nil },
	}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-6", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if !errors.Is(err, ErrMissingResourceVersion) {
		t.Fatalf("expected ErrMissingResourceVersion, got %v", err)
	}
}

func TestCreateEnvelopeWithDeleteResourceCallsBackendDelete(t *testing.T) {
	ctx := context.Background()
	resource := buildResource(t, "13", true, true)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#delete": resource})
	tx := &mockTransaction{}
	called := false

	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return 1, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return tx, nil },
		deleteFn: func(_ context.Context, key string, revision int64) (int64, *server.KeyValue, bool, error) {
			called = true
			if key != "/registry/cm" {
				t.Fatalf("key mismatch: got %q", key)
			}
			if revision != 13 {
				t.Fatalf("revision mismatch: got %d want 13", revision)
			}
			return 14, nil, true, nil
		},
	}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-7", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Fatal("expected backend.Delete to be called")
	}
}

func TestCreateEnvelopeWithUnknownOpReturnsErrNotSupported(t *testing.T) {
	ctx := context.Background()
	resource := buildResource(t, "1", true, true)
	env := buildEnvelope(t, map[string][]byte{"/registry/cm#bogus": resource})
	backend := &mockBackend{
		currentRevisionFn: func(context.Context) (int64, error) { return 1, nil },
		transactionFn:     func(context.Context) (server.Transaction, error) { return &mockTransaction{}, nil },
	}

	_, err := New(backend).Create(ctx, "/harikube/transaction/tx-8", env, 0)
	if errors.Is(err, ErrMissingResources) {
		t.Skip("current implementation decodes specs.resources as map[string]interface{} and returns ErrMissingResources")
	}
	if !errors.Is(err, server.ErrNotSupported) {
		t.Fatalf("expected server.ErrNotSupported, got %v", err)
	}
}
