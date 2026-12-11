package mining

import (
	"context"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

// MinerManager manages mining for an owner with multiple licenses
type MinerManager struct {
	ownerAddr   sdk.AccAddress
	vrfPrivKey  []byte // ecvrf private key bytes
	vrfPubKey   []byte // ecvrf public key bytes (32 bytes)
	licensesMu  sync.RWMutex
	licenses    []uint64
	selfMining  bool
	chainClient ChainClient
	stats       *MiningStats

	refreshingLicenses bool // guarded by licensesMu
	streamLicenses     bool
	indexedEpoch       uint64 // guarded by licensesMu
	indexedHeight      int64
	indexedBlockTime   time.Time
	indexedLicenses    []uint64
}

// ChainClient defines the interface for chain interactions
// This allows for dependency injection and testing
type ChainClient interface {
	GetOwnerAddress() (sdk.AccAddress, error)
	GetOwnerKeyInfo(ctx context.Context, owner string) (*minertypes.QueryOwnerKeyResponse, error)
	GetLicenseMinerInfo(ctx context.Context, licenseID uint64) (*minertypes.QueryLicenseMinerInfoResponse, error)
	GetMiningLicenses(ctx context.Context, miner string, selfMining bool) ([]uint64, error)
	MonitorEpochs(ctx context.Context, epochChan chan<- *minertypes.QueryEpochResponse) error
	MonitorDelegatedEpochs(ctx context.Context, publish func(*minertypes.QueryEpochResponse, []uint64)) error
	MonitorSelfMiningEpochs(ctx context.Context, publish func(*minertypes.QueryEpochResponse, int64, time.Time, []uint64)) error
	LatestBlockTime(ctx context.Context) (time.Time, error)
	GetParams(ctx context.Context) (*minertypes.Params, error)
	BatchSubmitWork(ctx context.Context, workResults []minertypes.WorkSubmission) (string, error)
	GetCurrentEpoch(ctx context.Context) (*minertypes.QueryEpochResponse, error)
	SetOwnerVRFKey(ctx context.Context, vrfPubkey []byte, nonce uint64, autoPoP bool) error
	GetChainID() string
	Close()
}
