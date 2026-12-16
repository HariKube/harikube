package generic

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/k3s-io/kine/pkg/query"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	_ "modernc.org/sqlite"
)

func newTestMetadataTx(t *testing.T, d *Generic) *Tx {
	t.Helper()

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	sqlTx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	t.Cleanup(func() {
		_ = sqlTx.Rollback()
	})

	if d.ErrCode == nil {
		d.ErrCode = func(error) string { return "" }
	}

	return &Tx{x: sqlTx, d: d}
}

func TestInsertMetadataPrevValueDecodeForegroundGCBookkeeping(t *testing.T) {
	ownerUID := types.UID("owner-uid-1")
	owners := []metav1.OwnerReference{{
		UID:                ownerUID,
		BlockOwnerDeletion: nil,
	}}
	labels := map[string]string{"skip-controller-manager-metadata-caching": "true"}

	t.Run("prev owner blockOwnerDeletion true triggers owner lookup", func(t *testing.T) {
		tx := newTestMetadataTx(t, &Generic{
			SelectorQueries: SelectorQueries{
				InsertOwnerSQL: query.New(`SELECT ?, ?, ?`, "?", false, "InsertOwner"),
				InsertLabelSQL: query.New(`SELECT ?, ?, ?, ?`, "?", false, "InsertLabel"),
				GetUIDSQL:      query.New(`SELECT id, name, deleted, create_revision, value FROM definitely_missing WHERE uid = ?`, "?", false, "GetUID"),
			},
		})

		prevValue := []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"ownerReferences":[{"uid":"owner-uid-1","blockOwnerDeletion":true}]}}`)
		err := tx.InsertMetadata(context.Background(), 1, "/registry/pods/default/p1", 1, nil, prevValue, nil, "child-uid", labels, nil, owners, nil, false)
		if err == nil || !strings.Contains(err.Error(), "definitely_missing") {
			t.Fatalf("expected owner lookup query error when foregroundGCNeeded is set, got: %v", err)
		}
	})

	t.Run("prev owner blockOwnerDeletion false does not trigger owner lookup", func(t *testing.T) {
		tx := newTestMetadataTx(t, &Generic{
			SelectorQueries: SelectorQueries{
				InsertOwnerSQL: query.New(`SELECT ?, ?, ?`, "?", false, "InsertOwner"),
				InsertLabelSQL: query.New(`SELECT ?, ?, ?, ?`, "?", false, "InsertLabel"),
				GetUIDSQL:      query.New(`SELECT id, name, deleted, create_revision, value FROM definitely_missing WHERE uid = ?`, "?", false, "GetUID"),
			},
		})

		prevValue := []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"ownerReferences":[{"uid":"owner-uid-1","blockOwnerDeletion":false}]}}`)
		err := tx.InsertMetadata(context.Background(), 1, "/registry/pods/default/p1", 1, nil, prevValue, nil, "child-uid", labels, nil, owners, nil, false)
		if err != nil {
			t.Fatalf("expected no owner lookup when previous blockOwnerDeletion is false, got: %v", err)
		}
	})
}

func TestInsertMetadataPrevValueDecodeMalformedReturnsExpectedError(t *testing.T) {
	tx := newTestMetadataTx(t, &Generic{
		SelectorQueries: SelectorQueries{
			InsertOwnerSQL: query.New(`SELECT ?, ?, ?`, "?", false, "InsertOwner"),
			InsertLabelSQL: query.New(`SELECT ?, ?, ?, ?`, "?", false, "InsertLabel"),
		},
	})

	owners := []metav1.OwnerReference{{
		UID:                "owner-uid-1",
		BlockOwnerDeletion: boolPtr(false),
	}}
	labels := map[string]string{"skip-controller-manager-metadata-caching": "true"}

	err := tx.InsertMetadata(context.Background(), 1, "/registry/pods/default/p1", 1, nil, []byte("{"), nil, "child-uid", labels, nil, owners, nil, false)
	if err == nil || err.Error() != "failed to decode previous value" {
		t.Fatalf("expected failed to decode previous value error, got: %v", err)
	}
}

func TestInsertMetadataOwnedChildDecodeMalformedValueReturnsError(t *testing.T) {
	tx := newTestMetadataTx(t, &Generic{
		SelectorQueries: SelectorQueries{
			GetOwnedSQL: query.New(`SELECT 1, '/registry/pods/default/child', 'child-uid', 1, x'01', 1 WHERE ? IS NOT NULL`, "?", false, "GetOwned"),
		},
	})

	labels := map[string]string{"skip-controller-manager-metadata-caching": "true"}

	err := tx.InsertMetadata(context.Background(), 1, "/registry/pods/default/owner", 1, []byte(`{"metadata":{}}`), nil, nil, "owner-uid-1", labels, nil, nil, nil, true)
	if err == nil {
		t.Fatal("expected owned child decode error, got nil")
	}
}
