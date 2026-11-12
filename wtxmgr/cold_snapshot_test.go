package wtxmgr

import (
	"bytes"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/walletdb"
)

func snapshotTestRecord(t *testing.T, parent chainhash.Hash) (*TxRecord, []byte) {
	t.Helper()
	msg := wire.NewMsgTx(2)
	msg.AddTxIn(&wire.TxIn{
		PreviousOutPoint: wire.OutPoint{Hash: parent, Index: 0},
		Witness:          wire.TxWitness{{0x01, 0x02, 0x03}},
	})
	msg.AddTxOut(&wire.TxOut{Value: 10, PkScript: []byte{0x51}})
	rec, err := NewTxRecordFromMsgTx(msg, time.Unix(123, 0))
	if err != nil {
		t.Fatal(err)
	}
	value, err := valueTxRecord(rec)
	if err != nil {
		t.Fatal(err)
	}
	return rec, value
}

func TestSnapshotUnminedTxs(t *testing.T) {
	store, db, err := testStore(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	parent, parentValue := snapshotTestRecord(t, chainhash.Hash{1})
	child, childValue := snapshotTestRecord(t, parent.Hash)
	err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
		ns := tx.ReadWriteBucket(namespaceKey)
		if err := putRawUnmined(ns, parent.Hash[:], parentValue); err != nil {
			return err
		}
		return putRawUnmined(ns, child.Hash[:], childValue)
	})
	if err != nil {
		t.Fatal(err)
	}

	err = walletdb.View(db, func(tx walletdb.ReadTx) error {
		ns := tx.ReadBucket(namespaceKey)
		items, err := store.SnapshotUnminedTxs(ns, 2, 1<<20)
		if err != nil {
			return err
		}
		if len(items) != 2 {
			t.Fatalf("got %d records, want 2", len(items))
		}
		want := map[chainhash.Hash][]byte{
			parent.Hash: parentValue[8:], child.Hash: childValue[8:],
		}
		for _, item := range items {
			var encoded bytes.Buffer
			if err := item.Tx.Serialize(&encoded); err != nil {
				return err
			}
			if !bytes.Equal(encoded.Bytes(), want[item.TxID]) ||
				len(item.Tx.TxIn[0].Witness) == 0 {

				t.Fatalf("snapshot changed witnessed transaction %v", item.TxID)
			}
			delete(want, item.TxID)
		}
		if len(want) != 0 {
			t.Fatalf("missing transaction from snapshot: %v", want)
		}
		for _, limits := range [][2]uint64{{1, 1 << 20}, {2, 1}} {
			limited, err := store.SnapshotUnminedTxs(
				ns, int(limits[0]), limits[1],
			)
			if err == nil || limited != nil {
				t.Fatal("limit did not fail closed")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotUnminedTxsRejectsCorruptRecord(t *testing.T) {
	valid, value := snapshotTestRecord(t, chainhash.Hash{1})
	badKey := bytes.Repeat([]byte{0xff}, chainhash.HashSize)
	cases := []struct {
		name  string
		key   []byte
		value []byte
	}{
		{"short key", []byte{1}, value},
		{"long key", append(bytes.Clone(valid.Hash[:]), 0), value},
		{"short value", badKey, value[:7]},
		{"trailing bytes", badKey, append(bytes.Clone(value), 0)},
		{"wrong transaction key", badKey, value},
		{"truncated transaction", badKey, value[:len(value)-1]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, db, err := testStore(t)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
				ns := tx.ReadWriteBucket(namespaceKey)
				if err := putRawUnmined(ns, valid.Hash[:], value); err != nil {
					return err
				}
				return putRawUnmined(ns, tc.key, tc.value)
			})
			if err != nil {
				t.Fatal(err)
			}
			err = walletdb.View(db, func(tx walletdb.ReadTx) error {
				items, err := store.SnapshotUnminedTxs(
					tx.ReadBucket(namespaceKey), 2, 1<<20,
				)
				if err == nil || items != nil {
					t.Fatal("corrupt record returned a partial snapshot")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnapshotUnminedTxsRejectsMissingStoreAndLimits(t *testing.T) {
	store, db, err := testStore(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if items, err := store.SnapshotUnminedTxs(nil, 1, 1); err == nil || items != nil {
		t.Fatal("nil namespace was accepted")
	}
	err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
		_, err := tx.CreateTopLevelBucket([]byte("empty"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = walletdb.View(db, func(tx walletdb.ReadTx) error {
		if items, err := store.SnapshotUnminedTxs(
			tx.ReadBucket([]byte("empty")), 1, 1,
		); err == nil || items != nil {

			t.Fatal("missing unmined bucket was accepted")
		}
		for _, limits := range [][2]uint64{{0, 1}, {1, 0}} {
			if items, err := store.SnapshotUnminedTxs(
				tx.ReadBucket(namespaceKey), int(limits[0]), limits[1],
			); err == nil || items != nil {

				t.Fatal("invalid limits were accepted")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
