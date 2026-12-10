package chain

import (
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
)

const (
	// defaultBlockPollInterval is the default interval used for querying
	// for new blocks.
	defaultBlockPollInterval = time.Second * 10

	// defaultTxPollInterval is the default interval used for querying for
	// new mempool transactions.
	defaultTxPollInterval = time.Second * 60
)

// PollingConfig holds all the config options used for setting up
// bitcoindRPCPollingEvents.
type PollingConfig struct {
	// BlockPollingInterval is the interval that will be used to poll
	// bitcoind for new blocks.
	BlockPollingInterval time.Duration

	// TxPollingInterval is the interval that will be used to poll bitcoind
	// for new transactions. If a jitter factor is configed, it will be
	// applied to this value to provide randomness in the range,
	// - max: TxPollingInterval * (1 + TxPollingIntervalJitter)
	// - min: TxPollingInterval * (1 - TxPollingIntervalJitter)
	TxPollingInterval time.Duration

	// TxPollingIntervalScale defines a factor that's used to simulates
	// jitter by scaling TxPollingInterval with it. This value must be no
	// less than 0. Default to 0, meaning no jitter will be applied.
	TxPollingIntervalJitter float64

	// RPCBatchSize defines the number of RPC requests to be batches before
	// sending them to the bitcoind node.
	RPCBatchSize uint32

	// RPCBatchInterval defines the time to wait before attempting the next
	// batch when the current one finishes.
	RPCBatchInterval time.Duration
}

// bitcoindRPCPollingEvents delivers block and transaction notifications that
// it gets by polling bitcoind's rpc interface at regular intervals.
type bitcoindRPCPollingEvents struct {
	cfg *PollingConfig

	client *rpcclient.Client

	// mempool holds all the transactions that we currently see as being in
	// the mempool. This is used so that we know which transactions we have
	// already sent notifications for.
	mempool *mempool

	// blockNtfns is a channel to which any new blocks will be sent.
	blockNtfns chan *wire.MsgBlock

	// txNtfns is a channel to which any new transactions will be sent.
	txNtfns chan *wire.MsgTx

	wg   sync.WaitGroup
	quit chan struct{}
}

// blockPollingClient contains the RPC methods used to detect and retrieve
// block-tip changes. Keeping this seam small allows transitions to be tested
// without starting a node.
type blockPollingClient interface {
	GetBlockChainInfo() (*btcjson.GetBlockChainInfoResult, error)
	GetBlockHash(height int64) (*chainhash.Hash, error)
	GetBlock(hash *chainhash.Hash) (*wire.MsgBlock, error)
}

// blockPollState tracks the last tip represented by block notifications.
type blockPollState struct {
	height int32
	hash   chainhash.Hash
}

// poll returns all blocks after the current height on extensions. If the tip
// changes without extending past the prior height, it returns the new tip as
// a reorg trigger. The caller commits the returned cursor after delivery.
func (s *blockPollState) poll(client blockPollingClient) ([]*wire.MsgBlock,
	int32, chainhash.Hash, error) {

	info, err := client.GetBlockChainInfo()
	if err != nil {
		return nil, s.height, s.hash, err
	}

	bestHash, err := chainhash.NewHashFromStr(info.BestBlockHash)
	if err != nil {
		return nil, s.height, s.hash, fmt.Errorf(
			"decode best block hash: %w", err,
		)
	}

	if info.Blocks == s.height && *bestHash == s.hash {
		return nil, s.height, s.hash, nil
	}

	if info.Blocks > s.height {
		var blocks []*wire.MsgBlock

		nextHeight := s.height

		nextHash := s.hash
		for height := s.height + 1; height <= info.Blocks; height++ {
			blockHash, err := client.GetBlockHash(int64(height))
			if err != nil {
				return blocks, nextHeight, nextHash, fmt.Errorf(
					"retrieve block hash at height %d: %w", height,
					err,
				)
			}

			block, err := client.GetBlock(blockHash)
			if err != nil {
				return blocks, nextHeight, nextHash, fmt.Errorf(
					"retrieve block %v: %w", blockHash, err,
				)
			}

			blocks = append(blocks, block)
			nextHeight = height
			nextHash = block.BlockHash()
		}

		return blocks, nextHeight, nextHash, nil
	}

	// The height is unchanged or lower but the tip hash differs. Fetching the
	// new best block lets the chain client rewind to the common ancestor.
	block, err := client.GetBlock(bestHash)
	if err != nil {
		return nil, s.height, s.hash, fmt.Errorf(
			"retrieve changed best block %v: %w", bestHash, err,
		)
	}

	return []*wire.MsgBlock{block}, info.Blocks, *bestHash, nil
}

// Ensure bitcoindRPCPollingEvents implements the BitcoinEvents interface at
// compile time.
var _ BitcoindEvents = (*bitcoindRPCPollingEvents)(nil)

// newBitcoindRPCPollingEvents instantiates a new bitcoindRPCPollingEvents
// object.
func newBitcoindRPCPollingEvents(cfg *PollingConfig, client *rpcclient.Client,
	bClient batchClient, hasRPC bool) *bitcoindRPCPollingEvents {

	if cfg.BlockPollingInterval == 0 {
		cfg.BlockPollingInterval = defaultBlockPollInterval
	}

	if cfg.TxPollingInterval == 0 {
		cfg.TxPollingInterval = defaultTxPollInterval
	}

	// Floor the jitter value to be 0.
	if cfg.TxPollingIntervalJitter < 0 {
		log.Warnf("Jitter value(%v) must be positive, setting to 0",
			cfg.TxPollingIntervalJitter)
		cfg.TxPollingIntervalJitter = 0
	}

	// Create the config for mempool and attach default values if not
	// configed.
	mCfg := &mempoolConfig{
		client:            bClient,
		getRawTxBatchSize: cfg.RPCBatchSize,
		batchWaitInterval: cfg.RPCBatchInterval,
		hasPrevoutRPC:     hasRPC,
	}

	if cfg.RPCBatchSize == 0 {
		mCfg.getRawTxBatchSize = DefaultGetRawTxBatchSize
	}

	if cfg.RPCBatchInterval == 0 {
		mCfg.batchWaitInterval = DefaultBatchWaitInterval
	}

	return &bitcoindRPCPollingEvents{
		cfg:        cfg,
		client:     client,
		txNtfns:    make(chan *wire.MsgTx),
		blockNtfns: make(chan *wire.MsgBlock),
		mempool:    newMempool(mCfg),
		quit:       make(chan struct{}),
	}
}

// Start kicks off all the bitcoindRPCPollingEvents goroutines.
func (b *bitcoindRPCPollingEvents) Start() error {
	info, err := b.client.GetBlockChainInfo()
	if err != nil {
		return err
	}

	// Load the mempool so we don't miss transactions.
	if err := b.mempool.LoadMempool(); err != nil {
		return err
	}

	bestHash, err := chainhash.NewHashFromStr(info.BestBlockHash)
	if err != nil {
		return err
	}

	b.wg.Add(2)

	go b.blockEventHandlerRPC(info.Blocks, *bestHash)
	go b.txEventHandlerRPC()
	return nil
}

// Stop cleans up all the bitcoindRPCPollingEvents resources and goroutines.
func (b *bitcoindRPCPollingEvents) Stop() error {
	b.mempool.Shutdown()

	close(b.quit)
	b.wg.Wait()
	return nil
}

// TxNotifications returns a channel which will deliver new transactions.
func (b *bitcoindRPCPollingEvents) TxNotifications() <-chan *wire.MsgTx {
	return b.txNtfns
}

// BlockNotifications returns a channel which will deliver new blocks.
func (b *bitcoindRPCPollingEvents) BlockNotifications() <-chan *wire.MsgBlock {
	return b.blockNtfns
}

// LookupInputSpend returns the transaction that spends the given outpoint
// found in the mempool.
func (b *bitcoindRPCPollingEvents) LookupInputSpend(
	op wire.OutPoint) (chainhash.Hash, bool) {

	b.mempool.RLock()
	defer b.mempool.RUnlock()

	// If `gettxspendingprevout` is not supported, we need to loop it up in
	// our local mempool.
	if !b.mempool.cfg.hasPrevoutRPC {
		// Check whether the input is in mempool.
		return b.mempool.containsInput(op)
	}

	// Otherwise, we can use the `gettxspendingprevout` RPC to look up the
	// input.
	return getTxSpendingPrevOut(op, b.client)
}

// blockEventHandlerRPC is a goroutine that uses the rpc client to check if we
// have a new block every so often.
func (b *bitcoindRPCPollingEvents) blockEventHandlerRPC(startHeight int32,
	startHash chainhash.Hash) {

	b.blockEventHandlerRPCWithClient(b.client, startHeight, startHash)
}

// blockEventHandlerRPCWithClient runs the production polling loop against a
// small RPC seam so queue delivery and cursor commits can be verified.
func (b *bitcoindRPCPollingEvents) blockEventHandlerRPCWithClient(
	client blockPollingClient, startHeight int32, startHash chainhash.Hash) {

	defer b.wg.Done()

	ticker := time.NewTicker(b.cfg.BlockPollingInterval)
	defer ticker.Stop()

	state := blockPollState{height: startHeight, hash: startHash}
	log.Infof("Started polling for new bitcoind blocks via RPC at "+
		"height %d", state.height)

	for {
		select {
		case <-ticker.C:
			blocks, height, hash, err := state.poll(client)
			if err != nil {
				log.Errorf("Unable to retrieve chain update: %v", err)
			}

			for _, newBlock := range blocks {
				// notify the client of the new block.
				select {
				case b.blockNtfns <- newBlock:
				case <-b.quit:
					return
				}

				// From our local mempool map, let's remove each
				// of the transactions that are confirmed in
				// this new block, since they are no longer in
				// the mempool.
				b.mempool.Clean(newBlock.Transactions)
			}

			state.height = height
			state.hash = hash

		case <-b.quit:
			return
		}
	}
}

// txEventHandlerRPC is a goroutine that uses the RPC client to check the
// mempool for new transactions.
func (b *bitcoindRPCPollingEvents) txEventHandlerRPC() {
	defer b.wg.Done()

	// We'll wait to start the main reconciliation loop until we're doing
	// the initial mempool load.
	b.mempool.WaitForInit()

	log.Info("Started polling mempool for new bitcoind transactions via RPC.")

	// Create a ticker that fires randomly.
	rand.Seed(time.Now().UnixNano())
	ticker := NewJitterTicker(
		b.cfg.TxPollingInterval, b.cfg.TxPollingIntervalJitter,
	)

	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			log.Tracef("Reconciling mempool spends with node " +
				"mempool...")

			now := time.Now()

			// After each ticker interval, we poll the mempool to
			// check for transactions we haven't seen yet and
			// update our local mempool with the new mempool.
			newTxs := b.mempool.UpdateMempoolTxes()

			log.Tracef("Reconciled mempool spends in %v",
				time.Since(now))

			// Notify the client of each new transaction.
			for _, tx := range newTxs {
				select {
				case b.txNtfns <- tx:
				case <-b.quit:
					return
				}
			}

		case <-b.quit:
			return
		}
	}
}
