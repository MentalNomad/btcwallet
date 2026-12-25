package txauthor

import (
	"bytes"
	"errors"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

type btgTestSecrets struct {
	params *chaincfg.Params
	key    *btcec.PrivateKey
}

func (s btgTestSecrets) GetKey(btcutil.Address) (*btcec.PrivateKey, bool, error) {
	return s.key, true, nil
}

func (btgTestSecrets) GetScript(btcutil.Address) ([]byte, error) {
	return nil, errors.New("no script in test key source")
}

func (s btgTestSecrets) ChainParams() *chaincfg.Params {
	return s.params
}

func btgTestInput(t *testing.T, prevScript []byte) *wire.MsgTx {
	t.Helper()

	tx := &wire.MsgTx{
		Version: 2,
		TxIn: []*wire.TxIn{{
			PreviousOutPoint: wire.OutPoint{Index: 3},
			Sequence:         wire.MaxTxInSequenceNum,
		}},
		TxOut: []*wire.TxOut{{
			Value:    9_000,
			PkScript: []byte{txscript.OP_TRUE},
		}},
	}
	tx.TxIn[0].PreviousOutPoint.Hash[0] = 1
	_ = prevScript
	return tx
}

func verifyBTGTestInput(t *testing.T, tx *wire.MsgTx,
	prevScript []byte, amount btcutil.Amount, flags txscript.ScriptFlags) error {
	t.Helper()

	return verifyBTGTestInputs(
		t, tx, [][]byte{prevScript}, []btcutil.Amount{amount}, flags,
	)
}

func verifyBTGTestInputs(t *testing.T, tx *wire.MsgTx,
	prevScripts [][]byte, amounts []btcutil.Amount,
	flags txscript.ScriptFlags) error {
	t.Helper()

	fetcher, err := TXPrevOutFetcher(tx, prevScripts, amounts)
	if err != nil {
		return err
	}
	hashes := txscript.NewTxSigHashes(tx, fetcher)
	for i, prevScript := range prevScripts {
		engine, err := txscript.NewEngine(
			prevScript, tx, i, flags, nil, hashes, int64(amounts[i]), fetcher,
		)
		if err != nil {
			return err
		}
		if err := engine.Execute(); err != nil {
			return err
		}
	}
	return nil
}

func TestBTGWalletTxAuthorForkIDWitnessInputs(t *testing.T) {
	t.Parallel()

	params := &chaincfg.BTGRegressionNetParams
	key, _ := btcec.PrivKeyFromBytes([]byte{7})
	pubKeyHash := btcutil.Hash160(key.PubKey().SerializeCompressed())
	witnessAddress, err := btcutil.NewAddressWitnessPubKeyHash(
		pubKeyHash, params,
	)
	if err != nil {
		t.Fatal(err)
	}
	witnessProgram, err := txscript.PayToAddrScript(witnessAddress)
	if err != nil {
		t.Fatal(err)
	}
	nestedAddress, err := btcutil.NewAddressScriptHash(
		witnessProgram, params,
	)
	if err != nil {
		t.Fatal(err)
	}
	nestedScript, err := txscript.PayToAddrScript(nestedAddress)
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range []struct {
		name       string
		prevScript []byte
	}{
		{name: "native P2WPKH", prevScript: witnessProgram},
		{name: "nested P2WPKH", prevScript: nestedScript},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			tx := btgTestInput(t, testCase.prevScript)
			tx.TxIn[0].SignatureScript = []byte{txscript.OP_TRUE}
			const amount = btcutil.Amount(10_000)
			err := AddAllInputScripts(
				tx, [][]byte{testCase.prevScript}, []btcutil.Amount{amount},
				btgTestSecrets{params: params, key: key},
			)
			if err != nil {
				t.Fatalf("author BTG witness input: %v", err)
			}
			if len(tx.TxIn[0].Witness) != 2 ||
				tx.TxIn[0].Witness[0][len(tx.TxIn[0].Witness[0])-1] != 0x41 {

				t.Fatalf("ForkID signature suffix is not 0x41: %x", tx.TxIn[0].Witness)
			}
			if err := verifyBTGTestInput(
				t, tx, testCase.prevScript, amount,
				txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
			); err != nil {

				t.Fatalf("BTG ForkID witness failed VM validation: %v", err)
			}

			if err := verifyBTGTestInput(
				t, tx, testCase.prevScript, amount+1,
				txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
			); err == nil {

				t.Fatal("BTG ForkID signature verified with the wrong input amount")
			}

			if err := verifyBTGTestInput(
				t, tx, testCase.prevScript, amount,
				txscript.StandardVerifyFlags,
			); err == nil {

				t.Fatal("BTG ForkID signature verified without ForkID activation")
			}

			for _, mutateOutput := range []struct {
				name   string
				mutate func(*wire.TxOut)
			}{
				{
					name: "value",
					mutate: func(output *wire.TxOut) {
						output.Value++
					},
				},
				{
					name: "script",
					mutate: func(output *wire.TxOut) {
						output.PkScript = []byte{txscript.OP_FALSE}
					},
				},
			} {
				t.Run("changed output "+mutateOutput.name, func(t *testing.T) {
					mutatedTx := tx.Copy()
					mutateOutput.mutate(mutatedTx.TxOut[0])
					if err := verifyBTGTestInput(
						t, mutatedTx, testCase.prevScript, amount,
						txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
					); err == nil {

						t.Fatalf("signature verified after changing output %s",
							mutateOutput.name)
					}
				})
			}
		})
	}
}

func TestBTGWalletTxAuthorForkIDSharedCacheAmounts(t *testing.T) {
	t.Parallel()

	params := &chaincfg.BTGRegressionNetParams
	key, _ := btcec.PrivKeyFromBytes([]byte{11})
	address, err := btcutil.NewAddressWitnessPubKeyHash(
		btcutil.Hash160(key.PubKey().SerializeCompressed()), params,
	)
	if err != nil {
		t.Fatal(err)
	}
	prevScript, err := txscript.PayToAddrScript(address)
	if err != nil {
		t.Fatal(err)
	}
	amounts := []btcutil.Amount{12_000, 22_000}
	tx := &wire.MsgTx{
		Version: 2,
		TxIn: []*wire.TxIn{
			{PreviousOutPoint: wire.OutPoint{Hash: [32]byte{1}, Index: 0}},
			{PreviousOutPoint: wire.OutPoint{Hash: [32]byte{2}, Index: 1}},
		},
		TxOut: []*wire.TxOut{{
			Value:    int64(amounts[0] + amounts[1] - 1_000),
			PkScript: []byte{txscript.OP_TRUE},
		}},
	}
	prevScripts := [][]byte{prevScript, prevScript}
	if err := AddAllInputScripts(
		tx, prevScripts, amounts,
		btgTestSecrets{params: params, key: key},
	); err != nil {
		t.Fatalf("author two BTG inputs with shared cache: %v", err)
	}
	for i, input := range tx.TxIn {
		if len(input.Witness) != 2 || input.Witness[0][len(input.Witness[0])-1] != 0x41 {
			t.Fatalf("input %d signature suffix is not 0x41: %x", i, input.Witness)
		}
	}
	if err := verifyBTGTestInputs(
		t, tx, prevScripts, amounts,
		txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
	); err != nil {
		t.Fatalf("two BTG signatures with distinct amounts failed validation: %v", err)
	}
}

func TestBTGWalletTxAuthorRejectsUnsupportedInputs(t *testing.T) {
	t.Parallel()

	params := &chaincfg.BTGRegressionNetParams
	key, _ := btcec.PrivKeyFromBytes([]byte{8})
	pkHash := btcutil.Hash160(key.PubKey().SerializeCompressed())
	legacyAddress, err := btcutil.NewAddressPubKeyHash(pkHash, params)
	if err != nil {
		t.Fatal(err)
	}
	legacyScript, err := txscript.PayToAddrScript(legacyAddress)
	if err != nil {
		t.Fatal(err)
	}
	witnessScriptHash, err := btcutil.NewAddressWitnessScriptHash(
		bytes.Repeat([]byte{1}, 32), params,
	)
	if err != nil {
		t.Fatal(err)
	}
	p2wsh, err := txscript.PayToAddrScript(witnessScriptHash)
	if err != nil {
		t.Fatal(err)
	}
	taproot := append([]byte{txscript.OP_1, 32}, bytes.Repeat([]byte{2}, 32)...)

	for _, testCase := range []struct {
		name   string
		script []byte
	}{
		{name: "legacy P2PKH", script: legacyScript},
		{name: "P2WSH", script: p2wsh},
		{name: "Taproot", script: taproot},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			tx := btgTestInput(t, testCase.script)
			err := AddAllInputScripts(
				tx, [][]byte{testCase.script}, []btcutil.Amount{10_000},
				btgTestSecrets{params: params, key: key},
			)
			if err == nil {
				t.Fatalf("BTG txauthor accepted unsupported %s input", testCase.name)
			}
		})
	}

	// A P2SH output with a non-witness redeem script must not be mistaken for
	// nested P2WPKH, even when the secrets source returns a valid private key.
	p2pkhAddress, err := btcutil.NewAddressPubKeyHash(pkHash, params)
	if err != nil {
		t.Fatal(err)
	}
	p2pkhScript, err := txscript.PayToAddrScript(p2pkhAddress)
	if err != nil {
		t.Fatal(err)
	}
	nonWitnessP2SHAddress, err := btcutil.NewAddressScriptHash(
		p2pkhScript, params,
	)
	if err != nil {
		t.Fatal(err)
	}
	nonWitnessP2SH, err := txscript.PayToAddrScript(nonWitnessP2SHAddress)
	if err != nil {
		t.Fatal(err)
	}
	nonWitnessTx := btgTestInput(t, nonWitnessP2SH)
	if err := AddAllInputScripts(
		nonWitnessTx, [][]byte{nonWitnessP2SH}, []btcutil.Amount{10_000},
		btgTestSecrets{params: params, key: key},
	); err == nil {
		t.Fatal("BTG txauthor accepted a P2SH output without a witness redeem script")
	}

	// A key for a different witness program must fail before producing a
	// signature for the requested output.
	otherKey, _ := btcec.PrivKeyFromBytes([]byte{10})
	otherSecrets := btgTestSecrets{params: params, key: otherKey}
	nativeAddress, err := btcutil.NewAddressWitnessPubKeyHash(
		btcutil.Hash160(key.PubKey().SerializeCompressed()), params,
	)
	if err != nil {
		t.Fatal(err)
	}
	nativeScript, err := txscript.PayToAddrScript(nativeAddress)
	if err != nil {
		t.Fatal(err)
	}
	wrongKeyTx := btgTestInput(t, nativeScript)
	if err := AddAllInputScripts(
		wrongKeyTx, [][]byte{nativeScript}, []btcutil.Amount{10_000},
		otherSecrets,
	); err == nil {
		t.Fatal("BTG txauthor accepted a key that does not match the witness program")
	}

	// If a later input fails validation, an earlier valid input must not leave
	// a signature attached to the caller's transaction.
	partialTx := &wire.MsgTx{
		Version: 2,
		TxIn: []*wire.TxIn{
			{PreviousOutPoint: wire.OutPoint{Hash: [32]byte{1}}},
			{PreviousOutPoint: wire.OutPoint{Hash: [32]byte{2}}},
		},
		TxOut: []*wire.TxOut{{Value: 1, PkScript: []byte{txscript.OP_TRUE}}},
	}
	partialTx.TxIn[0].SignatureScript = []byte{txscript.OP_TRUE}
	original := partialTx.Copy()
	if err := AddAllInputScripts(
		partialTx, [][]byte{nativeScript, p2pkhScript},
		[]btcutil.Amount{10_000, 10_000},
		btgTestSecrets{params: params, key: key},
	); err == nil {
		t.Fatal("BTG txauthor accepted a transaction with an unsupported later input")
	}
	for i, input := range partialTx.TxIn {
		before := original.TxIn[i].SignatureScript
		if !bytes.Equal(input.SignatureScript, before) ||
			len(input.Witness) != 0 {

			t.Fatalf("BTG txauthor left input %d partially signed after failure", i)
		}
	}
}

func TestBitcoinTxAuthorPreservesLegacyAndWitnessDigests(t *testing.T) {
	t.Parallel()

	params := &chaincfg.RegressionNetParams
	key, _ := btcec.PrivKeyFromBytes([]byte{9})
	pkHash := btcutil.Hash160(key.PubKey().SerializeCompressed())
	witnessAddress, err := btcutil.NewAddressWitnessPubKeyHash(pkHash, params)
	if err != nil {
		t.Fatal(err)
	}
	witnessScript, err := txscript.PayToAddrScript(witnessAddress)
	if err != nil {
		t.Fatal(err)
	}
	legacyAddress, err := btcutil.NewAddressPubKeyHash(pkHash, params)
	if err != nil {
		t.Fatal(err)
	}
	legacyScript, err := txscript.PayToAddrScript(legacyAddress)
	if err != nil {
		t.Fatal(err)
	}

	for _, prevScript := range [][]byte{witnessScript, legacyScript} {
		tx := btgTestInput(t, prevScript)
		amount := btcutil.Amount(10_000)
		if err := AddAllInputScripts(
			tx, [][]byte{prevScript}, []btcutil.Amount{amount},
			btgTestSecrets{params: params, key: key},
		); err != nil {
			t.Fatalf("Bitcoin txauthor behavior changed: %v", err)
		}
		if len(tx.TxIn[0].Witness) > 0 {
			if got := tx.TxIn[0].Witness[0][len(tx.TxIn[0].Witness[0])-1]; got != 0x01 {
				t.Fatalf("Bitcoin witness suffix = 0x%x, want 0x01", got)
			}
		}
		if err := verifyBTGTestInput(
			t, tx, prevScript, amount, txscript.StandardVerifyFlags,
		); err != nil {
			t.Fatalf("Bitcoin standard VM validation failed: %v", err)
		}
	}

	// A generic Bitcoin witness digest cannot be accepted under BTG's explicit
	// ForkID VM rule, even when its previous-output amount is correct.
	btgAddress, err := btcutil.NewAddressWitnessPubKeyHash(pkHash,
		&chaincfg.BTGRegressionNetParams)
	if err != nil {
		t.Fatal(err)
	}
	btgScript, err := txscript.PayToAddrScript(btgAddress)
	if err != nil {
		t.Fatal(err)
	}
	btgTx := btgTestInput(t, btgScript)
	amount := btcutil.Amount(10_000)
	fetcher, err := TXPrevOutFetcher(
		btgTx, [][]byte{btgScript}, []btcutil.Amount{amount},
	)
	if err != nil {
		t.Fatal(err)
	}
	hashes := txscript.NewTxSigHashes(btgTx, fetcher)
	witness, err := txscript.WitnessSignature(
		btgTx, hashes, 0, int64(amount), btgScript,
		txscript.SigHashAll, key, true,
	)
	if err != nil {
		t.Fatal(err)
	}
	btgTx.TxIn[0].Witness = witness
	if got := witness[0][len(witness[0])-1]; got != 0x01 {
		t.Fatalf("generic Bitcoin API suffix = 0x%x, want 0x01", got)
	}
	if err := verifyBTGTestInput(
		t, btgTx, btgScript, amount,
		txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
	); err == nil {
		t.Fatal("BTG VM accepted generic Bitcoin digest with suffix 0x01")
	}

	// A descriptor can carry an already-qualified 0x41 suffix, but that must
	// not make a Bitcoin digest valid: the sighash preimage itself differs.
	forkIDSuffixTx := btgTx.Copy()
	forkIDSuffixSig := append([]byte(nil), witness[0]...)
	forkIDSuffixSig[len(forkIDSuffixSig)-1] = 0x41
	forkIDSuffixTx.TxIn[0].Witness = wire.TxWitness{
		forkIDSuffixSig, append([]byte(nil), witness[1]...),
	}
	if err := verifyBTGTestInput(
		t, forkIDSuffixTx, btgScript, amount,
		txscript.StandardVerifyFlags|txscript.ScriptVerifyForkID,
	); err == nil {
		t.Fatal("BTG VM accepted Bitcoin digest after only changing suffix to 0x41")
	}
}
