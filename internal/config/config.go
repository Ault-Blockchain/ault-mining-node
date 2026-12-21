package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

// Environment variable names
const (
	EnvOperatorKey     = "MINER_OPERATOR_KEY"
	EnvOperatorAddress = "MINER_OPERATOR_ADDRESS"
	EnvVRFKey          = "MINER_VRF_KEY"
	EnvChainGRPC       = "CHAIN_GRPC"
	EnvChainGRPCTLS    = "CHAIN_GRPC_TLS"
	EnvChainRPC        = "CHAIN_RPC"
	EnvChainID         = "CHAIN_ID"
	EnvAPIPort         = "MINER_API_PORT"
	EnvBatchSize       = "MINER_BATCH_SIZE"
	EnvDataDir         = "MINER_DATA_DIR"

	EnvChainQueryTimeout = "CHAIN_QUERY_TIMEOUT"
)

// Default values
const (
	DefaultGRPCEndpoint = "localhost:9090"
	DefaultRPCEndpoint  = "tcp://localhost:26657"
	DefaultChainID      = "ault_20904-1"
	DefaultAPIPort      = "8080"
	DefaultBatchSize    = minertypes.MaxBatchSubmissions
	DefaultDataDir      = "data" // Data directory for keys

	DefaultChainQueryTimeout = 30 * time.Second
)

// Config holds all miner configuration values
type Config struct {
	GRPCEndpoint    string
	GRPCRequireTLS  bool // Require TLS for every CHAIN_GRPC endpoint (no plaintext fallback)
	RPCEndpoint     string
	QueryTimeout    time.Duration
	ChainID         string
	APIPort         string
	OperatorKey     string // Signing key: the mining agent key when OperatorAddress names another account
	OperatorAddress string // Operator (miner) address; empty means the signing key's own address
	VRFKey          string
	BatchSize       int    // Max submissions per batch, bounded by the chain limit
	DataDir         string // Data directory for keys
	AutoMode        bool   // True if no operator/VRF keys set (auto-generate on fly.io)
}

var (
	cfg     *Config
	cfgErr  error
	cfgOnce sync.Once
)

// Load initializes configuration from environment variables.
func Load() error {
	cfgOnce.Do(func() {
		grpcRequireTLS := false
		if v := os.Getenv(EnvChainGRPCTLS); v != "" {
			parsed, err := strconv.ParseBool(v)
			if err != nil {
				cfgErr = fmt.Errorf("invalid %s: %w", EnvChainGRPCTLS, err)
				return
			}
			grpcRequireTLS = parsed
		}

		batchSize := DefaultBatchSize
		if v := os.Getenv(EnvBatchSize); v != "" {
			if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
				batchSize = min(parsed, minertypes.MaxBatchSubmissions)
			}
		}

		queryTimeout := DefaultChainQueryTimeout
		if value := os.Getenv(EnvChainQueryTimeout); value != "" {
			duration, err := time.ParseDuration(value)
			if err != nil || duration <= 0 {
				cfgErr = fmt.Errorf("%s must be a positive duration such as 30s", EnvChainQueryTimeout)
				return
			}
			queryTimeout = duration
		}

		operatorKey := os.Getenv(EnvOperatorKey)
		vrfKey := os.Getenv(EnvVRFKey)

		cfg = &Config{
			GRPCEndpoint:    getEnvOrDefault(EnvChainGRPC, DefaultGRPCEndpoint),
			GRPCRequireTLS:  grpcRequireTLS,
			RPCEndpoint:     getEnvOrDefault(EnvChainRPC, DefaultRPCEndpoint),
			QueryTimeout:    queryTimeout,
			ChainID:         getEnvOrDefault(EnvChainID, DefaultChainID),
			APIPort:         getEnvOrDefault(EnvAPIPort, DefaultAPIPort),
			OperatorKey:     operatorKey,
			OperatorAddress: strings.TrimSpace(os.Getenv(EnvOperatorAddress)),
			VRFKey:          vrfKey,
			BatchSize:       batchSize,
			DataDir:         getEnvOrDefault(EnvDataDir, DefaultDataDir),
			AutoMode:        operatorKey == "" && vrfKey == "",
		}
	})
	return cfgErr
}

// Get returns the loaded configuration.
// Panics if Load() was not called successfully first.
func Get() *Config {
	if cfg == nil {
		panic("config.Load() must be called before config.Get()")
	}
	return cfg
}

func getEnvOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}
