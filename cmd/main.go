package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ProtonMail/go-ecvrf/ecvrf"
	"github.com/spf13/cobra"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/cosmos/evm/crypto/ethsecp256k1"

	"github.com/Ault-Blockchain/ault-miner-node/api"
	"github.com/Ault-Blockchain/ault-miner-node/internal/config"
	"github.com/Ault-Blockchain/ault-miner-node/internal/storage"
	"github.com/Ault-Blockchain/ault-miner-node/internal/version"
	"github.com/Ault-Blockchain/ault-miner-node/pkg/client"
	"github.com/Ault-Blockchain/ault-miner-node/pkg/mining"
	appcfg "github.com/Ault-Blockchain/ault/v2/app/config"

	"github.com/ethereum/go-ethereum/common"
)

var rootCmd = &cobra.Command{
	Use:     "aultmined",
	Short:   "Ault mining client",
	Long:    `A mining client for the Ault x/miner module that performs VRF-based mining with micro proof-of-work.`,
	Version: version.String(),
}

func loadConfig(*cobra.Command, []string) error { return config.Load() }

func init() {

	// Set Ault bech32 prefix from app config
	sdkConfig := sdk.GetConfig()
	appcfg.SetBech32Prefixes(sdkConfig)
	sdkConfig.Seal()

	// cobra auto-registers `--version`/`-v` on the root command.
	rootCmd.SetVersionTemplate("aultmined {{.Version}}\n")

	// Add subcommands
	rootCmd.AddCommand(
		keygenCmd(),
		vrfKeygenCmd(),
		setKeyCmd(),
		mineCmd(),
		versionCmd(),
	)
}

func keygenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keygen",
		Short: "Generate a mining agent (signing) key",
		Long: `Generate a new secp256k1 signing key for the miner.

The private key is written to the --output file and is never printed. On Unix
the file is owner read/write only; on Windows it inherits the folder's
permissions. The output includes:
- Public key (33 bytes compressed hex) - Approve it as the operator's mining agent
- Bech32 and EVM addresses of the key

Example:
  aultmined keygen --output mining-agent.key
  aultd tx agent approve <public-key-hex> --mining --from <operator-key>
  export MINER_OPERATOR_KEY="$(cat mining-agent.key)"
  export MINER_OPERATOR_ADDRESS="<operator-address>"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			output, _ := cmd.Flags().GetString("output")
			privKey, err := ethsecp256k1.GenerateKey()
			if err != nil {
				return fmt.Errorf("failed to generate key: %w", err)
			}
			if err := storage.WriteKeyFile(output, hex.EncodeToString(privKey.Bytes())); err != nil {
				return err
			}
			pubKey := privKey.PubKey()
			address := sdk.AccAddress(pubKey.Address())
			evmAddr := common.BytesToAddress([]byte(pubKey.Address()))
			pubKeyHex := hex.EncodeToString(pubKey.Bytes())

			fmt.Println("========================================")
			fmt.Println("Mining Agent Key Generated (secp256k1)")
			fmt.Println("========================================")
			fmt.Println()
			fmt.Printf("Private key saved to %s\n", output)
			fmt.Println()
			fmt.Println("Public Key (33 bytes compressed, hex):")
			fmt.Println(pubKeyHex)
			fmt.Println()
			fmt.Println("Bech32 Address:")
			fmt.Println(address.String())
			fmt.Println()
			fmt.Println("EVM Address:")
			fmt.Println(evmAddr.Hex())
			fmt.Println()
			fmt.Println("========================================")
			fmt.Println("Setup Instructions:")
			fmt.Println("========================================")
			fmt.Println()
			fmt.Println("1. Approve this key as your operator's mining agent, signing with the")
			fmt.Println("   operator key on another machine (not on the mining host):")
			fmt.Printf("   aultd tx agent approve %s --mining --from <operator-key>\n", pubKeyHex)
			fmt.Println()
			fmt.Println("2. Configure the miner:")
			fmt.Printf("   export %s=\"$(cat %s)\"\n", config.EnvOperatorKey, output)
			fmt.Printf("   export %s=\"<operator-address>\"\n", config.EnvOperatorAddress)
			fmt.Println()
			fmt.Println("The mining agent only submits mining work and needs no funds.")
			fmt.Println("Never use a funded or main wallet as the operator or agent on a mining host.")

			return nil
		},
	}
	cmd.Flags().String("output", "mining-agent.key", "file to write the private key to; must not exist")
	return cmd
}

func vrfKeygenCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "vrfkeygen",
		Short: "Generate a new VRF keypair",
		Long: `Generate a new Ed25519 VRF keypair for mining.

The output includes:
- Private key (64 bytes hex) - Set as MINER_VRF_KEY environment variable
- Public key (32 bytes hex) - Will be registered on-chain via set-key command

Example:
  aultmined vrfkeygen
  export MINER_VRF_KEY="<private-key-hex>"
  aultmined set-key`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Generate new Ed25519 VRF keypair
			privKey, err := ecvrf.GenerateKey(rand.Reader)
			if err != nil {
				return fmt.Errorf("failed to generate VRF key: %w", err)
			}

			pubKey, err := privKey.Public()
			if err != nil {
				return fmt.Errorf("failed to derive public key: %w", err)
			}

			privKeyHex := hex.EncodeToString(privKey.Bytes())
			pubKeyHex := hex.EncodeToString(pubKey.Bytes())

			fmt.Println("========================================")
			fmt.Println("VRF Keypair Generated (Ed25519)")
			fmt.Println("========================================")
			fmt.Println()
			fmt.Println("Private Key (64 bytes, hex):")
			fmt.Println(privKeyHex)
			fmt.Println()
			fmt.Println("Public Key (32 bytes, hex):")
			fmt.Println(pubKeyHex)
			fmt.Println()
			fmt.Println("========================================")
			fmt.Println("Setup Instructions:")
			fmt.Println("========================================")
			fmt.Println()
			fmt.Println("1. Set the private key as environment variable:")
			fmt.Printf("   export MINER_VRF_KEY=\"%s\"\n", privKeyHex)
			fmt.Println()
			fmt.Println("2. Register the public key on-chain:")
			fmt.Println("   aultmined set-key")
			fmt.Println()
			fmt.Println("3. Start mining:")
			fmt.Println("   aultmined mine --yes")
			fmt.Println()
			fmt.Println("IMPORTANT: Keep your private key secure!")

			return nil
		},
	}
}

func setKeyCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "set-key",
		Short:   "Set the owner's VRF key on-chain",
		Long:    `Set or update the VRF key for the owner. Uses MINER_VRF_KEY environment variable. Must run with the operator's own key, not a mining agent key.`,
		PreRunE: loadConfig,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load VRF key from environment
			_, vrfPubKey, err := LoadVRFKey()
			if err != nil {
				return fmt.Errorf("failed to load VRF key: %w", err)
			}

			// Create chain client (uses MINER_OPERATOR_KEY)
			chainClient, err := client.NewChainClient()
			if err != nil {
				return fmt.Errorf("failed to create chain client: %w", err)
			}
			defer chainClient.Close()
			if chainClient.UsesMiningAgent() {
				return fmt.Errorf("set-key needs the operator's own key, but MINER_OPERATOR_KEY is a mining agent key. %s", chainClient.VRFKeyRegistrationHint(vrfPubKey))
			}

			// Get owner address from operator key
			ownerAddr, err := chainClient.GetOwnerAddress()
			if err != nil {
				return fmt.Errorf("failed to get owner address: %w", err)
			}

			// Query current key info
			keyInfo, err := chainClient.GetOwnerKeyInfo(context.Background(), ownerAddr.String())
			if err != nil && !strings.Contains(err.Error(), "not found") {
				return fmt.Errorf("failed to query owner key info: %w", err)
			}

			nonce := uint64(0)
			if keyInfo != nil && keyInfo.VrfPubkey != nil {
				// Check if the VRF key is already set to the same value
				if bytes.Equal(keyInfo.VrfPubkey, vrfPubKey) {
					fmt.Printf("VRF key already registered for owner %s\n", ownerAddr.String())
					fmt.Printf("VRF Public Key: %x\n", vrfPubKey)
					fmt.Printf("Nonce: %d\n", keyInfo.Nonce)
					fmt.Println("\nNo action needed - key is already set.")
					return nil
				}
				nonce = keyInfo.Nonce
				fmt.Printf("Current VRF key found with nonce %d, updating to new key...\n", nonce)
			} else {
				fmt.Println("No existing VRF key found, setting initial key...")
			}

			fmt.Printf("Setting VRF key for owner %s\n", ownerAddr.String())
			fmt.Printf("VRF Public Key: %x\n", vrfPubKey)
			fmt.Printf("Nonce: %d\n", nonce)

			fmt.Println("\nBroadcasting transaction to chain...")
			if err := chainClient.SetOwnerVRFKey(context.Background(), vrfPubKey, nonce, true); err != nil {
				return fmt.Errorf("failed to set owner VRF key: %w", err)
			}

			fmt.Println("Owner VRF key set successfully!")
			return nil
		},
	}
}

// getVRFPubKeyHex derives the VRF public key hex from the private key hex.
func getVRFPubKeyHex(vrfKeyHex string) string {
	vrfPrivBytes, err := hex.DecodeString(vrfKeyHex)
	if err != nil {
		log.Printf("Warning: failed to decode VRF key: %v", err)
		return ""
	}
	vrfPrivKey, err := ecvrf.NewPrivateKey(vrfPrivBytes)
	if err != nil {
		log.Printf("Warning: failed to create VRF private key: %v", err)
		return ""
	}
	vrfPubKey, err := vrfPrivKey.Public()
	if err != nil {
		log.Printf("Warning: failed to derive VRF public key: %v", err)
		return ""
	}
	return hex.EncodeToString(vrfPubKey.Bytes())
}

func versionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Long:  `Print the version, git commit and build date of this miner client binary.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			short, _ := cmd.Flags().GetBool("short")
			if short {
				fmt.Println(version.Version)
				return nil
			}

			info := version.Get()
			if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
				out, err := json.MarshalIndent(info, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(out))
				return nil
			}

			fmt.Printf("aultmined:  %s\n", info.Version)
			if info.Commit != "" {
				fmt.Printf("commit:     %s\n", info.Commit)
			}
			if info.BuildDate != "" {
				fmt.Printf("build date: %s\n", info.BuildDate)
			}
			fmt.Printf("go:         %s\n", info.GoVersion)
			fmt.Printf("platform:   %s\n", info.Platform)
			return nil
		},
	}

	cmd.Flags().Bool("short", false, "Print only the version string")
	cmd.Flags().Bool("json", false, "Print version information as JSON")

	return cmd
}

func mineCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "mine",
		Short:   "Start mining delegated licenses or self-mine owned licenses",
		Long:    `Start the mining client for an operator to mine delegated licenses. Use --self-mining for a license owner to mine only owned licenses that are not delegated away. Set MINER_OPERATOR_ADDRESS to sign with the operator's mining agent key instead of the operator key.`,
		PreRunE: loadConfig,
		RunE: func(cmd *cobra.Command, args []string) error {
			log.Printf("aultmined %s", version.String())

			continuous, _ := cmd.Flags().GetBool("continuous")
			selfMining, _ := cmd.Flags().GetBool("self-mining")
			cfg := config.Get()

			var chainClient *client.ChainClient
			var operatorKeyHex, vrfKeyHex string
			var ownerAddr sdk.AccAddress
			var err error

			// AUTO MODE: Load or generate keys from storage
			if cfg.AutoMode {
				log.Println("Auto mode enabled: checking for stored keys...")

				// Try to load existing keys from volume
				stored, err := storage.LoadKeys(cfg.DataDir)
				if err != nil {
					return fmt.Errorf("failed to check stored keys: %w", err)
				}

				if stored != nil {
					log.Println("Loaded existing keys from storage")
					operatorKeyHex = stored.OperatorKeyHex
					vrfKeyHex = stored.VRFKeyHex
				} else {
					// Generate new keys
					log.Println("Generating new signing key...")
					opKey, _, err := storage.GenerateOperatorKey()
					if err != nil {
						return fmt.Errorf("failed to generate operator key: %w", err)
					}

					log.Println("Generating new VRF key...")
					vrfPriv, _, err := storage.GenerateVRFKey()
					if err != nil {
						return fmt.Errorf("failed to generate VRF key: %w", err)
					}

					// Save to volume
					stored = &storage.StoredKeys{
						OperatorKeyHex: opKey,
						VRFKeyHex:      vrfPriv,
						CreatedAt:      time.Now(),
					}
					if err := storage.SaveKeys(cfg.DataDir, stored); err != nil {
						return fmt.Errorf("failed to save keys: %w", err)
					}

					operatorKeyHex = opKey
					vrfKeyHex = vrfPriv
					log.Printf("Keys generated and saved to %s", storage.KeysPath(cfg.DataDir))
				}

				// Create chain client with auto-generated keys; with
				// MINER_OPERATOR_ADDRESS the stored key is the mining agent key.
				chainClient, err = client.NewChainClientWithKey(operatorKeyHex, cfg.OperatorAddress)
				if err != nil {
					return fmt.Errorf("failed to create chain client: %w", err)
				}

				// Store VRF key in environment for MinerManager to pick up
				os.Setenv(config.EnvVRFKey, vrfKeyHex)

			} else {
				// NORMAL MODE: Use keys from environment
				chainClient, err = client.NewChainClient()
				if err != nil {
					return fmt.Errorf("failed to create chain client: %w", err)
				}
			}
			defer chainClient.Close()
			ownerAddr, _ = chainClient.GetOwnerAddress()

			newManager := func(licenses []uint64) (*mining.MinerManager, error) {
				if continuous {
					return mining.NewStreamingMinerManager(chainClient, selfMining)
				}
				return mining.NewMinerManager(chainClient, selfMining, licenses...)
			}

			// Setup signal handling
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			sigChan := make(chan os.Signal, 1)
			signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

			// Handle shutdown
			go func() {
				<-sigChan
				log.Println("Gracefully shutting down miner...")
				cancel()
			}()

			// Start API server FIRST (for health checks)
			apiAddr := ":" + cfg.APIPort

			// Create a minimal API server that works before manager is ready.
			apiServer := api.New()

			go func() {
				log.Printf("Starting API server on %s", apiAddr)
				if err := apiServer.Start(apiAddr); err != nil {
					log.Printf("API server error: %v", err)
				}
			}()

			defer func() {
				shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer shutdownCancel()
				if err := apiServer.Shutdown(shutdownCtx); err != nil {
					log.Printf("API server shutdown error: %v", err)
				}
			}()

			// AUTO MODE: Wait for licenses, register VRF, then mine
			if cfg.AutoMode {
				// Get VRF public key for registration checks.
				vrfPubKeyHex := getVRFPubKeyHex(vrfKeyHex)

				if selfMining {
					log.Printf("Waiting for undelegated licenses owned by: %s", ownerAddr.String())
				} else {
					log.Printf("Waiting for licenses delegated to: %s", ownerAddr.String())
				}
				log.Printf("VRF public key: %s", vrfPubKeyHex)

				// Background loop: wait for licenses -> register VRF -> mine
				vrfRegistered := false
				for {
					select {
					case <-ctx.Done():
						return nil
					default:
					}

					var licenses []uint64
					var ready bool
					if continuous && !selfMining {
						ready, err = chainClient.HasDelegatedLicenses(ctx, ownerAddr.String())
					} else {
						licenses, err = chainClient.GetMiningLicenses(ctx, ownerAddr.String(), selfMining)
						ready = len(licenses) != 0
					}
					if err != nil {
						log.Printf("Error checking licenses: %v", err)
						time.Sleep(30 * time.Second)
						continue
					}

					if !ready {
						time.Sleep(30 * time.Second)
						continue
					}

					log.Print("Found mining licenses")
					if err := chainClient.EnsureAccountOpened(ctx); err != nil {
						log.Printf("Operator account is not ready (will retry): %v", err)
						time.Sleep(30 * time.Second)
						continue
					}
					if err := chainClient.EnsureMiningAgent(ctx); err != nil {
						log.Printf("Mining agent is not ready (will retry): %v", err)
						time.Sleep(30 * time.Second)
						continue
					}

					// Check if VRF already registered and matches local key
					if !vrfRegistered {
						// Decode and validate local VRF public key first
						vrfPubBytes, err := hex.DecodeString(vrfPubKeyHex)
						if err != nil || len(vrfPubBytes) != 32 {
							log.Printf("Invalid local VRF key (len=%d) - cannot proceed", len(vrfPubBytes))
							time.Sleep(30 * time.Second)
							continue
						}

						keyInfo, err := chainClient.GetOwnerKeyInfo(ctx, ownerAddr.String())
						if err != nil {
							log.Printf("Failed to query the operator's VRF key (will retry): %v", err)
							time.Sleep(30 * time.Second)
							continue
						}
						if chainClient.UsesMiningAgent() && (keyInfo == nil || !bytes.Equal(keyInfo.VrfPubkey, vrfPubBytes)) {
							// Only the operator key can register VRF keys.
							log.Printf("VRF key %s is not registered for operator %s (will retry). %s", vrfPubKeyHex, ownerAddr.String(), chainClient.VRFKeyRegistrationHint(vrfPubBytes))
							time.Sleep(30 * time.Second)
							continue
						}
						if keyInfo != nil && len(keyInfo.VrfPubkey) == 32 {
							// On-chain key exists - check if it matches local key
							if bytes.Equal(keyInfo.VrfPubkey, vrfPubBytes) {
								log.Println("VRF key already registered and matches local key")
								vrfRegistered = true
							} else {
								// Key mismatch - rotate to local key
								log.Printf("On-chain VRF key differs from local key (nonce %d), rotating...", keyInfo.Nonce)
								if err := chainClient.SetOwnerVRFKey(ctx, vrfPubBytes, keyInfo.Nonce, true); err != nil {
									log.Printf("VRF key rotation failed (will retry): %v", err)
									time.Sleep(30 * time.Second)
									continue
								}
								log.Println("VRF key rotated successfully!")
								vrfRegistered = true
							}
						} else {
							// No key on chain - register new
							log.Println("Registering VRF key on-chain...")
							if err := chainClient.SetOwnerVRFKey(ctx, vrfPubBytes, 0, true); err != nil {
								log.Printf("VRF registration failed (will retry): %v", err)
								time.Sleep(30 * time.Second)
								continue
							}
							log.Println("VRF key registered successfully!")
							vrfRegistered = true
						}
					}

					// VRF registered + licenses exist = ready to mine
					log.Println("Initializing miner...")
					manager, err := newManager(licenses)
					if err != nil {
						log.Printf("Failed to create miner manager: %v (will retry)", err)
						time.Sleep(30 * time.Second)
						continue
					}

					if continuous {
						return manager.Start(ctx)
					} else {
						log.Println("Mining single epoch...")
						epochInfo, err := chainClient.GetCurrentEpoch(ctx)
						if err != nil {
							return fmt.Errorf("failed to get epoch: %w", err)
						}
						manager.ProcessEpoch(ctx, epochInfo)
						return nil
					}
				}
			}

			// NORMAL MODE: Original flow
			if err := chainClient.EnsureAccountOpened(ctx); err != nil {
				return err
			}
			if err := chainClient.EnsureMiningAgent(ctx); err != nil {
				return err
			}
			log.Println("Initializing Ault Miner...")
			manager, err := newManager(nil)
			if err != nil {
				return fmt.Errorf("failed to create miner manager: %w", err)
			}

			// Verify VRF key is registered on chain and matches local key
			keyInfo, err := chainClient.GetOwnerKeyInfo(context.Background(), ownerAddr.String())
			if err != nil || keyInfo == nil || len(keyInfo.VrfPubkey) == 0 {
				return fmt.Errorf("VRF key not registered on chain. %s", chainClient.VRFKeyRegistrationHint(manager.GetVRFPubKey()))
			}
			if !bytes.Equal(keyInfo.VrfPubkey, manager.GetVRFPubKey()) {
				return fmt.Errorf("local VRF key does not match chain key. %s", chainClient.VRFKeyRegistrationHint(manager.GetVRFPubKey()))
			}
			log.Printf("VRF key verified (nonce: %d)", keyInfo.Nonce)

			if continuous {
				return manager.Start(ctx)
			} else {
				log.Println("Mining single epoch...")
				epochInfo, err := chainClient.GetCurrentEpoch(ctx)
				if err != nil {
					return fmt.Errorf("failed to get epoch: %w", err)
				}
				manager.ProcessEpoch(ctx, epochInfo)
				return nil
			}
		},
	}

	cmd.Flags().Bool("continuous", true, "mine continuously")
	cmd.Flags().Bool("self-mining", false, "mine only owned licenses that are not delegated away")
	cmd.Flags().Bool("yes", false, "skip confirmation prompts")

	return cmd
}

// LoadVRFKey loads VRF key from MINER_VRF_KEY environment variable
func LoadVRFKey() ([]byte, []byte, error) {
	hexKey := config.Get().VRFKey
	if hexKey == "" {
		return nil, nil, fmt.Errorf("MINER_VRF_KEY environment variable is required")
	}

	privKeyBytes, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid hex VRF key: %w", err)
	}

	pk, err := ecvrf.NewPrivateKey(privKeyBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid ECVRF private key: %w", err)
	}

	pubKey, err := pk.Public()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to derive public key: %w", err)
	}

	log.Println("Loaded VRF key from MINER_VRF_KEY")
	return pk.Bytes(), pubKey.Bytes(), nil
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
