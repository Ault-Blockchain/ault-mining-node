package client

import (
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	agenttypes "github.com/Ault-Blockchain/ault/v2/x/agent/types"
	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

// ChainClient handles all chain interactions
type ChainClient struct {
	grpcConn          *grpc.ClientConn
	queryClient       minertypes.QueryClient
	licenseClient     licensetypes.QueryClient
	authClient        authtypes.QueryClient
	accountxClient    accountxtypes.QueryClient
	agentClient       agenttypes.QueryClient
	txClient          txtypes.ServiceClient
	grpcEndpoints     []grpcEndpointConfig
	rpcEndpoints      []string
	epochQueryConns   map[grpcEndpointConfig]*grpc.ClientConn
	epochQueryClients map[grpcEndpointConfig]minertypes.QueryClient
	chainID           string
	queryTimeout      time.Duration

	// privKey signs every tx. address is the operator (miner) address used in
	// messages and queries. agentAddress is set in mining agent mode, when
	// privKey belongs to the operator's mining agent instead of the operator.
	privKey      cryptotypes.PrivKey
	address      sdk.AccAddress
	agentAddress sdk.AccAddress

	// signing/encoding
	interfaceRegistry codectypes.InterfaceRegistry
	protoCodec        *codec.ProtoCodec
	txConfig          client.TxConfig

	// Sequence/number management (serialize signing and keep a local next sequence)
	mu          sync.Mutex
	endpointMu  sync.RWMutex
	epochMu     sync.Mutex
	closed      bool
	accNum      uint64
	nextSeq     uint64
	seqInit     bool
	lastSeqSync time.Time

	// Fee-free gas limits cache (per-msg-type-URL). Values come from the
	// chain's accountx Query/FeeFreeGasLimits RPC and change only on chain
	// upgrades, so a short TTL is enough to pick them up automatically.
	gasLimitsMu      sync.Mutex
	gasLimitsCache   map[string]feeFreeGasLimit
	gasLimitsCacheAt time.Time
}

// feeFreeGasLimit mirrors accountxtypes.FeeFreeGasLimit but without the
// dependency on the proto pointer; gas = base + perUnit * n.
type feeFreeGasLimit struct {
	base    uint64
	perUnit uint64
}
