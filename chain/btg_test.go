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

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/rpcclient"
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

func TestBTGRejectsBitcoinBackendAndPrunedFallback(t *testing.T) {
	params := &chaincfg.BTGRegressionNetParams
	if err := validateBTGBackend(nil, params, true); err == nil || !strings.Contains(err.Error(), "unpruned") {
		t.Fatal("pruned BTG backend did not fail before fallback discovery")
	}
	if err := validateBTGBackend(nil, &chaincfg.RegressionNetParams, true); err != nil {
		t.Fatal("changed Bitcoin pruned behavior")
	}
	var raw bytes.Buffer
	if err := chaincfg.RegressionNetParams.GenesisBlock.Header.Serialize(&raw); err != nil {
		t.Fatal(err)
	}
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
		json.NewEncoder(w).Encode(map[string]interface{}{"result": hex.EncodeToString(raw.Bytes()), "error": nil, "id": request.ID})
	}))
	defer server.Close()
	activation := uint32(2000)
	client, err := rpcclient.New(&rpcclient.ConnConfig{
		Host: strings.TrimPrefix(server.URL, "http://"), HTTPPostMode: true,
		DisableTLS: true, BTGActivationHeight: &activation,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Shutdown()
	if err := validateBTGBackend(client, params, false); err == nil {
		t.Fatal("accepted Bitcoin backend with shared genesis")
	}
}
