# Fly.io Deployment Guide

One-click deployment with automatic key generation. No binary download. No secrets required.

## Security Model

This guide uses a **delegation-based approach** where:

- Your main wallet (with AULT and licenses) is **NEVER** exposed
- A fresh key is auto-generated on Fly.io
- You delegate mining rights from your main wallet to the operator
- Mining rewards still go to your license holders
- Revoke delegation anytime to regain control

The auto-generated key is the operator key unless you set `MINER_OPERATOR_ADDRESS`. Anyone who copies an operator key can change its commission and commission recipient, so keep the operator key off Fly.io and run the miner with a [mining agent](#mining-agent-setup-recommended) instead. Never use a main or funded wallet as the operator or the agent.

Note: Auto mode only mines **delegated** licenses; transferring license ownership to the operator is not supported.

## Prerequisites

- [Fly.io account](https://fly.io/app/sign-up) with `flyctl` installed
- Access to Ault testnet or mainnet
- One or more mining licenses owned by your main wallet
- `aultd` CLI for on-chain transactions (delegation)

## Quick Start

> **Note**: This guide deploys a **single replica**. For high availability with multiple
> replicas (recommended for production), see [Multi-Replica Deployment](#multi-replica-deployment-high-availability).

### Step 1: Clone and Launch

```bash
git clone https://github.com/Ault-Blockchain/ault-mining-node.git
cd ault-mining-node

# Launch Fly app (first time only)
fly launch --no-deploy
```

### Step 2: Deploy

```bash
fly deploy
```

A persistent volume is automatically created on first deploy to store auto-generated keys.

The miner will:

1. Auto-generate an operator wallet and VRF key
2. Save keys to the persistent volume
3. Start healthy and wait for license delegation

### Step 3: Get Your Operator Address

```bash
fly logs
```

Look for the startup log lines:

```text
Delegate licenses to: ault1abc123...
VRF public key: deadbeef...
```

Copy the operator address for the next step.

### Step 4: Open the Operator Account

Use a funded wallet on your local machine to open the auto-generated operator address from the logs. The payer can be different from the operator, so the operator key stays on Fly.io. Query `accountx params` for the network's `allowed_fees`, then send:

```bash
aultd q accountx params --node https://test-rpc.cloud.aultblockchain.xyz
aultd tx accountx open-account <operator-address> <fee-denom> \
  --from <funded-wallet> --chain-id ault_10904-1 \
  --node https://test-rpc.cloud.aultblockchain.xyz \
  --gas auto --gas-adjustment 1.3 --gas-prices 10000000aault
aultd q accountx is-opened <operator-address> \
  --node https://test-rpc.cloud.aultblockchain.xyz
```

Fund the payer for the opening fee and transaction gas. Wait for confirmation. The miner never opens accounts automatically; if delegation arrives first, it logs instructions and retries until the account is opened.

### Step 5: Delegate Licenses

From your **main wallet**, delegate your mining licenses to the operator:

```bash
# Get your license IDs first
aultd q license owned-by <your-main-wallet-address> \
  --node https://test-rpc.cloud.aultblockchain.xyz

# Delegate licenses to the operator address
aultd tx miner delegate-mining <operator-address> <license-id-1> <license-id-2> ... \
  --from <your-main-wallet> \
  --node https://test-rpc.cloud.aultblockchain.xyz \
  --chain-id ault_10904-1 \
  --gas 200000 --gas-prices 10000000aault -y
```

### Step 6: Watch Mining Start

Once licenses are delegated:

1. The miner detects the delegation (within 30 seconds)
2. VRF key is auto-registered on-chain
3. Mining starts automatically

Monitor with:

```bash
fly logs
```

Or check health:

```bash
curl https://<your-app>.fly.dev/health
```

## Mining Agent Setup (Recommended)

The operator key stays on your machine; Fly.io holds only a mining agent key, which can submit mining work for the operator and nothing else.

1. Create a dedicated operator key locally (not your main wallet), for example `aultd keys add operator`. Open it as in Step 4 and delegate licenses to it as in Step 5.
2. Before the first deploy, point the miner at the operator:

   ```bash
   fly secrets set MINER_OPERATOR_ADDRESS="<operator-address>"
   fly deploy
   ```

   An existing auto-mode deployment already has a key in `/data/keys.json`. That key is an operator with a VRF key, so the chain will not approve it as a mining agent. Copy it off Fly.io first (see [Extract Existing Keys](#step-1-extract-existing-keys)); it can stay your operator. Then delete `/data/keys.json` or attach a new volume before setting `MINER_OPERATOR_ADDRESS`, so the miner generates a new agent key.

3. `fly logs` shows the agent public key and the approve command. Run it locally with the operator key:

   ```bash
   aultd tx agent approve <agent-public-key-hex> --mining --from operator \
     --chain-id ault_10904-1 --node https://test-rpc.cloud.aultblockchain.xyz
   ```

4. The agent cannot register VRF keys. Register the VRF public key from the logs with the operator key:

   ```bash
   aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce --from operator \
     --chain-id ault_10904-1 --node https://test-rpc.cloud.aultblockchain.xyz
   ```

The miner retries every 30 seconds until the account is opened, the agent is approved and the VRF key matches, then starts mining. To rotate the agent, approve a new key; the old one stops working immediately.

## How It Works

**Boot Sequence:**

```
Deploy -> Generate Keys -> Save to Volume -> API Healthy
       -> Status: "awaiting_delegation"

User Delegates License(s)

       -> Detect Delegation -> Register VRF Key
       -> Status: "registering_vrf"

       -> VRF Registration Success
       -> Status: "mining"
```

**Key persistence**: Keys are stored on a Fly volume at `/data/keys.json`. They persist across container restarts and redeploys.

## Mainnet Configuration

To deploy to mainnet, update environment variables:

```bash
fly secrets set \
  CHAIN_GRPC="<mainnet-grpc-endpoint>" \
  CHAIN_RPC="<mainnet-rpc-endpoint>" \
  CHAIN_ID="ault_20904-1"
```

Or modify `fly.toml` before deployment.

## Security Best Practices

1. **Your main wallet key is NEVER exposed** - only auto-generated keys are on Fly.io
2. **Keep the operator key off Fly.io** - use a [mining agent](#mining-agent-setup-recommended); if the agent key leaks, approve a new one
3. **Use unique deployments** - each Fly app gets its own key
4. **Revoke delegation if the operator key is compromised**:
   ```bash
   aultd tx miner undelegate-mining <operator-address> <license-ids...> \
     --from <main-wallet> \
     --node https://test-rpc.cloud.aultblockchain.xyz \
     --chain-id ault_10904-1 -y
   ```
5. **Monitor process activity** via logs and `/health`

## Fly.io Configuration

The default `fly.toml` uses:

| Setting      | Value              | Purpose                     |
| ------------ | ------------------ | --------------------------- |
| Machine      | shared-cpu-2x, 1GB | Default in fly.toml         |
| Region       | nrt (Tokyo)        | Low latency to chain        |
| Volume       | 4GB                | Key persistence             |
| Health check | GET /health        | Monitors chain connectivity |
| Auto-stop    | Disabled           | Mining runs 24/7            |

## Troubleshooting

### Status stuck on "awaiting_delegation"

Ensure licenses are **delegated** to the operator address. Check:

```bash
aultd q miner delegated-licenses <operator-address> \
  --node https://test-rpc.cloud.aultblockchain.xyz
```

### VRF registration keeps retrying

VRF registration requires an owned or delegated license and an opened mining account. In the operator setup above, wait for delegation to take effect and check that the operator account is opened.

### Health check failing

Check logs for gRPC/RPC connection errors:

```bash
fly logs
```

Verify testnet endpoints are accessible.

### Keys not persisting after restart

Ensure the volume is properly attached:

```bash
fly volumes list
```

If missing, redeploy with `fly deploy` (volumes are auto-created via `initial_size` in fly.toml).

### Deployment fails

Check Docker build:

```bash
fly deploy --verbose
```

## API Endpoints

| Endpoint      | Description                       |
| ------------- | --------------------------------- |
| `GET /health` | Health check (chain connectivity) |

## Cost Estimate

Fly.io pricing (as of January 2026):

### Single Replica (Auto Mode)

- **shared-cpu-2x, 1GB**: ~$6.39/month
- **4GB Volume**: ~$0.60/month
- **Bandwidth**: First 100GB free, then $0.02/GB

Mining is lightweight and should stay within free tiers for bandwidth.

### Multi-Replica (Production)

See the [sizing table](#recommended-configuration) for detailed recommendations. Summary:

| Setup      | Est. Cost/mo |
| ---------- | ------------ |
| 2 replicas | ~$15-60      |
| 3 replicas | ~$60-480     |

Costs scale with license count due to increased CPU requirements for VRF computation.

## Manual Mode (Advanced)

If you prefer to provide your own keys instead of auto-generation:

```bash
# Generate keys locally
./aultmined keygen --output mining-agent.key   # prints the agent public key
./aultmined vrfkeygen                          # save the private key

# Approve the agent with the operator key
aultd tx agent approve <agent-public-key-hex> --mining --from <operator-key>

# Set as Fly secrets
fly secrets set \
  MINER_OPERATOR_KEY="$(cat mining-agent.key)" \
  MINER_OPERATOR_ADDRESS="<operator-address>" \
  MINER_VRF_KEY="<vrf-private-key>"

# Deploy (auto-mode is disabled when secrets are set)
fly deploy
```

The operator is the license owner for self-mining or a separate operator for delegated mining. The default mines only delegated licenses; for self-mining, pass `--self-mining` to `mine` (including the container command). Check that the operator is opened as described above, then register the VRF key with the operator key before mining:

```bash
aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce --from <operator-key>
```

## Multi-Replica Deployment (High Availability)

For production deployments where you cannot afford to miss epochs, deploy multiple replicas across regions.

### Why Auto Mode is Single-Replica Only

Auto mode generates keys and stores them on a Fly volume. Since each replica gets its own volume, each would generate **different keys** with different operator addresses. Licenses delegated to one operator wouldn't be mineable by other replicas.

For multi-replica deployments, all replicas must share the **same keys** via Fly secrets. Use the [Manual Mode](#manual-mode-advanced) mining agent setup so the shared secret is an agent key, not the operator key.

### How Multi-Replica Works

```
┌─────────────┐     ┌─────────────┐     ┌─────────────┐
│  Replica A  │     │  Replica B  │     │  Replica C  │
│  (syd)      │     │   (nrt)     │     │   (sin)     │
│  Same keys  │     │  Same keys  │     │  Same keys  │
└──────┬──────┘     └──────┬──────┘     └──────┬──────┘
       │                   │                   │
       └───────────────────┼───────────────────┘
                           │
                    ┌──────▼──────┐
                    │    Chain     |
                    │(deduplicates)|
                    └──────────────┘
```

Every epoch:

1. All replicas independently compute VRF proofs and solve PoW
2. All replicas race to submit their batch
3. First submission wins, others are rejected as duplicates (harmless)
4. If any replica fails, others still submit successfully

### Recommended Configuration

| Licenses    | VM Size        | Memory | Replicas | Regions       | Est. Cost/mo    |
| ----------- | -------------- | ------ | -------- | ------------- | --------------- |
| <= 10K      | shared-cpu-2x  | 512MB  | 2        | syd, nrt      | ~$3.89\*replica |
| 10K - 100K  | performance-2x | 4GB    | 2        | syd, nrt, sin | ~$62\*replica   |
| 100K - 500K | performance-4x | 8GB    | 2        | syd, nrt, sin | ~$124\*replica  |
| 500K - 1M   | performance-8x | 16GB   | 3        | syd, nrt, sin | ~$250\*replica  |

### Setup Guide

#### Step 1: Generate Keys Locally

```bash
# Download the miner binary or build from source
./aultmined keygen --output mining-agent.key
# Output: agent public key; approve it with the operator key:
aultd tx agent approve <agent-public-key-hex> --mining --from <operator-key>

./aultmined vrfkeygen
# Output: VRF private key and public key - SAVE THESE
```

#### Step 2: Store Keys as Fly Secrets

```bash
fly secrets set \
  MINER_OPERATOR_KEY="$(cat mining-agent.key)" \
  MINER_OPERATOR_ADDRESS="<operator-address>" \
  MINER_VRF_KEY="<vrf-private-key-hex>"
```

#### Step 3: Configure fly.toml for Multi-Replica

Update your `fly.toml`:

```toml
[env]
  MINER_AUTO_MODE = "false"      # Disable auto mode
  MINER_BATCH_SIZE = "500"

# Remove the [mounts] section - no volume needed with secrets
# [mounts]
#   source = "miner_data"
#   destination = "/data"
```

#### Step 4: Deploy and Scale

```bash
# Deploy the app
fly deploy

# Scale to multiple regions
fly scale count 1 --region nrt
fly scale count 1 --region syd
fly scale count 1 --region sin

```

#### Step 5: Register VRF Key On-Chain

With the operator key, not on the replicas:

```bash
aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce --from <operator-key>
```

#### Step 6: Delegate Licenses

Delegate your licenses to the operator address (same as single-replica setup).

### Expected Behavior

In your logs, you'll see:

- One replica successfully submits each epoch
- Other replicas show "duplicate submission" messages - **this is normal**
- If one replica goes down, others continue mining without interruption

### Monitoring

Check that at least one replica is healthy:

```bash
# Check all replicas
fly status

# Check logs across all replicas
fly logs
```

## Migrating from Auto Mode to Multi-Replica

If you started with auto mode and want to upgrade to multi-replica for reliability:

### Step 1: Extract Existing Keys

```bash
# SSH into your running auto-mode instance
fly ssh console

# Inside the container, view your keys
cat /data/keys.json
```

Output:

```json
{
  "operator_key": "abc123...",
  "vrf_key": "def456...",
  "created_at": "2025-01-01T00:00:00Z"
}
```

**Copy the `operator_key` and `vrf_key` values.** Without `MINER_OPERATOR_ADDRESS`, `operator_key` is the operator key itself; consider moving it off Fly.io and approving a [mining agent](#mining-agent-setup-recommended) instead. That key cannot become the agent, because it has a VRF key: generate a new one with `aultmined keygen`, approve it with this operator key, and store it as `MINER_OPERATOR_KEY` with `MINER_OPERATOR_ADDRESS` set to the operator address. The `vrf_key` stays valid.

### Step 2: Store as Fly Secrets

```bash
fly secrets set \
  MINER_OPERATOR_KEY="<operator_key from json>" \
  MINER_VRF_KEY="<vrf_key from json>"
```

### Step 3: Update fly.toml

```toml
[env]
  MINER_AUTO_MODE = "false"

# Remove or comment out the mounts section
# [mounts]
#   source = "miner_data"
#   destination = "/data"
```

### Step 4: Deploy and Scale

```bash
fly deploy

fly scale count 1 --region nrt

fly scale count 1 --region syd

fly scale count 1 --region sin

```

### What's Preserved

- **Same operator address** - no re-delegation needed
- **Same VRF key** - already registered on-chain
- **Mining continues** - no interruption during migration
