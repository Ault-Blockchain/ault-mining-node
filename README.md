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

Choose one mining mode. The default mines only licenses delegated to the operator; see [Operator Mode](#operator-mode-mining-pool). For self-mining, the license owner is the operator: run with `--self-mining` to mine only its active owned licenses that are not delegated away. The modes do not combine owned and delegated licenses. Delegation changes take effect at an epoch boundary.

The miner signs with a [mining agent](#mining-agent) key, so the operator key stays off the mining host.

### 2. Generate Keys

```bash
./aultmined vrfkeygen
./aultmined keygen --output mining-agent.key   # mining agent key; prints its public key
```

### 3. Approve the Mining Agent

On a machine that holds the operator key, not the mining host:

```bash
aultd tx agent approve <agent-public-key-hex> --mining --from <operator-key> \
  --chain-id "$CHAIN_ID" --node "$CHAIN_RPC"
```

### 4. Configure

```bash
export MINER_OPERATOR_KEY="$(cat mining-agent.key)"   # mining agent key
export MINER_OPERATOR_ADDRESS="<operator-address>"
export MINER_VRF_KEY="<generated-vrf-private-key-hex>"
export CHAIN_GRPC="localhost:9090"
export CHAIN_RPC="tcp://localhost:26657"
export CHAIN_ID="<your-chain-id>"
```

### 5. Open the Mining Account

Before registering a VRF key or mining, the operator (or the license owner when self-mining) must be opened for fee-free transactions. Check `aultd q accountx is-opened <miner-address>` first. If it is not opened, use `aultd` with a funded wallet to open it; the payer can be a different wallet. Funding the mining wallet alone does not open it:

```bash
aultd q accountx params --node "$CHAIN_RPC"
aultd tx accountx open-account <miner-address> <fee-denom> \
  --from <funded-wallet> --chain-id "$CHAIN_ID" --node "$CHAIN_RPC" \
  --gas auto --gas-adjustment 1.3 --gas-prices 10000000aault
aultd q accountx is-opened <miner-address> --node "$CHAIN_RPC"
```

Choose `fee-denom` from `allowed_fees` in the queried parameters and fund the payer for both the opening fee and transaction gas. Wait for confirmation before continuing. The miner checks the open flag and prints instructions; it does not spend funds to open accounts automatically.

### 6. Register VRF Key

Only the operator key can register a VRF key. On the operator's machine:

```bash
aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce \
  --from <operator-key> --chain-id "$CHAIN_ID" --node "$CHAIN_RPC"
```

`aultmined set-key` does the same when run with `MINER_OPERATOR_KEY` set to the operator key and `MINER_OPERATOR_ADDRESS` unset.

### 7. Start Mining

```bash
./aultmined mine --yes
```

For self-mining, with `MINER_OPERATOR_ADDRESS` set to the license owner:

```bash
./aultmined mine --self-mining --yes
```

## Mining Agent

A mining agent is a key the operator approves in `x/agent` to submit mining work on its behalf. It can sign only `MsgSubmitWork` and `MsgBatchSubmitWork` for the operator. It cannot change commission, operator settings, delegations or VRF keys, and it needs no funds or opened account. Work, licenses and rewards stay with the operator address.

- Set `MINER_OPERATOR_KEY` to the agent key and `MINER_OPERATOR_ADDRESS` to the operator. The miner then checks at startup that the key is the operator's approved agent and exits with the `aultd tx agent approve` command if not.
- Approve with `--mining`. A general agent passes the startup check but the chain rejects its work submissions.
- Never use a main or funded wallet as the operator or the agent on a mining host. Do not reuse a key that is or was an operator or holds a VRF key; the chain rejects it as an agent.
- Each operator has one mining agent with no expiry. To rotate, generate a new key and approve it. The old agent stops working immediately; restart the miner with the new key.
- Agent transactions are unordered and expire after one minute, so keep the host clock in sync. Several miners may share one agent key; a duplicate submission fails on-chain and is reported as `duplicate`.
- Without `MINER_OPERATOR_ADDRESS`, or with the key's own address, the miner signs as the operator, as in earlier versions, and logs a warning every epoch.

## Deploy to Fly.io

For hosted deployments (including Fly.io), use the deployment guide for the full, up-to-date instructions.
See **[Fly.io Deployment Guide](docs/FLY_DEPLOYMENT.md)**.

## Commands

| Command                | Description                              |
| ---------------------- | ---------------------------------------- |
| `aultmined keygen`     | Generate a secp256k1 mining agent key into a 0600 file (`--output`, default `mining-agent.key`) |
| `aultmined vrfkeygen`  | Generate new Ed25519 VRF keypair         |
| `aultmined set-key`    | Register VRF public key on-chain (operator key only) |
| `aultmined mine`       | Start mining only delegated licenses |
| `aultmined mine --self-mining` | Start mining only owned licenses not delegated away |
| `aultmined mine --yes` | Start mining without confirmation prompt |
| `aultmined version`    | Print version, commit and build date     |
| `aultmined --version`  | Print version (short form, `-v`)         |

## Environment Variables

| Variable             | Required | Default                 | Testnet                                     | Description                            |
| -------------------- | -------- | ----------------------- | ------------------------------------------- | -------------------------------------- |
| `MINER_OPERATOR_KEY` | No\*     | -                       | -                                           | Signing private key (hex, secp256k1): the mining agent key, or the operator key without `MINER_OPERATOR_ADDRESS` |
| `MINER_OPERATOR_ADDRESS` | No   | -                       | -                                           | Operator (or self-mining owner) address; enables mining agent mode |
| `MINER_VRF_KEY`      | No\*     | -                       | -                                           | VRF private key (hex, Ed25519)         |
| `CHAIN_GRPC`         | No       | `localhost:9090`        | `test-grpc.cloud.aultblockchain.xyz:9090`   | gRPC endpoint(s), comma-separated for fallback |
| `CHAIN_GRPC_TLS`     | No       | `false`                 | `true`                                      | Require TLS for all gRPC endpoints     |
| `CHAIN_RPC`          | No       | `tcp://localhost:26657` | `https://test-rpc.cloud.aultblockchain.xyz` | RPC endpoint(s), comma-separated for fallback  |
| `CHAIN_QUERY_TIMEOUT` | No      | `30s`                   | -                                           | Positive duration per license query, bootstrap epoch lookup, or historical block request |
| `CHAIN_ID`           | No       | `ault_20904-1`          | `ault_10904-1`                              | Chain identifier                       |
| `MINER_API_PORT`     | No       | `8080`                  | -                                           | REST API port                          |
| `MINER_BATCH_SIZE`   | No       | `500`                  | -                                           | Max submissions per batch (capped at 500) |
| `MINER_DATA_DIR`     | No       | `data`                  | `/data`                                     | Directory for auto-generated keys      |

\*If both `MINER_OPERATOR_KEY` and `MINER_VRF_KEY` are unset, auto mode is enabled and keys are auto-generated. With `MINER_OPERATOR_ADDRESS`, the generated signing key is the mining agent key.

Block-stream bootstrap reads license pages at a fixed block height. The timeout applies to each page, so the full snapshot can take longer.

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

# Approve the mining host's agent key, then start mining - automatically detects delegated licenses
aultd tx agent approve <agent-public-key-hex> --mining --from <your-key>
aultmined mine --yes
```

## License

Apache 2.0
