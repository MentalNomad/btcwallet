package btgservice

import (
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/chain"
	"github.com/btcsuite/btcwallet/wtxmgr"
)

func TestWithdrawalRejectsUnqualifiedWitnessVersion(t *testing.T) {
	keys := newKey(t)
	prevScript, err := txscript.PayToAddrScript(keys.address)
	if err != nil {
		t.Fatal(err)
	}
	deposit := Deposit{Output: wire.TxOut{Value: 50_000, PkScript: prevScript}}
	destination, err := btcutil.NewAddressTaproot(make([]byte, 32), keys.ChainParams())
	if err != nil {
		t.Fatal(err)
	}
	if tx, err := SignWithdrawal(deposit, destination, 1_000, keys); err == nil || tx != nil {
		t.Fatal("signed a withdrawal to an unsupported witness version")
	}
}

func TestReceiptReplay(t *testing.T) {
	script := []byte{0x51}
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&wire.OutPoint{}, nil, nil))
	tx.AddTxOut(wire.NewTxOut(50_000, script))
	tx.AddTxOut(wire.NewTxOut(25_000, []byte{0x52}))
	rec, err := wtxmgr.NewTxRecordFromMsgTx(tx, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	original := wtxmgr.BlockMeta{Block: wtxmgr.Block{Hash: chainhash.Hash{1}, Height: 42}}
	replacement := wtxmgr.BlockMeta{Block: wtxmgr.Block{Hash: chainhash.Hash{2}, Height: 42}}
	deposits := make(map[wire.OutPoint]Deposit)
	credit := func(block *wtxmgr.BlockMeta) {
		ApplyNotification(deposits, script, chain.FilteredBlockConnected{
			Block: block, RelevantTxs: []*wtxmgr.TxRecord{rec},
		})
	}
	credit(&original)
	credit(&original)
	credit(&replacement)
	ApplyNotification(deposits, script, chain.BlockDisconnected(original))
	got := deposits[wire.OutPoint{Hash: tx.TxHash()}]
	if len(deposits) != 1 || got.Block != replacement.Hash || got.Output.Value != 50_000 {
		t.Fatal("replayed notifications changed the canonical deposit")
	}
	ApplyNotification(deposits, script, chain.BlockDisconnected(replacement))
	if len(deposits) != 0 {
		t.Fatal("deposit survived a disconnect of its confirming block")
	}
}
