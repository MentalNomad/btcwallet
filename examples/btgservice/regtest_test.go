package btgservice

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/chain"
)

type testKey struct {
	private *btcec.PrivateKey
	address btcutil.Address
}

func (k testKey) ChainParams() *chaincfg.Params { return &chaincfg.BTGRegressionNetParams }

func (k testKey) GetKey(address btcutil.Address) (*btcec.PrivateKey, bool, error) {
	if address.EncodeAddress() != k.address.EncodeAddress() {
		return nil, false, errors.New("unknown address")
	}
	return k.private, true, nil
}

func (testKey) GetScript(btcutil.Address) ([]byte, error) {
	return nil, errors.New("no redeem scripts in this test")
}

func newKey(t *testing.T) testKey {
	t.Helper()
	key, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	addr, err := btcutil.NewAddressWitnessPubKeyHash(
		btcutil.Hash160(key.PubKey().SerializeCompressed()), &chaincfg.BTGRegressionNetParams,
	)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{key, addr}
}

func newNestedKey(t *testing.T) testKey {
	t.Helper()
	key := newKey(t)
	program, err := txscript.PayToAddrScript(key.address)
	if err != nil {
		t.Fatal(err)
	}
	key.address, err = btcutil.NewAddressScriptHash(program, key.ChainParams())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// startCore creates a fresh chain with P2P disabled and loopback-only RPC.
func startCore(t *testing.T, params *chaincfg.Params) (*rpcclient.Client, *chain.BitcoindConfig) {
	t.Helper()
	binary := os.Getenv("BTG_TEST_BGOLDD")
	if binary == "" {
		t.Skip("set BTG_TEST_BGOLDD to run the Core 0.21.3 tests")
	}
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := listener.Addr().String()
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"-datadir=" + dir, "-server=1", "-networkactive=0",
		"-listen=0", "-connect=0", "-discover=0", "-dnsseed=0",
		"-rpcbind=127.0.0.1", "-rpcallowip=127.0.0.1", "-rpcport=" + port}
	cookie := filepath.Join(dir, ".cookie")
	if params == &chaincfg.BTGRegressionNetParams {
		args = append(args, "-regtest")
		cookie = filepath.Join(dir, "regtest", ".cookie")
	}
	cmd := exec.Command(binary, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var rpc *rpcclient.Client
	t.Cleanup(func() {
		if rpc != nil {
			_, _ = rpc.RawRequest("stop", nil)
			rpc.Shutdown()
			rpc.WaitForShutdown()
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Core exit: %v", err)
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("Core failed to stop normally")
		}
	})

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(cookie)
		user, pass, ok := strings.Cut(strings.TrimSpace(string(data)), ":")
		if err == nil && ok {
			if rpc == nil {
				rpc, err = rpcclient.New(&rpcclient.ConnConfig{
					Host: host, User: user, Pass: pass, HTTPPostMode: true,
					DisableTLS: true, BTGActivationHeight: params.BTGActivationHeight,
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if height, err := rpc.GetBlockCount(); err == nil && height == 0 {
				return rpc, &chain.BitcoindConfig{
					Host: host, User: user, Pass: pass, ChainParams: params,
					PollingConfig: &chain.PollingConfig{
						BlockPollingInterval: 50 * time.Millisecond,
						TxPollingInterval:    100 * time.Millisecond,
					},
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("fresh Core instance for %s did not become ready", params.Name)
	return nil, nil
}

func mine(t *testing.T, rpc *rpcclient.Client, n int64, address btcutil.Address) *chainhash.Hash {
	t.Helper()
	hashes, err := rpc.GenerateToAddress(n, address, nil)
	if err != nil || int64(len(hashes)) != n {
		t.Fatalf("mine %d blocks: got %d, err %v", n, len(hashes), err)
	}
	return hashes[len(hashes)-1]
}

func TestCoreMainnetIdentity(t *testing.T) {
	rpc, config := startCore(t, &chaincfg.BTGMainNetParams)
	info, err := rpc.GetBlockChainInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.Chain != "main" || info.Blocks != 0 {
		t.Fatalf("unexpected chain %s at height %d", info.Chain, info.Blocks)
	}
	conn, err := chain.NewBitcoindConn(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Stop)
	if err := conn.Start(); err != nil {
		t.Fatal(err)
	}
	bitcoin := *config
	bitcoin.ChainParams = &chaincfg.MainNetParams
	if wrong, err := chain.NewBitcoindConn(&bitcoin); err == nil {
		wrong.Stop()
		t.Fatal("Bitcoin wallet accepted the BTG mainnet backend")
	}
}

func TestCoreDepositsAndWithdrawal(t *testing.T) {
	rpc, config := startCore(t, &chaincfg.BTGRegressionNetParams)
	miner, service, recipient := newKey(t), newKey(t), newNestedKey(t)
	first := mine(t, rpc, 1, miner.address)
	// Keep each generation call below the RPC timeout on slower hosts.
	// A retry of one large call can mine a second set of blocks.
	for range 20 {
		mine(t, rpc, 100, miner.address)
	}
	tip := mine(t, rpc, 10, miner.address)
	header, err := rpc.GetBlockHeader(tip)
	if err != nil || header.BTG == nil || header.BTG.Height != 2011 || header.BlockHash() != *tip {
		t.Fatalf("post-fork raw header: %v", err)
	}
	firstBlock, err := rpc.GetBlock(first)
	if err != nil {
		t.Fatal(err)
	}
	coinbase := firstBlock.Transactions[0]
	coin := Deposit{OutPoint: wire.OutPoint{Hash: coinbase.TxHash()}, Output: *coinbase.TxOut[0]}

	conn, err := chain.NewBitcoindConn(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Stop)
	if err := conn.Start(); err != nil {
		t.Fatal(err)
	}
	client := conn.NewBitcoindClient()
	t.Cleanup(func() { client.Stop(); client.WaitForShutdown() })
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := client.NotifyReceived([]btcutil.Address{service.address}); err != nil {
		t.Fatal(err)
	}
	script, err := txscript.PayToAddrScript(service.address)
	if err != nil {
		t.Fatal(err)
	}

	funding, err := SignWithdrawal(coin, service.address, 1000, miner)
	if err != nil {
		t.Fatal(err)
	}
	fundingID, err := rpc.SendRawTransaction(funding, false)
	if err != nil {
		t.Fatal(err)
	}
	op := wire.OutPoint{Hash: *fundingID}
	deposits := make(map[wire.OutPoint]Deposit)
	waitFor := func(label string, condition func() bool) {
		t.Helper()
		timeout := time.NewTimer(15 * time.Second)
		defer timeout.Stop()
		for !condition() {
			select {
			case event, ok := <-client.Notifications():
				if !ok {
					t.Fatal("subscription closed")
				}
				ApplyNotification(deposits, script, event)
			case <-timeout.C:
				t.Fatalf("timed out waiting for %s", label)
			}
		}
	}
	original := mine(t, rpc, 1, miner.address)
	waitFor("confirmed deposit", func() bool { return deposits[op].Block == *original })
	if err := rpc.InvalidateBlock(original); err != nil {
		t.Fatal(err)
	}
	waitFor("deposit rollback", func() bool { return len(deposits) == 0 })
	replacement := mine(t, rpc, 1, recipient.address)
	if *replacement == *original {
		t.Fatal("replacement block matches original")
	}
	waitFor("reconfirmed deposit", func() bool { return deposits[op].Block == *replacement })
	deposit := deposits[op]
	if deposit.Height != 2012 || deposit.Output.Value != funding.TxOut[0].Value ||
		!bytes.Equal(deposit.Output.PkScript, script) {
		t.Fatal("notification returned an incorrect previous output")
	}

	withdrawal, err := SignWithdrawal(deposit, recipient.address, 1000, service)
	if err != nil {
		t.Fatal(err)
	}
	nestedOutput := confirmWithdrawal(t, rpc, withdrawal, miner.address)
	wrappedSpend, err := SignWithdrawal(nestedOutput, miner.address, 1000, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if len(wrappedSpend.TxIn[0].SignatureScript) == 0 {
		t.Fatal("nested input omitted its witness program")
	}
	confirmWithdrawal(t, rpc, wrappedSpend, miner.address)
	t.Logf("deposit reconfirmed at %d; Core mined native and nested ForkID withdrawals", deposit.Height)
}

func confirmWithdrawal(t *testing.T, rpc *rpcclient.Client, withdrawal *wire.MsgTx, miner btcutil.Address) Deposit {
	t.Helper()
	witness := withdrawal.TxIn[0].Witness
	if len(witness) != 2 || len(witness[0]) == 0 || witness[0][len(witness[0])-1] != 0x41 {
		t.Fatal("withdrawal missing SIGHASH_ALL | SIGHASH_FORKID")
	}
	verdict, err := rpc.TestMempoolAccept([]*wire.MsgTx{withdrawal}, 0.1)
	if err != nil || len(verdict) != 1 || !verdict[0].Allowed || verdict[0].Txid != withdrawal.TxHash().String() {
		t.Fatalf("Core did not accept withdrawal: %v %v", verdict, err)
	}
	id, err := rpc.SendRawTransaction(withdrawal, false)
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := rpc.GetBlock(mine(t, rpc, 1, miner))
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range confirmed.Transactions {
		if tx.TxHash() == *id && tx.WitnessHash() == withdrawal.WitnessHash() {
			return Deposit{
				OutPoint: wire.OutPoint{Hash: *id}, Output: *tx.TxOut[0],
				Block: confirmed.BlockHash(), Height: int32(confirmed.Header.BTG.Height),
			}
		}
	}
	t.Fatal("confirmed block omitted the signed withdrawal")
	return Deposit{}
}
