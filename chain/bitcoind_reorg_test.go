package chain

import (
	"fmt"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/stretchr/testify/require"
)

type testChain struct {
	blocks  map[chainhash.Hash]*wire.MsgBlock
	heights map[chainhash.Hash]int32
}

type oneShotBlockFailure struct {
	*testChain

	failHash chainhash.Hash
	err      error
}

func (c *oneShotBlockFailure) GetBlock(hash *chainhash.Hash) (
	*wire.MsgBlock, error) {

	if c.err != nil && *hash == c.failHash {
		err := c.err
		c.err = nil

		return nil, err
	}

	return c.testChain.GetBlock(hash)
}

func newTestChain() *testChain {
	return &testChain{
		blocks:  make(map[chainhash.Hash]*wire.MsgBlock),
		heights: make(map[chainhash.Hash]int32),
	}
}

func (c *testChain) GetBlockHeight(hash *chainhash.Hash) (int32, error) {
	height, ok := c.heights[*hash]
	if !ok {
		return 0, fmt.Errorf("%w: %v", errTestUnknownBlock, hash)
	}

	return height, nil
}

func (c *testChain) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock, error) {
	block, ok := c.blocks[*hash]
	if !ok {
		return nil, fmt.Errorf("%w: %v", errTestUnknownBlock, hash)
	}

	return block, nil
}

func (c *testChain) GetBlockHeader(hash *chainhash.Hash) (*wire.BlockHeader,
	error) {

	block, err := c.GetBlock(hash)
	if err != nil {
		return nil, err
	}

	header := block.Header

	return &header, nil
}

//nolint:whitespace // Wrapped helper signature keeps this fixture readable.
func (c *testChain) addBlock(t *testing.T, parent *wire.MsgBlock,
	height int32, nonce uint32) *wire.MsgBlock {
	t.Helper()

	var previous chainhash.Hash
	if parent != nil {
		previous = parent.BlockHash()
	}

	block := &wire.MsgBlock{Header: wire.BlockHeader{
		Version:   1,
		PrevBlock: previous,
		Timestamp: time.Unix(int64(nonce+1), 0),
		Bits:      1,
		Nonce:     nonce,
	}}
	hash := block.BlockHash()
	c.blocks[hash] = block
	c.heights[hash] = height

	return block
}

type pollSnapshotClient struct {
	info       *btcjson.GetBlockChainInfoResult
	blocks     map[chainhash.Hash]*wire.MsgBlock
	heights    map[int64]chainhash.Hash
	blockError error
}

//nolint:lll // This interface method must return the concrete RPC result type.
func (c *pollSnapshotClient) GetBlockChainInfo() (*btcjson.GetBlockChainInfoResult,
	error) {

	if c.info == nil {
		return nil, errTestMissingSnapshot
	}

	info := *c.info

	return &info, nil
}

func (c *pollSnapshotClient) GetBlockHash(height int64) (*chainhash.Hash,
	error) {

	hash, ok := c.heights[height]
	if !ok {
		return nil, fmt.Errorf("%w: %d", errTestUnknownHeight, height)
	}

	return &hash, nil
}

func (c *pollSnapshotClient) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock,
	error) {

	if c.blockError != nil {
		return nil, c.blockError
	}

	block, ok := c.blocks[*hash]
	if !ok {
		return nil, fmt.Errorf("%w: %v", errTestUnknownBlock, hash)
	}

	return block, nil
}

func setSnapshot(client *pollSnapshotClient, tip *wire.MsgBlock, height int32) {
	hash := tip.BlockHash()
	client.info = &btcjson.GetBlockChainInfoResult{
		Blocks:        height,
		BestBlockHash: hash.String(),
	}
}

func TestBlockPollStateDetectsTipReplacementAndExtension(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 1)
	old1 := chain.addBlock(t, genesis, 1, 2)
	old2 := chain.addBlock(t, old1, 2, 3)
	old3 := chain.addBlock(t, old2, 3, 4)
	new1 := chain.addBlock(t, genesis, 1, 5)
	new2 := chain.addBlock(t, new1, 2, 6)
	new3 := chain.addBlock(t, new2, 3, 7)
	new4 := chain.addBlock(t, new3, 4, 8)

	client := &pollSnapshotClient{
		blocks: chain.blocks,
		heights: map[int64]chainhash.Hash{
			1: new1.BlockHash(), 2: new2.BlockHash(),
			3: new3.BlockHash(), 4: new4.BlockHash(),
		},
	}
	state := blockPollState{height: 3, hash: old3.BlockHash()}

	setSnapshot(client, new3, 3)
	blocks, height, hash, err := state.poll(client)
	require.NoError(err)
	require.Equal([]*wire.MsgBlock{new3}, blocks)
	require.Equal(int32(3), height)
	require.Equal(new3.BlockHash(), hash)
	state.height, state.hash = height, hash

	// Repeated polls of the same replacement do not replay notifications.
	blocks, height, hash, err = state.poll(client)
	require.NoError(err)
	require.Empty(blocks)
	require.Equal(int32(3), height)
	require.Equal(new3.BlockHash(), hash)

	// A shorter replacement is reported even though its height regresses.
	setSnapshot(client, new2, 2)
	blocks, height, hash, err = state.poll(client)
	require.NoError(err)
	require.Equal([]*wire.MsgBlock{new2}, blocks)
	require.Equal(int32(2), height)
	require.Equal(new2.BlockHash(), hash)
	state.height, state.hash = height, hash

	// Normal extension after the rollback sends each newly reached height.
	setSnapshot(client, new4, 4)
	blocks, height, hash, err = state.poll(client)
	require.NoError(err)
	require.Equal([]*wire.MsgBlock{new3, new4}, blocks)
	require.Equal(int32(4), height)
	require.Equal(new4.BlockHash(), hash)
}

func TestBlockPollStatePreservesCursorOnRPCError(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 31)
	old1 := chain.addBlock(t, genesis, 1, 32)
	old2 := chain.addBlock(t, old1, 2, 33)
	new2 := chain.addBlock(t, genesis, 1, 34)
	client := &pollSnapshotClient{
		blocks:     chain.blocks,
		blockError: errTestTransientBlockRead,
	}
	setSnapshot(client, new2, 1)

	state := blockPollState{height: 2, hash: old2.BlockHash()}

	blocks, height, hash, err := state.poll(client)
	require.Error(err)
	require.Empty(blocks)
	require.Equal(state.height, height)
	require.Equal(state.hash, hash)

	client.blockError = nil
	blocks, height, hash, err = state.poll(client)
	require.NoError(err)
	require.Equal([]*wire.MsgBlock{new2}, blocks)
	require.Equal(int32(1), height)
	require.Equal(new2.BlockHash(), hash)
}

func TestProcessReorgOrdersSameHeightShorterAndExtension(t *testing.T) {
	t.Parallel()

	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 10)
	old1 := chain.addBlock(t, genesis, 1, 11)
	old2 := chain.addBlock(t, old1, 2, 12)
	old3 := chain.addBlock(t, old2, 3, 13)
	old4 := chain.addBlock(t, old3, 4, 14)
	new1 := chain.addBlock(t, genesis, 1, 21)
	new2 := chain.addBlock(t, new1, 2, 22)
	new3 := chain.addBlock(t, new2, 3, 23)
	new4 := chain.addBlock(t, new3, 4, 24)

	t.Run("same height", func(t *testing.T) {
		t.Parallel()

		assertReorgEvents(t, chain, old3, new3,
			[]*wire.MsgBlock{old3, old2, old1},
			[]*wire.MsgBlock{new1, new2, new3},
		)
	})

	t.Run("shorter replacement", func(t *testing.T) {
		t.Parallel()

		assertReorgEvents(t, chain, old4, new2,
			[]*wire.MsgBlock{old4, old3, old2, old1},
			[]*wire.MsgBlock{new1, new2},
		)
	})

	t.Run("longer replacement", func(t *testing.T) {
		t.Parallel()

		assertReorgEvents(t, chain, old3, new4,
			[]*wire.MsgBlock{old3, old2, old1},
			[]*wire.MsgBlock{new1, new2, new3, new4},
		)
	})

	t.Run("extension", func(t *testing.T) {
		t.Parallel()

		assertReorgEvents(t, chain, old2, old3,
			nil, []*wire.MsgBlock{old3},
		)
	})
}

func TestProcessReorgDoesNotEmitEventsUntilAllReadsSucceed(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 71)
	old1 := chain.addBlock(t, genesis, 1, 72)
	old2 := chain.addBlock(t, old1, 2, 73)
	new1 := chain.addBlock(t, genesis, 1, 74)
	new2 := chain.addBlock(t, new1, 2, 75)

	source := &oneShotBlockFailure{
		testChain: chain, failHash: new1.BlockHash(),
		err: errTestTransientReplacement,
	}
	current := waddrmgr.BlockStamp{
		Hash: old2.BlockHash(), Height: 2, Timestamp: old2.Header.Timestamp,
	}

	var events []chainhash.Hash

	disconnect := func(hash *chainhash.Hash, _ int32, _ time.Time) {
		events = append(events, *hash)
	}
	connect := func(block *wire.MsgBlock, _ int32) {
		events = append(events, block.BlockHash())
	}

	_, err := processReorg(current, new2, source, disconnect, connect)
	require.Error(err)
	require.Empty(events, "a read failure must not partially deliver a reorg")

	best, err := processReorg(current, new2, source, disconnect, connect)
	require.NoError(err)
	require.Equal([]chainhash.Hash{
		old2.BlockHash(), old1.BlockHash(), new1.BlockHash(), new2.BlockHash(),
	}, events)
	require.Equal(new2.BlockHash(), best.Hash)
}

func TestRetryReorgRetriesSameNotification(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 81)
	old1 := chain.addBlock(t, genesis, 1, 82)
	old2 := chain.addBlock(t, old1, 2, 83)
	new1 := chain.addBlock(t, genesis, 1, 84)
	new2 := chain.addBlock(t, new1, 2, 85)
	source := &oneShotBlockFailure{
		testChain: chain, failHash: new1.BlockHash(),
		err: errTestTransientReplacement,
	}
	current := waddrmgr.BlockStamp{
		Hash: old2.BlockHash(), Height: 2, Timestamp: old2.Header.Timestamp,
	}
	retry := make(chan time.Time)
	quit := make(chan struct{})
	failed := make(chan error, 1)

	var events []chainhash.Hash

	result := make(chan waddrmgr.BlockStamp, 1)
	go func() {
		best, _ := retryReorg(current, new2, source,
			func(hash *chainhash.Hash, _ int32, _ time.Time) {
				events = append(events, *hash)
			},
			func(block *wire.MsgBlock, _ int32) {
				events = append(events, block.BlockHash())
			}, retry, quit, func(err error) { failed <- err },
		)
		result <- best
	}()

	require.Error(<-failed)
	require.Empty(events)

	retry <- time.Now()

	best := <-result
	require.Equal(new2.BlockHash(), best.Hash)
	require.Equal([]chainhash.Hash{
		old2.BlockHash(), old1.BlockHash(), new1.BlockHash(), new2.BlockHash(),
	}, events)
}

func assertReorgEvents(t *testing.T, chain *testChain,
	oldTip, newTip *wire.MsgBlock, expectedDisconnects,
	expectedConnects []*wire.MsgBlock) {

	t.Helper()
	require := require.New(t)

	type event struct {
		connected bool
		hash      chainhash.Hash
		height    int32
	}

	var events []event

	current := waddrmgr.BlockStamp{
		Hash:      oldTip.BlockHash(),
		Height:    chain.heights[oldTip.BlockHash()],
		Timestamp: oldTip.Header.Timestamp,
	}

	best, err := processReorg(
		current, newTip, chain,
		func(hash *chainhash.Hash, height int32, _ time.Time) {
			events = append(events, event{hash: *hash, height: height})
		},
		func(block *wire.MsgBlock, height int32) {
			events = append(events, event{
				connected: true, hash: block.BlockHash(), height: height,
			})
		},
	)
	require.NoError(err)

	gotDisconnects := make([]chainhash.Hash, 0, len(expectedDisconnects))
	gotConnects := make([]chainhash.Hash, 0, len(expectedConnects))
	gotEvents := make([]event, 0, len(events))

	for _, item := range events {
		gotEvents = append(gotEvents, item)
		if item.connected {
			gotConnects = append(gotConnects, item.hash)
		} else {
			gotDisconnects = append(gotDisconnects, item.hash)
		}
	}

	wantDisconnects := make([]chainhash.Hash, 0, len(expectedDisconnects))
	wantConnects := make([]chainhash.Hash, 0, len(expectedConnects))

	for _, block := range expectedDisconnects {
		wantDisconnects = append(wantDisconnects, block.BlockHash())
	}

	for _, block := range expectedConnects {
		wantConnects = append(wantConnects, block.BlockHash())
	}

	require.Equal(wantDisconnects, gotDisconnects)
	require.Equal(wantConnects, gotConnects)
	require.Len(gotEvents, len(wantDisconnects)+len(wantConnects))

	for i := range wantDisconnects {
		require.False(gotEvents[i].connected)
	}

	for i := len(wantDisconnects); i < len(gotEvents); i++ {
		require.True(gotEvents[i].connected)
	}

	require.Equal(newTip.BlockHash(), best.Hash)
	require.Equal(chain.heights[newTip.BlockHash()], best.Height)
	require.Equal(newTip.Header.Timestamp, best.Timestamp)
}
