module github.com/btcsuite/btcwallet/wtxmgr

require (
	github.com/btcsuite/btcd v0.25.1-0.20260310163610-1c55c7c18179
	github.com/btcsuite/btcd/btcutil v1.1.6
	github.com/btcsuite/btcd/chaincfg/chainhash v1.1.0
	github.com/btcsuite/btclog v1.0.0
	github.com/btcsuite/btcwallet v0.16.20-0.20260915140118-f2c79d772865
	github.com/btcsuite/btcwallet/walletdb v1.5.1
	github.com/lightningnetwork/lnd/clock v1.0.1
	github.com/stretchr/testify v1.11.1
)

require (
	github.com/btcsuite/btcd/btcec/v2 v2.3.6 // indirect
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/decred/dcrd/crypto/blake256 v1.1.0 // indirect
	github.com/decred/dcrd/dcrec/secp256k1/v4 v4.4.1 // indirect
	github.com/pmezard/go-difflib v1.0.0 // indirect
	go.etcd.io/bbolt v1.3.11 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

go 1.26.0

replace github.com/btcsuite/btcd => github.com/MentalNomad/btcd v0.0.0-20261210062047-097117a10daf

replace github.com/btcsuite/btcd/btcutil => github.com/MentalNomad/btcd/btcutil v0.0.0-20261210062047-097117a10daf

replace github.com/btcsuite/btcwallet => ..
