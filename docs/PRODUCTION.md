# Production Deployment Guide

## Prerequisites

- **AULT Account**: Operator account opened for fee-free miner txs
- **Mining License(s)**: Licenses delegated from the owner wallet to a separate operator wallet
- **Access to Ault Node**: gRPC and RPC endpoints

## Installation

```bash
git clone https://github.com/Ault-Blockchain/ault.git
cd ault/miner
make install
```

## Setup

### 1. Generate VRF Key

Generate Ed25519 keypair for VRF (Verifiable Random Function) proof generation.

```bash
aultmined vrfkeygen
```

Output:

- **Private Key** (64 bytes hex) → Set as `MINER_VRF_KEY`
- **Public Key** (32 bytes hex) → Registered on-chain

### 2. Environment Variables

Configure miner with required keys and network endpoints:

```bash
# Required
MINER_OPERATOR_KEY=<your-account-private-key-hex>  # secp256k1, for signing txs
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

### 3. Open the Operator Account

Open the separate operator account using a funded wallet before registering its VRF key. Funding alone does not set the open flag. Follow [Open the Operator Account](../README.md#4-open-the-operator-account) to query the network fee, send `accountx open-account`, and verify confirmation. The miner only checks this state and prints instructions; it does not pay the opening fee automatically.

### 4. Register VRF Key

Submit VRF public key to chain. Required before mining - chain verifies proofs against this key. Delegate licenses to the separate operator wallet before registering its VRF key. Self-mining with the license owner key is not supported.

```bash
aultmined set-key
```

### 5. Start Mining

Begin continuous mining. Auto-detects licenses delegated to the operator.

```bash
aultmined mine --yes
```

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
  -e MINER_OPERATOR_KEY="<key>" \
  -e MINER_VRF_KEY="<vrf-key>" \
  -e CHAIN_GRPC="test-grpc.cloud.aultblockchain.xyz:9090" \
  -e CHAIN_RPC="https://test-rpc.cloud.aultblockchain.xyz" \
  -e CHAIN_ID="ault_10904-1" \
  -p 8080:8080 \
  ault-miner
```
