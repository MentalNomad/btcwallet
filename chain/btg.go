package chain

import (
	"bytes"
	"fmt"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
)

func copyActivationHeight(height *uint32) *uint32 {
	if height == nil {
		return nil
	}
	value := *height
	return &value
}

// validateCoreBackend supplements genesis/magic matching with a raw genesis
// header identity check. BTG Core uses extended header encoding even before
// activation; Bitcoin Core must return exactly one standard 80-byte header.
// This checks the configured trusted RPC service, not consensus or public peers.
func validateCoreBackend(client *rpcclient.Client, params *chaincfg.Params,
	pruned bool) error {

	if params.BTGActivationHeight != nil && pruned {
		// The inherited fallback discovers P2P peers and uses Bitcoin wire
		// decoding. Keep it unreachable until that path is qualified for BTG.
		return fmt.Errorf("BTG candidate requires an unpruned Core backend")
	}

	header, err := client.GetBlockHeader(params.GenesisHash)
	if err != nil {
		return fmt.Errorf("Core raw genesis check: %w", err)
	}
	if header.BlockHash() != *params.GenesisHash {
		return fmt.Errorf("Core raw genesis hash mismatch")
	}
	if params.BTGActivationHeight != nil && (header.BTG == nil || header.BTG.Height != 0) {
		return fmt.Errorf("BTG Core raw genesis identity mismatch")
	}

	return nil
}

// decodeBitcoindBlock applies the same explicit chain context to raw ZMQ data as
// the configured RPC client applies to getblock. Never infer it from shared magic.
func decodeBitcoindBlock(raw []byte, activationHeight *uint32) (*wire.MsgBlock, error) {
	block := &wire.MsgBlock{}
	reader := bytes.NewReader(raw)
	var err error
	if activationHeight == nil {
		err = block.Deserialize(reader)
	} else {
		err = block.DeserializeBTG(reader, *activationHeight)
	}
	if err != nil {
		return nil, err
	}
	if reader.Len() != 0 {
		return nil, fmt.Errorf("trailing raw block data: %d bytes", reader.Len())
	}
	return block, nil
}
