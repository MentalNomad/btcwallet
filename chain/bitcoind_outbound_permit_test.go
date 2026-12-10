package chain

import (
	"testing"

	"github.com/btcsuite/btcd/wire"
	"github.com/stretchr/testify/require"
)

// TestBitcoindClientOutboundDeferral checks both Core send entry points return
// a typed local deferral before touching an unavailable RPC connection. The
// wallet relies on this identity to retain its persisted unmined record.
func TestBitcoindClientOutboundDeferral(t *testing.T) {
	t.Parallel()

	client := &BitcoindClient{}
	cause := errTestReconciliationPending
	permitCalls := 0
	releaseCalls := 0
	require.NoError(t, client.SetOutboundPermit(func(
		txns []*wire.MsgTx) (func(), error) {

		permitCalls++

		require.Len(t, txns, 1)

		return func() { releaseCalls++ }, cause
	}))
	tx := wire.NewMsgTx(2)
	_, err := client.SendRawTransaction(tx, false)
	require.ErrorIs(t, err, ErrOutboundDeferred)
	require.ErrorIs(t, err, cause)
	_, err = client.SubmitPackage([]*wire.MsgTx{tx}, nil)
	require.ErrorIs(t, err, ErrOutboundDeferred)
	require.ErrorIs(t, err, cause)
	require.Equal(t, 2, permitCalls)
	require.Equal(t, 2, releaseCalls)
	require.Error(t, client.SetOutboundPermit(func(
		[]*wire.MsgTx) (func(), error) {

		return func() {}, nil
	}))
}

func TestBitcoindClientOutboundPermitRequiresRelease(t *testing.T) {
	t.Parallel()

	client := &BitcoindClient{}
	require.NoError(t, client.SetOutboundPermit(func(
		[]*wire.MsgTx) (func(), error) {

		return nil, nil //nolint:nilnil // Simulate a missing release hook.
	}))
	_, err := client.SendRawTransaction(wire.NewMsgTx(2), false)
	require.ErrorIs(t, err, ErrOutboundDeferred)
}

// TestOutboundSnapshotIsolatesPolicyAndCaller checks both one-transaction
// and package inputs. Mutating a policy or caller copy after validation must
// not alter the bytes retained for the Core send.
func TestOutboundSnapshotIsolatesPolicyAndCaller(t *testing.T) {
	t.Parallel()

	for _, count := range []int{1, 2} {
		txns := make([]*wire.MsgTx, count)

		expected := make([]*wire.MsgTx, count)
		for i := range txns {
			tx := wire.NewMsgTx(2)
			tx.AddTxIn(&wire.TxIn{
				PreviousOutPoint: wire.OutPoint{Index: uint32(i)},
				Witness:          wire.TxWitness{[]byte{byte(i + 1)}},
			})
			tx.AddTxOut(&wire.TxOut{
				Value: int64(i + 1), PkScript: []byte{0x51},
			})
			txns[i] = tx
			expected[i] = tx.Copy()
		}

		send, policy, err := snapshotOutbound(txns)
		require.NoError(t, err)

		for i := range txns {
			policy[i].TxIn[0].Witness[0][0] = 9
			policy[i].TxOut[0].PkScript[0] = 0x52
			policy[i].TxOut[0].Value = 99
			txns[i].LockTime = 99
		}

		require.Equal(t, expected, send)
		require.NotEqual(t, policy, send)
	}
}

// TestBitcoindClientMutatingPermitDefers checks a policy that changes its
// approved bytes cannot cause Core to receive different bytes. Both paths
// must reject before reaching the unavailable RPC connection.
func TestBitcoindClientMutatingPermitDefers(t *testing.T) {
	t.Parallel()

	client := &BitcoindClient{}
	released := 0
	require.NoError(t, client.SetOutboundPermit(func(
		txns []*wire.MsgTx) (func(), error) {

		if len(txns) == 1 {
			txns[0].TxIn[0].Witness[0][0] = 9
		} else {
			txns[0], txns[1] = txns[1], txns[0]
		}

		return func() { released++ }, nil
	}))
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(&wire.TxIn{Witness: wire.TxWitness{[]byte{1}}})
	tx.AddTxOut(&wire.TxOut{Value: 1, PkScript: []byte{0x51}})
	_, err := client.SendRawTransaction(tx, false)
	require.ErrorIs(t, err, ErrOutboundDeferred)

	child := tx.Copy()
	child.TxIn[0].PreviousOutPoint.Index = 1
	_, err = client.SubmitPackage([]*wire.MsgTx{tx, child}, nil)
	require.ErrorIs(t, err, ErrOutboundDeferred)
	require.Equal(t, 2, released)
}
