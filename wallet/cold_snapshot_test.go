package wallet

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/walletdb"
	_ "github.com/btcsuite/btcwallet/walletdb/bdb"
	"github.com/btcsuite/btcwallet/wtxmgr"
	"github.com/stretchr/testify/require"
)

func TestSnapshotUnminedTxsUsesResendStore(t *testing.T) {
	t.Parallel()

	w, cleanup := testWallet(t)
	defer cleanup()

	rec, err := wtxmgr.NewTxRecord(TstSerializedTx, time.Unix(123, 0))
	require.NoError(t, err)
	err = walletdb.Update(w.db, func(tx walletdb.ReadWriteTx) error {
		return w.TxStore.InsertTx(
			tx.ReadWriteBucket(wtxmgrNamespaceKey), rec, nil,
		)
	})
	require.NoError(t, err)

	items, err := w.SnapshotUnminedTxs()
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, rec.Hash, items[0].TxID)
	require.Equal(t, rec.Hash, items[0].Tx.TxHash())

	txs, err := unminedTxs(w)
	require.NoError(t, err)
	require.Len(t, txs, 1)
	require.Equal(t, rec.Hash, txs[0].TxHash())
}

func TestSnapshotUnminedTxsFromReadOnlyDB(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "wallet.db")
	rec, err := wtxmgr.NewTxRecord(TstSerializedTx, time.Unix(123, 0))
	require.NoError(t, err)
	createSnapshotTestDB(t, path, rec, nil, true)
	before := readSnapshotDBFile(t, path)

	ro, err := walletdb.Open("bdb", path, false, time.Second, true)
	require.NoError(t, err)
	items, err := SnapshotUnminedTxsFromDB(ro, &chaincfg.TestNet3Params)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, rec.Hash, items[0].TxID)
	require.NoError(t, ro.Close())
	require.Equal(t, sha256.Sum256(before),
		sha256.Sum256(readSnapshotDBFile(t, path)))

	items, err = SnapshotUnminedTxsFromDB(nil, &chaincfg.TestNet3Params)
	require.Nil(t, items)
	require.ErrorIs(t, err, errSnapshotDatabaseParamsRequired)
	items, err = SnapshotUnminedTxsFromDB(nil, nil)
	require.Nil(t, items)
	require.ErrorIs(t, err, errSnapshotDatabaseParamsRequired)
}

func TestSnapshotUnminedTxsFromDBRejectsMissingOrOldStore(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		version     []byte
		hasDatabase bool
	}{
		{name: "missing namespace"},
		{name: "old schema", version: []byte{0, 0, 0, 0}, hasDatabase: true},
		{name: "corrupt schema", version: []byte{1}, hasDatabase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "wallet.db")
			createSnapshotTestDB(t, path, nil, tc.version,
				tc.hasDatabase)
			before := readSnapshotDBFile(t, path)
			ro, err := walletdb.Open("bdb", path, false, time.Second, true)
			require.NoError(t, err)

			items, err := SnapshotUnminedTxsFromDB(
				ro, &chaincfg.TestNet3Params,
			)
			require.Error(t, err)
			require.Nil(t, items)
			require.NoError(t, ro.Close())
			require.Equal(t, sha256.Sum256(before),
				sha256.Sum256(readSnapshotDBFile(t, path)))
		})
	}
}

func createSnapshotTestDB(t *testing.T, path string,
	rec *wtxmgr.TxRecord, version []byte, createNamespace bool) {

	t.Helper()

	db, err := walletdb.Create("bdb", path, false, time.Second, false)
	require.NoError(t, err)

	if !createNamespace {
		require.NoError(t, db.Close())
		return
	}

	err = walletdb.Update(db, func(tx walletdb.ReadWriteTx) error {
		ns, err := tx.CreateTopLevelBucket(wtxmgrNamespaceKey)
		if err != nil {
			return err
		}

		if rec != nil || version != nil {
			err = wtxmgr.Create(ns)
			if err != nil {
				return err
			}
		}

		if rec != nil {
			store, err := wtxmgr.Open(ns, &chaincfg.TestNet3Params)
			if err != nil {
				return err
			}

			err = store.InsertTx(ns, rec, nil)
			if err != nil {
				return err
			}
		}

		if version != nil {
			return ns.Put([]byte("vers"), version)
		}

		return nil
	})
	require.NoError(t, err)

	require.NoError(t, db.Close())
}

func readSnapshotDBFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	return data
}

func unminedTxs(w *Wallet) ([]*wire.MsgTx, error) {
	var txs []*wire.MsgTx

	err := walletdb.View(w.db, func(tx walletdb.ReadTx) error {
		var err error

		txs, err = w.TxStore.UnminedTxs(tx.ReadBucket(wtxmgrNamespaceKey))

		return err
	})

	return txs, err
}
