# Production Deployment Guide

## Prerequisites

- **AULT Account**: License owner or operator account opened for fee-free miner txs. Keep its key off the mining host.
- **Mining License(s)**: Owned licenses that are not delegated away, or licenses delegated to your wallet
- **Access to Ault Node**: gRPC and RPC endpoints

## Installation

```bash
git clone https://github.com/Ault-Blockchain/ault.git
cd ault/miner
make install
```

## Setup

### 1. Generate Keys

Generate Ed25519 keypair for VRF (Verifiable Random Function) proof generation.

```bash
aultmined vrfkeygen
```

Output:

- **Private Key** (64 bytes hex) → Set as `MINER_VRF_KEY`
- **Public Key** (32 bytes hex) → Registered on-chain

Generate the [mining agent](../README.md#mining-agent) key and approve it with the operator key from another machine:

```bash
aultmined keygen --output /etc/aultmined/mining-agent.key   # writes a 0600 file, prints the public key
aultd tx agent approve <agent-public-key-hex> --mining --from <operator-key> --chain-id <chain-id>
```

Never use a main or funded wallet as the operator or the agent on the mining host. To rotate, approve a new agent key; the old one stops working immediately.

### 2. Environment Variables

Configure miner with required keys and network endpoints:

```bash
# Required
MINER_OPERATOR_KEY=<mining-agent-private-key-hex>  # secp256k1, contents of mining-agent.key
MINER_OPERATOR_ADDRESS=<operator-address>          # operator, or license owner for self-mining
MINER_VRF_KEY=<generated-vrf-private-key-hex>      # Ed25519, from vrfkeygen

# Network (Testnet)
CHAIN_GRPC=test-grpc.cloud.aultblockchain.xyz:9090
CHAIN_RPC=https://test-rpc.cloud.aultblockchain.xyz
CHAIN_ID=ault_10904-1

# Multiple endpoints can be configured as comma-separated fallbacks:
# CHAIN_GRPC=grpc-1.example:9090,grpc-2.example:9090
# CHAIN_RPC=https://rpc-1.example,https://rpc-2.example

# Require TLS for every gRPC endpoint (no plaintext fallback; default port 443):
# CHAIN_GRPC_TLS=true

# Network (Mainnet)
#CHAIN_GRPC=COMING SOON
#CHAIN_RPC=COMING SOON
#CHAIN_ID=COMING SOON


# Optional
MINER_API_PORT=8080
MINER_BATCH_SIZE=500        # max submissions per batch (capped at 500; <=0 = fallback 500)
```

### 3. Open the Mining Account

Check that the operator (or the license owner when self-mining) is opened before registering its VRF key. If needed, open it using a funded wallet; funding alone does not set the open flag. Follow [Open the Mining Account](../README.md#5-open-the-mining-account) to query the network fee, send `accountx open-account`, and verify confirmation. The miner only checks this state and prints instructions; it does not pay the opening fee automatically.

### 4. Register VRF Key

Submit the VRF public key for the operator. Only the operator key can sign this, so run it on the operator's machine, not the mining host. Before registering, the operator must own a license or have licenses delegated to it. For self-mining, the license owner is the operator and leaves the licenses undelegated.

```bash
aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce --from <operator-key> --chain-id <chain-id>
```

Alternatively, run `aultmined set-key` there with `MINER_OPERATOR_KEY` set to the operator key and `MINER_OPERATOR_ADDRESS` unset.

### 5. Start Mining

Begin continuous mining in one mode. The default mines only licenses delegated to the configured wallet:

```bash
aultmined mine --yes
```

For self-mining, set `MINER_OPERATOR_ADDRESS` to the license owner and select `--self-mining`:

```bash
aultmined mine --self-mining --yes
```

Self-mining uses only owned licenses that are not delegated away. Each mode refreshes its license list every epoch.

## Systemd Service Example

`/etc/systemd/system/aultmined.service`:

```ini
[Unit]
Description=Ault Miner Client
After=network-online.target

[Service]
Type=simple
EnvironmentFile=/path/to/.env
ExecStart=/usr/local/bin/aultmined mine --yes
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
```

For a self-mining service, add `--self-mining` to `ExecStart`.

```bash
sudo systemctl daemon-reload
sudo systemctl enable aultmined
sudo systemctl start aultmined
journalctl -u aultmined -f
```

## Docker Example

```bash
docker run -d \
  --name ault-miner \
  --restart unless-stopped \
  -e MINER_OPERATOR_KEY="<mining-agent-key>" \
  -e MINER_OPERATOR_ADDRESS="<operator-address>" \
  -e MINER_VRF_KEY="<vrf-key>" \
  -e CHAIN_GRPC="test-grpc.cloud.aultblockchain.xyz:9090" \
  -e CHAIN_RPC="https://test-rpc.cloud.aultblockchain.xyz" \
  -e CHAIN_ID="ault_10904-1" \
  -p 8080:8080 \
  ault-miner
```
