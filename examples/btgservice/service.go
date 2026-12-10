// Package btgservice demonstrates a Core-backed deposit watcher and a
// single-input withdrawal using the BTG chain and wallet libraries.
package btgservice

import (
	"bytes"
	"errors"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/chain"
	"github.com/btcsuite/btcwallet/wallet/txauthor"
)

// Deposit records the exact output needed by the ForkID signer and the block
// that confirmed it. Values are integer satoshis.
type Deposit struct {
	OutPoint wire.OutPoint
	Output   wire.TxOut
	Block    chainhash.Hash
	Height   int32
}

// ApplyNotification updates one address's confirmed receipts. The caller
// consumes its chain client's notification channel in order. A persistent
// service commits the updates and its block cursor in one database transaction.
func ApplyNotification(deposits map[wire.OutPoint]Deposit, script []byte, event any) {
	switch event := event.(type) {
	case chain.FilteredBlockConnected:
		for _, rec := range event.RelevantTxs {
			for i, out := range rec.MsgTx.TxOut {
				if !bytes.Equal(out.PkScript, script) {
					continue
				}
				op := wire.OutPoint{Hash: rec.Hash, Index: uint32(i)}
				deposits[op] = Deposit{
					OutPoint: op,
					Output:   wire.TxOut{Value: out.Value, PkScript: bytes.Clone(out.PkScript)},
					Block:    event.Block.Hash,
					Height:   event.Block.Height,
				}
			}
		}
	case chain.BlockDisconnected:
		for op, deposit := range deposits {
			if deposit.Block == event.Hash {
				delete(deposits, op)
			}
		}
	}
}

// SignWithdrawal spends one previously selected unspent deposit to its
// destination. The caller supplies its confirmation policy, fee and keys.
func SignWithdrawal(deposit Deposit, destination btcutil.Address, fee btcutil.Amount,
	keys txauthor.SecretsSource) (*wire.MsgTx, error) {

	if keys == nil || keys.ChainParams() == nil || keys.ChainParams().BTGActivationHeight == nil {
		return nil, errors.New("BTG chain parameters required")
	}
	if fee <= 0 || int64(fee) >= deposit.Output.Value || deposit.Output.Value > btcutil.MaxSatoshi {
		return nil, errors.New("invalid withdrawal amount or fee")
	}
	script, err := txscript.PayToAddrScript(destination)
	if err != nil {
		return nil, err
	}
	if !destination.IsForNet(keys.ChainParams()) {
		return nil, errors.New("destination belongs to another network")
	}
	if witness, ok := destination.(interface{ WitnessVersion() byte }); ok && witness.WitnessVersion() != 0 {
		return nil, errors.New("withdrawal destination uses an unsupported witness version")
	}
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&deposit.OutPoint, nil, nil))
	tx.AddTxOut(wire.NewTxOut(deposit.Output.Value-int64(fee), script))
	err = txauthor.AddAllInputScripts(tx, [][]byte{deposit.Output.PkScript},
		[]btcutil.Amount{btcutil.Amount(deposit.Output.Value)}, keys)
	if err != nil {
		return nil, err
	}
	return tx, nil
}
