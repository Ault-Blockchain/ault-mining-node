# Windows Mining Guide

Run the Ault miner on Windows using pre-built binaries.

## Prerequisites

- Windows 10 or 11 (64-bit)
- Owned mining licenses that are not delegated away, or licenses delegated to your wallet

## Quick Start

### 1. Download

Download `aultmined-windows-amd64.exe` from [GitHub Releases](https://github.com/Ault-Blockchain/ault-mining-node/releases).

If Windows Defender SmartScreen blocks it: click **More info** > **Run anyway**, or right-click the file > Properties > check **Unblock**.

### 2. Choose Your Setup

**Self-mining:** The license owner is the operator. Keep the licenses undelegated and select `--self-mining` when starting the miner.

**Operator mining:** Use a separate operator wallet (not your main wallet) and delegate your licenses to it from your main wallet.

In both cases this PC holds only a [mining agent](../README.md#mining-agent) key, which can submit mining work for the operator and nothing else. Never put a main or funded wallet key on the mining PC.

1. Generate the agent key. The private key is written to `mining-agent.key`, which inherits the folder's permissions, so use a folder only your account can read. Only the public key is printed:
   ```powershell
   .\aultmined-windows-amd64.exe keygen --output mining-agent.key
   ```
2. Approve it with the operator key from another machine:
   ```powershell
   aultd tx agent approve <agent-public-key-hex> --mining --from <operator-key> --chain-id ault_10904-1 --node https://test-rpc.cloud.aultblockchain.xyz
   ```

To rotate, generate and approve a new agent key; the old one stops working immediately.

### 3. Generate VRF Key

```powershell
.\aultmined-windows-amd64.exe vrfkeygen
```

Save the private key.

### 4. Configure

Set environment variables in PowerShell:

```powershell
$env:MINER_OPERATOR_KEY = Get-Content mining-agent.key
$env:MINER_OPERATOR_ADDRESS = "<operator-address>"   # license owner for self-mining
$env:MINER_VRF_KEY = "<vrf-private-key-hex>"
$env:CHAIN_GRPC = "test-grpc.cloud.aultblockchain.xyz:9090"
$env:CHAIN_RPC = "https://test-rpc.cloud.aultblockchain.xyz"
$env:CHAIN_ID = "ault_10904-1"
```

### 5. Open the Mining Account

Before registering the VRF key, check that the operator (or the license owner when self-mining) is opened. If it is not opened, use a funded wallet and `aultd` to open it. Query the opening fee and permitted denom on the selected network:

```powershell
aultd q accountx params --node $env:CHAIN_RPC
aultd tx accountx open-account <miner-address> <fee-denom> --from <funded-wallet> --chain-id $env:CHAIN_ID --node $env:CHAIN_RPC --gas auto --gas-adjustment 1.3 --gas-prices 10000000aault
aultd q accountx is-opened <miner-address> --node $env:CHAIN_RPC
```

The payer needs the configured opening fee plus transaction gas. Wait for confirmation. Funding the mining wallet alone does not open it; the miner prints instructions without opening it automatically.

### 6. Register VRF Key

Only the operator key can register the VRF key. On the operator's machine:

```powershell
aultd tx miner set-owner-vrf-key <vrf-public-key-hex> --auto-pop --query-nonce --from <operator-key> --chain-id $env:CHAIN_ID --node $env:CHAIN_RPC
```

### 7. Start Mining

```powershell
.\aultmined-windows-amd64.exe mine --yes
```

For self-mining:

```powershell
.\aultmined-windows-amd64.exe mine --self-mining --yes
```

The default mines only delegated licenses. Self-mining uses only owned licenses that are not delegated away. Each mode refreshes its license list every epoch. Logs print to the console.
