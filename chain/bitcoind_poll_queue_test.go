package chain

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/stretchr/testify/require"
)

// queuePollClient keeps the snapshot mutable without racing the live polling
// goroutine. Its blocks are fixed after construction.
type queuePollClient struct {
	mu      sync.Mutex
	height  int32
	hash    chainhash.Hash
	blocks  map[chainhash.Hash]*wire.MsgBlock
	heights map[int64]chainhash.Hash

	failHash chainhash.Hash
	failOnce bool
	reads    int
	failed   chan struct{}
	fetched  chan chainhash.Hash
}

func (c *queuePollClient) GetBlockChainInfo() (*btcjson.GetBlockChainInfoResult,
	error) {

	c.mu.Lock()
	defer c.mu.Unlock()

	c.reads++

	return &btcjson.GetBlockChainInfoResult{
		Blocks: c.height, BestBlockHash: c.hash.String(),
	}, nil
}

func (c *queuePollClient) GetBlockHash(height int64) (*chainhash.Hash, error) {
	hash, ok := c.heights[height]
	if !ok {
		return nil, fmt.Errorf("%w: %d", errTestUnknownHeight, height)
	}

	return &hash, nil
}

func (c *queuePollClient) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock,
	error) {

	c.mu.Lock()

	fail := c.failOnce && *hash == c.failHash
	if fail {
		c.failOnce = false
	}

	c.mu.Unlock()

	if fail {
		c.failed <- struct{}{}
		return nil, errTestOneShotBlockRead
	}

	block, ok := c.blocks[*hash]
	if !ok {
		return nil, fmt.Errorf("%w: %v", errTestUnknownBlock, hash)
	}

	select {
	case c.fetched <- *hash:
	default:
	}

	return block, nil
}

func (c *queuePollClient) setTip(block *wire.MsgBlock, height int32) {
	c.mu.Lock()
	c.height, c.hash = height, block.BlockHash()
	c.mu.Unlock()
}

func (c *queuePollClient) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.reads
}

func receiveQueueBlock(t *testing.T, ch <-chan *wire.MsgBlock) *wire.MsgBlock {
	t.Helper()

	select {
	case block := <-ch:
		return block
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for queued block")
		return nil
	}
}

func TestBlockEventHandlerRPCQueueRetryAndBackpressure(t *testing.T) {
	t.Parallel()

	chain := newTestChain()
	genesis := chain.addBlock(t, nil, 0, 101)
	old1 := chain.addBlock(t, genesis, 1, 102)
	old2 := chain.addBlock(t, old1, 2, 103)
	new2 := chain.addBlock(t, old1, 2, 104)
	new3 := chain.addBlock(t, new2, 3, 105)
	client := &queuePollClient{
		blocks: chain.blocks,
		heights: map[int64]chainhash.Hash{
			2: new2.BlockHash(), 3: new3.BlockHash(),
		},
		failHash: new2.BlockHash(), failOnce: true,
		failed:  make(chan struct{}, 1),
		fetched: make(chan chainhash.Hash, 2),
	}
	client.setTip(new2, 2)

	events := &bitcoindRPCPollingEvents{
		cfg:        &PollingConfig{BlockPollingInterval: 5 * time.Millisecond},
		blockNtfns: make(chan *wire.MsgBlock),
		mempool:    newMempool(&mempoolConfig{hasPrevoutRPC: true}),
		quit:       make(chan struct{}),
	}
	events.wg.Add(1)

	go events.blockEventHandlerRPCWithClient(client, 2, old2.BlockHash())
	defer func() {
		close(events.quit)

		stopped := make(chan struct{})
		go func() { events.wg.Wait(); close(stopped) }()

		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Error("polling handler did not stop after quit")
		}
	}()

	select {
	case <-client.failed:
	case <-time.After(time.Second):
		t.Fatal("first replacement read was not attempted")
	}

	select {
	case hash := <-client.fetched:
		require.Equal(t, new2.BlockHash(), hash)
	case <-time.After(time.Second):
		t.Fatal("replacement was not retried")
	}
	// With no receiver the handler must remain at the unbuffered delivery.
	// Advance the backend; it may not poll the extension before delivering B.
	client.setTip(new3, 3)
	reads := client.readCount()

	time.Sleep(50 * time.Millisecond)
	require.Equal(t, reads, client.readCount(),
		"handler polled again before queued replacement was delivered")
	require.Equal(t, new2.BlockHash(),
		receiveQueueBlock(t, events.BlockNotifications()).BlockHash())
	require.Equal(t, new3.BlockHash(),
		receiveQueueBlock(t, events.BlockNotifications()).BlockHash())

	select {
	case block := <-events.BlockNotifications():
		t.Fatalf("duplicate notification for %v", block.BlockHash())
	case <-time.After(30 * time.Millisecond):
	}
}
