package wtxmgr

import (
	"bytes"
	"fmt"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/walletdb"
)

// UnminedSnapshot is a detached, read-only view of one wallet transaction.
// Its transaction must not be used as permission to publish it.
type UnminedSnapshot struct {
	TxID chainhash.Hash
	Tx   *wire.MsgTx
}

// SnapshotUnminedTxs reads every unmined record without changing wallet state.
// It fails rather than returning a partial view if the store is malformed or
// exceeds either limit. maxEstimatedBytes includes a conservative allowance
// for decoded transactions and per-record overhead, not just on-disk bytes.
func (s *Store) SnapshotUnminedTxs(ns walletdb.ReadBucket,
	maxRecords int, maxEstimatedBytes uint64) ([]UnminedSnapshot, error) {

	if s == nil || ns == nil || maxRecords <= 0 || maxEstimatedBytes == 0 {
		return nil, storeError(ErrInput, "invalid unmined snapshot input", nil)
	}

	bucket := ns.NestedReadBucket(bucketUnmined)
	if bucket == nil {
		return nil, storeError(ErrData, "missing unmined transaction bucket", nil)
	}

	var snapshot []UnminedSnapshot
	var estimatedBytes uint64
	err := bucket.ForEach(func(k, v []byte) error {
		if len(snapshot) >= maxRecords {
			return storeError(ErrData, "unmined transaction count exceeds snapshot limit", nil)
		}
		if len(k) != chainhash.HashSize || len(v) < 8 ||
			len(v)-8 > wire.MaxBlockPayload {

			return storeError(ErrData, "invalid unmined transaction record size", nil)
		}

		// The per-record payload is capped above, so this multiplication
		// cannot overflow uint64. Check the remaining budget before decode.
		cost := uint64(4096) + 32*uint64(len(k)+len(v))
		if cost > maxEstimatedBytes-estimatedBytes {
			return storeError(ErrData, "unmined transaction bytes exceed snapshot limit", nil)
		}
		estimatedBytes += cost

		var txID chainhash.Hash
		copy(txID[:], k)
		reader := bytes.NewReader(v[8:])
		var msg wire.MsgTx
		if err := msg.Deserialize(reader); err != nil {
			return storeError(ErrData, "invalid unmined transaction encoding", err)
		}
		if reader.Len() != 0 || msg.TxHash() != txID {
			return storeError(ErrData, "unmined transaction does not match its key or length", nil)
		}
		var encoded bytes.Buffer
		if err := msg.Serialize(&encoded); err != nil {
			return storeError(ErrData, "cannot reserialize unmined transaction", err)
		}
		if !bytes.Equal(encoded.Bytes(), v[8:]) {
			return storeError(ErrData, "noncanonical unmined transaction encoding", nil)
		}

		snapshot = append(snapshot, UnminedSnapshot{TxID: txID, Tx: &msg})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot unmined transactions: %w", err)
	}
	return snapshot, nil
}
