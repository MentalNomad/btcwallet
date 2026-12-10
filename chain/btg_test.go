package chain

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
)

// Core fixtures are the independently checked wire/testdata/btg_headers.json
// from the selected chain adapter, copied here so this module tests on its own.
//
//go:embed btg_headers_test.json
var btgBackendFixture []byte

func TestBTGRawBlockContext(t *testing.T) {
	var fixture struct {
		ActivationHeight uint32 `json:"activation_height"`
		Headers          []struct {
			Height   uint32 `json:"height"`
			Hash     string `json:"hash"`
			RawBlock string `json:"raw_block"`
		} `json:"headers"`
	}
	if err := json.Unmarshal(btgBackendFixture, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, vector := range fixture.Headers {
		raw, err := hex.DecodeString(vector.RawBlock)
		if err != nil {
			t.Fatal(err)
		}
		block, err := decodeBitcoindBlock(raw, &fixture.ActivationHeight)
		if err != nil || block.Header.BTG == nil || block.Header.BTG.Height != vector.Height ||
			block.BlockHash().String() != vector.Hash {
			t.Fatalf("Core block at %d: %v", vector.Height, err)
		}
		if _, err := decodeBitcoindBlock(append(raw, 0), &fixture.ActivationHeight); err == nil {
			t.Fatal("accepted trailing raw block bytes")
		}
		if _, err := decodeBitcoindBlock(raw[:len(raw)-1], &fixture.ActivationHeight); err == nil {
			t.Fatal("accepted truncated raw block")
		}
	}
	// Ordinary Bitcoin data keeps its ordinary parser and header context.
	genesis := chaincfg.RegressionNetParams.GenesisBlock
	var encoded bytes.Buffer
	if err := genesis.Serialize(&encoded); err != nil {
		t.Fatal(err)
	}
	block, err := decodeBitcoindBlock(encoded.Bytes(), nil)
	if err != nil || block.Header.BTG != nil || block.BlockHash() != genesis.BlockHash() {
		t.Fatalf("Bitcoin defaults changed: %v", err)
	}
}

func TestNetworkForSharedBTGMainnetGenesis(t *testing.T) {
	btgParams := &chaincfg.BTGMainNetParams
	genesis := *chaincfg.MainNetParams.GenesisHash
	got, err := networkForGenesis(&genesis, btgParams)
	if err != nil || got != wire.BitcoinNet(0x446d47e1) ||
		got != btgParams.Net {
		t.Fatalf("BTG shared genesis network = %v, %v; want %v",
			got, err, wire.BitcoinNet(0x446d47e1))
	}

	got, err = networkForGenesis(&genesis, &chaincfg.MainNetParams)
	if err != nil || got != chaincfg.MainNetParams.Net {
		t.Fatalf("Bitcoin shared genesis network = %v, %v; want %v",
			got, err, chaincfg.MainNetParams.Net)
	}

	wrongGenesis := chainhash.Hash{1}
	if _, err := networkForGenesis(&wrongGenesis, btgParams); err == nil {
		t.Fatal("accepted an unknown genesis for BTG parameters")
	}
}

func TestNotifyMethodsReturnBlockSetupFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {

		var request struct {
			ID interface{} `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"result": nil,
			"error":  map[string]interface{}{"code": -1, "message": "offline"},
			"id":     request.ID,
		})
	}))
	defer server.Close()

	client, err := rpcclient.New(&rpcclient.ConnConfig{
		Host:         strings.TrimPrefix(server.URL, "http://"),
		User:         "test-user",
		Pass:         "test-pass",
		HTTPPostMode: true,
		DisableTLS:   true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		client.Shutdown()
		client.WaitForShutdown()
	}()

	conn := &BitcoindConn{
		client:        client,
		rescanClients: make(map[uint64]*BitcoindClient),
	}
	btcClient := conn.NewBitcoindClient()
	checks := []struct {
		name string
		call func() error
	}{
		{name: "received", call: func() error {
			return btcClient.NotifyReceived([]btcutil.Address{})
		}},
		{name: "spent", call: func() error {
			return btcClient.NotifySpent(nil)
		}},
		{name: "transaction", call: func() error {
			return btcClient.NotifyTx(nil)
		}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.call(); err == nil || !strings.Contains(err.Error(), "offline") {
				t.Fatalf("notification setup error = %v, want RPC error", err)
			}
			if btcClient.shouldNotifyBlocks() {
				t.Fatal("failed notification setup left block notifications active")
			}
		})
	}
}

func TestBTGRejectsBitcoinBackendAndPrunedFallback(t *testing.T) {
	params := &chaincfg.BTGRegressionNetParams
	if err := validateCoreBackend(nil, params, true); err == nil || !strings.Contains(err.Error(), "unpruned") {
		t.Fatal("pruned BTG backend did not fail before fallback discovery")
	}
	var raw bytes.Buffer
	if err := chaincfg.RegressionNetParams.GenesisBlock.Header.Serialize(&raw); err != nil {
		t.Fatal(err)
	}
	rawHeader := raw.Bytes()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     interface{} `json:"id"`
			Method string      `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Method != "getblockheader" {
			t.Errorf("unexpected RPC %s", request.Method)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"result": hex.EncodeToString(rawHeader), "error": nil, "id": request.ID})
	}))
	defer server.Close()
	activation := uint32(2000)
	btgClient, err := rpcclient.New(&rpcclient.ConnConfig{
		Host: strings.TrimPrefix(server.URL, "http://"), HTTPPostMode: true,
		User: "test-user", Pass: "test-pass", DisableTLS: true,
		BTGActivationHeight: &activation,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		btgClient.Shutdown()
		btgClient.WaitForShutdown()
	}()
	if err := validateCoreBackend(btgClient, params, false); err == nil {
		t.Fatal("accepted Bitcoin backend with shared genesis")
	}

	bitcoinClient, err := rpcclient.New(&rpcclient.ConnConfig{
		Host: strings.TrimPrefix(server.URL, "http://"), HTTPPostMode: true,
		User: "test-user", Pass: "test-pass", DisableTLS: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		bitcoinClient.Shutdown()
		bitcoinClient.WaitForShutdown()
	}()
	if err := validateCoreBackend(
		bitcoinClient, &chaincfg.RegressionNetParams, false,
	); err != nil {
		t.Fatalf("rejected Bitcoin's standard genesis header: %v", err)
	}

	// Ordinary header decoding ignores trailing bytes. Enforce the exact raw
	// encoding so a BTG backend cannot pass when configured as Bitcoin.
	rawHeader = append(append([]byte(nil), rawHeader...), 0)
	if err := validateCoreBackend(
		bitcoinClient, &chaincfg.RegressionNetParams, false,
	); err == nil {
		t.Fatal("accepted an extended BTG header as Bitcoin")
	}
}
