package wallet

import (
	"testing"
	"time"

	"github.com/btcsuite/btcwallet/walletdb"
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
