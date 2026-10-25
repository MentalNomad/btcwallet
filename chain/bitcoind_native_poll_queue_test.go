//go:build nativecore

package chain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/stretchr/testify/require"
)

const nativeQueueRuntimePath = "/mnt/d/Code/review/btg-lightning/integration/runtime/a4-pollqueue-native-01"

// nativeQueueOwnCore starts one pinned child on an exclusive private datadir.
// The test cleanup owns its stop, reap, signal restoration and evidence write.
func nativeQueueOwnCore(t *testing.T, evidence map[string]interface{}) *rpcclient.Client {
	t.Helper()
	binary := os.Getenv("BTG_NATIVE_CORE_BINARY")
	runtime := os.Getenv("BTG_NATIVE_QUEUE_RUNTIME")
	require.Equal(t, nativeSnapshotCorePath, binary)
	require.Equal(t, nativeQueueRuntimePath, runtime)
	coreInfo, err := os.Lstat(binary)
	require.NoError(t, err)
	require.True(t, coreInfo.Mode().IsRegular(), "Core must be a regular non-symlink file")
	coreBytes, err := os.ReadFile(binary)
	require.NoError(t, err)
	coreHash := sha256.Sum256(coreBytes)
	require.Equal(t, nativeSnapshotCoreSHA256, hex.EncodeToString(coreHash[:]))
	require.NoError(t, os.Mkdir(runtime, 0700)) // A started attempt consumes this literal path.
	coreDir := filepath.Join(runtime, "core")
	require.NoError(t, os.Mkdir(coreDir, 0700))
	logFile, err := os.OpenFile(filepath.Join(runtime, "core.log"),
		os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host := listener.Addr().String()
	require.NoError(t, listener.Close())
	ctx, cancel := context.WithCancel(context.Background())
	deadlineTimer := time.AfterFunc(5*time.Minute, cancel)
	_, stopSignals := nativeSnapshotSignalHandler(cancel)
	t.Cleanup(func() { stopSignals(); deadlineTimer.Stop(); cancel() })
	cmd := exec.CommandContext(ctx, binary, "-regtest", "-datadir="+coreDir,
		"-server=1", "-listen=0", "-discover=0", "-dnsseed=0", "-connect=0",
		"-rpcbind=127.0.0.1", "-rpcallowip=127.0.0.1",
		"-rpcport="+host[len("127.0.0.1:"):], "-printtoconsole=0")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	childDone := make(chan error, 1)
	waitStarted := false
	var client *rpcclient.Client
	cookie := filepath.Join(coreDir, "regtest", ".cookie")
	t.Cleanup(func() {
		var waitErr error
		reaped := false
		if cmd.Process != nil {
			if !waitStarted {
				waitStarted = true
				go func() { childDone <- cmd.Wait() }()
			}
			if client != nil && ctx.Err() == nil {
				stopDone := make(chan struct{}, 1)
				go func() {
					_, _ = client.RawRequest("stop", nil)
					stopDone <- struct{}{}
				}()
				select {
				case <-stopDone:
				case <-time.After(5 * time.Second):
				}
			}
			if client != nil {
				client.Shutdown()
			}
			select {
			case waitErr = <-childDone:
				reaped = true
			case <-time.After(20 * time.Second):
				cancel()
				_ = cmd.Process.Kill() // Only this test's child.
				select {
				case waitErr = <-childDone:
					reaped = true
				case <-time.After(10 * time.Second):
					waitErr = errors.New("owned Core was not reaped")
				}
			}
		}
		exitCode := -1
		if reaped && cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		_, cookieErr := os.Lstat(cookie)
		cookieAbsent := errors.Is(cookieErr, os.ErrNotExist)
		evidence["core_process"] = map[string]interface{}{
			"exit_code": exitCode, "reaped": reaped,
			"cookie_absent": cookieAbsent,
		}
		if cmd.Process == nil || waitErr != nil || !reaped ||
			exitCode != 0 || !cookieAbsent || ctx.Err() != nil {
			evidence["result"] = "fail"
			t.Errorf("owned Core cleanup failed: exit=%d reaped=%t cookie_absent=%t",
				exitCode, reaped, cookieAbsent)
		}
		if t.Failed() {
			evidence["result"] = "fail"
		}
		evidencePath := filepath.Join(runtime, "evidence.json")
		if err := nativeSnapshotPersist(
			evidencePath, ctx, evidence, stopSignals,
		); err != nil {
			evidence["result"] = "fail"
			t.Errorf("write private native queue evidence: %v", err)
		}
		if evidence["result"] == "pass" && !t.Failed() {
			if !deadlineTimer.Stop() || ctx.Err() != nil {
				evidence["result"] = "fail"
				if err := nativeSnapshotWriteEvidence(evidencePath, evidence); err != nil {
					t.Errorf("rewrite canceled queue evidence: %v", err)
				}
				t.Error("native queue canceled after evidence persistence")
			} else {
				cancel()
				t.Log("PASS: exact native polling queue, backpressure and retryReorg")
			}
		}
	})
	coreBytes, err = os.ReadFile(binary)
	require.NoError(t, err)
	coreHash = sha256.Sum256(coreBytes)
	require.Equal(t, nativeSnapshotCoreSHA256, hex.EncodeToString(coreHash[:]),
		"Core artifact changed before use")
	require.NoError(t, cmd.Start())
	waitStarted = true
	go func() { childDone <- cmd.Wait() }()
	evidence["core_pid"] = cmd.Process.Pid

	activation := uint32(2000)
	startupDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(startupDeadline) {
		if _, err := os.Stat(cookie); err == nil {
			candidate, err := rpcclient.New(&rpcclient.ConnConfig{
				Host: host, CookiePath: cookie, HTTPPostMode: true,
				DisableTLS: true, BTGActivationHeight: &activation,
			}, nil)
			if err == nil {
				if _, err = candidate.GetBlockChainInfo(); err == nil {
					client = candidate
					break
				}
				candidate.Shutdown()
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.NotNil(t, client, "owned Core RPC startup timed out")
	return client
}

// nativeQueueReorgReadFault delegates real Core reads except for one ancestor.
type nativeQueueReorgReadFault struct {
	nativeSnapshotSource
	failHash chainhash.Hash
	fail     bool
}

func (s *nativeQueueReorgReadFault) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock, error) {
	if s.fail && *hash == s.failHash {
		s.fail = false
		return nil, errors.New("injected native reorg ancestor read failure")
	}
	return s.Client.GetBlock(hash)
}

// nativeQueuePollFault supplies the actual Core snapshot and native blocks to
// the live handler while exposing only one deterministic read-error seam.
type nativeQueuePollFault struct {
	*rpcclient.Client
	target  chainhash.Hash
	fail    atomic.Bool
	reads   atomic.Int64
	failed  chan struct{}
	fetched chan struct{}
}

func (s *nativeQueuePollFault) GetBlockChainInfo() (*btcjson.GetBlockChainInfoResult, error) {
	s.reads.Add(1)
	return s.Client.GetBlockChainInfo()
}

func (s *nativeQueuePollFault) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock, error) {
	if *hash == s.target && s.fail.CompareAndSwap(true, false) {
		s.failed <- struct{}{}
		return nil, errors.New("injected native queue block read failure")
	}
	block, err := s.Client.GetBlock(hash)
	if err == nil && *hash == s.target {
		select {
		case s.fetched <- struct{}{}:
		default:
		}
	}
	return block, err
}

func TestNativeCorePollingQueueAndRetry(t *testing.T) {
	binary := os.Getenv("BTG_NATIVE_CORE_BINARY")
	runtime := os.Getenv("BTG_NATIVE_QUEUE_RUNTIME")
	if binary == "" && runtime == "" {
		t.Skip("set both BTG_NATIVE_CORE_BINARY and BTG_NATIVE_QUEUE_RUNTIME for the finite native profile")
	}
	require.NotEmpty(t, binary)
	require.NotEmpty(t, runtime)
	require.True(t, filepath.IsAbs(binary) && filepath.IsAbs(runtime))
	evidence := map[string]interface{}{
		"profile": "native-core-polling-queue-retry-01",
		"result":  "fail", "phase": "startup",
		"core_sha256": nativeSnapshotCoreSHA256,
	}
	client := nativeQueueOwnCore(t, evidence)
	evidence["phase"] = "postfork"
	firstAddress := nativeSnapshotAddress(t, 0x41)
	secondAddress := nativeSnapshotAddress(t, 0x42)
	thirdAddress := nativeSnapshotAddress(t, 0x43)
	info, err := client.GetBlockChainInfo()
	require.NoError(t, err)
	for info.Blocks < 2011 {
		batch := int64(2011 - info.Blocks)
		if batch > 200 {
			batch = 200
		}
		nativeSnapshotMine(t, client, batch, firstAddress)
		info, err = client.GetBlockChainInfo()
		require.NoError(t, err)
	}
	require.Equal(t, int32(2011), info.Blocks)
	parent, err := client.GetBlockHash(2011)
	require.NoError(t, err)
	original := nativeSnapshotMine(t, client, 1, firstAddress)[0]
	originalBlock, err := client.GetBlock(original)
	require.NoError(t, err)
	height := int32(2012)
	require.Equal(t, *parent, originalBlock.Header.PrevBlock)
	rawHash, err := json.Marshal(original.String())
	require.NoError(t, err)
	_, err = client.RawRequest("invalidateblock", []json.RawMessage{rawHash})
	require.NoError(t, err)
	info, err = client.GetBlockChainInfo()
	require.NoError(t, err)
	require.Equal(t, height-1, info.Blocks)
	require.Equal(t, parent.String(), info.BestBlockHash)
	// The polling goroutine has not started; it cannot observe the shorter tip.
	replacement := nativeSnapshotMine(t, client, 1, secondAddress)[0]
	require.NotEqual(t, *original, *replacement)
	info, err = client.GetBlockChainInfo()
	require.NoError(t, err)
	require.Equal(t, height, info.Blocks)
	require.Equal(t, replacement.String(), info.BestBlockHash)
	replacementBlock := mustNativeQueueBlock(t, client, replacement)
	require.Equal(t, *parent, replacementBlock.Header.PrevBlock)
	evidence["phase"] = "replacement"
	evidence["parent"] = parent.String()
	evidence["original"] = original.String()
	evidence["replacement"] = replacement.String()
	evidence["height"] = height

	// retryReorg must retain the original stamp and emit no callbacks until
	// the one failed native ancestor block read succeeds on retry.
	source := &nativeQueueReorgReadFault{
		nativeSnapshotSource: nativeSnapshotSource{client},
		failHash:             *parent, fail: true,
	}
	oldStamp := waddrmgr.BlockStamp{
		Hash: *original, Height: height,
		Timestamp: originalBlock.Header.Timestamp,
	}
	retry := make(chan time.Time)
	quit := make(chan struct{})
	failed := make(chan error, 1)
	type retryResult struct {
		stamp waddrmgr.BlockStamp
		err   error
	}
	result := make(chan retryResult, 1)
	done := make(chan struct{})
	var reorgEvents []string
	go func() {
		defer close(done)
		best, retryErr := retryReorg(oldStamp, replacementBlock, source,
			func(hash *chainhash.Hash, gotHeight int32, _ time.Time) {
				reorgEvents = append(reorgEvents, fmt.Sprintf("disconnect:%d:%s", gotHeight, hash))
			},
			func(block *wire.MsgBlock, gotHeight int32) {
				reorgEvents = append(reorgEvents, fmt.Sprintf("connect:%d:%s", gotHeight, block.BlockHash()))
			}, retry, quit, func(err error) {
				select {
				case failed <- err:
				case <-quit:
				}
			},
		)
		result <- retryResult{stamp: best, err: retryErr}
	}()
	defer func() {
		close(quit)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("native retryReorg worker did not stop")
		}
	}()
	select {
	case err := <-failed:
		require.ErrorContains(t, err, "injected native reorg ancestor read failure")
	case <-time.After(5 * time.Second):
		t.Fatal("native retryReorg did not report the first read error")
	}
	require.Empty(t, reorgEvents)
	select {
	case retry <- time.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("native retryReorg did not await retry")
	}
	var completed retryResult
	select {
	case completed = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("native retryReorg did not finish")
	}
	require.NoError(t, completed.err)
	require.Equal(t, *replacement, completed.stamp.Hash)
	require.Equal(t, height, completed.stamp.Height)
	require.Equal(t, []string{
		fmt.Sprintf("disconnect:%d:%s", height, original),
		fmt.Sprintf("connect:%d:%s", height, replacement),
	}, reorgEvents)
	evidence["reorg_events"] = reorgEvents
	evidence["reorg_read_retry"] = true

	// Start the production polling goroutine at the old stamp, using real
	// Core RPC data and one injected GetBlock failure. Hold its unbuffered
	// notification while Core extends the replacement branch.
	pollClient := &nativeQueuePollFault{
		Client: client, target: *replacement,
		failed: make(chan struct{}, 1), fetched: make(chan struct{}, 1),
	}
	pollClient.fail.Store(true)
	events := &bitcoindRPCPollingEvents{
		cfg:        &PollingConfig{BlockPollingInterval: 10 * time.Millisecond},
		blockNtfns: make(chan *wire.MsgBlock),
		mempool:    newMempool(&mempoolConfig{hasPrevoutRPC: true}),
		quit:       make(chan struct{}),
	}
	events.wg.Add(1)
	go events.blockEventHandlerRPCWithClient(pollClient, height, *original)
	defer func() {
		close(events.quit)
		stopped := make(chan struct{})
		go func() { events.wg.Wait(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("native polling goroutine did not stop")
		}
	}()
	select {
	case <-pollClient.failed:
	case <-time.After(5 * time.Second):
		t.Fatal("native polling loop did not hit the one-shot read failure")
	}
	select {
	case <-pollClient.fetched:
	case <-time.After(5 * time.Second):
		t.Fatal("native polling loop did not retry replacement block")
	}
	extension := nativeSnapshotMine(t, client, 1, thirdAddress)[0]
	info, err = client.GetBlockChainInfo()
	require.NoError(t, err)
	require.Equal(t, height+1, info.Blocks)
	require.Equal(t, extension.String(), info.BestBlockHash)
	extensionBlock := mustNativeQueueBlock(t, client, extension)
	require.Equal(t, *replacement, extensionBlock.Header.PrevBlock)
	reads := pollClient.reads.Load()
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, reads, pollClient.reads.Load(),
		"native polling loop advanced before replacement delivery")
	first := receiveNativeQueueBlock(t, events.BlockNotifications())
	second := receiveNativeQueueBlock(t, events.BlockNotifications())
	require.Equal(t, *replacement, first.BlockHash())
	require.Equal(t, *extension, second.BlockHash())
	select {
	case block := <-events.BlockNotifications():
		t.Fatalf("duplicate native notification for %v", block.BlockHash())
	case <-time.After(50 * time.Millisecond):
	}
	evidence["extension"] = extension.String()
	evidence["queue_events"] = []string{
		fmt.Sprintf("block:%d:%s", height, replacement),
		fmt.Sprintf("block:%d:%s", height+1, extension),
	}
	evidence["queue_read_retry"] = true
	evidence["queue_backpressure"] = true
	evidence["phase"] = "complete"
	evidence["result"] = "pass"
}

func mustNativeQueueBlock(t *testing.T, client *rpcclient.Client,
	hash *chainhash.Hash) *wire.MsgBlock {
	t.Helper()
	block, err := client.GetBlock(hash)
	require.NoError(t, err)
	return block
}

func receiveNativeQueueBlock(t *testing.T, ch <-chan *wire.MsgBlock) *wire.MsgBlock {
	t.Helper()
	select {
	case block := <-ch:
		return block
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for native queued block")
		return nil
	}
}
