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

**Self-mining:** Use the license owner's private key, keep the licenses undelegated, and select `--self-mining` when starting the miner. Continue to step 3.

**Operator mining:** Use a separate wallet to mine delegated licenses:

1. Generate a fresh operator wallet:
   ```powershell
   .\aultmined-windows-amd64.exe keygen
   ```
2. Save the private key and address
3. Delegate your licenses to this new address from your main wallet (required before `set-key` will work)

### 3. Generate VRF Key

```powershell
.\aultmined-windows-amd64.exe vrfkeygen
```

Save the private key.

### 4. Configure

Set environment variables in PowerShell:

```powershell
# Use the license owner key for self-mining or the separate operator wallet key
$env:MINER_OPERATOR_KEY = "<private-key-hex>"
$env:MINER_VRF_KEY = "<vrf-private-key-hex>"
$env:CHAIN_GRPC = "test-grpc.cloud.aultblockchain.xyz:9090"
$env:CHAIN_RPC = "https://test-rpc.cloud.aultblockchain.xyz"
$env:CHAIN_ID = "ault_10904-1"
```

### 5. Open the Mining Account

Before `set-key`, check that the configured license owner or operator account is opened. If it is not opened, use a funded wallet and `aultd` to open it. Query the opening fee and permitted denom on the selected network:

```powershell
aultd q accountx params --node $env:CHAIN_RPC
aultd tx accountx open-account <miner-address> <fee-denom> --from <funded-wallet> --chain-id $env:CHAIN_ID --node $env:CHAIN_RPC --gas auto --gas-adjustment 1.3 --gas-prices 10000000aault
aultd q accountx is-opened <miner-address> --node $env:CHAIN_RPC
```

The payer needs the configured opening fee plus transaction gas. Wait for confirmation. Funding the mining wallet alone does not open it; the miner prints instructions without opening it automatically.

### 6. Register VRF Key

```powershell
.\aultmined-windows-amd64.exe set-key
```

### 7. Start Mining

```powershell
.\aultmined-windows-amd64.exe mine --yes
```

For self-mining with the license owner's key:

```powershell
.\aultmined-windows-amd64.exe mine --self-mining --yes
```

The default mines only delegated licenses. Self-mining uses only owned licenses that are not delegated away. Each mode refreshes its license list every epoch. Logs print to the console.
