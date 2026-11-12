package wallet

import (
	"errors"

	"github.com/btcsuite/btcwallet/walletdb"
	"github.com/btcsuite/btcwallet/wtxmgr"
)

const (
	coldSnapshotMaxRecords        = 10000
	coldSnapshotMaxEstimatedBytes = 128 << 20
)

// SnapshotUnminedTxs reads the same unmined transaction namespace used by
// wallet resend. It does not synchronize with the chain or authorize sends.
func (w *Wallet) SnapshotUnminedTxs() ([]wtxmgr.UnminedSnapshot, error) {
	if w == nil || w.db == nil || w.TxStore == nil {
		return nil, errors.New("wallet transaction store is not open")
	}

	var snapshot []wtxmgr.UnminedSnapshot
	err := walletdb.View(w.db, func(tx walletdb.ReadTx) error {
		ns := tx.ReadBucket(wtxmgrNamespaceKey)
		if ns == nil {
			return errors.New("wallet transaction namespace is missing")
		}
		var err error
		snapshot, err = w.TxStore.SnapshotUnminedTxs(
			ns, coldSnapshotMaxRecords, coldSnapshotMaxEstimatedBytes,
		)
		return err
	})
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}
