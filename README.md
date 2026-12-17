# Ault Miner Client

A production-ready mining client for the Ault blockchain. Uses VRF-based mining with proof-of-work to earn AULT rewards.

## Features

- **Batch Submission**: Automatically batches winning submissions to save gas costs
- **Multi-License Support**: Choose self-mining with owned licenses or operator mining with delegated licenses
- **VRF-Based Mining**: Secure random number generation for fair mining
- **Auto-Detection**: Refreshes the selected mode's licenses each epoch
- **REST API**: Built-in health check and version endpoints

The miner signs only fee-free transactions with a zero fee. If the chain no longer allows fee-free mining, including after `FreeMiningUntilEpoch`, submissions fail without switching to paid transactions. Opening the operator account still requires the on-chain opening fee and transaction gas described below.

## Quick Start

### 1. Build

```bash
cd miner
make build
```

Choose one mining mode. The default mines only licenses delegated to the configured wallet; see [Operator Mode](#operator-mode-mining-pool). For self-mining, configure the license owner's key and run with `--self-mining` to mine only its active owned licenses that are not delegated away. The modes do not combine owned and delegated licenses. Delegation changes take effect at an epoch boundary.

### 2. Generate VRF Key

```bash
./aultmined vrfkeygen
```

### 3. Configure

```bash
export MINER_OPERATOR_KEY="<your-account-private-key-hex>"
export MINER_VRF_KEY="<generated-vrf-private-key-hex>"
export CHAIN_GRPC="localhost:9090"
export CHAIN_RPC="tcp://localhost:26657"
export CHAIN_ID="<your-chain-id>"
```

### 4. Open the Mining Account

Before registering a VRF key or mining, the configured wallet (license owner or operator) must be opened for fee-free transactions. Check `aultd q accountx is-opened <miner-address>` first. If it is not opened, use `aultd` with a funded wallet to open it; the payer can be a different wallet. Funding the mining wallet alone does not open it:

```bash
aultd q accountx params --node "$CHAIN_RPC"
aultd tx accountx open-account <miner-address> <fee-denom> \
  --from <funded-wallet> --chain-id "$CHAIN_ID" --node "$CHAIN_RPC" \
  --gas auto --gas-adjustment 1.3 --gas-prices 10000000aault
aultd q accountx is-opened <miner-address> --node "$CHAIN_RPC"
```

Choose `fee-denom` from `allowed_fees` in the queried parameters and fund the payer for both the opening fee and transaction gas. Wait for confirmation before continuing. The miner checks the open flag and prints instructions; it does not spend funds to open accounts automatically.

### 5. Register VRF Key

```bash
./aultmined set-key
```

### 6. Start Mining

```bash
./aultmined mine --yes
```

For self-mining with the license owner's key:

```bash
./aultmined mine --self-mining --yes
```

## Deploy to Fly.io

For hosted deployments (including Fly.io), use the deployment guide for the full, up-to-date instructions.
See **[Fly.io Deployment Guide](docs/FLY_DEPLOYMENT.md)**.

## Commands

| Command                | Description                              |
| ---------------------- | ---------------------------------------- |
| `aultmined keygen`     | Generate new secp256k1 operator wallet   |
| `aultmined vrfkeygen`  | Generate new Ed25519 VRF keypair         |
| `aultmined set-key`    | Register VRF public key on-chain         |
| `aultmined mine`       | Start mining only delegated licenses |
| `aultmined mine --self-mining` | Start mining only owned licenses not delegated away |
| `aultmined mine --yes` | Start mining without confirmation prompt |
| `aultmined version`    | Print version, commit and build date     |
| `aultmined --version`  | Print version (short form, `-v`)         |

## Environment Variables

| Variable             | Required | Default                 | Testnet                                     | Description                            |
| -------------------- | -------- | ----------------------- | ------------------------------------------- | -------------------------------------- |
| `MINER_OPERATOR_KEY` | No\*     | -                       | -                                           | Account private key (hex, secp256k1)   |
| `MINER_VRF_KEY`      | No\*     | -                       | -                                           | VRF private key (hex, Ed25519)         |
| `CHAIN_GRPC`         | No       | `localhost:9090`        | `test-grpc.cloud.aultblockchain.xyz:9090`   | gRPC endpoint(s), comma-separated for fallback |
| `CHAIN_GRPC_TLS`     | No       | `false`                 | `true`                                      | Require TLS for all gRPC endpoints     |
| `CHAIN_RPC`          | No       | `tcp://localhost:26657` | `https://test-rpc.cloud.aultblockchain.xyz` | RPC endpoint(s), comma-separated for fallback  |
| `CHAIN_QUERY_TIMEOUT` | No      | `30s`                   | -                                           | Positive duration per historical block request and license query outside block-stream bootstrap |
| `CHAIN_ID`           | No       | `ault_20904-1`          | `ault_10904-1`                              | Chain identifier                       |
| `MINER_API_PORT`     | No       | `8080`                  | -                                           | REST API port                          |
| `MINER_BATCH_SIZE`   | No       | `500`                  | -                                           | Max submissions per batch (capped at 500) |
| `MINER_DATA_DIR`     | No       | `data`                  | `/data`                                     | Directory for auto-generated keys      |

\*If both `MINER_OPERATOR_KEY` and `MINER_VRF_KEY` are unset, auto mode is enabled and keys are auto-generated.

Block-stream bootstrap and its epoch-boundary refresh wait for all license pages at the selected block height. Stopping the miner cancels these queries.

## Documentation

- **[Fly.io Deployment Guide](docs/FLY_DEPLOYMENT.md)** - One-click cloud deployment
- **[Production Deployment Guide](docs/PRODUCTION.md)** - Systemd, Docker setup
- **[Windows Mining Guide](docs/WINDOWS.md)** - Run on Windows with pre-built binaries
- **[Local Testing Guide](docs/LOCAL_TESTING.md)** - Development and testing scenarios
- **[REST API Reference](docs/API.md)** - Monitoring endpoints and usage

## How Mining Works

1. **Monitor epochs** - New epoch every ~10 minutes
2. **Compute VRF** - Generate verifiable random output for each license
3. **Check threshold** - Win if VRF output < threshold
4. **Solve PoW** - Micro proof-of-work for anti-spam
5. **Batch submit** - Submit all wins in a single transaction

## Operator Mode (Mining Pool)

Register as an operator to mine on behalf of delegated licenses:

```bash
# Register with 10% commission
aultd tx miner register-operator 10 --from <your-key>

# License holders delegate to you
aultd tx miner delegate-mining <operator-addr> <license-ids...> --from <license-owner>

# Start mining - automatically detects delegated licenses
aultmined mine --yes
```

## License

Apache 2.0
