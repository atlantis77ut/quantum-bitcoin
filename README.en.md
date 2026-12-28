[Türkçe](README.md)

# KuantBTC

A prototype proof-of-work (PoW) Layer-1 with quantum-resistant signatures, written in Go.

> **Status: prototype, mainnet not launched.** The mainnet genesis block has not been produced yet; the node refuses to run on mainnet. Testnet and regtest are for development. Nothing of value should be stored with this software. Launch preparation status: [docs/LANSMAN.md](docs/LANSMAN.md).

This is the English version of [README.md](README.md). The Turkish version is authoritative, and the other documents linked from here are in Turkish.

## Features

- **Signatures:** ML-DSA-65 (FIPS 204), via [liboqs](https://github.com/open-quantum-safe/liboqs) (cgo). At startup the node checks against a fixed known-answer vector that the library implements ML-DSA-65 correctly; if the check fails, it does not run.
- **Proof of work:** Autolykos v2 (Ergo's function) with chain-specific constants; a table of 2^26 elements (2 GiB), with the table seed changing once a day. The block ID is the SHA256d hash of the 96-byte header; the proof of work is checked separately from it (hit ≤ target). The chain-specific constants keep off-the-shelf miners and the hashrate rental market out; this is not a security measure ([docs/GUVENLIK-VARSAYIMLARI.md](docs/GUVENLIK-VARSAYIMLARI.md)).
- **Block time:** 60 seconds. Difficulty is adjusted every block with ASERT (2-hour half-life).
- **Emission:** no premine. The reward increases linearly over the first 20,000 blocks, then is 5 KUANTBTC per block; it halves every 2,100,000 blocks; there is a tail reward of 0.1 KUANTBTC per block. A mining reward can be spent after 240 blocks.
- **Addresses:** Bech32m; they carry a network prefix (`kuant1…`, testnet `tkuant1…`, regtest `rkuant1…`) and a checksum ([docs/CUZDAN.md](docs/CUZDAN.md), "Adres"). What is written to the chain is not the address but the account ID it represents. The payment link (`kuantbtc:<address>?amount=12.5`) is experimental and works only on test networks ([docs/CUZDAN.md](docs/CUZDAN.md), "Ödeme bağlantısı").
- **Transactions:** every transaction has a mandatory expiry height.
- **Chain selection:** most accumulated work.
- **Storage:** LevelDB; state updates are written in atomic batches.
- **Mining:** a multi-core CPU miner and an open-source OpenCL GPU miner (`-tags opencl`).

Consensus decisions and their rationale: [CLAUDE.md](CLAUDE.md) ("Dondurulmuş uzlaşma kararları") and [docs/MAINNET-ONCESI.md](docs/MAINNET-ONCESI.md). Security assumptions: [docs/GUVENLIK-VARSAYIMLARI.md](docs/GUVENLIK-VARSAYIMLARI.md).

## Building

Requirements: Linux, Go 1.27.5 or later (Go 1.21 and above downloads the required version itself), a C compiler (cgo), CMake, Ninja, pkg-config and the OpenSSL development package (`libssl-dev`). liboqs 0.15.0 must be installed under `/usr/local`.

A script does all of this in one step: `bash scripts/kur.sh` (reports missing packages, installs the pinned liboqs, builds the binaries; [docs/TESTNET.md](docs/TESTNET.md)). By hand:

```bash
git clone --branch 0.15.0 --depth 1 https://github.com/open-quantum-safe/liboqs /tmp/liboqs
cmake -S /tmp/liboqs -B /tmp/liboqs/build -GNinja \
  -DBUILD_SHARED_LIBS=ON -DOQS_BUILD_ONLY_LIB=ON -DOQS_USE_OPENSSL=OFF \
  -DOQS_MINIMAL_BUILD="SIG_ml_dsa_65" -DCMAKE_INSTALL_PREFIX=/usr/local
sudo ninja -C /tmp/liboqs/build install && sudo ldconfig

go mod download   # go list below returns the module path only after it is downloaded
export PKG_CONFIG_PATH="$(go list -m -f '{{.Dir}}' github.com/open-quantum-safe/liboqs-go)/.config:/usr/local/lib/pkgconfig"
go build -o qbtc .
```

The GPU miner needs the OpenCL development packages (e.g. `ocl-icd-opencl-dev`, `opencl-headers`) and an OpenCL driver: `go build -tags opencl -o qbtc .`

## Running

```bash
./qbtc -network regtest                  # local test network
./qbtc -network testnet -api 127.0.0.1:9001 # testnet, connecting to the built-in seed nodes
./qbtc -network regtest -mine <address>  # mining; the reward goes to <address> (that network's address, rkuant1... on regtest)
./qbtc -gpu-list                         # OpenCL devices (-tags opencl)
./qbtc -bench-hashrate 30s               # hashrate measurement on the KuantBTC header
```

The public testnet is experimental, its coins have no value and it may be reset; joining, decisions and operation: [docs/TESTNET.md](docs/TESTNET.md).

The default network is testnet. All flags: `./qbtc -h`. The data directory defaults to `qbtc_<network>_db`. Old data directories do not open when the schema version changes; they must be deleted and started over.

The HTTP API listens on this computer only by default (`-api 127.0.0.1:9001`). Older versions listened on every network interface without the flag: if you reach the API from another machine, pass the address explicitly when you update (e.g. `-api :9001`); the API has no authentication, so restrict access with a firewall and use `-tls-cert`/`-tls-key`.

## Wallet

The command-line wallet is a separate binary; it keeps the key on this computer and sends transactions through a node's API. **This release opens wallets only on test networks** and has not undergone an independent security review.

```bash
go build -o qbtc-wallet ./cmd/qbtc-wallet
./qbtc-wallet new -wallet ~/cuzdan.json -network testnet   # shows the backup code; write it on paper
./qbtc-wallet info -wallet ~/cuzdan.json                   # balance (default node http://127.0.0.1:9001)
./qbtc-wallet send -wallet ~/cuzdan.json -to <address> -amount 12.5
./qbtc-wallet address -wallet ~/cuzdan.json -uri -amount 12.5   # payment link (experimental)
./qbtc-wallet pending -wallet ~/cuzdan.json -close         # outcome of the payment; closes the record before the next payment
```

Keep the wallet file outside the repository (the home directory in the example). The wallet stores the payments it has closed in a history file next to it and does not sign the same payment a second time on its own; scripts give every payment an ID (`send -id`). Commands, exit codes, the backup code, file formats, double-payment protection, trust in the node and limitations: [docs/CUZDAN.md](docs/CUZDAN.md).

## Block explorer

The read-only block explorer is also a separate binary: it reads a node's API and shows blocks, transactions, accounts and the network status in the browser. It trusts the node it is connected to and does not verify the chain itself. Its pages are in Turkish.

```bash
go build -o qbtc-explorer ./cmd/qbtc-explorer
./qbtc-explorer -network testnet   # http://127.0.0.1:8080 (default node http://127.0.0.1:9001)
```

Decisions, limits and exposing it to the internet: [docs/GEZGIN.md](docs/GEZGIN.md).

## Mining pool

The pool server and the miner that connects to it are separate binaries. The pool takes work from the node's mining interface (`-mining-api`, off by default, access token required), and verifies and counts the miners' shares. It sends no money: the reward goes to the address set on the node, and the operator distributes it.

```bash
go build -o qbtc-pool ./cmd/qbtc-pool && go build -o qbtc-miner ./cmd/qbtc-miner
(umask 077 && openssl rand -hex 32 > ~/mining-token)
./qbtc -network testnet -mining-api 127.0.0.1:9101 -mining-address <pool address> -mining-token-file ~/mining-token
./qbtc-pool -network testnet -token-file ~/mining-token
./qbtc-miner -network testnet -address <miner's address>   # GPU: build with -tags opencl and add -gpu
```

Decisions, protocol, limits, exposing it to the internet and trust in the pool: [docs/HAVUZ.md](docs/HAVUZ.md).

## Tests

```bash
go vet ./... && go test -race -count=1 ./...
python3 -I scripts/genesis_vektor_test.py
python3 -I scripts/lansman_commit_denetle_test.py
python3 -I scripts/lansman_test.py
python3 -I scripts/cuzdan_vektor.py
python3 -I scripts/adres_vektor_test.py
python3 -I scripts/odeme_baglantisi_vektor_test.py
python3 -I scripts/testnet_dosyalari_test.py
```

In addition to these, CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs a format check, an end-to-end test of the startup check, an end-to-end test of the node and wallet binaries together on regtest (`scripts/uctan_uca.py`, [docs/CUZDAN.md](docs/CUZDAN.md)), the same kind of test for the node and block explorer binaries (`scripts/gezgin_uctan_uca.py`), a test of the node, pool and miner binaries together (`scripts/havuz_uctan_uca.py`), the correctness of the GPU kernel on pocl, and the Python computation of the genesis vectors that is independent of the Go code.

## Repository layout

| Directory | Contents |
|---|---|
| `core/` | Blocks, chain, balance ledger, difficulty, emission, mempool, launch file |
| `crypto/` | ML-DSA-65 keys and the startup check |
| `wallet/`, `cmd/qbtc-wallet/` | Command-line wallet: library and binary |
| `address/` | Address text: Bech32m, network prefix, checksum |
| `explorer/`, `cmd/qbtc-explorer/` | Read-only block explorer: library and binary |
| `pool/`, `cmd/qbtc-pool/`, `cmd/qbtc-miner/` | Mining pool: server, share ledger, protocol and the miner that connects to the pool |
| `workapi/` | Request and response format of the node's mining interface |
| `payuri/` | Payment link: parser and generator (experimental, not part of consensus) |
| `apitx/` | The view of a transaction in the HTTP API (with addresses) |
| `network/` | HTTP API and P2P |
| `gpu/` | OpenCL miner and kernel generator |
| `scripts/` | Independent vector scripts, measurement scripts, launch script, install script |
| `deploy/` | systemd and nginx files for a testnet node and explorer |
| `docs/` | Design notes and guides (Turkish) |

Documentation and comments are in Turkish; code, identifiers and commit messages are in English.

## Security

This software has not undergone an independent security audit. A private channel for security reports will be announced before launch. Until then, if you find a vulnerability, do not publish its details or the way to exploit it; just open an issue that says only "there is a security report".

## License

[MIT](LICENSE). Dependencies come with their own licenses: liboqs and liboqs-go are MIT (some third-party parts within liboqs are under the licenses in their own subdirectories), goleveldb is BSD-2-Clause, snappy is BSD-3-Clause. liboqs is not included in the repository; it is installed separately.
