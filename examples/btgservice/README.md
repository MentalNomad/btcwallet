# Follow a BTG deposit and sign a withdrawal

This directory is an independent Go module. Its [go.mod](go.mod) pins five
modules from the two MentalNomad forks. Copy the `replace` directives to the
main module of your service and keep importing the canonical
`github.com/btcsuite/...` packages. Go applies replacements from the main
module. The example builds with `GOWORK=off` and uses Go 1.26 or later.

[service.go](service.go) records observed confirmed receipts by outpoint and
removes them when their confirming block disconnects. It does not track
subsequent spends. The receipt ledger therefore cannot establish a spendable
balance or serve as an authoritative UTXO set.

The signer uses the selected output's exact script and satoshi value, a fee
in satoshis, and the service's key source. It returns a signed transaction
for the caller to inspect or submit.

1. Connect `chain.NewBitcoindConn` to a trusted, unpruned BTG Core 0.21.3
   RPC endpoint. Supply `chaincfg.BTGMainNetParams` or
   `chaincfg.BTGRegressionNetParams`. The adapter supports RPC polling
   (`PollingConfig`) or Core ZeroMQ (`ZMQConfig`). Select one. The integration
   tests below exercise RPC polling only.
2. Start the connection and client, call `NotifyReceived` for the deposit
   addresses, then consume `client.Notifications()` in order. Apply
   `FilteredBlockConnected` and `BlockDisconnected` to the receipt ledger.
   For a durable service, store the block cursor with each ledger change and
   reconcile intervening blocks against Core after a restart.
3. Select a receipt that meets your confirmation policy. Before calling
   `SignWithdrawal`, verify with Core that the selected outpoint is still
   unspent and validate the destination and fee. The input may be native
   P2WPKH or P2SH-wrapped P2WPKH. For wrapped inputs the key source looks up
   the compressed key by the outer P2SH address. The signer reconstructs and
   checks the witness program. Witness-v0 signatures use
   `SIGHASH_ALL | SIGHASH_FORKID`. The example accepts legacy and witness-v0
   withdrawal destinations.

## Run the Core integration tests

Set `BTG_TEST_BGOLDD` to the Bitcoin Gold Core 0.21.3 executable. The
reference build used commit `4ca55feaad7958d24593f0980aca20784eb54ebc`.
Both tests start a loopback-only daemon with a temporary datadir and P2P
disabled.

- `TestCoreMainnetIdentity` checks chain identity at isolated BTG mainnet
  genesis. It verifies that the adapter accepts BTG parameters and rejects
  Bitcoin parameters at height zero. This does not qualify a production
  mainnet deployment.
- `TestCoreDepositsAndWithdrawal` uses **RPC polling** on regtest. It observes
  a deposit, rolls it back during a reorg, and observes it reconfirm at the
  same height. Core validates and mines native and wrapped P2WPKH withdrawals.
  The test checks both mined witnesses. It does not exercise ZeroMQ.

```sh
BTG_TEST_BGOLDD=/absolute/path/to/bgoldd GOWORK=off go test -count=1 -v ./...
```

The test uses the main service APIs directly. [Regtest source](regtest_test.go)

## Test local library changes

The checked-in module pins select published commits even when run inside
a modified checkout. With sibling directories named `btcd` and `btcwallet`,
run the following from `btcwallet/examples/btgservice` in a POSIX shell.
The temporary module file selects both local trees for this run.

```sh
export GOWORK=off
export BTG_TEST_BGOLDD=/absolute/path/to/bgoldd
(
  set -eu
  root=$(cd ../../.. && pwd -P)
  tmp=$(mktemp -d)
  trap 'rm -f "$tmp/service.mod" "$tmp/service.sum" && rmdir "$tmp"' EXIT
  cp go.mod "$tmp/service.mod"
  cp go.sum "$tmp/service.sum"
  for name in btcd btcd/btcutil btcwallet btcwallet/wallet/txauthor btcwallet/wtxmgr
  do
    go mod edit -modfile="$tmp/service.mod" \
      "-replace=github.com/btcsuite/$name=$root/$name"
  done
  go test -mod=readonly -modfile="$tmp/service.mod" -count=1 -v ./...
)
```
