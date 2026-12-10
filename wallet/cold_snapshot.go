package wallet

import (
	"errors"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcwallet/walletdb"
	"github.com/btcsuite/btcwallet/wtxmgr"
)

const (
	coldSnapshotMaxRecords        = 10000
	coldSnapshotMaxEstimatedBytes = 128 << 20
)

var (
	errSnapshotWalletNotOpen = errors.New(
		"wallet transaction store is not open",
	)
	errSnapshotNamespaceMissing = errors.New(
		"wallet transaction namespace is missing",
	)
	errSnapshotDatabaseParamsRequired = errors.New(
		"wallet database and chain parameters are required",
	)
)

// SnapshotUnminedTxs reads the same unmined transaction namespace used by
// wallet resend. It does not synchronize with the chain or authorize sends.
func (w *Wallet) SnapshotUnminedTxs() ([]wtxmgr.UnminedSnapshot, error) {
	if w == nil || w.db == nil || w.TxStore == nil {
		return nil, errSnapshotWalletNotOpen
	}

	var snapshot []wtxmgr.UnminedSnapshot

	err := walletdb.View(w.db, func(tx walletdb.ReadTx) error {
		ns := tx.ReadBucket(wtxmgrNamespaceKey)
		if ns == nil {
			return errSnapshotNamespaceMissing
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

// SnapshotUnminedTxsFromDB inspects an existing wallet transaction store
// without opening a Wallet, running migrations, or starting wallet goroutines.
// Callers inspecting a stopped wallet should supply a read-only database
// handle. The returned signed transactions must remain private and cannot
// authorize publication or establish that older transactions were never sent.
func SnapshotUnminedTxsFromDB(db walletdb.DB, params *chaincfg.Params) (
	[]wtxmgr.UnminedSnapshot, error) {

	if db == nil || params == nil {
		return nil, errSnapshotDatabaseParamsRequired
	}

	var snapshot []wtxmgr.UnminedSnapshot

	err := walletdb.View(db, func(tx walletdb.ReadTx) error {
		ns := tx.ReadBucket(wtxmgrNamespaceKey)
		if ns == nil {
			return errSnapshotNamespaceMissing
		}

		store, err := wtxmgr.Open(ns, params)
		if err != nil {
			return err
		}

		snapshot, err = store.SnapshotUnminedTxs(
			ns, coldSnapshotMaxRecords, coldSnapshotMaxEstimatedBytes,
		)

		return err
	})
	if err != nil {
		return nil, err
	}

	return snapshot, nil
}
