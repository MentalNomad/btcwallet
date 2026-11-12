package wallet

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcwallet/walletdb"
	_ "github.com/btcsuite/btcwallet/walletdb/bdb"
	"github.com/btcsuite/btcwallet/wtxmgr"
)

func TestSnapshotUnminedTxsUsesResendStore(t *testing.T) {
	w, cleanup := testWallet(t)
	defer cleanup()

	rec, err := wtxmgr.NewTxRecord(TstSerializedTx, time.Unix(123, 0))
	if err != nil {
		t.Fatal(err)
	}
	err = walletdb.Update(w.db, func(tx walletdb.ReadWriteTx) error {
		return w.TxStore.InsertTx(tx.ReadWriteBucket(wtxmgrNamespaceKey), rec, nil)
	})
	if err != nil {
		t.Fatal(err)
	}

	items, err := w.SnapshotUnminedTxs()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].TxID != rec.Hash ||
		items[0].Tx.TxHash() != rec.Hash {

		t.Fatalf("unexpected wallet snapshot: %+v", items)
	}

	err = walletdb.View(w.db, func(tx walletdb.ReadTx) error {
		txs, err := w.TxStore.UnminedTxs(tx.ReadBucket(wtxmgrNamespaceKey))
		if err != nil {
			return err
		}
		if len(txs) != 1 || txs[0].TxHash() != rec.Hash {
			t.Fatal("snapshot changed the resend store")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotUnminedTxsFromReadOnlyDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.db")
	db, err := walletdb.Create("bdb", path, false, time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := wtxmgr.NewTxRecord(TstSerializedTx, time.Unix(123, 0))
	if err != nil {
		t.Fatal(err)
	}
	err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
		ns, err := tx.CreateTopLevelBucket(wtxmgrNamespaceKey)
		if err != nil {
			return err
		}
		if err := wtxmgr.Create(ns); err != nil {
			return err
		}
		store, err := wtxmgr.Open(ns, &chaincfg.TestNet3Params)
		if err != nil {
			return err
		}
		return store.InsertTx(ns, rec, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := sha256.Sum256(before)

	ro, err := walletdb.Open("bdb", path, false, time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	items, err := SnapshotUnminedTxsFromDB(ro, &chaincfg.TestNet3Params)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].TxID != rec.Hash {
		t.Fatalf("unexpected read-only snapshot: %+v", items)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(after) != beforeHash {
		t.Fatal("read-only snapshot changed the wallet database")
	}

	if items, err := SnapshotUnminedTxsFromDB(nil,
		&chaincfg.TestNet3Params); err == nil || items != nil {

		t.Fatal("nil wallet database was accepted")
	}
	if items, err := SnapshotUnminedTxsFromDB(db, nil); err == nil || items != nil {
		t.Fatal("nil chain parameters were accepted")
	}
}

func TestSnapshotUnminedTxsFromDBRejectsMissingOrOldStore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version []byte
	}{
		{name: "missing namespace"},
		{name: "old schema", version: []byte{0, 0, 0, 0}},
		{name: "corrupt schema", version: []byte{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wallet.db")
			db, err := walletdb.Create("bdb", path, false, time.Second, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.version != nil {
				err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
					ns, err := tx.CreateTopLevelBucket(wtxmgrNamespaceKey)
					if err != nil {
						return err
					}
					if err := wtxmgr.Create(ns); err != nil {
						return err
					}
					return ns.Put([]byte("vers"), tc.version)
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ro, err := walletdb.Open("bdb", path, false, time.Second, true)
			if err != nil {
				t.Fatal(err)
			}
			items, err := SnapshotUnminedTxsFromDB(
				ro, &chaincfg.TestNet3Params,
			)
			if err == nil || items != nil {
				t.Fatal("missing or invalid store returned a snapshot")
			}
			if err := ro.Close(); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if sha256.Sum256(after) != sha256.Sum256(before) {
				t.Fatal("failed read-only inspection changed the database")
			}
		})
	}
}
