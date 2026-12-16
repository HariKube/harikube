// HariKube: fork-only transaction extensions to the generic SQL driver.
//
// tx.go is kept as close to upstream kine as possible; BeginTx (with
// server.TransactionKey joining) and fork-only logic (InsertMetadata, foreground GC) live here.

package generic

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"

	jsoniter "github.com/json-iterator/go"
	"github.com/k3s-io/kine/pkg/query"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

type contextKey int

const (
	txKey contextKey = iota
)

type generic interface {
	execute(context.Context, *query.Named, ...interface{}) (sql.Result, error)
	query(context.Context, *query.Named, ...interface{}) (*sql.Rows, error)
	queryRow(context.Context, *query.Named, ...interface{}) *sql.Row
}

var _ server.MetadataTransaction = (*Tx)(nil)

// BeginTx keeps the upstream server.Dialect signature but joins an outer
// transaction carried in ctx under server.TransactionKey.
func (d *Generic) BeginTx(ctx context.Context, opts *sql.TxOptions) (server.Transaction, error) {
	if cx := ctx.Value(server.TransactionKey); cx != nil {
		x, ok := cx.(server.Transaction)
		if !ok {
			logrus.Fatalf("HARIKUBE_TRANSACTION is not server.Transaction")
		}

		return x, nil
	}

	logrus.Tracef("TX BEGIN")
	x, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{
		x: x,
		d: d,
	}, nil
}

//nolint:revive
func (t *Tx) InsertMetadata(ctx context.Context, id int64, key string, createRevision int64, value, prevValue []byte, obj runtime.Object, uid types.UID, labels map[string]string, fieldsSet fields.Set, owners []metav1.OwnerReference, finalizers []string, delete bool) (err error) {
	metadataSQLs := []struct {
		sql  *query.Named
		args []any
	}{}

	foreground := len(finalizers) == 1 && finalizers[0] == metav1.FinalizerDeleteDependents
	foregroundGCNeeded := map[string]bool{}

	if !delete {
		var prevValueObj map[string]interface{}
		var prevValueDecodeErr error
		prevValueDecodeOnce := sync.Once{}
		prevValueDecode := func() (map[string]interface{}, error) {
			if len(prevValue) == 0 {
				return nil, nil
			}

			prevValueDecodeOnce.Do(func() {
				prevValueObj = map[string]interface{}{}
				if err := jsoniterUseNumber.Unmarshal(prevValue, &prevValueObj); err != nil {
					prevValueDecodeErr = errors.New("failed to decode previous value")
				}
			})

			if prevValueDecodeErr != nil {
				return nil, prevValueDecodeErr
			}

			return prevValueObj, nil
		}

		for _, owner := range owners {
			if _, ok := labels["skip-controller-manager-metadata-caching"]; ok && (owner.BlockOwnerDeletion == nil || !*owner.BlockOwnerDeletion) {
				if prevValueObj, err := prevValueDecode(); err != nil {
					return err
				} else if prevValueObj != nil {
					if prevOwnerReferences, ok := mapGet(prevValueObj, "metadata", "ownerReferences"); ok {
						if refs, ok := prevOwnerReferences.([]interface{}); ok {
							for _, ref := range refs {
								por, ok := ref.(map[string]interface{})
								if !ok {
									continue
								}

								if types.UID(mapGetString(por, "uid")) == owner.UID {
									if blockOwnerDeletion, ok := por["blockOwnerDeletion"].(bool); ok && blockOwnerDeletion {
										foregroundGCNeeded[string(owner.UID)] = true
									}
								}
							}
						}
					}
				}
			}

			metadataSQLs = append(metadataSQLs, struct {
				sql  *query.Named
				args []any
			}{
				sql:  t.d.InsertOwnerSQL,
				args: []any{id, owner.UID, owner.BlockOwnerDeletion},
			})
		}

		for k, v := range labels {
			metadataSQLs = append(metadataSQLs, struct {
				sql  *query.Named
				args []any
			}{
				sql:  t.d.InsertLabelSQL,
				args: []any{id, key, k, v},
			})
		}

		if len(fieldsSet) != 0 {
			fieldsMap := map[string]string{}
			for k, v := range fieldsSet {
				fieldsMap[strings.ReplaceAll(k, ".", "_")] = v
			}

			var jsonData string
			if jsonData, err = jsoniter.MarshalToString(fieldsMap); err != nil {
				return err
			}

			metadataSQLs = append(metadataSQLs, struct {
				sql  *query.Named
				args []any
			}{
				sql:  t.d.InsertFieldsSQL,
				args: []any{id, key, jsonData},
			})
		}

		if foreground {
			delete = true
		}
	} else if _, ok := labels["skip-controller-manager-metadata-caching"]; ok && delete {
		for _, owner := range owners {
			metadataSQLs = append(metadataSQLs, struct {
				sql  *query.Named
				args []any
			}{
				sql:  t.d.InsertOwnerSQL,
				args: []any{id, owner.UID, owner.BlockOwnerDeletion},
			})
		}
	}

	if _, ok := labels["skip-controller-manager-metadata-caching"]; ok && delete {

		orphan := len(finalizers) == 1 && finalizers[0] == metav1.FinalizerOrphanDependents

		rows, err := t.query(ctx, t.d.GetOwnedSQL, uid)
		if err != nil {
			if err != sql.ErrNoRows {
				return err
			}
		}
		defer rows.Close()

		foregroundDeletionBlocked := false
		ownedCount := 0
		for rows.Next() {
			ownedCount++
			var ownedKey, ownedUID string
			var ownedValue []byte
			var ownedId, ownedCreateRevision int64
			var ownedBlockOwnerDeletion bool
			if err = rows.Scan(&ownedId, &ownedKey, &ownedUID, &ownedCreateRevision, &ownedValue, &ownedBlockOwnerDeletion); err != nil {
				return err
			} else if ownedId == 0 {
				continue
			}

			ownedObj := map[string]interface{}{}
			if err := jsoniterUseNumber.Unmarshal(ownedValue, &ownedObj); err != nil {
				return err
			}

			metadata := mapGetMap(ownedObj, "metadata")
			if metadata == nil {
				metadata = map[string]interface{}{}
				ownedObj["metadata"] = metadata
			}

			ownerReferences := []interface{}{}
			if refs, ok := metadata["ownerReferences"].([]interface{}); ok {
				ownerReferences = refs
			}

			finalizers := []interface{}{}
			if fs, ok := metadata["finalizers"].([]interface{}); ok {
				finalizers = fs
			}

			deletionTimestamp := mapGetString(ownedObj, "metadata", "deletionTimestamp")

			if orphan {
				filteredOwnerReferences := make([]interface{}, 0, len(ownerReferences))
				for _, ref := range ownerReferences {
					por, ok := ref.(map[string]interface{})
					if !ok || types.UID(mapGetString(por, "uid")) != uid {
						filteredOwnerReferences = append(filteredOwnerReferences, ref)
					}
				}
				metadata["ownerReferences"] = filteredOwnerReferences

				ownedNewValue, err := jsoniter.Marshal(ownedObj)
				if err != nil {
					return err
				}

				if t.d.LastInsertID {
					metadataSQLs = append(metadataSQLs, struct {
						sql  *query.Named
						args []any
					}{
						sql:  t.d.InsertLastInsertIDSQL,
						args: []any{ownedKey, ownedUID, 0, 0, ownedCreateRevision, ownedId, 0, ownedNewValue, ownedValue},
					})
				} else {
					if err := t.queryRow(ctx, t.d.InsertSQL, ownedKey, ownedUID, 0, 0, ownedCreateRevision, ownedId, 0, ownedNewValue, ownedValue).Err(); err != nil {
						return err
					}
				}
			} else if len(finalizers) == 0 {
				if _, err := t.d.InsertWithPrev(context.WithValue(ctx, txKey, t), ownedKey, false, true, ownedCreateRevision, ownedId, 0, nil, ownedValue); err != nil {
					return err
				}
			} else if deletionTimestamp != "" && foreground && ownedBlockOwnerDeletion {
				foregroundDeletionBlocked = true
			} else if deletionTimestamp == "" {
				if foreground && ownedBlockOwnerDeletion {
					foregroundDeletionBlocked = true
				}

				metadata["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)

				ownedNewValue, err := jsoniter.Marshal(ownedObj)
				if err != nil {
					return err
				}

				if t.d.LastInsertID {
					metadataSQLs = append(metadataSQLs, struct {
						sql  *query.Named
						args []any
					}{
						sql:  t.d.InsertLastInsertIDSQL,
						args: []any{ownedKey, ownedUID, 0, 0, ownedCreateRevision, ownedId, 0, ownedNewValue, ownedValue},
					})
				} else {
					if err := t.queryRow(ctx, t.d.InsertSQL, ownedKey, ownedUID, 0, 0, ownedCreateRevision, ownedId, 0, ownedNewValue, ownedValue).Err(); err != nil {
						return err
					}
				}
			}
		}

		if foreground && !foregroundDeletionBlocked {
			if _, err := t.d.InsertWithPrev(context.WithValue(ctx, txKey, t), key, false, true, createRevision, id, 0, nil, value); err != nil {
				return err
			}
		}

		if !foreground || (foreground && !foregroundDeletionBlocked) {
			for _, owner := range owners {
				foregroundGCNeeded[string(owner.UID)] = true
			}
		}
	}

	for _, meta := range metadataSQLs {
		if _, err = t.execute(ctx, meta.sql, meta.args...); err != nil {
			return err
		}
	}

	for ownerUID := range foregroundGCNeeded {
		rows, err := t.query(ctx, t.d.GetUIDSQL, ownerUID)
		if err != nil {
			if err != sql.ErrNoRows {
				return err
			}
		}
		defer rows.Close()

		for rows.Next() {
			var ownerId int64
			var ownerKey string
			var ownerDeleted bool
			var ownerCreateRev int64
			var ownerValue []byte
			if err = rows.Scan(&ownerId, &ownerKey, &ownerDeleted, &ownerCreateRev, &ownerValue); err != nil {
				return err
			} else if ownerDeleted {
				continue
			}

			ownerObj := &unstructured.Unstructured{}
			if _, _, err := unstructuredDecoder.Decode(ownerValue, nil, ownerObj); err != nil {
				return err
			}

			if len(ownerObj.GetFinalizers()) != 1 || ownerObj.GetFinalizers()[0] != metav1.FinalizerDeleteDependents {
				continue
			}

			ownedRows, err := t.query(ctx, t.d.GetOwnedSQL, ownerUID)
			if err != nil {
				if err != sql.ErrNoRows {
					return err
				}
			}
			defer ownedRows.Close()

			foregroundDeletionUnblocked := true
			for rows.Next() {
				var ownedKey, ownedUID string
				var ownedValue []byte
				var ownedId, ownedCreateRevision int64
				var ownedBlockOwnerDeletion bool
				if err = rows.Scan(&ownedId, &ownedKey, &ownedUID, &ownedCreateRevision, &ownedValue, &ownedBlockOwnerDeletion); err != nil {
					return err
				} else if ownedId == 0 {
					continue
				}

				ownedObj := &unstructured.Unstructured{}
				if _, _, err := unstructuredDecoder.Decode(ownedValue, nil, ownedObj); err != nil {
					return err
				}

				for _, ownerRef := range ownedObj.GetOwnerReferences() {
					if string(ownerRef.UID) == ownerUID && ownerRef.BlockOwnerDeletion != nil && *ownerRef.BlockOwnerDeletion {
						foregroundDeletionUnblocked = false
					}
				}
			}

			if foregroundDeletionUnblocked {
				if _, err := t.d.InsertWithPrev(context.WithValue(ctx, txKey, t), ownerKey, false, true, ownerCreateRev, ownerId, 0, nil, ownerValue); err != nil {
					return err
				}
			}
		}
	}

	return
}
