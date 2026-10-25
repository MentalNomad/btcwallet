//go:build nativecore

package chain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/stretchr/testify/require"
)

const nativeSnapshotCoreSHA256 = "30f22ab7adc834d88fef1f63e2d7087b4650f857b5f479d758ab083f8fdbdf9d"
const nativeSnapshotCorePath = "/mnt/d/Code/review/btg-lightning/references/core/build/src/bgoldd"
const nativeSnapshotRuntimePath = "/mnt/d/Code/review/btg-lightning/integration/runtime/a4-equalheight-native-01"

func nativeSnapshotSignalHandler(cancel context.CancelFunc) (chan os.Signal, func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	stopWorker := make(chan struct{})
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		select {
		case <-signals:
			cancel()
		case <-stopWorker:
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(signals)
			close(stopWorker)
			<-workerDone
			// Stop guarantees no later delivery to this channel. Drain a signal
			// that raced with worker shutdown before accepting a PASS result.
			select {
			case <-signals:
				cancel()
			default:
			}
		})
	}
	return signals, stop
}

func nativeSnapshotWriteEvidence(path string, evidence map[string]interface{}) error {
	encoded, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0600)
}

func nativeSnapshotPersist(path string, ctx context.Context,
	evidence map[string]interface{}, endSignalHandling func()) error {
	if err := nativeSnapshotWriteEvidence(path, evidence); err != nil {
		evidence["result"] = "fail"
		return err
	}
	// A signal received during the first write cancels ctx. After restoring
	// default signal handling, persist the failed result before any PASS log.
	endSignalHandling()
	if ctx.Err() != nil {
		evidence["result"] = "fail"
		if err := nativeSnapshotWriteEvidence(path, evidence); err != nil {
			return fmt.Errorf("persist canceled native result: %w", err)
		}
		return errors.New("native snapshot canceled during evidence persistence")
	}
	return nil
}

func TestNativeSnapshotLateCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals, stopSignals := nativeSnapshotSignalHandler(cancel)
	defer stopSignals()
	evidence := map[string]interface{}{"result": "pass"}
	path := filepath.Join(t.TempDir(), "evidence.json")
	err := nativeSnapshotPersist(path, ctx, evidence, func() {
		signals <- syscall.SIGTERM
		stopSignals()
	})
	require.ErrorContains(t, err, "canceled during evidence persistence")
	encoded, err := os.ReadFile(path)
	require.NoError(t, err)
	var retained map[string]interface{}
	require.NoError(t, json.Unmarshal(encoded, &retained))
	require.Equal(t, "fail", retained["result"])
}

func TestNativeSnapshotNormalPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, stopSignals := nativeSnapshotSignalHandler(cancel)
	defer stopSignals()
	evidence := map[string]interface{}{"result": "pass"}
	path := filepath.Join(t.TempDir(), "evidence.json")
	require.NoError(t, nativeSnapshotPersist(path, ctx, evidence, stopSignals))
	require.NoError(t, ctx.Err())
	encoded, err := os.ReadFile(path)
	require.NoError(t, err)
	var retained map[string]interface{}
	require.NoError(t, json.Unmarshal(encoded, &retained))
	require.Equal(t, "pass", retained["result"])
}

type nativeSnapshotSource struct{ *rpcclient.Client }

func (s nativeSnapshotSource) GetBlockHeight(hash *chainhash.Hash) (int32, error) {
	header, err := s.GetBlockHeaderVerbose(hash)
	if err != nil {
		return 0, err
	}
	return header.Height, nil
}

type onceFailedNativeBlock struct {
	*rpcclient.Client
	fail bool
}

func (s *onceFailedNativeBlock) GetBlock(hash *chainhash.Hash) (*wire.MsgBlock, error) {
	if s.fail {
		s.fail = false
		return nil, errors.New("injected one-shot block read failure")
	}
	return s.Client.GetBlock(hash)
}

func nativeSnapshotAddress(t *testing.T, marker byte) btcutil.Address {
	t.Helper()
	address, err := btcutil.NewAddressWitnessPubKeyHash(
		bytes.Repeat([]byte{marker}, 20), &chaincfg.BTGRegressionNetParams,
	)
	require.NoError(t, err)
	return address
}

func nativeSnapshotMine(t *testing.T, client *rpcclient.Client,
	count int64, address btcutil.Address) []*chainhash.Hash {
	t.Helper()
	hashes, err := client.GenerateToAddress(count, address, nil)
	require.NoError(t, err)
	require.Len(t, hashes, int(count))
	return hashes
}

// TestNativeCoreEqualHeightSnapshot deliberately makes the original and
// replacement blocks without calling blockPollState.poll between them. The
// next poll therefore sees only Core's final same-height snapshot. This is a
// manual, pinned integration profile; ordinary wallet tests do not launch Core.
func TestNativeCoreEqualHeightSnapshot(t *testing.T) {
	binary := os.Getenv("BTG_NATIVE_CORE_BINARY")
	runtime := os.Getenv("BTG_NATIVE_SNAPSHOT_RUNTIME")
	if binary == "" && runtime == "" {
		t.Skip("set both BTG_NATIVE_CORE_BINARY and BTG_NATIVE_SNAPSHOT_RUNTIME for the finite native profile")
	}
	require.NotEmpty(t, binary)
	require.NotEmpty(t, runtime)
	require.True(t, filepath.IsAbs(binary) && filepath.IsAbs(runtime))
	require.Equal(t, nativeSnapshotCorePath, binary)
	require.Equal(t, nativeSnapshotRuntimePath, runtime)
	coreInfo, err := os.Lstat(binary)
	require.NoError(t, err)
	require.True(t, coreInfo.Mode().IsRegular(), "Core must be a regular non-symlink file")

	coreBytes, err := os.ReadFile(binary)
	require.NoError(t, err)
	coreHash := sha256.Sum256(coreBytes)
	require.Equal(t, nativeSnapshotCoreSHA256, hex.EncodeToString(coreHash[:]))
	require.NoError(t, os.Mkdir(runtime, 0700)) // An attempted profile consumes this literal target.
	coreDir := filepath.Join(runtime, "core")
	require.NoError(t, os.Mkdir(coreDir, 0700))
	logFile, err := os.OpenFile(filepath.Join(runtime, "core.log"),
		os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	defer logFile.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host := listener.Addr().String()
	require.NoError(t, listener.Close())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deadlineTimer := time.AfterFunc(5*time.Minute, cancel)
	defer deadlineTimer.Stop()
	_, stopSignals := nativeSnapshotSignalHandler(cancel)
	defer stopSignals()
	cmd := exec.CommandContext(ctx, binary, "-regtest", "-datadir="+coreDir,
		"-server=1", "-listen=0", "-discover=0", "-dnsseed=0", "-connect=0",
		"-rpcbind=127.0.0.1", "-rpcallowip=127.0.0.1",
		"-rpcport="+host[len("127.0.0.1:"):], "-printtoconsole=0")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	childDone := make(chan error, 1)
	waitStarted := false
	evidence := map[string]interface{}{
		"profile": "native-core-equal-height-poll-snapshot-01",
		"result":  "fail", "phase": "startup", "core_sha256": nativeSnapshotCoreSHA256,
	}
	cookie := filepath.Join(coreDir, "regtest", ".cookie")
	var client *rpcclient.Client
	// Register cleanup before Start so even a failure between Start and the
	// first RPC cannot leave the owned child behind.
	defer func() {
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
				_ = cmd.Process.Kill() // Only the child started above.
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
		evidencePath := filepath.Join(runtime, "evidence.json")
		if err := nativeSnapshotPersist(
			evidencePath, ctx, evidence, stopSignals,
		); err != nil {
			evidence["result"] = "fail"
			t.Errorf("write private native evidence: %v", err)
		}
		if evidence["result"] == "pass" && !t.Failed() {
			// Stop wins the timer race before the final success marker.
			// A fired deadline, even if its callback has not run, fails.
			if !deadlineTimer.Stop() || ctx.Err() != nil {
				evidence["result"] = "fail"
				if err := nativeSnapshotWriteEvidence(evidencePath, evidence); err != nil {
					t.Errorf("rewrite canceled native evidence: %v", err)
				}
				t.Error("native snapshot canceled after evidence persistence")
			} else {
				// Core has exited and signal delivery is restored; stop the
				// deadline before publishing the successful test marker.
				cancel()
				t.Log("PASS: exact native equal-height polling snapshot and one-shot read retry")
			}
		}
	}()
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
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
	evidence["phase"] = "postfork"
	firstAddress := nativeSnapshotAddress(t, 0x31)
	secondAddress := nativeSnapshotAddress(t, 0x32)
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
	parent, err := client.GetBlockHash(int64(info.Blocks))
	require.NoError(t, err)
	original := nativeSnapshotMine(t, client, 1, firstAddress)[0]
	originalBlock, err := client.GetBlock(original)
	require.NoError(t, err)
	height := info.Blocks + 1
	require.Equal(t, *parent, originalBlock.Header.PrevBlock)
	state := blockPollState{height: height, hash: *original}
	blocks, nextHeight, nextHash, err := state.poll(client)
	require.NoError(t, err)
	require.Empty(t, blocks)
	require.Equal(t, height, nextHeight)
	require.Equal(t, *original, nextHash)
	evidence["phase"] = "original"
	evidence["parent"] = parent.String()
	evidence["original"] = original.String()
	evidence["height"] = height

	rawHash, err := json.Marshal(original.String())
	require.NoError(t, err)
	_, err = client.RawRequest("invalidateblock", []json.RawMessage{rawHash})
	require.NoError(t, err)
	info, err = client.GetBlockChainInfo()
	require.NoError(t, err)
	require.Equal(t, height-1, info.Blocks)
	require.Equal(t, parent.String(), info.BestBlockHash)
	// No state.poll call occurs at the lower tip.
	replacement := nativeSnapshotMine(t, client, 1, secondAddress)[0]
	require.NotEqual(t, *original, *replacement)
	info, err = client.GetBlockChainInfo()
	require.NoError(t, err)
	require.Equal(t, height, info.Blocks)
	require.Equal(t, replacement.String(), info.BestBlockHash)
	replacementBlock, err := client.GetBlock(replacement)
	require.NoError(t, err)
	require.Equal(t, *parent, replacementBlock.Header.PrevBlock)
	evidence["phase"] = "replacement"
	evidence["replacement"] = replacement.String()

	// A temporary native-block read error must not advance the old cursor.
	failedRead := &onceFailedNativeBlock{Client: client, fail: true}
	blocks, nextHeight, nextHash, err = state.poll(failedRead)
	require.ErrorContains(t, err, "injected one-shot")
	require.Empty(t, blocks)
	require.Equal(t, height, nextHeight)
	require.Equal(t, *original, nextHash)
	require.Equal(t, height, state.height)
	require.Equal(t, *original, state.hash)
	blocks, nextHeight, nextHash, err = state.poll(failedRead)
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	require.Equal(t, *replacement, blocks[0].BlockHash())
	require.Equal(t, height, nextHeight)
	require.Equal(t, *replacement, nextHash)

	var events []string
	oldStamp := waddrmgr.BlockStamp{
		Hash: *original, Height: height,
		Timestamp: originalBlock.Header.Timestamp,
	}
	newStamp, err := processReorg(oldStamp, blocks[0], nativeSnapshotSource{client},
		func(hash *chainhash.Hash, gotHeight int32, _ time.Time) {
			events = append(events, fmt.Sprintf("disconnect:%d:%s", gotHeight, hash))
		},
		func(block *wire.MsgBlock, gotHeight int32) {
			events = append(events, fmt.Sprintf("connect:%d:%s", gotHeight, block.BlockHash()))
		})
	require.NoError(t, err)
	require.Equal(t, []string{
		fmt.Sprintf("disconnect:%d:%s", height, original),
		fmt.Sprintf("connect:%d:%s", height, replacement),
	}, events)
	require.Equal(t, height, newStamp.Height)
	require.Equal(t, *replacement, newStamp.Hash)
	evidence["events"] = events
	evidence["read_retry"] = true
	evidence["phase"] = "complete"
	evidence["result"] = "pass"
}
