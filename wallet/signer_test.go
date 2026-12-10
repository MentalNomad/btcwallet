// Copyright (c) 2020 The btcsuite developers
// Use of this source code is governed by an ISC
// license that can be found in the LICENSE file.

package wallet

import (
	"fmt"
	"testing"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/stretchr/testify/require"
)

// TestComputeInputScript checks that the wallet can create the full
// witness script for a witness output.
func TestComputeInputScript(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name              string
		scope             waddrmgr.KeyScope
		expectedScriptLen int
	}{{
		name:              "BIP084 P2WKH",
		scope:             waddrmgr.KeyScopeBIP0084,
		expectedScriptLen: 0,
	}, {
		name:              "BIP049 nested P2WKH",
		scope:             waddrmgr.KeyScopeBIP0049Plus,
		expectedScriptLen: 23,
	}}

	w, cleanup := testWallet(t)
	defer cleanup()

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			runTestCase(t, w, tc.scope, tc.expectedScriptLen)
		})
	}
}

func TestComputeInputScriptBTGForkID(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name  string
		scope waddrmgr.KeyScope
	}{
		{name: "native P2WPKH", scope: waddrmgr.KeyScopeBIP0084},
		{name: "nested P2WPKH", scope: waddrmgr.KeyScopeBIP0049Plus},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			testBTGSigningForScope(t, testCase.scope)
		})
	}
}

func testBTGSigningForScope(t *testing.T, scope waddrmgr.KeyScope) {
	t.Helper()

	w, cleanup := testWalletWithParams(t, &chaincfg.BTGRegressionNetParams)
	defer cleanup()

	address, err := w.CurrentAddress(0, scope)
	require.NoError(t, err)
	prevScript, err := txscript.PayToAddrScript(address)
	require.NoError(t, err)

	const inputValue = int64(100_000)

	prevTx := &wire.MsgTx{
		TxIn:  []*wire.TxIn{{}},
		TxOut: []*wire.TxOut{wire.NewTxOut(inputValue, prevScript)},
	}
	addUtxo(t, w, prevTx)
	spendTx := &wire.MsgTx{
		TxIn: []*wire.TxIn{{
			PreviousOutPoint: wire.OutPoint{
				Hash:  prevTx.TxHash(),
				Index: 0,
			},
		}},
		TxOut: []*wire.TxOut{wire.NewTxOut(
			inputValue-1_000, []byte{txscript.OP_TRUE},
		)},
	}
	prevFetcher := txscript.NewCannedPrevOutputFetcher(prevScript, inputValue)
	sigHashes := txscript.NewTxSigHashes(spendTx, prevFetcher)

	for _, hashType := range []txscript.SigHashType{
		txscript.SigHashAll,
		txscript.SigHashAll | txscript.SigHashForkID,
	} {
		witness, sigScript, err := w.ComputeInputScript(
			spendTx, prevTx.TxOut[0], 0, sigHashes, hashType, nil,
		)
		require.NoError(t, err)
		require.Len(t, witness, 2)
		require.Equal(t, byte(txscript.SigHashAll|txscript.SigHashForkID),
			witness[0][len(witness[0])-1])
		spendTx.TxIn[0].Witness = witness
		spendTx.TxIn[0].SignatureScript = sigScript

		require.NoError(t, validateMsgTx(
			spendTx, [][]byte{prevScript},
			[]btcutil.Amount{btcutil.Amount(inputValue)}, w.chainParams,
		))
	}
}

func TestComputeInputScriptBTGRejectsUnsupportedSighashes(t *testing.T) {
	t.Parallel()

	w, cleanup := testWalletWithParams(t, &chaincfg.BTGRegressionNetParams)
	defer cleanup()

	nativeAddress, err := w.CurrentAddress(0, waddrmgr.KeyScopeBIP0084)
	require.NoError(t, err)
	nativeScript, err := txscript.PayToAddrScript(nativeAddress)
	require.NoError(t, err)

	unsupportedSighashTx := &wire.MsgTx{
		TxIn:  []*wire.TxIn{{}},
		TxOut: []*wire.TxOut{wire.NewTxOut(1, []byte{txscript.OP_TRUE})},
	}

	for _, hashType := range []txscript.SigHashType{
		txscript.SigHashDefault,
		txscript.SigHashNone,
		txscript.SigHashSingle,
		txscript.SigHashAll | txscript.SigHashAnyOneCanPay,
		txscript.SigHashAll | txscript.SigHashForkID |
			txscript.SigHashAnyOneCanPay,
		txscript.SigHashNone | txscript.SigHashForkID,
		txscript.SigHashType(0x10041),
	} {
		_, _, err = w.ComputeInputScript(
			unsupportedSighashTx, wire.NewTxOut(1, nativeScript), 0,
			txscript.NewTxSigHashes(unsupportedSighashTx,
				txscript.NewCannedPrevOutputFetcher(nativeScript, 1)),
			hashType, nil,
		)
		require.Error(t, err)
	}
}

func TestComputeInputScriptBTGRejectsUnsupportedScopes(t *testing.T) {
	t.Parallel()

	for _, scope := range []waddrmgr.KeyScope{
		waddrmgr.KeyScopeBIP0044, waddrmgr.KeyScopeBIP0086,
	} {
		t.Run(fmt.Sprintf("scope %v", scope), func(t *testing.T) {
			t.Parallel()

			w, cleanup := testWalletWithParams(
				t, &chaincfg.BTGRegressionNetParams,
			)
			defer cleanup()

			testBTGUnsupportedScope(t, w, scope)
		})
	}
}

func testBTGUnsupportedScope(t *testing.T, w *Wallet,
	scope waddrmgr.KeyScope) {

	t.Helper()

	address, err := w.CurrentAddress(0, scope)
	require.NoError(t, err)
	pkScript, err := txscript.PayToAddrScript(address)
	require.NoError(t, err)

	unsupportedTx := &wire.MsgTx{
		TxIn:  []*wire.TxIn{{}},
		TxOut: []*wire.TxOut{wire.NewTxOut(1, []byte{txscript.OP_TRUE})},
	}
	_, _, err = w.ComputeInputScript(
		unsupportedTx, wire.NewTxOut(1, pkScript), 0,
		txscript.NewTxSigHashes(unsupportedTx,
			txscript.NewCannedPrevOutputFetcher(pkScript, 1)),
		txscript.SigHashAll, nil,
	)
	require.Error(t, err)
}

func TestBTGLegacySignTransactionUnsupported(t *testing.T) {
	t.Parallel()

	w, cleanup := testWalletWithParams(t, &chaincfg.BTGRegressionNetParams)
	defer cleanup()

	_, err := w.SignTransaction(
		&wire.MsgTx{}, txscript.SigHashAll, nil, nil, nil,
	)
	require.Error(t, err)
}

func runTestCase(t *testing.T, w *Wallet, scope waddrmgr.KeyScope,
	scriptLen int) {

	// Create an address we can use to send some coins to.
	addr, err := w.CurrentAddress(0, scope)
	if err != nil {
		t.Fatalf("unable to get current address: %v", addr)
	}
	p2shAddr, err := txscript.PayToAddrScript(addr)
	if err != nil {
		t.Fatalf("unable to convert wallet address to p2sh: %v", err)
	}

	// Add an output paying to the wallet's address to the database.
	utxOut := wire.NewTxOut(100000, p2shAddr)
	incomingTx := &wire.MsgTx{
		TxIn:  []*wire.TxIn{{}},
		TxOut: []*wire.TxOut{utxOut},
	}
	addUtxo(t, w, incomingTx)

	// Create a transaction that spends the UTXO created above and spends to
	// the same address again.
	prevOut := wire.OutPoint{
		Hash:  incomingTx.TxHash(),
		Index: 0,
	}
	outgoingTx := &wire.MsgTx{
		TxIn: []*wire.TxIn{{
			PreviousOutPoint: prevOut,
		}},
		TxOut: []*wire.TxOut{utxOut},
	}
	fetcher := txscript.NewCannedPrevOutputFetcher(
		utxOut.PkScript, utxOut.Value,
	)
	sigHashes := txscript.NewTxSigHashes(outgoingTx, fetcher)

	// Compute the input script to spend the UTXO now.
	witness, script, err := w.ComputeInputScript(
		outgoingTx, utxOut, 0, sigHashes, txscript.SigHashAll, nil,
	)
	if err != nil {
		t.Fatalf("error computing input script: %v", err)
	}
	if len(script) != scriptLen {
		t.Fatalf("unexpected script length, got %d wanted %d",
			len(script), scriptLen)
	}
	if len(witness) != 2 {
		t.Fatalf("unexpected witness stack length, got %d, wanted %d",
			len(witness), 2)
	}

	// Finally verify that the created witness is valid.
	outgoingTx.TxIn[0].Witness = witness
	outgoingTx.TxIn[0].SignatureScript = script
	err = validateMsgTx(
		outgoingTx, [][]byte{utxOut.PkScript}, []btcutil.Amount{100000},
	)
	if err != nil {
		t.Fatalf("error validating tx: %v", err)
	}
}
