package chain

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
	"github.com/stretchr/testify/require"
)

// Core fixtures are the independently checked wire/testdata/btg_headers.json
// from the selected chain adapter, copied here so this module tests on its own.
//
//go:embed btg_headers_test.json
var btgBackendFixture []byte

type btgBackendFixtureData struct {
	//nolint:tagliatelle // Names follow the embedded Core fixture schema.
	ActivationHeight uint32           `json:"activation_height"`
	Headers          []btgBlockVector `json:"headers"`
}

type btgBlockVector struct {
	Height uint32 `json:"height"`
	Hash   string `json:"hash"`
	//nolint:tagliatelle // Names follow the embedded Core fixture schema.
	RawBlock string `json:"raw_block"`
}

func TestBTGRawBlockContext(t *testing.T) {
	t.Parallel()

	var fixture btgBackendFixtureData

	err := json.Unmarshal(btgBackendFixture, &fixture)
	if err != nil {
		t.Fatal(err)
	}

	for _, vector := range fixture.Headers {
		t.Run(vector.Hash, func(t *testing.T) {
			t.Parallel()
			checkBTGRawBlockVector(t, vector, fixture.ActivationHeight)
		})
	}

	checkBitcoinRawBlockContext(t)
}

//nolint:whitespace // Go requires the brace after a wrapped function signature.
func checkBTGRawBlockVector(t *testing.T, vector btgBlockVector,
	activationHeight uint32) {
	t.Helper()

	raw, err := hex.DecodeString(vector.RawBlock)
	if err != nil {
		t.Fatal(err)
	}

	block, err := decodeBitcoindBlock(raw, &activationHeight)
	//nolint:whitespace // Keep the multi-field fixture validation grouped.
	if err != nil || block.Header.BTG == nil ||
		block.Header.BTG.Height != vector.Height ||
		block.BlockHash().String() != vector.Hash {
		t.Fatalf("Core block at %d: %v", vector.Height, err)
	}

	_, err = decodeBitcoindBlock(append(raw, 0), &activationHeight)
	if err == nil {
		t.Fatal("accepted trailing raw block bytes")
	}

	_, err = decodeBitcoindBlock(raw[:len(raw)-1], &activationHeight)
	if err == nil {
		t.Fatal("accepted truncated raw block")
	}
}

func checkBitcoinRawBlockContext(t *testing.T) {
	t.Helper()
	// Ordinary Bitcoin data keeps its ordinary parser and header context.
	genesis := chaincfg.RegressionNetParams.GenesisBlock

	var encoded bytes.Buffer

	err := genesis.Serialize(&encoded)
	if err != nil {
		t.Fatal(err)
	}

	block, err := decodeBitcoindBlock(encoded.Bytes(), nil)
	//nolint:whitespace // Keep the Bitcoin context assertions together.
	if err != nil || block.Header.BTG != nil ||
		block.BlockHash() != genesis.BlockHash() {
		t.Fatalf("Bitcoin defaults changed: %v", err)
	}
}

func TestNetworkForSharedBTGMainnetGenesis(t *testing.T) {
	t.Parallel()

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

	_, err = networkForGenesis(&wrongGenesis, btgParams)
	if err == nil {
		t.Fatal("accepted an unknown genesis for BTG parameters")
	}
}

func TestNotifyMethodsReturnBlockSetupFailure(t *testing.T) {
	t.Parallel()

	var first sync.Once

	pending := make(chan struct{})
	resume := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {

		first.Do(func() {
			close(pending)
			<-resume
		})

		var request struct {
			ID interface{} `json:"id"`
		}

		err := json.NewDecoder(r.Body).Decode(&request)
		if err != nil {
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

	checkPendingWatch(t, btcClient, pending, resume)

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
		require.ErrorContains(t, check.call(), "offline", check.name)
		require.False(t, btcClient.shouldNotifyBlocks(), check.name)
	}

	btcClient.Stop()
	require.ErrorIs(t, btcClient.NotifyTx(nil), ErrBitcoindClientShuttingDown)
}

// Hold the first RPC open until the second watch installs its filter.
func checkPendingWatch(t *testing.T, client *BitcoindClient,
	pending <-chan struct{}, resume chan struct{}) {

	t.Helper()

	release := sync.OnceFunc(func() { close(resume) })
	defer release()

	const timeout = 10 * time.Second

	results := make(chan error, 2)
	go func() { results <- client.NotifyReceived(nil) }()

	select {
	case <-pending:
	case <-time.After(timeout):
		t.Fatal("first registration never reached Core")
	}

	op := wire.OutPoint{Index: 1}
	go func() { results <- client.NotifySpent([]*wire.OutPoint{&op}) }()

	require.Eventually(t, func() bool {
		client.watchMtx.RLock()
		defer client.watchMtx.RUnlock()

		_, found := client.watchedOutPoints[op]

		return found
	}, timeout, time.Millisecond)
	require.False(t, client.shouldNotifyBlocks())
	release()

	for range 2 {
		select {
		case err := <-results:
			require.ErrorContains(t, err, "offline")
		case <-time.After(timeout):
			t.Fatal("registration blocked after Core returned")
		}
	}
}

type drainingEvents struct {
	BitcoindEvents

	batch   *rpcclient.Client
	stopped bool
	err     error
}

// Finish a mempool poll as the subscriber drains its event loop.
func (e *drainingEvents) Stop() error {
	e.stopped = true
	pending := e.batch.GetRawMempoolAsync()

	e.err = e.batch.Send()
	if e.err == nil {
		_, e.err = pending.Receive()
	}

	return e.err
}

func TestBTGDrainEventsBeforeRPCShutdown(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {

		var batch []struct {
			ID uint64 `json:"id"`
		}

		err := json.NewDecoder(r.Body).Decode(&batch)
		if err != nil || len(batch) != 1 {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": batch[0].ID, "result": []string{}, "error": nil,
		}})
	}))
	defer server.Close()

	cfg := &rpcclient.ConnConfig{
		Host:         strings.TrimPrefix(server.URL, "http://"),
		HTTPPostMode: true,
		DisableTLS:   true,
		Pass:         "test",
	}
	client, err := rpcclient.New(cfg, nil)
	require.NoError(t, err)

	defer client.Shutdown()

	batch, err := rpcclient.NewBatch(cfg)
	require.NoError(t, err)

	defer batch.Shutdown()

	events := &drainingEvents{batch: batch}
	conn := &BitcoindConn{
		client:      client,
		batchClient: batch,
		events:      events,
		quit:        make(chan struct{}),
	}

	done := make(chan struct{})
	go func() {
		conn.Stop()
		close(done)
	}()

	select {
	case <-done:
		require.True(t, events.stopped)
		require.NoError(t, events.err)
	case <-time.After(10 * time.Second):
		t.Fatal("pending mempool poll blocked shutdown")
	}
}

func TestBTGRejectsPrunedBackend(t *testing.T) {
	t.Parallel()
	checkPrunedBackendRejected(t)
}

func checkPrunedBackendRejected(t *testing.T) {
	t.Helper()

	params := &chaincfg.BTGRegressionNetParams

	err := validateCoreBackend(nil, params, true)
	if err == nil || !strings.Contains(err.Error(), "unpruned") {
		t.Fatal("pruned BTG backend did not fail before fallback discovery")
	}
}

func TestBTGRejectsBitcoinBackend(t *testing.T) {
	t.Parallel()
	checkBitcoinBackendRejected(t)
}

func checkBitcoinBackendRejected(t *testing.T) {
	t.Helper()

	params := &chaincfg.BTGRegressionNetParams

	var raw bytes.Buffer

	err := chaincfg.RegressionNetParams.GenesisBlock.Header.Serialize(&raw)
	if err != nil {
		t.Fatal(err)
	}

	rawHeader := raw.Bytes()

	//nolint:whitespace // Inline test RPC handler.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		var request struct {
			ID     interface{} `json:"id"`
			Method string      `json:"method"`
		}

		err := json.NewDecoder(r.Body).Decode(&request)
		if err != nil {
			t.Error(err)
			return
		}

		if request.Method != "getblockheader" {
			t.Errorf("unexpected RPC %s", request.Method)
		}

		err = json.NewEncoder(w).Encode(map[string]interface{}{
			"result": hex.EncodeToString(rawHeader), "error": nil,
			"id": request.ID,
		})
		if err != nil {
			t.Error(err)
		}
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

	err = validateCoreBackend(btgClient, params, false)
	if err == nil {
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

	err = validateCoreBackend(
		bitcoinClient, &chaincfg.RegressionNetParams, false,
	)
	if err != nil {
		t.Fatalf("rejected Bitcoin's standard genesis header: %v", err)
	}

	// Ordinary header decoding ignores trailing bytes. Enforce the exact raw
	// encoding so a BTG backend cannot pass when configured as Bitcoin.
	rawHeader = append(append([]byte(nil), rawHeader...), 0)

	err = validateCoreBackend(
		bitcoinClient, &chaincfg.RegressionNetParams, false,
	)
	if err == nil {
		t.Fatal("accepted an extended BTG header as Bitcoin")
	}
}
